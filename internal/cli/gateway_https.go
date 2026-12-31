// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"time"

	"github.com/samjetski/lilac/internal/gateway"
	"github.com/spf13/cobra"
)

// Keep the existing Compose endpoint for host probes; sbx authenticates on the
// TLS leg. The upstream and both socket addresses are always host loopback.
func newGatewayHTTPS(opts *options) *cobra.Command {
	var host, cert, key string
	var port int
	cmd := &cobra.Command{Use: "serve-https", Short: "Serve the local gateway over loopback HTTPS in the foreground", Args: cobra.NoArgs}
	cmd.Flags().StringVar(&host, "hostname", "", "Gateway certificate DNS name resolving to host loopback")
	cmd.Flags().StringVar(&cert, "cert", "", "PEM certificate chain trusted by the sbx host")
	cmd.Flags().StringVar(&key, "key", "", "Matching PEM private key")
	cmd.Flags().IntVar(&port, "port", 4443, "HTTPS loopback port (0 selects a free port)")
	for _, flag := range []string{"hostname", "cert", "key"} {
		_ = cmd.MarkFlagRequired(flag)
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		dir, err := gatewayDir(cmd, opts)
		if err != nil {
			return err
		}
		raw, err := gateway.URL(dir)
		if err != nil {
			return err
		}
		upstream, err := url.Parse(raw)
		if err != nil {
			return err
		}
		pair, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return errors.New("cannot load gateway TLS certificate and private key")
		}
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil || leaf.VerifyHostname(host) != nil {
			return errors.New("gateway TLS certificate does not cover --hostname")
		}
		ips, err := net.DefaultResolver.LookupIPAddr(cmd.Context(), host)
		if err != nil {
			return fmt.Errorf("resolve HTTPS hostname: %w", err)
		}
		hasIPv4 := false
		for _, ip := range ips {
			if !ip.IP.IsLoopback() {
				return errors.New("HTTPS hostname must resolve only to loopback")
			}
			hasIPv4 = hasIPv4 || ip.IP.Equal(net.IPv4(127, 0, 0, 1))
		}
		if !hasIPv4 {
			return errors.New("HTTPS hostname must resolve to 127.0.0.1")
		}
		ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return err
		}
		defer ln.Close()
		listenPort := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
		if listenPort == upstream.Port() {
			return errors.New("HTTPS listener and LiteLLM must use different ports")
		}
		origin := "https://" + net.JoinHostPort(host, listenPort)
		if opts.json {
			err = json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]string{"gateway_url": origin, "probe_url": raw})
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Gateway URL: %s\nProbe URL: %s\n", origin, raw)
		}
		if err != nil {
			return err
		}
		server := &http.Server{Handler: &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(upstream) }}, ReadHeaderTimeout: 10 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}}
		stop := context.AfterFunc(cmd.Context(), func() { _ = server.Close() })
		defer stop()
		err = server.ServeTLS(ln, "", "")
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
	return cmd
}

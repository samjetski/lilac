// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGatewayServeHTTPS(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: hello\n\n")
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	write(".env", []byte("LITELLM_PORT="+u.Port()+"\n"))
	t.Setenv("LITELLM_PORT", "")
	fixture := httptest.NewTLSServer(nil)
	defer fixture.Close()
	pair := fixture.TLS.Certificates[0]
	cert := write("cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]}))
	keyDER, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	key := write("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	output, writer := io.Pipe()
	defer output.Close()
	cmd := NewCommand("test", writer, io.Discard)
	cmd.SetArgs([]string{"--dir", dir, "--json", "gateway", "serve-https", "--hostname", "127.0.0.1", "--port", "0", "--cert", cert, "--key", key})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { err := cmd.ExecuteContext(ctx); writer.CloseWithError(err); done <- err }()
	var info struct {
		Gateway string `json:"gateway_url"`
		Probe   string `json:"probe_url"`
	}
	if err = json.NewDecoder(output).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.Probe != up.URL {
		t.Fatalf("wrong upstream: %s", info.Probe)
	}
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	defer client.CloseIdleConnections()
	req, err := http.NewRequest("POST", info.Gateway+"/v1/messages", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer fixture")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || string(b) != "data: hello\n\n" {
		t.Fatalf("proxy response: %d %q %v", resp.StatusCode, b, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

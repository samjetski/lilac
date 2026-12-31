// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/config"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
	"golang.org/x/term"
)

type doctorCheck struct {
	Source string `json:"source"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func printDoctorChecks(out io.Writer, checks []doctorCheck) {
	file, ok := out.(*os.File)
	color := ok && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(file.Fd()))
	for _, check := range checks {
		label := fmt.Sprintf("%-8s", check.Status)
		if color {
			code := map[string]string{"PASS": "32", "FAIL": "31", "UNKNOWN": "33", "NOT RUN": "33", "INFO": "36", "CONFIG": "34", "HISTORY": "35"}[check.Status]
			if code != "" {
				label = "\x1b[" + code + "m" + label + "\x1b[0m"
			}
		}
		fmt.Fprintf(out, "%s %s: %s\n", label, check.Source, check.Reason)
	}
}

type doctorReport struct {
	Binding     string        `json:"binding"`
	Client      string        `json:"client"`
	Sandbox     string        `json:"sandbox,omitempty"`
	Target      string        `json:"target,omitempty"`
	Model       string        `json:"model"`
	ModelSource string        `json:"model_source"`
	ObservedAt  time.Time     `json:"observed_at"`
	Checks      []doctorCheck `json:"checks"`
}

func (r *doctorReport) add(source, status, reason string) {
	r.Checks = append(r.Checks, doctorCheck{source, status, reason})
}

func doctorBindings(ctx context.Context, dir, kind, agent, name, id string) ([]registry.ClientRecord, error) {
	rows, err := registry.ListClients(ctx, filepath.Join(dir, registry.Filename))
	if err != nil {
		return nil, err
	}
	var matches []registry.ClientRecord
	for _, r := range rows {
		if r.Kind == kind && r.Target == name && (agent == "" || r.Client == agent) && (id == "" || r.ID == id) {
			matches = append(matches, r)
		}
	}
	return matches, nil
}

func newDoctor(o *options) *cobra.Command {
	var agent, name, id, model, ssh, sshConfig, probeURL, targetPython string
	var local, send, credentials bool
	c := &cobra.Command{Use: "doctor", Short: "Diagnose a target and its recorded clients", Args: cobra.NoArgs}
	c.Flags().StringVar(&agent, "client", "", "Limit diagnosis to claude or opencode")
	c.Flags().StringVar(&name, "sbx", "", "Sandbox name")
	c.Flags().StringVar(&id, "binding", "", "Select a specific recorded incarnation")
	c.Flags().StringVar(&model, "model", "", "Public gateway model ID (default: configured model)")
	c.Flags().BoolVar(&local, "local", false, "Diagnose clients on this host")
	c.Flags().StringVar(&ssh, "ssh", "", "Diagnose clients on this SSH target")
	c.Flags().StringVar(&sshConfig, "ssh-config", "", "Invocation-only SSH configuration")
	c.Flags().StringVar(&probeURL, "probe-url", "", "Host-side catalogue URL for local or SSH delivery")
	c.Flags().StringVar(&targetPython, "target-python", "", "Python 3.10+ on a local or SSH target")
	c.Flags().BoolVar(&send, "send-message", false, "Send one test message through the selected client and verify its reply. May incur provider charges and create session state.")
	c.Flags().BoolVar(&credentials, "credentials", false, "Check the delivered credential from the target; allow a foreground Keychain access prompt if needed")
	c.MarkFlagsMutuallyExclusive("local", "ssh", "sbx")
	c.RunE = func(c *cobra.Command, _ []string) error {
		timeout := 45 * time.Second
		if credentials {
			timeout += 2 * time.Minute // Allow time to answer foreground Keychain prompts.
		}
		if send {
			timeout += 50 * time.Second
		}
		ctx, cancel := context.WithTimeout(c.Context(), timeout)
		defer cancel()
		dir, err := clientDir(c, o)
		if err != nil {
			return err
		}
		if !c.Flags().Changed("local") && !c.Flags().Changed("ssh") && !c.Flags().Changed("sbx") {
			if agent != "" || id != "" || send || credentials || model != "" || sshConfig != "" || probeURL != "" || targetPython != "" {
				return errors.New("select an explicit target for client, binding, model, SSH, credential or message options")
			}
			return systemDoctor(ctx, c, o, dir)
		}
		data, err := gateway.ReadConfigFile(filepath.Join(dir, "lilac.yaml"))
		if err != nil && !os.IsNotExist(err) {
			return errors.New("cannot read preferences")
		}
		if c.Flags().Changed("client") && agent != "claude" && agent != "opencode" {
			return errors.New("--client must be claude or opencode")
		}
		if c.Flags().Changed("model") && strings.TrimSpace(model) == "" {
			return errors.New("--model must not be empty")
		}
		if c.Flags().Changed("binding") && id == "" || c.Flags().Changed("probe-url") && probeURL == "" || c.Flags().Changed("target-python") && targetPython == "" {
			return errors.New("binding, probe URL and Python overrides must not be empty")
		}
		if send && agent == "" {
			return errors.New("--send-message requires --client claude or opencode")
		}
		kind := "sbx"
		if c.Flags().Changed("local") && !local {
			return errors.New("--local must select a target")
		}
		if local {
			kind, name = "local", "local"
		} else if ssh != "" {
			kind, name = "ssh", ssh
		}
		if name == "" {
			return errors.New("select a nonempty target")
		}
		if kind == "sbx" && (probeURL != "" || targetPython != "") {
			return errors.New("sandbox diagnosis uses the prepared kit's endpoints and interpreter")
		}
		if c.Flags().Changed("ssh-config") && (kind != "ssh" || sshConfig == "") {
			return errors.New("--ssh-config requires an SSH target and a nonempty path")
		}
		rows, err := doctorBindings(ctx, dir, kind, agent, name, id)
		if err != nil {
			return err
		}
		single := agent != "" || id != ""
		if len(rows) == 0 {
			if id != "" {
				return errors.New("no matching recorded binding")
			}
			agents := []string{"claude", "opencode"}
			if agent != "" {
				agents = []string{agent}
			}
			for _, a := range agents {
				rows = append(rows, registry.ClientRecord{Kind: kind, Target: name, Client: a})
			}
		}
		if single && len(rows) > 1 {
			return errors.New("multiple recorded bindings; select --binding from client list")
		}
		reports := make([]doctorReport, len(rows))
		var probes []func() bool
		ok := true
		for i, row := range rows {
			reports[i] = doctorReport{Binding: row.ID, Client: row.Client, Model: model, ObservedAt: time.Now().UTC()}
			r := &reports[i]
			var probe func() bool
			var passed bool
			if kind == "sbx" {
				r.Sandbox = name
			} else {
				r.Target = name
			}
			if err = doctorPreferences(ctx, r, data, row); err != nil {
				passed = false
			} else if kind == "sbx" {
				probe, passed, err = r.checkHost(ctx, dir, data, row, send, credentials)
			} else {
				probe, passed, err = r.direct(ctx, dir, data, row, sshConfig, probeURL, targetPython, send, credentials)
			}
			if err != nil {
				r.add("binding", "UNKNOWN", err.Error())
			} else {
				probes = append(probes, probe)
			}
			ok = ok && passed
		}
		for _, probe := range probes {
			if !probe() {
				ok = false
			}
		}
		for i := range reports {
			r := &reports[i]
			if len(r.Checks) == 0 || r.Checks[len(r.Checks)-1].Source != "native inference" {
				r.add("native inference", "NOT RUN", "target prerequisites not established")
			}
		}
		if o.json {
			if single {
				err = writeJSON(c.OutOrStdout(), reports[0])
			} else {
				field := "target"
				if kind == "sbx" {
					field = "sandbox"
				}
				err = writeJSON(c.OutOrStdout(), map[string]any{field: name, "bindings": reports})
			}
			if err != nil {
				return err
			}
		} else {
			for _, r := range reports {
				fmt.Fprintf(c.OutOrStdout(), "%s / %s; binding %s; %s\n", r.Client, name, r.Binding, r.ObservedAt.Format(time.RFC3339))
				if r.Model != "" {
					fmt.Fprintf(c.OutOrStdout(), "Model: %s (%s)\n", r.Model, r.ModelSource)
				}
				printDoctorChecks(c.OutOrStdout(), r.Checks)
			}
		}
		if !ok {
			return errors.New("requested doctor checks did not all pass")
		}
		return nil
	}
	return c
}

func (r *doctorReport) checkHost(ctx context.Context, dir string, data []byte, row registry.ClientRecord, send, credentials bool) (probe func() bool, passed bool, err error) {
	prefs, err := config.Resolve(data, config.Target{Kind: "sbx", Name: r.Sandbox}, r.Client)
	if err != nil {
		return nil, false, errors.New("invalid client, sandbox selector or preferences")
	}
	if row.ID == "" {
		return r.unboundSandbox(ctx, dir, row, send || credentials), true, nil
	}
	k, err := sandbox.Load(dir, row.ID)
	if err != nil {
		return nil, false, err
	}
	if k.Name != r.Sandbox || k.Client != r.Client || k.Gateway != row.GatewayURL {
		return nil, false, errors.New("kit does not match recorded binding")
	}
	r.ModelSource = "--model"
	if r.Model == "" {
		r.Model = k.Model
		r.ModelSource = "prepared kit"
		if r.Client == "opencode" {
			r.Model = strings.TrimPrefix(r.Model, "lilac/")
		}
	}
	for _, endpoint := range []struct{ field, value string }{{"gateway_url", k.Gateway}, {"probe_url", k.Probe}} {
		u, err := url.Parse(endpoint.value)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, false, errors.New("invalid endpoint in prepared kit")
		}
		reason := u.Scheme + "://" + u.Host + " (prepared kit)"
		if v, ok := prefs.Values[endpoint.field].(string); ok && v != endpoint.value {
			reason += "; current preference differs (from " + prefs.Origins[endpoint.field] + ")"
		}
		r.add(endpoint.field, "CONFIG", reason)
	}
	approved := true
	if u, e := url.Parse(k.Gateway); e != nil || u.Scheme != "https" || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" || k.Resource != "" && !strings.EqualFold(k.Resource, u.Host) {
		return nil, false, errors.New("kit HTTPS authority and policy resource do not match")
	} else if k.Resource != "" {
		home, err := os.UserHomeDir()
		approved = err == nil && exactApproval(filepath.Join(k.Path(dir), "credential-binding.json"), k) && exactApproval(filepath.Join(home, ".config", "sbx", "credentials.yaml"), k)
		if approved {
			r.add("sbx service declaration", "CONFIG", "kit and host approve the same exact authority")
		} else {
			r.add("sbx service declaration", "FAIL", "kit or host approval unavailable or differs from kit authority")
		}
		probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		address := u.Host
		if u.Port() == "" {
			address += ":443"
		}
		conn, e := (&tls.Dialer{}).DialContext(probeCtx, "tcp", address)
		cancel()
		if e != nil {
			r.add("host HTTPS listener", "UNKNOWN", "host could not establish a trusted TLS connection; guest trust checked separately")
		} else {
			conn.Close()
			r.add("host HTTPS listener", "PASS", "certificate and hostname verified from controller")
		}
	}
	history := "no successful guest verification recorded"
	if !row.LastVerified.IsZero() {
		history = row.LastVerified.UTC().Format(time.RFC3339Nano) + " UUID " + row.TargetIdentity
	}
	r.add("registry.last_verified", "HISTORY", history)
	r.add("registry.status", "INFO", row.Status)
	credentialOK := false
	if row.Status == "succeeded" {
		var value []byte
		value, credentialOK = r.retained(ctx, dir, row, credentials)
		clear(value)
	}
	key, err := gateway.MasterKey(dir)
	var gw *gateway.Client
	if err == nil {
		gw, err = gateway.NewClient(k.Probe, key)
	}
	hostOK := false
	if err != nil {
		r.add("host /v1/models", "UNKNOWN", "cannot initialize host catalogue access")
	} else {
		hostOK = r.host(ctx, gw)
	}
	return func() bool {
		ok := r.live(ctx, row, k, gw, approved)
		return r.message(send, ok && hostOK && credentialOK, func() error { return (sandbox.Runtime{Kit: k, ID: row.TargetIdentity}).SendTestMessage(ctx, r.Model) }) && ok
	}, hostOK && credentialOK, nil
}

func exactApproval(file string, k sandbox.Kit) bool {
	payload, err := gateway.ReadConfigFile(file)
	var declaration struct {
		Bindings map[string]struct {
			APIKey struct {
				Domains []string `yaml:"domains"`
			} `yaml:"apiKey"`
		} `yaml:"bindings"`
	}
	if err != nil || yaml.Unmarshal(payload, &declaration) != nil {
		return false
	}
	domains := declaration.Bindings[k.Service()].APIKey.Domains
	return len(domains) == 1 && domains[0] == k.Resource
}

func (r *doctorReport) message(send, ready bool, run func() error) bool {
	if !send {
		r.add("native inference", "NOT RUN", "no test message requested")
		return true
	}
	if !ready || r.Model == "" {
		r.add("native inference", "NOT RUN", "test-message prerequisites not established")
		return false
	}
	start := time.Now()
	err := run()
	elapsed := time.Since(start).Round(time.Millisecond)
	if err != nil {
		r.add("native inference", "FAIL", fmt.Sprintf("expected reply not verified in %s; not retried", elapsed))
		return false
	}
	r.add("native inference", "PASS", fmt.Sprintf("expected test reply received in %s", elapsed))
	return true
}

func (r *doctorReport) host(ctx context.Context, gw *gateway.Client) bool {
	cat, err := gw.DiagnosticCatalogue(ctx)
	if err != nil {
		var httpErr *gateway.HTTPError
		if errors.As(err, &httpErr) {
			r.add("host /v1/models", "FAIL", httpErr.Error())
		} else {
			r.add("host /v1/models", "UNKNOWN", "catalogue request or response unavailable")
		}
		return false
	}
	return r.checkModels(cat)
}

func (r *doctorReport) checkModels(cat gateway.Catalogue) bool {
	if r.Model == "" {
		r.add("host /v1/models", "PASS", fmt.Sprintf("catalogue reachable; %d models listed", len(cat.Models)))
		r.add("model compatibility", "NOT RUN", "no model selected")
		return true
	}
	for _, m := range cat.Models {
		if m.ID != r.Model {
			continue
		}
		if m.AnthropicModel != "" {
			reason := "Anthropic route: " + m.AnthropicModel
			if len(m.AnthropicEfforts) > 0 {
				reason += "; advertised adaptive efforts: " + strings.Join(m.AnthropicEfforts, ", ")
			}
			r.add("host /model/info", "INFO", reason)
		}
		if m.OutputTokens > 0 {
			r.add("host /model/info", "INFO", fmt.Sprintf("group output limit: %d tokens", m.OutputTokens))
		}
		if m.WindowTokens > 0 {
			r.add("host /model/info", "INFO", fmt.Sprintf("reported total context window: %d tokens", m.WindowTokens))
		}
		if m.UpstreamModel != "" {
			r.add("host /model/info", "INFO", strings.TrimSpace("reported upstream model: "+m.UpstreamModel+" "+m.UpstreamVersion))
		}
		r.add("host /v1/models", "PASS", "model listed")
		if m.ContextTokens > 0 {
			r.add("host /model/info", "INFO", fmt.Sprintf("group input limit: %d tokens", m.ContextTokens))
		} else {
			r.add("host /model/info", "UNKNOWN", "no reliable group input limit")
		}
		if !client.CompatibleChatModel(m, r.Client) {
			r.add("host /model/info", "FAIL", "group excluded by client model selection")
			return false
		}
		return true
	}
	r.add("host /v1/models", "FAIL", "model absent from host catalogue")
	return false
}

func (r *doctorReport) live(ctx context.Context, rec registry.ClientRecord, k sandbox.Kit, gw *gateway.Client, approved bool) bool {
	row, err := sandbox.Observe(ctx, k.Name)
	switch {
	case err != nil:
		r.add("sbx identity", "UNKNOWN", err.Error())
	case row.ID != rec.TargetIdentity:
		r.add("sbx identity", "FAIL", "recorded "+rec.TargetIdentity+" differs from current "+row.ID)
	default:
		r.add("sbx identity", "PASS", "current UUID "+row.ID)
		switch {
		case rec.Status != "succeeded":
			r.add("guest /v1/models", "NOT RUN", "binding "+rec.Status)
		case !approved:
			r.add("guest /v1/models", "NOT RUN", "exact host service approval not established")
		case row.State != "running":
			r.add("guest /v1/models", "NOT RUN", "sandbox not confirmed running")
		case gw == nil:
			r.add("guest /v1/models", "NOT RUN", "host sentinel rejection not established")
		default:
			if !k.Registration(ctx) {
				r.add("sbx registration", "UNKNOWN", "cannot establish one sandbox-scoped registration and no global registration")
				r.add("guest /v1/models", "NOT RUN", "scoped registration not established")
				return false
			}
			r.add("sbx registration", "PASS", "one sandbox-scoped service; no global registration")
			r.add("sbx network policy", "INFO", k.NetworkPolicy(ctx))
			var denied *gateway.HTTPError
			err := gw.CheckKey(ctx, client.ProxySentinel)
			if !errors.As(err, &denied) || (denied.Status != 401 && denied.Status != 403) {
				r.add("guest /v1/models", "NOT RUN", "host sentinel rejection not established")
				return false
			}
			status, reason := (sandbox.Runtime{Kit: k, ID: row.ID}).ProbeRunning(ctx, r.Model)
			r.add("guest /v1/models", status, reason)
			return status == "PASS"
		}
		return false
	}
	r.add("guest /v1/models", "NOT RUN", "identity not confirmed")
	return false
}

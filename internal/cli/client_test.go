// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samjetski/lilac/internal/app"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/model"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/samjetski/lilac/internal/targetio"
	"github.com/spf13/cobra"
)

func runClientCLI(d clientDependencies, args ...string) (string, error) {
	var out bytes.Buffer
	var o options
	c := &cobra.Command{Use: "lilac", SilenceErrors: true, SilenceUsage: true}
	c.PersistentFlags().StringVar(&o.directory, "dir", "", "")
	c.PersistentFlags().BoolVar(&o.json, "json", false, "")
	c.AddCommand(newClientsWithDependencies(&o, d))
	c.SetOut(&out)
	c.SetErr(&out)
	c.SetArgs(append([]string{"client"}, args...))
	err := c.Execute()
	return out.String(), err
}

type cliClientTransport struct {
	body     []byte
	identity string
	fail     bool
	reads    int
}

func (f *cliClientTransport) Observe(ctx context.Context) (targetio.Observation, error) {
	if f.fail {
		return targetio.Observation{}, errors.New("SECRET collaborator stderr")
	}
	return targetio.Observation{Home: "/home/example", User: "example", Identity: f.identity}, nil
}
func (f *cliClientTransport) Read(_ context.Context, path string) ([]byte, bool, error) {
	f.reads++
	if strings.HasSuffix(path, ".lilac-key") {
		return nil, false, nil
	}
	return f.body, f.body != nil, nil
}
func (*cliClientTransport) Apply(context.Context, string, []byte, string, uint32) error {
	panic("unexpected write")
}

type cliClientGateway struct{}

func TestOpenCodePreviewNoWritesOrSecrets(t *testing.T) {
	for _, target := range []string{"--local", "--ssh=dev"} {
		dir := t.TempDir()
		d := clientTestDeps(&cliClientTransport{body: []byte(`{"mcp":{"secret-extension":"PRIVATE"}}`)})
		out, err := runClientCLI(d, "setup", "opencode", target, "--dry-run", "--settings=~/opencode.jsonc", "--dir", dir, "--json", "--gateway-url=http://target:4000")
		if err != nil || !json.Valid([]byte(out)) || strings.Contains(out, "PRIVATE") || !strings.Contains(out, "lilac/chat") {
			t.Fatalf("preview: %s %v", out, err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatal("preview modified registry/config directory")
		}
	}
}

func (cliClientGateway) Catalogue(context.Context) (gateway.Catalogue, error) {
	return gateway.Catalogue{Models: []model.Model{{ID: "chat", ContextTokens: 1000}}}, nil
}
func (cliClientGateway) GenerateKey(context.Context, string) (gateway.Key, error) {
	panic("unexpected key generation")
}
func (cliClientGateway) CheckKey(context.Context, string) error  { panic("unexpected key check") }
func (cliClientGateway) DeleteKey(context.Context, string) error { panic("unexpected deletion") }

func clientTestDeps(tr *cliClientTransport) clientDependencies {
	return clientDependencies{
		transport: func(client.Target) (client.Transport, error) { return tr, nil },
		gateway:   func(string, string) (app.GatewayAPI, error) { return cliClientGateway{}, nil },
		masterKey: func(string) (string, error) { return "SECRET-master", nil },
		url:       func(string) (string, error) { return "http://localhost:4000", nil },
		store:     func() (secrets.Store, error) { return nil, errors.New("SECRET keychain error") },
	}
}

type cliInstallingTransport struct {
	*cliClientTransport
	t *testing.T
}

func (tr cliInstallingTransport) EnsureClient(ctx context.Context, name string, dry bool) (targetio.Installation, error) {
	if !dry {
		tr.t.Fatal("dry run installed Claude")
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < 9*time.Minute {
		tr.t.Fatal("--install did not use 10m default")
	}
	return targetio.Installation{Path: "/home/example/.local/bin/" + name, Status: "planned"}, nil
}

func TestClientInstallPreview(t *testing.T) {
	tr := &cliClientTransport{identity: "target"}
	d := clientTestDeps(tr)
	d.transport = func(client.Target) (client.Transport, error) {
		return cliInstallingTransport{tr, t}, nil
	}
	for _, name := range []string{"claude", "opencode"} {
		out, err := runClientCLI(d, "setup", name, "--local", "--install", "--dry-run", "--json", "--dir", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		var report clientSetupEnvelope
		if err := json.Unmarshal([]byte(out), &report); err != nil || report.Result.Installation == nil ||
			report.Result.Installation.Status != "planned" || filepath.Base(report.Result.Installation.Path) != name {
			t.Fatalf("%s: %v", out, err)
		}
	}
}

type progressClientTransport struct{ *cliClientTransport }

type v1Transport struct {
	*cliClientTransport
	version string
}

func (tr v1Transport) EnsureClient(_ context.Context, _ string, dry bool) (targetio.Installation, error) {
	if dry {
		r := targetio.Installation{Path: "/bin/opencode", Status: "present"}
		if tr.version != "" {
			r.Version, r.VersionSource = tr.version, "homebrew"
		}
		return r, nil
	}
	return targetio.Installation{}, targetio.ErrOpenCodeV1
}

func TestOpenCodeInstallReportsV1(t *testing.T) {
	d := clientTestDeps(&cliClientTransport{})
	tr := &v1Transport{cliClientTransport: &cliClientTransport{}}
	d.transport = func(client.Target) (client.Transport, error) { return tr, nil }
	args := []string{"setup", "opencode", "--local", "--install", "--dir", t.TempDir()}
	out, err := runClientCLI(d, append(args, "--dry-run")...)
	if err != nil || !strings.Contains(out, "version unchecked") {
		t.Fatalf("preview: %s %v", out, err)
	}
	tr.version = "1.7.0"
	out, err = runClientCLI(d, append(args, "--dry-run")...)
	if err != nil || !strings.Contains(out, "Version: 1.7.0 (homebrew)") || !strings.Contains(out, "apply requires V2") {
		t.Fatalf("version hint: %s %v", out, err)
	}
	out, err = runClientCLI(d, append(args, "--json")...)
	if !errors.Is(err, targetio.ErrOpenCodeV1) || !strings.Contains(out, "OpenCode V1 detected") {
		t.Fatalf("apply: %s %v", out, err)
	}
}

func (tr progressClientTransport) Apply(_ context.Context, _ string, body []byte, _ string, _ uint32) error {
	tr.body = bytes.Clone(body)
	return nil
}
func (tr progressClientTransport) EnsureClient(_ context.Context, _ string, dry bool) (targetio.Installation, error) {
	status := "installed"
	if dry {
		status = "planned"
	}
	return targetio.Installation{Path: "/home/example/.local/bin/claude", Status: status}, nil
}

type progressClientGateway struct{ cliClientGateway }

func (progressClientGateway) GenerateKey(context.Context, string) (gateway.Key, error) {
	return gateway.Key{Value: "SECRET-progress-key"}, nil
}

func TestClientProgressOutputModes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		flags    []string
		progress bool
		trace    bool
		json     bool
		silent   bool
		failure  bool
	}{
		{name: "default", progress: true},
		{name: "verbose json", flags: []string{"-v", "--json"}, progress: true, trace: true, json: true},
		{name: "quiet", flags: []string{"-q"}, silent: true},
		{name: "quiet json", flags: []string{"--quiet", "--json"}, json: true},
		{name: "dry json", flags: []string{"--dry-run", "-v", "--json"}, json: true},
		{name: "quiet failure", flags: []string{"-q"}, silent: true, failure: true},
		{name: "failure", progress: true, failure: true},
		{name: "exclusive", flags: []string{"-q", "-v"}, silent: true, failure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := progressClientTransport{&cliClientTransport{identity: "machine", fail: tc.failure}}
			d := clientTestDeps(tr.cliClientTransport)
			d.transport = func(client.Target) (client.Transport, error) { return tr, nil }
			d.gateway = func(string, string) (app.GatewayAPI, error) { return progressClientGateway{}, nil }
			d.store = func() (secrets.Store, error) { return secrets.NewMemory(), nil }
			opts := &options{directory: t.TempDir(), json: tc.json}
			cmd := newClientsWithDependencies(opts, d)
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			cmd.PersistentFlags().BoolVar(&opts.json, "json", tc.json, "")
			// Real command roots carry --dir; pass it explicitly to exercise resolution.
			cmd.PersistentFlags().StringVar(&opts.directory, "dir", opts.directory, "")
			var out, stderr bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&stderr)
			args := []string{"setup", "claude", "--local", "--install", "--dir", opts.directory}
			cmd.SetArgs(append(args, tc.flags...))
			err := cmd.Execute()
			if (err != nil) != tc.failure {
				t.Fatalf("error=%v output=%s", err, out.String())
			}
			if strings.Contains(stderr.String(), "Observing target") != tc.progress {
				t.Fatalf("progress: %q", stderr.String())
			}
			if strings.Contains(stderr.String(), "Effect:") != tc.trace {
				t.Fatalf("trace: %q", stderr.String())
			}
			if tc.progress && !tc.failure && !strings.Contains(stderr.String(), "Installing Claude Code") {
				t.Fatalf("missing installer phase: %q", stderr.String())
			}
			if tc.json && !json.Valid(out.Bytes()) {
				t.Fatalf("invalid stdout JSON: %q", out.String())
			}
			if tc.silent && (out.Len() > 0 || stderr.Len() > 0) {
				t.Fatalf("quiet output: %q %q", out.String(), stderr.String())
			}
			if strings.Contains(out.String()+stderr.String(), "SECRET") {
				t.Fatal("credential-bearing output")
			}
			if tc.progress {
				end := "Client setup completed"
				if tc.failure {
					end = "Client setup failed"
				}
				if !strings.Contains(stderr.String(), end) {
					t.Fatalf("missing completion: %q", stderr.String())
				}
			}
		})
	}
}

func TestClientFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"setup", "claude"}, "at least one"},
		{[]string{"setup", "other", "--local"}, "claude or opencode"},
		{[]string{"setup", "claude", "--local=false"}, "--local must be true"},
		{[]string{"setup", "claude", "--local", "--ssh", "example"}, "none of the others"},
		{[]string{"setup", "claude", "--local", "--ssh-config", "config"}, "requires an SSH"},
		{[]string{"setup", "claude", "--local", "--timeout=0"}, "positive"},
		{[]string{"setup", "claude", "--local", "--timeout=31m"}, "at most 30m"},
		{[]string{"setup", "claude", "--local", "--adopt-key", "--create-key"}, "none of the others"},
		{[]string{"inspect", "--id=x", "claude"}, "no positional"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			_, e := runClientCLI(clientDependencies{}, tc.args...)
			if e == nil || !strings.Contains(e.Error(), tc.want) {
				t.Fatalf("got %v, want %s", e, tc.want)
			}
		})
	}
}

func TestClientSetupProvenanceAndDryRun(t *testing.T) {
	dir := t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, "lilac.yaml"), []byte("clients: {local: {python: configured-python, probe_url: 'http://configured:4000', claude: {config_sources: [unused]}}}"), 0600); e != nil {
		t.Fatal(e)
	}
	tr := &cliClientTransport{identity: "machine"}
	d := clientTestDeps(tr)
	d.transport = func(target client.Target) (client.Transport, error) {
		if target.Python != "chosen-python" {
			t.Fatalf("target %+v", target)
		}
		return tr, nil
	}
	d.gateway = func(u, k string) (app.GatewayAPI, error) {
		if u != "http://probe:4000" || k != "SECRET-master" {
			t.Fatalf("gateway inputs")
		}
		return cliClientGateway{}, nil
	}
	// Start with no sources so the real planner can complete the dry run.
	data := []byte("clients: {local: {python: configured-python, probe_url: 'http://configured:4000'}}")
	if e := os.WriteFile(filepath.Join(dir, "lilac.yaml"), data, 0600); e != nil {
		t.Fatal(e)
	}
	out, e := runClientCLI(d, "setup", "claude", "--local", "--dir", dir, "--json", "--dry-run", "--target-python=chosen-python", "--probe-url=http://probe:4000")
	if e != nil {
		t.Fatal(e, out)
	}
	var got clientSetupEnvelope
	if e = json.Unmarshal([]byte(out), &got); e != nil {
		t.Fatal(e)
	}
	if got.Preferences.Origins["python"] != "--target-python" || got.Preferences.Values["gateway_url"] != "http://probe:4000" || got.Result.KeyAction != "create" || !got.Result.DryRun {
		t.Fatalf("%s", out)
	}
	if strings.Contains(out, "SECRET") {
		t.Fatal(out)
	}
	if _, e = os.Stat(filepath.Join(dir, registry.Filename)); !os.IsNotExist(e) {
		t.Fatal("dry run wrote registry", e)
	}
	tr.fail = true
	if e := os.WriteFile(filepath.Join(dir, "lilac.yaml"), []byte("clients: {local: {claude: {config_sources: [old, older, oldest]}}}"), 0600); e != nil {
		t.Fatal(e)
	}
	out, e = runClientCLI(d, "setup", "claude", "--local", "--dir", dir, "--json", "--dry-run", "--target-python=chosen-python", "--probe-url=http://probe:4000", "--config-source=first", "--config-source=second")
	if e == nil || strings.Contains(out+e.Error(), "SECRET") {
		t.Fatal(out, e)
	}
	if e = json.Unmarshal([]byte(out), &got); e != nil {
		t.Fatal(e)
	}
	if got.Preferences.Origins["config_sources.1"] != "--config-source" || got.Error != "target observation failed" {
		t.Fatal(out)
	}
	if _, ok := got.Preferences.Origins["config_sources.2"]; ok {
		t.Fatal("stale source origin", out)
	}
	values := got.Preferences.Values["config_sources"].([]any)
	if len(values) != 2 || values[0] != "first" || values[1] != "second" {
		t.Fatal(out)
	}
}

func seedClientRecord(t *testing.T, dir, settings string) registry.ClientRecord {
	t.Helper()
	ctx := context.Background()
	p := filepath.Join(dir, registry.Filename)
	if e := registry.Initialise(ctx, p); e != nil {
		t.Fatal(e)
	}
	r, e := registry.BeginAttempt(ctx, p, registry.ClientRecord{Kind: "local", Target: "local", Client: "claude", Home: "/home/example", User: "example", SettingsPath: settings, GatewayURL: "http://localhost:4000", TargetIdentity: "machine", TargetPython: "recorded-python"}, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	if e = registry.FinishAttempt(ctx, p, r.ID, time.Now(), true, true, ""); e != nil {
		t.Fatal(e)
	}
	return r
}

func TestClientResumePreviewDoesNotFinishPendingAttempt(t *testing.T) {
	dir := t.TempDir()
	record := seedClientRecord(t, dir, "/home/example/.claude/settings.json")
	db := filepath.Join(dir, registry.Filename)
	if _, err := registry.BeginAttempt(context.Background(), db, record, time.Now()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	d := clientTestDeps(&cliClientTransport{identity: "machine"})
	args := []string{"setup", "claude", "--local", "--dir", dir, "--dry-run", "--json"}
	if _, err := runClientCLI(d, args...); err == nil || !strings.Contains(err.Error(), "--resume") {
		t.Fatalf("missing recovery instruction: %v", err)
	}
	out, err := runClientCLI(d, append(args, "--resume")...)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "resume_interrupted_attempt") {
		t.Fatal("resume preview did not describe reconciliation")
	}
	after, err := os.ReadFile(db)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("resume preview mutated registry", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".setup.lock")); !os.IsNotExist(err) {
		t.Fatal("resume preview created a lock", err)
	}
}

func TestSetupReportsSafeNativeFailureAtFailingOperation(t *testing.T) {
	dir := t.TempDir()
	record := seedClientRecord(t, dir, "/home/example/.claude/settings.json")
	store := secrets.NewMemory()
	store.SetFailure(fmt.Errorf("SECRET raw backend text: %w", &secrets.SecurityStatusError{Code: -67050}))
	d := clientTestDeps(&cliClientTransport{identity: "machine"})
	d.store = func() (secrets.Store, error) { return store, nil }
	args := []string{"setup", "claude", "--local", "--json", "--dir", dir}
	out, err := runClientCLI(d, args...)
	if !errors.Is(err, app.ErrStoreAuthorization) || !strings.Contains(out, "write native store probe: credential store unavailable (macOS Security status -67050)") || strings.Contains(out+err.Error(), "SECRET") {
		t.Fatalf("probe failure: %v %s", err, out)
	}
	if err := registry.ChangeActive(context.Background(), filepath.Join(dir, registry.Filename), record.ID, registry.Active{
		KeyID: "fixture", Ref: secrets.Ref{Service: "fixture", Account: "missing"},
	}); err != nil {
		t.Fatal(err)
	}
	store.SetFailure(nil)
	out, err = runClientCLI(d, args...)
	if !errors.Is(err, app.ErrStoreAuthorization) || !strings.Contains(out, "read retained client credential: credential not found") {
		t.Fatalf("retained read: %v %s", err, out)
	}
	out, err = runClientCLI(d, append(args, "--dry-run")...)
	if err != nil || !strings.Contains(out, "blocked_reuse") || !strings.Contains(out, "read retained client credential: credential not found") {
		t.Fatalf("preview: %v %s", err, out)
	}
}

func TestClientInspectionOfflineAmbiguityAndLive(t *testing.T) {
	dir := t.TempDir()
	a := seedClientRecord(t, dir, "/home/example/a.json")
	seedClientRecord(t, dir, "/home/example/b.json")
	before, e := os.ReadFile(filepath.Join(dir, registry.Filename))
	if e != nil {
		t.Fatal(e)
	}
	out, e := runClientCLI(clientDependencies{}, "inspect", "claude", "--local", "--dir", dir, "--json")
	if e == nil || !strings.Contains(out, a.ID) || !strings.Contains(e.Error(), "ambiguous") {
		t.Fatal(out, e)
	}
	out, e = runClientCLI(clientDependencies{}, "inspect", "claude", "--local", "--settings=~/a.json", "--dir", dir, "--json")
	if e != nil || !strings.Contains(out, a.ID) || strings.Contains(out, "observed") {
		t.Fatal(out, e)
	}
	tr := &cliClientTransport{identity: "machine", body: []byte(`{"env":{"ANTHROPIC_AUTH_TOKEN":"SECRET-token"}}`)}
	d := clientTestDeps(tr)
	d.transport = func(target client.Target) (client.Transport, error) {
		if target.Python != "recorded-python" {
			t.Fatal(target)
		}
		return tr, nil
	}
	for _, body := range [][]byte{tr.body, nil, []byte(`SECRET invalid JSON`)} {
		tr.body = body
		out, e = runClientCLI(d, "inspect", "--id", a.ID[:12], "--live", "--dir", dir, "--json")
		if strings.Contains(out, "SECRET") || !strings.Contains(out, a.ID) {
			t.Fatal(out, e)
		}
		if body == nil && !strings.Contains(out, `"exists": false`) {
			t.Fatal(out)
		}
		if bytes.HasPrefix(body, []byte("SECRET")) && (e == nil || !strings.Contains(e.Error(), "valid JSON")) {
			t.Fatal(out, e)
		}
	}
	tr.identity = "different"
	reads := tr.reads
	out, e = runClientCLI(d, "inspect", "--id", a.ID, "--live", "--dir", dir, "--json")
	if !errors.Is(e, registry.ErrTargetChanged) || tr.reads != reads {
		t.Fatal(out, e)
	}
	after, e := os.ReadFile(filepath.Join(dir, registry.Filename))
	if e != nil || !bytes.Equal(before, after) {
		t.Fatal("inspection changed registry", e)
	}
}

func TestClientMissingAndMalformedPreferences(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	out, e := runClientCLI(clientDependencies{}, "list", "--dir", dir, "--json")
	if e != nil || strings.TrimSpace(out) != "[]" {
		t.Fatal(out, e)
	}
	_, e = runClientCLI(clientDependencies{}, "inspect", "--id=missing", "--dir", dir)
	if e == nil || !strings.Contains(e.Error(), "not found") {
		t.Fatal(e)
	}
	if _, e = os.Stat(dir); !os.IsNotExist(e) {
		t.Fatal("read created directory")
	}
	dir = t.TempDir()
	for _, doc := range []string{"clients: SECRET: [", "clients: {local: {claude: {statusline: true}}}"} {
		if e = os.WriteFile(filepath.Join(dir, "lilac.yaml"), []byte(doc), 0600); e != nil {
			t.Fatal(e)
		}
		out, e = runClientCLI(clientDependencies{}, "setup", "claude", "--local", "--dir", dir)
		if e == nil || strings.Contains(out+e.Error(), "SECRET") {
			t.Fatal(out, e)
		}
	}
	_, e = runClientCLI(clientTestDeps(&cliClientTransport{}), "setup", "claude", "--ssh=example", "--dir", t.TempDir())
	if e == nil || !strings.Contains(e.Error(), "requires --gateway-url") {
		t.Fatal(e)
	}
}

func TestClientDirectoryPrecedence(t *testing.T) {
	home, env, explicit := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LILAC_HOME", env)
	fallback := filepath.Join(home, ".lilac")
	if err := os.MkdirAll(fallback, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{fallback, env, explicit} {
		seedClientRecord(t, dir, "/home/example/"+filepath.Base(dir)+".json")
	}
	for _, tc := range []struct {
		dir   string
		args  []string
		unset bool
	}{
		{explicit, []string{"--dir", explicit}, false},
		{env, nil, false},
		{fallback, nil, true},
	} {
		if tc.unset {
			t.Setenv("LILAC_HOME", "")
		}
		out, err := runClientCLI(clientDependencies{}, append([]string{"list", "--json"}, tc.args...)...)
		if err != nil || !strings.Contains(out, "/home/example/"+filepath.Base(tc.dir)+".json") {
			t.Fatal(out, err)
		}
	}
}

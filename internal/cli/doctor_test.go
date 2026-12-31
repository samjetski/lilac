// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/samjetski/lilac/internal/targetio"
)

func TestDoctorExplicitTargetCredential(t *testing.T) {
	ctx := context.Background()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("LITELLM_MASTER_KEY", "fixture-admin")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	tr, err := targetio.NewTransport(targetio.Target{Kind: "local", Python: python})
	if err != nil {
		t.Fatal(err)
	}
	obs, err := tr.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Identity == "" {
		t.Skip("target has no stable identity")
	}
	calls := make(chan bool, 4)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected %s", r.Method)
		}
		if r.URL.Path == "/model/info" {
			fmt.Fprint(w, `{"data":[]}`)
			return
		}
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") == "Bearer fixture-delivered" {
			calls <- true
		}
		fmt.Fprint(w, `{"data":[{"id":"fixture"}]}`)
	}))
	defer host.Close()
	settings := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settings, []byte(fmt.Sprintf(`{"model":"fixture","env":{"ANTHROPIC_BASE_URL":%q,"ANTHROPIC_AUTH_TOKEN":"fixture-delivered"}}`, host.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	row := registry.ClientRecord{ID: uuid.NewString(), TargetIdentity: obs.Identity, Kind: "local", Target: "local", Client: "claude", User: obs.User, Home: obs.Home, Status: "succeeded", SettingsPath: settings, GatewayURL: host.URL}
	for _, explicit := range []bool{false, true} {
		r := doctorReport{Client: "claude"}
		probe, ok, err := r.direct(ctx, dir, nil, row, "", host.URL, python, false, explicit)
		if err != nil || !ok || probe() {
			t.Fatalf("unavailable retained reference must fail independently: %v %+v", err, r.Checks)
		}
		if (len(calls) == 1) != explicit {
			t.Fatalf("unexpected target request count %d: %+v", len(calls), r.Checks)
		}
		expected := "NOT RUN"
		if explicit {
			expected = "PASS"
		}
		found := false
		for _, c := range r.Checks {
			if c.Source == "target /v1/models" && c.Status == expected {
				found = true
			}
		}
		if !found {
			t.Fatal(r.Checks)
		}
	}
}

func TestDoctorEvidence(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected mutation %s", r.Method)
		}
		switch r.URL.Path {
		case "/v1/models":
			if r.Header.Get("Authorization") == "Bearer proxy-managed" {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"qwen"}]}`)
		case "/model/info":
			w.WriteHeader(502)
			fmt.Fprint(w, "private upstream details")
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer host.Close()
	k := sandbox.Kit{ID: uuid.NewString(), Name: "dev", Client: "claude", Model: "qwen", Probe: host.URL, Gateway: "https://gateway.example"}
	p := k.Path(dir)
	if err := os.MkdirAll(p, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(k)
	if err := os.WriteFile(filepath.Join(p, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, registry.Filename)
	ctx := context.Background()
	if err := registry.Initialise(ctx, db); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	row := registry.ClientRecord{ID: k.ID, Kind: "sbx", Target: k.Name, Client: k.Client, SettingsPath: filepath.Join(p, "spec.yaml"), GatewayURL: k.Gateway, TargetIdentity: id}
	at := time.Now().UTC()
	if _, err := registry.BeginAttempt(ctx, db, row, at); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishAttempt(ctx, db, k.ID, at, true, true, ""); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
echo "$1 $2" >> "$TRACE"
case "$1 $2" in
 'daemon status') echo '{"status":"running"}';;
 'inspect dev') printf '{"id":"%s","name":"dev","state":"%s"}\n' "$INSTANCE" "$STATE";;
 'secret ls') case "$*" in *--global*) echo '{"secrets":[]}';; *) echo '{"secrets":[{}]}';; esac;;
 'exec --help') printf '%s\n' "$HELP";;
 'exec --no-start') printf '%s\n' "$VERDICT";;
 *) exit 1;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "sbx"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("LITELLM_MASTER_KEY", "private-master")
	for _, tc := range []struct {
		name, id, state, help, verdict, want string
		ok, exec                             bool
	}{
		// The independent guest observation passes despite the fixture's absent retained key.
		{"unknown context", id, "running", "  --no-start    Never start", "listed", "model listed via guest proxy", false, true},
		{"bad gateway", id, "running", "  --no-start    Never start", "HTTP 502", "HTTP 502; upstream cause unknown", false, true},
		{"replacement", uuid.NewString(), "running", "", "", "identity not confirmed", false, false},
		{"stopped", id, "stopped", "", "", "sandbox not confirmed running", false, false},
		{"auto-start runtime", id, "running", "If stopped, it is started first", "", "no verified exec --no-start", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "trace")
			t.Setenv("TRACE", trace)
			t.Setenv("INSTANCE", tc.id)
			t.Setenv("STATE", tc.state)
			t.Setenv("HELP", tc.help)
			t.Setenv("VERDICT", tc.verdict)
			var out bytes.Buffer
			cmd := NewCommand("test", &out, &out)
			args := []string{"doctor", "--sbx", "dev", "--client", "claude", "--dir", dir, "--json"}
			cmd.SetArgs(args)
			err := cmd.Execute()
			if tc.ok != (err == nil) {
				t.Fatalf("err=%v, report=%s", err, out.String())
			}
			var report doctorReport
			if json.Unmarshal(out.Bytes(), &report) != nil || report.Binding != k.ID || !strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), "no reliable group input limit") {
				t.Fatal(out.String())
			}
			if strings.Contains(out.String(), "private-") || strings.Contains(out.String(), "private upstream") {
				t.Fatal("leaked private data")
			}
			calls, _ := os.ReadFile(trace)
			if !strings.Contains(string(calls), "inspect dev") || strings.Contains(string(calls), "exec --no-start") != tc.exec {
				t.Fatalf("unexpected sbx calls: %s", calls)
			}
			after, err := registry.GetClient(ctx, db, k.ID)
			if err != nil || !after.LastVerified.Equal(at) || !after.LastAttempt.Equal(at) {
				t.Fatal("history changed", err)
			}
		})
	}
	row.ID = uuid.NewString()
	row.TargetIdentity = uuid.NewString()
	row.SettingsPath = filepath.Join(dir, "kits", row.ID, "kit", "spec.yaml")
	if _, err := registry.BeginAttempt(ctx, db, row, at); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd := NewCommand("test", &out, &out)
	cmd.SetArgs([]string{"doctor", "--sbx", k.Name, "--client", k.Client, "--dir", dir})
	if err := cmd.Execute(); err == nil {
		t.Fatal("ambiguous client selected without a binding ID")
	}
	if got, err := doctorBindings(ctx, dir, "sbx", "", k.Name, k.ID); err != nil || len(got) != 1 || got[0].ID != k.ID {
		t.Fatal("could not select original binding", err)
	}
	k.ID = row.ID
	k.Model = ""
	if err := os.MkdirAll(k.Path(dir), 0700); err != nil {
		t.Fatal(err)
	}
	data, _ = json.Marshal(k)
	if err := os.WriteFile(filepath.Join(k.Path(dir), "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	cmd = NewCommand("test", &out, &out)
	cmd.SetArgs([]string{"doctor", "--sbx", k.Name, "--dir", dir, "--json"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("unverified sandbox should prevent overall success")
	}
	var target struct{ Bindings []doctorReport }
	if err := json.Unmarshal(out.Bytes(), &target); err != nil || len(target.Bindings) != 2 || !strings.Contains(out.String(), "catalogue reachable; 1 models listed") {
		t.Fatal(out.String())
	}
	cmd.SetArgs([]string{"doctor", "--sbx", k.Name, "--live"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "unknown flag: --live") {
		t.Fatalf("obsolete doctor flag accepted: %v", err)
	}
}

func TestSystemDoctorIndependentEvidence(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("LITELLM_MASTER_KEY", "private-admin")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health/readiness":
			fmt.Fprint(w, `{}`)
		case "/v1/models":
			http.Error(w, "private-raw-error", 403)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	t.Setenv("LITELLM_PORT", strings.Split(server.URL, ":")[2])
	root := filepath.Join(dir, "missing")
	run := func() string {
		t.Helper()
		var out bytes.Buffer
		cmd := NewCommand("fixture", &out, &out)
		cmd.SetArgs([]string{"doctor", "--json", "--dir", root})
		if err := cmd.Execute(); err == nil || !json.Valid(out.Bytes()) || strings.Contains(out.String(), "private-") {
			t.Fatalf("unexpected system report: %s", out.String())
		}
		return out.String()
	}
	if !strings.Contains(run(), "root absent") {
		t.Fatal("missing root not diagnosed")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("doctor created missing root")
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("COMPOSE_PROJECT_NAME=test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "litellm-config.yaml"), []byte("bad: ["), 0600); err != nil {
		t.Fatal(err)
	}
	result := run()
	for _, want := range []string{"host readiness endpoint succeeded", "403", "invalid native YAML", "Docker CLI not on PATH"} {
		if !strings.Contains(result, want) {
			t.Fatalf("missing %q in %s", want, result)
		}
	}
}

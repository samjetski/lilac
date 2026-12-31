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

	"github.com/samjetski/lilac/internal/app"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/model"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/samjetski/lilac/internal/targetio"
)

// Two real settings files, the production target helper and a changing loopback
// catalogue. No Keychain/Secret Service or provider inference is involved.
func TestRefreshFleet(t *testing.T) {
	ctx := context.Background()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	tr, err := targetio.NewTransport(client.Target{Python: python})
	if err != nil {
		t.Fatal(err)
	}
	obs, err := tr.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Identity == "" {
		t.Skip("no stable local identity")
	}
	metadata := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture-admin" {
			t.Error("unexpected gateway operation")
			http.Error(w, "denied", 403)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"coding"},{"id":"custom"}]}`)
		case "/model/info":
			if !metadata {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"data":[{"model_name":"coding","litellm_params":{"model":"anthropic/claude-sonnet-4-6"},"model_info":{"max_input_tokens":16000,"max_output_tokens":1024,"supports_function_calling":true,"supports_vision":true,"supports_adaptive_thinking":true,"supports_low_reasoning_effort":true}},{"model_name":"custom","model_info":{"max_input_tokens":16000}}]}`)
		default:
			t.Errorf("unexpected gateway endpoint %s", r.URL.Path)
		}
	}))
	defer server.Close()
	db := filepath.Join(dir, registry.Filename)
	if err := registry.Initialise(ctx, db); err != nil {
		t.Fatal(err)
	}
	contents := map[string]string{
		"claude": fmt.Sprintf(`{"model":"coding","env":{"ANTHROPIC_AUTH_TOKEN":"fixture-private","ANTHROPIC_BASE_URL":%q},"modelPicker":{"options":[{"model":"coding","label":"old-private"},{"model":"custom","other":13}]}}`, server.URL),
		"opencode": fmt.Sprintf(`{// retained comment
"model":"other/default","providers":{"lilac":{"name":"Lilac (LiteLLM)","package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":%q,"apiKey":"{file:./opencode.jsonc.lilac-key}"},"models":{"coding":{"name":"old-private","limit":{"input":10}},"custom":{"unused":"preserved"}}}}}`, server.URL+"/v1"),
	}
	rows := map[string]registry.ClientRecord{}
	for name, body := range contents {
		file := filepath.Join(dir, name+".jsonc")
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		row, err := registry.BeginAttempt(ctx, db, registry.ClientRecord{Kind: "local", Target: "local", Client: name, Home: obs.Home, User: obs.User, SettingsPath: file, GatewayURL: server.URL, TargetIdentity: obs.Identity, TargetPython: python}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.FinishAttempt(ctx, db, row.ID, time.Now(), true, true, ""); err != nil {
			t.Fatal(err)
		}
		rows[name], err = registry.GetClient(ctx, db, row.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	d := clientDependencies{transport: client.NewTransport, gateway: func(u, k string) (app.GatewayAPI, error) { return gateway.NewClient(u, k) }, url: func(string) (string, error) { return server.URL, nil }, masterKey: func(string) (string, error) { return "fixture-admin", nil }}
	run := func(wantErr bool, flags ...string) []refreshResult {
		t.Helper()
		out, err := runClientCLI(d, append([]string{"refresh", "--model", "coding", "--dir", dir, "--json"}, flags...)...)
		var report struct{ Results []refreshResult }
		if (err != nil) != wantErr || strings.Contains(out, "private") || json.Unmarshal([]byte(out), &report) != nil {
			t.Fatalf("refresh: %v %s", err, out)
		}
		return report.Results
	}
	report := run(false, "--all")
	for _, r := range report {
		if r.Status != "planned" || len(r.Changes) == 0 {
			t.Fatal(r)
		}
		b, _ := os.ReadFile(rows[r.Client].SettingsPath)
		if string(b) != contents[r.Client] {
			t.Fatal("preview changed settings")
		}
	}
	if len(report) != 2 {
		t.Fatal(report)
	}
	oc := rows["opencode"].SettingsPath
	if err := os.Rename(oc, oc+".saved"); err != nil {
		t.Fatal(err)
	}
	report = run(true, "--all", "--apply")
	if report[0].Status != "applied" || report[1].Status != "failed" {
		t.Fatal(report)
	}
	if err := os.Rename(oc+".saved", oc); err != nil {
		t.Fatal(err)
	}
	report = run(false, "--all", "--apply")
	if report[0].Status != "unchanged" || report[1].Status != "applied" {
		t.Fatal(report)
	}
	report = run(false, "--binding", rows["opencode"].ID, "--binding", rows["claude"].ID, "--apply")
	for _, r := range report {
		if r.Status != "unchanged" {
			t.Fatal(report)
		}
		record, err := registry.GetClient(ctx, db, r.Binding)
		if err != nil || record != rows[r.Client] {
			t.Fatal("metadata refresh changed binding history")
		}
	}
	b, _ := os.ReadFile(oc)
	for _, s := range []string{"// retained comment", "other/default", "preserved", "anthropic-compatible", "16000", `"low"`} {
		if !bytes.Contains(b, []byte(s)) {
			t.Fatal("missing OpenCode setting", s)
		}
	}
	cl, _ := os.ReadFile(rows["claude"].SettingsPath)
	for _, s := range []string{"fixture-private", "custom", "behavesAs", "16000"} {
		if !bytes.Contains(cl, []byte(s)) {
			t.Fatal("missing Claude setting", s)
		}
	}
	metadata = false
	report = run(true, "--binding", rows["opencode"].ID, "--apply")
	after, _ := os.ReadFile(oc)
	if report[0].Status != "failed" || !bytes.Equal(b, after) {
		t.Fatal("failed lookup changed settings")
	}
}

func TestRefreshImmutableKit(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	k, err := sandbox.Prepare(ctx, dir, "dev", "opencode", "gw.example", "http://localhost:4000", client.PlanOptions{GatewayURL: "https://gw.example", Model: "chat", Models: []model.Model{{ID: "chat", ContextTokens: 32}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, registry.Filename)
	if err := registry.Initialise(ctx, db); err != nil {
		t.Fatal(err)
	}
	row := registry.ClientRecord{ID: k.ID, Kind: "sbx", Target: k.Name, TargetIdentity: "incarnation", Client: k.Client, SettingsPath: filepath.Join(k.Path(dir), "kit", "spec.yaml"), GatewayURL: k.Gateway}
	if _, err := registry.BeginAttempt(ctx, db, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := registry.FinishAttempt(ctx, db, k.ID, time.Now(), true, true, ""); err != nil {
		t.Fatal(err)
	}
	d := clientTestDeps(nil)
	for _, apply := range []bool{false, true} {
		args := []string{"refresh", "--dir", dir, "--binding", k.ID, "--model", "chat", "--json"}
		if apply {
			args = append(args, "--apply")
		}
		out, err := runClientCLI(d, args...)
		if (err != nil) != apply || !strings.Contains(out, `"kit_rebuild"`) || !strings.Contains(out, `"input": 1000`) {
			t.Fatal(out, err)
		}
	}
}

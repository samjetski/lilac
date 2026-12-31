// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"context"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/model"
)

func TestOpenCodeNativePlan(t *testing.T) {
	ctx := context.Background()
	obs := Observation{Home: "/home/user", XDGConfigHome: "/config"}
	const config = "/config/opencode/opencode.json"
	tr := memoryTransport{config: []byte("{// keep\n\"model\":\"other/existing\",\"providers\":{\"other\":{}},}")}
	src := fixture(t, map[string]string{"opencode.jsonc": `{"snapshots":false}`, "instructions.md": "keep"})
	opts := PlanOptions{GatewayURL: "http://gateway/prefix/v1/", Sources: []string{src}, Models: []model.Model{
		{ID: "hidden", SupportedClients: []string{}}, {ID: "vector", Mode: "embedding"},
		{ID: "vendor/coder", Label: "Coder", ContextTokens: 8192, SupportedClients: []string{"opencode"}},
	}}
	p, err := PlanOpenCode(ctx, tr, obs, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 3 || len(p.Models) != 1 || p.SelectedModel != "" {
		t.Fatalf("unexpected plan: %+v", p)
	}
	f := p.Files[2]
	if f.Path != config || !strings.Contains(string(f.After), "// keep") || f.ExpectedHash != hash(tr[config], true) {
		t.Fatal("lost primary file or comments")
	}
	o, err := object(f.After)
	if err != nil || o["model"] != "other/existing" || o["snapshots"] != false {
		t.Fatal("lost composed settings")
	}
	providers := o["providers"].(map[string]any)
	lilac := providers["lilac"].(map[string]any)
	if lilac["name"] != "Lilac (LiteLLM)" {
		t.Fatal("incorrect provider display name")
	}
	if providers["other"] == nil || lilac["settings"].(map[string]any)["baseURL"] != "http://gateway/prefix/v1" {
		t.Fatal("incorrect provider merge or endpoint")
	}
	opts.Model = "vendor/coder"
	p, err = PlanOpenCode(ctx, tr, obs, opts)
	if err != nil || p.SelectedModel != "lilac/vendor/coder" {
		t.Fatalf("explicit selection: %v", err)
	}
	p, err = Materialize(p, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.Files {
		tr[f.Path] = f.After
	}
	for _, name := range []string{"LiteLLM", "Lilac"} {
		legacy, err := merge(tr[config], []byte(`{"providers":{"lilac":{"name":"`+name+`"}}}`))
		if err != nil {
			t.Fatal(err)
		}
		tr[config] = legacy
		migration, err := PlanOpenCode(ctx, tr, obs, opts)
		if err != nil || !migration.Files[2].Changed || string(migration.Files[2].After) != string(p.Files[2].After) {
			t.Fatalf("display name %q was not migrated: %v", name, err)
		}
		tr[config] = migration.Files[2].After
	}
	p, err = PlanOpenCode(ctx, tr, obs, opts)
	if err != nil {
		t.Fatal(err)
	}
	p, err = Materialize(p, "fixture-token")
	if err != nil || p.Files[0].Changed || p.Files[1].Changed || p.Files[2].Changed {
		t.Fatalf("repeated plan changed files: %v", err)
	}
	opts.Model = "next"
	opts.Models = []model.Model{{ID: "next"}}
	p, err = PlanOpenCode(ctx, tr, obs, opts)
	if err != nil || strings.Contains(string(p.Files[2].After), "vendor/coder") || p.SelectedModel != "lilac/next" {
		t.Fatalf("catalogue refresh: %v", err)
	}
	tr[config+"c"] = []byte(`{}`)
	if _, err := PlanOpenCode(ctx, tr, obs, opts); err == nil {
		t.Fatal("ambiguous config was guessed")
	}
	opts.SettingsPath = config
	tr[config] = []byte(`{"providers":{"lilac":{"secret":"private"}}}`)
	if _, err := PlanOpenCode(ctx, tr, obs, opts); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("existing provider not protected")
	}
}

func TestAnthropicModelRefresh(t *testing.T) {
	p := &Plan{}
	opts := PlanOptions{GatewayURL: "https://gw", SettingsPath: "/home/user/opencode.json", Model: "coding"}
	yes := true
	opts.Models = []model.Model{{ID: "coding", AnthropicModel: "claude-sonnet-4-6", ContextTokens: 16000, OutputTokens: 4096, AnthropicEfforts: []string{"low"}, Tools: &yes, Vision: &yes}}
	doc, err := patchOpenCode([]byte("{}"), opts, p)
	if err != nil {
		t.Fatal(err)
	}
	_, _, messages, err := MessageRoute(doc, "opencode", opts.SettingsPath, opts.GatewayURL, "coding")
	if err != nil || !messages.Anthropic {
		t.Fatal("doctor did not recognize generated settings", err)
	}
	same, err := patchOpenCode(doc, opts, &Plan{})
	if err != nil || string(same) != string(doc) {
		t.Fatal("non-idempotent setup", err)
	}
	opts.Models = []model.Model{{ID: "coding", ContextTokens: 16000}}
	plain, err := patchOpenCode(doc, opts, &Plan{})
	if err != nil {
		t.Fatal(err)
	}
	for _, stale := range []string{anthropicPackage, `"variants"`, `"capabilities"`, `"output"`} {
		if strings.Contains(string(plain), stale) {
			t.Fatal("stale model settings:", stale)
		}
	}
}

func TestClaudeDiagnosticModelHint(t *testing.T) {
	doc := []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://gw","ANTHROPIC_AUTH_TOKEN":"test"},"model":"coding","modelPicker":{"options":[{"model":"other","behavesAs":"different"},{"model":"coding","behavesAs":"claude-sonnet-4-6"}]}}`)
	id, _, options, err := MessageRoute(doc, "claude", "", "https://gw", "")
	if err != nil || id != "coding" || options.BehavesAs != "claude-sonnet-4-6" {
		t.Fatal("missing diagnostic alias hint", err)
	}
}

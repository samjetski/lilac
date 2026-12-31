// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/model"
)

type memoryTransport map[string][]byte

func (m memoryTransport) Observe(context.Context) (Observation, error) {
	return Observation{Home: "/fixture"}, nil
}
func (m memoryTransport) Read(_ context.Context, p string) ([]byte, bool, error) {
	b, ok := m[p]
	return b, ok, nil
}
func (m memoryTransport) Apply(context.Context, string, []byte, string, uint32) error {
	panic("planning must not write")
}
func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	d := t.TempDir()
	d, e := filepath.EvalSymlinks(d)
	if e != nil {
		t.Fatal(e)
	}
	for n, b := range files {
		if e = os.WriteFile(filepath.Join(d, n), []byte(b), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return d
}
func TestSourcesAndCredentialBoundary(t *testing.T) {
	a := fixture(t, map[string]string{"settings.json": `{"flag":true,"nested":{"a":1},"list":[1,2]}`, "CLAUDE.md": CredentialPlaceholder + "\n"})
	b := fixture(t, map[string]string{"settings.json": `{"flag":false,"nested":{"b":null},"list":[3]}`})
	tr := memoryTransport{"/fixture/.claude/settings.json": []byte("{ // preserved\n\"env\":{\"ANTHROPIC_API_KEY\":\"old-secret\"},\"other\":true}")}
	p, e := PlanClaude(context.Background(), tr, Observation{Home: "/fixture"}, PlanOptions{GatewayURL: "http://gateway", Sources: []string{a, b}, Models: []model.Model{{ID: "z"}, {ID: "a", Label: "A"}, {ID: "hidden", SupportedClients: []string{}}, {ID: "vectors", Mode: "embedding"}}})
	if e != nil {
		t.Fatal(e)
	}
	if p.SelectedModel != "a" || len(p.Models) != 2 {
		t.Fatalf("wrong catalogue: %+v", p.Models)
	}
	material, e := Materialize(p, "actual-secret")
	if e != nil {
		t.Fatal(e)
	}
	for i, f := range material.Files {
		if f.Kind == "claude-settings" {
			o, e := object(f.After)
			if e != nil {
				t.Fatal(e)
			}
			if o["flag"] != false || o["nested"].(map[string]any)["b"] != nil || len(o["list"].([]any)) != 1 {
				t.Fatal("merge semantics")
			}
			if !strings.Contains(string(f.After), "// preserved") {
				t.Fatalf("lost comment: %s", f.After)
			}
			if strings.Contains(string(p.Files[i].After), "actual-secret") {
				t.Fatal("mutated input plan")
			}
		} else if string(f.After) != CredentialPlaceholder+"\n" {
			t.Fatal("replaced source credential-like text")
		}
	}
	report, _ := json.Marshal(material)
	if strings.Contains(string(report), "actual-secret") || strings.Contains(string(report), "old-secret") {
		t.Fatal("secret in report")
	}
}
func TestModelConflictsAndIdempotence(t *testing.T) {
	ctx := context.Background()
	opts := PlanOptions{GatewayURL: "http://gateway", Models: []model.Model{{ID: "served", ContextTokens: 1000}}}
	for _, b := range []string{`{"model":"unserved"}`, `{"apiKeyHelper":"command"}`, `{"env":false}`, `{"a":1,"a":2}`} {
		if _, e := PlanClaude(ctx, memoryTransport{"/fixture/.claude/settings.json": []byte(b)}, Observation{Home: "/fixture"}, opts); e == nil {
			t.Fatalf("accepted %s", b)
		}
	}
	tr := memoryTransport{}
	p, e := PlanClaude(ctx, tr, Observation{Home: "/fixture"}, opts)
	if e != nil {
		t.Fatal(e)
	}
	p, e = Materialize(p, "retained-key")
	if e != nil {
		t.Fatal(e)
	}
	for _, f := range p.Files {
		tr[f.Path] = f.After
	}
	p, e = PlanClaude(ctx, tr, Observation{Home: "/fixture"}, opts)
	if e != nil {
		t.Fatal(e)
	}
	p, e = Materialize(p, "retained-key")
	if e != nil {
		t.Fatal(e)
	}
	for _, f := range p.Files {
		if f.Changed {
			t.Fatal("retained key caused rewrite")
		}
	}
}
func TestUnsupportedSource(t *testing.T) {
	for _, content := range []string{"\xff", `[1]`, `{"duplicate":1,"duplicate":2}`} {
		name := "settings.json"
		if content == "\xff" {
			name = "notes.md"
		}
		src := fixture(t, map[string]string{name: content})
		if _, e := sources([]string{src}); e == nil {
			t.Fatal("accepted unsupported source")
		}
	}
}

func TestModeAndAuthenticationValidation(t *testing.T) {
	opts := PlanOptions{Models: []model.Model{{ID: "unknown"}, {ID: "chat", Mode: "chat"}, {ID: "completion", Mode: "completion"}, {ID: "image", Mode: "image_generation"}, {ID: "audio", Mode: "audio_transcription"}, {ID: "rerank", Mode: "rerank"}}}
	ctx := context.Background()
	obs := Observation{Home: "/fixture"}
	p, err := PlanClaude(ctx, memoryTransport{}, obs, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Models) != 3 {
		t.Fatal("non-chat modes leaked into catalogue")
	}
	for _, header := range []string{"Authorization: stale", "x-LiteLLM-API-Key: stale", "X-Trace: safe\n authorization : stale"} {
		b, _ := json.Marshal(map[string]any{"env": map[string]string{"ANTHROPIC_CUSTOM_HEADERS": header}})
		if _, err := PlanClaude(ctx, memoryTransport{"/fixture/.claude/settings.json": b}, obs, opts); err == nil {
			t.Fatal("accepted conflicting authentication header")
		}
	}
	for _, key := range []string{"key value", "key\n", "\tkey", "key\x00", "key\u0085"} {
		if _, err := Materialize(p, key); err == nil {
			t.Fatal("accepted unsafe key")
		}
	}
	if _, err := PlanClaude(ctx, memoryTransport{"/fixture/.claude/settings.json": []byte(`{"env":{"ANTHROPIC_CUSTOM_HEADERS":"X-Trace: safe"}}`)}, obs, opts); err != nil {
		t.Fatal(err)
	}
}

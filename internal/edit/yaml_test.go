// SPDX-License-Identifier: GPL-3.0-or-later

package edit

import (
	"bytes"
	"os"
	"strings"
	"testing"

	goccy "github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/parser"
	yaml "go.yaml.in/yaml/v4"
)

func gateway(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../tests/fixtures/edit/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestYAMLGatewayBoundedEdit(t *testing.T) {
	b := gateway(t)
	path := []string{"model_list", "0", "model_info", "input_cost_per_token"}
	r, err := SetYAML(b, path, []byte("0.000003"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"# Native gateway settings", "# public group", "# manual price", "# trailing gateway comment", "vendor_extension:", "unknown_feature:", "Including its second line.", "'yes'", "coding-east", "coding-west", "os.environ/EAST_KEY", "os.environ/WEST_KEY", "0.000002"} {
		if !bytes.Contains(r.Bytes, []byte(s)) {
			t.Fatalf("lost %q:\n%s", s, r.Bytes)
		}
	}
	if bytes.Count(r.Bytes, []byte("model_name: coding")) != 2 {
		t.Fatal("collapsed public model group")
	}
	again, err := SetYAML(r.Bytes, path, []byte("0.000003"))
	if err != nil || again.Changed || !bytes.Equal(again.Bytes, r.Bytes) {
		t.Fatal("non-idempotent")
	}
	noop, err := SetYAML(b, path, []byte("0.000001"))
	if err != nil || noop.Changed || !bytes.Equal(noop.Bytes, b) {
		t.Fatal("no-op bytes")
	}
	// Typed read proves duplicate public groups retain independent deployment IDs.
	var typed struct {
		Models []struct {
			Name string `yaml:"model_name"`
			Info struct {
				ID string `yaml:"id"`
			} `yaml:"model_info"`
		} `yaml:"model_list"`
	}
	if err := yaml.Unmarshal(r.Bytes, &typed); err != nil {
		t.Fatal(err)
	}
	if len(typed.Models) != 2 || typed.Models[0].Name != typed.Models[1].Name || typed.Models[0].Info.ID == typed.Models[1].Info.ID {
		t.Fatal("deployment identity lost")
	}
}

func TestYAMLSafety(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		path        []string
		replacement string
		bad         bool
	}{
		{"anchor-target", "a: &shared {x: 1}\nb: *shared\n", []string{"a", "x"}, "2", true},
		{"alias-target", "a: &shared {x: 1}\nb: *shared\n", []string{"b"}, "2", true},
		{"anchor-subtree", "a: {x: &x 1}\nb: *x\n", []string{"a"}, "{}", true},
		{"untouched-anchor", "a: &shared {x: 1}\nb: *shared\nc: 1\n", []string{"c"}, "2", false},
		{"new-anchor", "a: 1\n", []string{"a"}, "&x 2", true},
		{"merge-key", "a: &a {x: 1}\nb: {<<: *a}\n", []string{"a"}, "2", true},
		{"duplicate", "a: 1\na: 2\n", []string{"a"}, "2", true},
		{"nested-duplicate", "a: [{x: 1, x: 2}]", []string{"b"}, "2", true},
		{"complex-key", "? [a, b]\n: 1\n", []string{"b"}, "2", true},
		{"multi-document", "a: 1\n---\na: 2\n", []string{"a"}, "3", true},
		{"comment-subtree", "a:\n  x: 1 # user note\n", []string{"a"}, "{}", true},
		{"missing-parent", "a: 1", []string{"b", "c"}, "2", true},
		{"add", "a: 1", []string{"b"}, "null", false},
		{"list-replace", "a: [1, 2]", []string{"a"}, "[3]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := SetYAML([]byte(tc.input), tc.path, []byte(tc.replacement))
			if tc.bad {
				if err == nil {
					t.Fatalf("accepted unsafe edit %s", r.Bytes)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "untouched-anchor" && (!bytes.Contains(r.Bytes, []byte("&shared")) || !bytes.Contains(r.Bytes, []byte("*shared"))) {
				t.Fatal("lost untouched anchor")
			}
		})
	}
}

// This is a reproducible library evaluation, not an assertion that either
// library alone supplies all editing policy. Production adds duplicate-key,
// anchor, comment-loss and no-op guards around yaml/v4 nodes.
func TestYAMLLibraryComparison(t *testing.T) {
	b := gateway(t)
	f, err := parser.ParseBytes(b, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	p, err := goccy.PathString("$.model_list[0].model_info.input_cost_per_token")
	if err != nil {
		t.Fatal(err)
	}
	if err = p.ReplaceWithReader(f, strings.NewReader("0.000003")); err != nil {
		t.Fatal(err)
	}
	g := f.String()
	v, err := SetYAML(b, []string{"model_list", "0", "model_info", "input_cost_per_token"}, []byte("0.000003"))
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"goccy-path-replace": g, "yaml-v4-bounded-node": string(v.Bytes)} {
		if strings.Count(out, "model_name: coding") != 2 || !strings.Contains(out, "unknown_feature:") {
			t.Fatalf("%s lost native fields", name)
		}
		t.Logf("%s: inline-price-comment=%v, trailing-comment=%v, exact-bytes=%v", name, strings.Contains(out, "# manual price"), strings.Contains(out, "# trailing gateway comment"), out == string(b))
	}
	// Bare node round trips normalize presentation; our editor bypasses encoding
	// entirely on no-op, rather than promising universal lossless YAML emission.
	var node yaml.Node
	if err = yaml.Unmarshal(b, &node); err != nil {
		t.Fatal(err)
	}
	round, err := yaml.Marshal(&node)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("yaml-v4 bare node roundtrip exact=%v", bytes.Equal(b, round))
}

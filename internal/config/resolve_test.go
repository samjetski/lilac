// SPDX-License-Identifier: GPL-3.0-or-later

package config_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/config"
)

func resolve(t *testing.T, data string, target config.Target, client string) config.Resolution {
	t.Helper()
	r, err := config.Resolve([]byte(data), target, client)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v; want %#v", got, want)
	}
}

func TestPrecedenceAndProvenance(t *testing.T) {
	data := `clients:
  ssh:dev-1:
    gateway_url: exact
    claude:
      statusline: false
  ssh:dev-?:
    gateway_url: first-glob
    claude:
      config_sources: [first]
  ssh:
    gateway_url: kind
    claude:
      statusline_python: python-custom
  "*":
    gateway_url: global
    probe_url: probe
    claude:
      statusline: true
      config_sources: [base]
  ssh:dev-*:
    gateway_url: later-glob
    claude:
      config_sources: [later]
  sbx:
    gateway_url: wrong-kind
`
	target := config.Target{Kind: "ssh", Name: "dev-1"}
	r := resolve(t, data, target, "claude")
	equal(t, r.Target, target)
	equal(t, r.Client, "claude")
	equal(t, r.Selectors, []string{"*", "ssh", "ssh:dev-?", "ssh:dev-*", "ssh:dev-1"})
	equal(t, r.Values, map[string]any{
		"gateway_url": "exact", "probe_url": "probe", "statusline": false,
		"statusline_python": "python-custom", "config_sources": []string{"base", "first", "later"},
	})
	equal(t, r.Origins, map[string]string{
		"gateway_url": "ssh:dev-1", "probe_url": "*", "statusline": "ssh:dev-1",
		"statusline_python": "ssh", "config_sources": "ssh:dev-*",
		"config_sources.0": "*", "config_sources.1": "ssh:dev-?", "config_sources.2": "ssh:dev-*",
	})
	var gateways []config.Contribution
	for _, c := range r.Trace {
		if c.Field == "gateway_url" {
			gateways = append(gateways, c)
		}
	}
	equal(t, gateways, []config.Contribution{
		{Field: "gateway_url", Value: "global", Source: "*", Operation: "set"},
		{Field: "gateway_url", Value: "kind", Source: "ssh", Operation: "set"},
		{Field: "gateway_url", Value: "first-glob", Source: "ssh:dev-?", Operation: "set"},
		{Field: "gateway_url", Value: "later-glob", Source: "ssh:dev-*", Operation: "set"},
		{Field: "gateway_url", Value: "exact", Source: "ssh:dev-1", Operation: "set"},
	})
	// Removing the exact block exposes declaration-order precedence, not pattern length.
	r = resolve(t, data, config.Target{Kind: "ssh", Name: "dev-2"}, "claude")
	equal(t, r.Values["gateway_url"], "later-glob")
}

func TestSourcesResetAndTrace(t *testing.T) {
	r := resolve(t, `clients:
  "*":
    claude:
      config_sources: [old-a, old-b, old-c]
  ssh:
    claude:
      config_sources: [kind]
      config_sources_reset: true
  ssh:dev-*:
    claude:
      config_sources: [glob]
  ssh:dev-1:
    claude:
      config_sources_reset: false
      config_sources: [exact, exact]
`, config.Target{Kind: "ssh", Name: "dev-1"}, "claude")
	equal(t, r.Values, map[string]any{"config_sources": []string{"kind", "glob", "exact", "exact"}})
	equal(t, r.Origins, map[string]string{
		"config_sources": "ssh:dev-1", "config_sources.0": "ssh", "config_sources.1": "ssh:dev-*",
		"config_sources.2": "ssh:dev-1", "config_sources.3": "ssh:dev-1",
	})
	equal(t, r.Trace, []config.Contribution{
		{Field: "config_sources.0", Value: "old-a", Source: "*", Operation: "append"},
		{Field: "config_sources.1", Value: "old-b", Source: "*", Operation: "append"},
		{Field: "config_sources.2", Value: "old-c", Source: "*", Operation: "append"},
		{Field: "config_sources_reset", Value: true, Source: "ssh", Operation: "reset"},
		{Field: "config_sources.0", Value: "kind", Source: "ssh", Operation: "append"},
		{Field: "config_sources.1", Value: "glob", Source: "ssh:dev-*", Operation: "append"},
		{Field: "config_sources_reset", Value: false, Source: "ssh:dev-1", Operation: "reset"},
		{Field: "config_sources.2", Value: "exact", Source: "ssh:dev-1", Operation: "append"},
		{Field: "config_sources.3", Value: "exact", Source: "ssh:dev-1", Operation: "append"},
	})
}

func TestEmptySourcesAndResetWithoutList(t *testing.T) {
	for _, tc := range []struct {
		name, prefs string
		want        []string
		origin      string
	}{
		{"empty append", "config_sources: []", []string{"a", "b"}, "local"},
		{"reset only", "config_sources_reset: true", []string{}, "local"},
		{"false reset", "config_sources_reset: false", []string{"a", "b"}, "*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := resolve(t, `clients:
  "*": {claude: {config_sources: [a, b]}}
  local: {claude: {`+tc.prefs+`}}
`, config.Target{Kind: "local"}, "claude")
			equal(t, r.Values, map[string]any{"config_sources": tc.want})
			equal(t, r.Origins["config_sources"], tc.origin)
			if len(tc.want) == 0 {
				equal(t, r.Origins, map[string]string{"config_sources": "local"})
			}
		})
	}
}

func TestClientsAreIsolated(t *testing.T) {
	data := `clients:
  "*":
    gateway_url: gateway
    claude: {statusline: true, statusline_python: python3, config_sources: [claude-base]}
    opencode: {config_sources: [opencode-base]}
  local:
    claude: {config_sources_reset: true}
    opencode: {config_sources: [opencode-local]}
`
	local := config.Target{Kind: "local"}
	r := resolve(t, data, local, "opencode")
	equal(t, r.Values, map[string]any{"gateway_url": "gateway",
		"config_sources": []string{"opencode-base", "opencode-local"}})
	r = resolve(t, data, local, "claude")
	equal(t, r.Values, map[string]any{"gateway_url": "gateway", "statusline": true,
		"statusline_python": "python3", "config_sources": []string{}})
	r = resolve(t, `clients: {local: {claude: {statusline: true}}}`, local, "opencode")
	equal(t, r.Values, map[string]any{})
	equal(t, r.Trace, []config.Contribution{})
}

func TestClaudeOnlyPreferences(t *testing.T) {
	for _, preference := range []string{"statusline: true", "statusline: false", "statusline_python: python3"} {
		for _, selector := range []string{"local", "sbx:unused"} {
			for _, client := range []string{"claude", "opencode"} {
				t.Run(preference+"/"+selector+"/"+client, func(t *testing.T) {
					data := "clients: {'" + selector + "': {opencode: {" + preference + "}}}"
					r, err := config.Resolve([]byte(data), config.Target{Kind: "local"}, client)
					if err == nil || !strings.Contains(err.Error(), "unknown preference") {
						t.Fatalf("expected rejected Claude-only preference, got resolution %#v, error %v", r, err)
					}
					equal(t, r, config.Resolution{})
				})
			}
		}
	}
}

func TestYAMLAnchorsAndAliasesUnsupported(t *testing.T) {
	// Anchors wrap AST nodes rather than being silently expanded. Verify rejection
	// at each schema level, including aliases without a preceding anchor so that
	// alias tests cannot pass merely because an earlier anchor was rejected.
	for name, data := range map[string]string{
		"root anchor":      "&root {clients: {}}",
		"clients anchor":   "clients: &selectors {}",
		"selector anchor":  "clients: {local: &prefs {}}",
		"client anchor":    "clients: {local: {claude: &prefs {}}}",
		"list anchor":      "clients: {local: {claude: {config_sources: &sources []}}}",
		"element anchor":   "clients: {local: {claude: {config_sources: [&source example]}}}",
		"root alias":       "*root",
		"clients alias":    "clients: *selectors",
		"selector alias":   "clients: {local: *prefs}",
		"client alias":     "clients: {local: {claude: *prefs}}",
		"scalar alias":     "clients: {local: {gateway_url: *url}}",
		"list alias":       "clients: {local: {claude: {config_sources: *sources}}}",
		"element alias":    "clients: {local: {claude: {config_sources: [*source]}}}",
		"declared alias":   "clients: {local: {gateway_url: &url example, probe_url: *url}}",
		"unmatched anchor": "clients: {'sbx:unused': &prefs {}}",
		"unselected alias": "clients: {local: {opencode: *prefs}}",
	} {
		t.Run(name, func(t *testing.T) {
			r, err := config.Resolve([]byte(data), config.Target{Kind: "local"}, "claude")
			if err == nil {
				t.Fatalf("accepted unsupported YAML: %s", data)
			}
			equal(t, r, config.Resolution{})
		})
	}
}

func TestGlobGrammar(t *testing.T) {
	for _, tc := range []struct {
		selector, name string
		match          bool
	}{
		{"ssh:dev-*", "dev-one", true},
		{"ssh:dev-?", "dev-1", true},
		{"ssh:dev-?", "dev-12", false},
		{"ssh:dev-[a-c]", "dev-b", true},
		{"ssh:dev-[^a-c]", "dev-z", true},
		{"ssh:dev-*", "Dev-one", false},
		{"ssh:*", "team/dev", false},
		{"ssh:team/*", "team/dev", true},
		{"ssh:team/dev", "team/dev", true},
		{"ssh:dev-?", "dev-λ", true},
		{`ssh:dev-\a`, "dev-a", true},
		{"sbx:*", "dev-one", false},
	} {
		t.Run(tc.selector+"/"+tc.name, func(t *testing.T) {
			r := resolve(t, "clients: {'"+tc.selector+"': {gateway_url: matched}}",
				config.Target{Kind: "ssh", Name: tc.name}, "claude")
			_, got := r.Values["gateway_url"]
			equal(t, got, tc.match)
		})
	}
	r := resolve(t, `clients: {sbx: {probe_url: box}, 'sbx:box-*': {gateway_url: match}}`,
		config.Target{Kind: "sbx", Name: "box-1"}, "opencode")
	equal(t, r.Selectors, []string{"sbx", "sbx:box-*"})
}

func TestEmptyConfigAndJSON(t *testing.T) {
	if _, err := config.Resolve(nil, config.Target{Kind: "local"}, "claude"); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"", " \n\t", "# only a comment\n", "{}", "clients: {}", "---\n", "---\n{}\n...\n"} {
		t.Run(data, func(t *testing.T) {
			r := resolve(t, data, config.Target{Kind: "local"}, "claude")
			equal(t, r, config.Resolution{Target: config.Target{Kind: "local"}, Client: "claude",
				Selectors: []string{}, Values: map[string]any{}, Origins: map[string]string{}, Trace: []config.Contribution{}})
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			equal(t, string(b), `{"target":{"kind":"local"},"client":"claude","selectors":[],"values":{},"origins":{},"trace":[]}`)
		})
	}
}

func TestLiteralStringsAndEmptyListTrace(t *testing.T) {
	r := resolve(t, `clients:
  local:
    gateway_url: "---"
    probe_url: |-
      ---
      ...
    claude:
      statusline: false
      config_sources: []
`, config.Target{Kind: "local"}, "claude")
	equal(t, r.Values, map[string]any{"gateway_url": "---", "probe_url": "---\n...",
		"statusline": false, "config_sources": []string{}})
	equal(t, r.Trace[len(r.Trace)-1], config.Contribution{
		Field: "config_sources", Value: []string{}, Source: "local", Operation: "append",
	})
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"statusline":false`) {
		t.Fatalf("false lost in JSON: %s", b)
	}
}

func TestInvalidPreferences(t *testing.T) {
	for _, tc := range []struct{ name, data, errorPart string }{
		{"syntax", "clients: [", ""},
		{"root scalar", "hello", "mapping"},
		{"root null", "null", "mapping"},
		{"root list", "[]", "mapping"},
		{"clients null", "clients:", "mapping"},
		{"clients list", "clients: []", "mapping"},
		{"selector null", "clients: {local: null}", "mapping"},
		{"client list", "clients: {local: {claude: []}}", "mapping"},
		{"root unknown", "other: {}", "unknown"},
		{"target unknown", "clients: {local: {other: true}}", "unknown"},
		{"client unknown", "clients: {local: {claude: {other: true}}}", "unknown"},
		{"wrong level", "clients: {local: {statusline: true}}", "unknown"},
		{"client gateway", "clients: {local: {claude: {gateway_url: x}}}", "unknown"},
		{"other client invalid", "clients: {local: {opencode: {statusline_python: python}}}", "unknown"},
		{"gateway number", "clients: {local: {gateway_url: 4}}", "string"},
		{"probe bool", "clients: {local: {probe_url: false}}", "string"},
		{"statusline string", "clients: {local: {claude: {statusline: 'false'}}}", "boolean"},
		{"statusline null", "clients: {local: {claude: {statusline: null}}}", "boolean"},
		{"python bool", "clients: {local: {claude: {statusline_python: true}}}", "string"},
		{"reset number", "clients: {local: {claude: {config_sources_reset: 1}}}", "boolean"},
		{"sources scalar", "clients: {local: {claude: {config_sources: source}}}", "list of strings"},
		{"sources map", "clients: {local: {claude: {config_sources: {a: b}}}}", "list of strings"},
		{"source null", "clients: {local: {claude: {config_sources: [null]}}}", "config_sources.0"},
		{"source nested", "clients: {local: {claude: {config_sources: [[a]]}}}", "config_sources.0"},
		{"source number", "clients: {local: {claude: {config_sources: [a, 1]}}}", "config_sources.1"},
		{"duplicate root", "clients: {}\nclients: {}", ""},
		{"duplicate selector", "clients: {local: {}, 'local': {}}", ""},
		{"duplicate field", "clients: {local: {gateway_url: a, gateway_url: b}}", ""},
		{"duplicate nested", "clients: {local: {claude: {statusline: true, statusline: false}}}", ""},
		{"unmatched invalid", "clients: {'sbx:unused': {claude: {statusline: 1}}}", "boolean"},
		{"numeric key", "clients: {12: {}}", "strings"},
		{"unknown kind", "clients: {remote: {}}", "selector"},
		{"named local", "clients: {'local:name': {}}", "selector"},
		{"empty name", "clients: {'ssh:': {}}", "selector"},
		{"whitespace name", "clients: {'ssh:bad name': {}}", "selector"},
		{"unmatched broken glob", "clients: {'sbx:unused[': {}}", "selector"},
		{"broken class", "clients: {'ssh:[]': {}}", "selector"},
		{"broken range", "clients: {'ssh:[a-]': {}}", "selector"},
		{"broken escape", `clients: {'ssh:bad\': {}}`, "selector"},
		{"multiple docs", "clients: {}\n---\nclients: {}", "multiple"},
		{"empty second doc", "{}\n---\n", "multiple"},
		{"empty first doc", "---\n---\n{}", "multiple"},
		{"tag", "clients: {local: {gateway_url: !!str 1}}", "string"},
		{"anchor", "clients: {local: {gateway_url: &url value}}", "string"},
		{"merge", "clients: {local: {<<: {gateway_url: value}}}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := config.Resolve([]byte(tc.data), config.Target{Kind: "local"}, "claude")
			if err == nil {
				t.Fatalf("accepted invalid preferences: %s", tc.data)
			}
			if !strings.Contains(err.Error(), tc.errorPart) {
				t.Fatalf("error %q does not contain %q", err, tc.errorPart)
			}
			equal(t, r, config.Resolution{})
		})
	}
}

func TestInvalidInvocation(t *testing.T) {
	for _, target := range []config.Target{{}, {Kind: "remote"}, {Kind: "local", Name: "named"},
		{Kind: "ssh"}, {Kind: "sbx"}, {Kind: "ssh", Name: "*"}, {Kind: "sbx", Name: "a b"}} {
		if _, err := config.Resolve(nil, target, "claude"); err == nil {
			t.Errorf("accepted target %#v", target)
		}
	}
	for _, client := range []string{"", "other", "Claude"} {
		if _, err := config.Resolve(nil, config.Target{Kind: "local"}, client); err == nil {
			t.Errorf("accepted client %q", client)
		}
	}
}

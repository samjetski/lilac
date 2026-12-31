// SPDX-License-Identifier: GPL-3.0-or-later

//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestYAMLResolutionAndRendering(t *testing.T) {
	const document = `clients:
  ssh:dev-1:
    claude:
      statusline: false
      config_sources_reset: false
      config_sources: [exact, exact]
  ssh:dev-?:
    claude:
      statusline_python: first-python
      config_sources: ['~/literal/$SOURCE']
  ssh:
    claude:
      config_sources: [kind]
      config_sources_reset: true
  '*':
    claude:
      statusline: true
      config_sources: [old-a, old-b, old-c, old-d, old-e, old-f]
    opencode:
      config_sources: [other-client]
  ssh:dev-*:
    claude:
      statusline_python: later-python
      config_sources: [later]
  sbx:
    claude:
      config_sources: [wrong-target]
`
	s := newSandbox(t)
	writeConfig(t, s.config, document)
	args := []string{"config", "explain", "--client", "claude", "--ssh", "dev-1"}
	r := decode(t, s.run(t, nil, append(args, "--json")...))
	equal(t, r.ConfigExists, true)
	equal(t, r.ConfigPath, filepath.Join(s.config, "lilac.yaml"))
	equal(t, r.Client, "claude")
	equal(t, r.Target.Kind, "ssh")
	equal(t, r.Target.Name, "dev-1")
	equal(t, r.Selectors, []string{"*", "ssh", "ssh:dev-?", "ssh:dev-*", "ssh:dev-1"})
	equal(t, r.Values, map[string]any{
		"statusline": false, "statusline_python": "later-python",
		"config_sources": []any{"kind", "~/literal/$SOURCE", "later", "exact", "exact"},
	})
	equal(t, r.Origins, map[string]string{
		"statusline": "ssh:dev-1", "statusline_python": "ssh:dev-*",
		"config_sources": "ssh:dev-1", "config_sources.0": "ssh",
		"config_sources.1": "ssh:dev-?", "config_sources.2": "ssh:dev-*",
		"config_sources.3": "ssh:dev-1", "config_sources.4": "ssh:dev-1",
	})
	equal(t, r.Trace, []contribution{
		{"statusline", true, "*", "set"},
		{"config_sources.0", "old-a", "*", "append"},
		{"config_sources.1", "old-b", "*", "append"},
		{"config_sources.2", "old-c", "*", "append"},
		{"config_sources.3", "old-d", "*", "append"},
		{"config_sources.4", "old-e", "*", "append"},
		{"config_sources.5", "old-f", "*", "append"},
		{"config_sources_reset", true, "ssh", "reset"},
		{"config_sources.0", "kind", "ssh", "append"},
		{"statusline_python", "first-python", "ssh:dev-?", "set"},
		{"config_sources.1", "~/literal/$SOURCE", "ssh:dev-?", "append"},
		{"statusline_python", "later-python", "ssh:dev-*", "set"},
		{"config_sources.2", "later", "ssh:dev-*", "append"},
		{"config_sources_reset", false, "ssh:dev-1", "reset"},
		{"statusline", false, "ssh:dev-1", "set"},
		{"config_sources.3", "exact", "ssh:dev-1", "append"},
		{"config_sources.4", "exact", "ssh:dev-1", "append"},
	})
	text := s.run(t, nil, args...)
	success(t, text)
	contains(t, text.stdout,
		"Selectors: * -> ssh -> ssh:dev-? -> ssh:dev-* -> ssh:dev-1\n",
		"config_sources: [kind ~/literal/$SOURCE later exact exact] (from ssh:dev-1)\n",
		"statusline: false (from ssh:dev-1)\n",
		"statusline_python: later-python (from ssh:dev-*)\n",
		"Contributions:\n", "reset config_sources_reset: true (from ssh)",
		"reset config_sources_reset: false (from ssh:dev-1)",
		"append config_sources.5: old-f (from *)")
	other := decode(t, s.run(t, nil, "config", "explain", "--client", "opencode", "--ssh", "dev-1", "--json"))
	equal(t, other.Values, map[string]any{"config_sources": []any{"other-client"}})
	equal(t, other.Origins, map[string]string{"config_sources": "*", "config_sources.0": "*"})
	equal(t, other.Trace, []contribution{{"config_sources.0", "other-client", "*", "append"}})
}

func TestURLOverridesAndRedaction(t *testing.T) {
	const document = `clients:
  '*':
    gateway_url: 'https://yaml-user:yaml-password@gateway.invalid/base?token=yaml-query#yaml-fragment'
    probe_url: 'http://probe-user:probe-password@probe.invalid/health?key=probe-query#probe-fragment'
`
	for _, override := range []bool{false, true} {
		name := "YAML"
		if override {
			name = "explicit overrides"
		}
		t.Run(name, func(t *testing.T) {
			s := newSandbox(t)
			writeConfig(t, s.config, document)
			args := []string{"config", "explain", "--client", "claude", "--local"}
			gateway := "https://REDACTED@gateway.invalid/base?REDACTED#REDACTED"
			probe := "http://REDACTED@probe.invalid/health?REDACTED#REDACTED"
			wantTrace := []contribution{{"gateway_url", gateway, "*", "set"}, {"probe_url", probe, "*", "set"}}
			origins := map[string]string{"gateway_url": "*", "probe_url": "*"}
			if override {
				args = append(args, "--gateway-url", "https://flag-user:flag-password@override.invalid/v1?token=flag-query#flag-fragment",
					"--probe-url", "http://check-user:check-password@check.invalid/ready?key=check-query#check-fragment")
				gateway, probe = "https://REDACTED@override.invalid/v1?REDACTED#REDACTED", "http://REDACTED@check.invalid/ready?REDACTED#REDACTED"
				origins = map[string]string{"gateway_url": "--gateway-url", "probe_url": "--probe-url"}
				wantTrace = append(wantTrace, contribution{"gateway_url", gateway, "--gateway-url", "set"}, contribution{"probe_url", probe, "--probe-url", "set"})
			}
			jsonResult := s.run(t, nil, append(args, "--json")...)
			r := decode(t, jsonResult)
			equal(t, r.Values, map[string]any{"gateway_url": gateway, "probe_url": probe})
			equal(t, r.Origins, origins)
			equal(t, r.Trace, wantTrace)
			text := s.run(t, nil, args...)
			success(t, text)
			contains(t, text.stdout, "gateway_url: "+gateway+" (from "+origins["gateway_url"]+")",
				"probe_url: "+probe+" (from "+origins["probe_url"]+")")
			for _, c := range wantTrace {
				contains(t, text.stdout, "set "+c.Field+": "+c.Value.(string)+" (from "+c.Source+")")
			}
			for _, prefix := range []string{"yaml", "probe", "flag", "check"} {
				for _, suffix := range []string{"user", "password", "query", "fragment"} {
					secret := prefix + "-" + suffix
					if strings.Contains(jsonResult.stdout+jsonResult.stderr+text.stdout+text.stderr, secret) {
						t.Errorf("output leaked %s", secret)
					}
				}
			}
		})
	}
}

func TestInvalidURLsAreRedacted(t *testing.T) {
	for _, tc := range []struct{ name, raw string }{
		{"malformed escape", "https://user:bad%zz@host.invalid/?secret-query#secret-fragment"},
		{"unsupported scheme", "file:///secret-path?secret-query"},
		{"missing scheme", "secret-without-scheme"},
	} {
		// TempDir includes the test name, so names must not contain URL secrets.
		t.Run(tc.name, func(t *testing.T) {
			s := newSandbox(t)
			writeConfig(t, s.config, "clients: {local: {gateway_url: '"+tc.raw+"'}}")
			args := []string{"config", "explain", "--client", "opencode", "--local", "--probe-url", tc.raw}
			jsonResult := s.run(t, nil, append(args, "--json")...)
			r := decode(t, jsonResult)
			equal(t, r.Values, map[string]any{"gateway_url": "[redacted invalid URL]", "probe_url": "[redacted invalid URL]"})
			equal(t, r.Trace, []contribution{{"gateway_url", "[redacted invalid URL]", "local", "set"}, {"probe_url", "[redacted invalid URL]", "--probe-url", "set"}})
			text := s.run(t, nil, args...)
			success(t, text)
			contains(t, text.stdout, "gateway_url: [redacted invalid URL]", "probe_url: [redacted invalid URL]")
			output := jsonResult.stdout + jsonResult.stderr + text.stdout + text.stderr
			if strings.Contains(output, "secret-") || strings.Contains(output, tc.raw) {
				t.Fatal("invalid URL leaked in output")
			}
		})
	}
}

func TestConfigFailuresDoNotLeakOrWrite(t *testing.T) {
	for name, document := range map[string]string{
		"syntax":          "clients: [DOCUMENT_SECRET",
		"unknown field":   "clients: {local: {DOCUMENT_SECRET: value}}",
		"invalid type":    "clients: {local: {claude: {statusline: DOCUMENT_SECRET}}}",
		"unmatched block": "clients: {'sbx:unused': {DOCUMENT_SECRET: value}}",
	} {
		for _, format := range []string{"text", "json"} {
			t.Run(name+"/"+format, func(t *testing.T) {
				s := newSandbox(t)
				writeConfig(t, s.config, document)
				args := []string{"config", "explain", "--client", "claude", "--local"}
				if format == "json" {
					args = append(args, "--json")
				}
				r := s.run(t, nil, args...)
				failure(t, r, "cannot resolve preferences")
				contains(t, r.stderr, filepath.Join(s.config, "lilac.yaml"), "check the client, target and YAML schema")
				if strings.Contains(r.stdout+r.stderr, "DOCUMENT_SECRET") {
					t.Fatal("document secret leaked")
				}
			})
		}
	}
	t.Run("config path is directory", func(t *testing.T) {
		s := newSandbox(t)
		path := filepath.Join(s.config, "lilac.yaml")
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		r := s.run(t, nil, "config", "explain", "--client", "claude", "--local", "--json")
		failure(t, r, "read preferences:")
		contains(t, r.stderr, path)
	})
}

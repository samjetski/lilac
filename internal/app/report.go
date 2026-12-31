// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/edit"
	"github.com/samjetski/lilac/internal/model"
	"github.com/samjetski/lilac/internal/targetio"
	"github.com/tailscale/hujson"
)

// Report contains public metadata only. File bodies are exposed only as redacted
// JSON objects for the primary settings file, never as source text.
type Report struct {
	onEffect        func(Effect)
	Binding         string                 `json:"binding"`
	Target          TargetReport           `json:"target"`
	ClientStatus    string                 `json:"client_status"`
	DryRun          bool                   `json:"dry_run"`
	MigrationNeeded bool                   `json:"migration_needed"`
	SelectedModel   string                 `json:"selected_model"`
	Models          []model.Model          `json:"models"`
	Warnings        []string               `json:"warnings"`
	Files           []FileReport           `json:"files"`
	KeyAction       string                 `json:"key_action"`
	Effects         []Effect               `json:"effects"`
	Verification    Verification           `json:"verification"`
	Installation    *targetio.Installation `json:"installation,omitempty"`
}
type TargetReport struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Identity string `json:"identity"`
}
type FileReport struct {
	Path         string         `json:"path"`
	Kind         string         `json:"kind"`
	Changed      bool           `json:"changed"`
	Before       any            `json:"before,omitempty"`
	After        any            `json:"after,omitempty"`
	ManagedPatch map[string]any `json:"managed_patch,omitempty"`
}
type Effect struct {
	Action string `json:"action"`
	Path   string `json:"path,omitempty"`
	Status string `json:"status"`
}
type Verification struct {
	Scope  string `json:"scope"`
	Status string `json:"status"`
}

func (r *Report) files(p client.Plan) {
	r.Files = []FileReport{}
	for _, f := range p.Files {
		v := FileReport{Path: f.Path, Kind: f.Kind, Changed: f.Changed}
		if f.Kind == "claude-settings" {
			v.Before = redactedJSON(f.Before)
			v.After = redactedJSON(f.After)
		}
		if f.Kind == "opencode-settings" {
			v.ManagedPatch = p.ManagedPatch
		}
		r.Files = append(r.Files, v)
	}
}
func (r *Report) effect(action, path, status string) {
	e := Effect{action, path, status}
	r.Effects = append(r.Effects, e)
	if r.onEffect != nil {
		r.onEffect(e)
	}
}

func redactedJSON(b []byte) any {
	v, e := hujson.Parse(bytes.Clone(b))
	if e != nil {
		return nil
	}
	v.Standardize()
	var out any
	d := json.NewDecoder(bytes.NewReader(v.Pack()))
	d.UseNumber()
	if d.Decode(&out) != nil {
		return nil
	}
	return redact(out)
}

// RedactDocument validates an observed native JSON/JSONC object before reporting
// it. Inspection uses the same redaction rules as setup and never returns input
// fragments in parse errors.
func RedactDocument(b []byte) (any, error) {
	if _, err := edit.MergeJSONC(b, []byte(`{}`)); err != nil {
		return nil, errors.New("observed client configuration is not a valid JSON object")
	}
	return redactedJSON(b), nil
}
func redact(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			name := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(k, "-", ""), "_", ""))
			if name == "env" {
				values, ok := v.(map[string]any)
				if !ok {
					x[k] = "<redacted>"
					continue
				}
				for variable, value := range values {
					switch variable {
					case "ANTHROPIC_BASE_URL", "CLAUDE_CODE_MAX_CONTEXT_TOKENS":
						values[variable] = redact(value)
					default:
						values[variable] = "<redacted>"
					}
				}
				continue
			}
			if name == "command" || name == "args" || name == "arguments" || name == "script" || name == "scripts" {
				x[k] = "<redacted>"
				continue
			}
			if name == "permissions" {
				if permissions, ok := v.(map[string]any); ok {
					for _, field := range []string{"allow", "deny", "ask"} {
						if _, present := permissions[field]; present {
							permissions[field] = "<redacted>"
						}
					}
				}
			}
			sensitive := false
			for _, part := range []string{"auth", "token", "secret", "password", "apikey", "privatekey", "customheaders"} {
				if strings.Contains(name, part) {
					sensitive = true
				}
			}
			sensitive = sensitive || name == "key"
			if sensitive {
				x[k] = "<redacted>"
			} else {
				x[k] = redact(v)
			}
		}
	case []any:
		for i := range x {
			x[i] = redact(x[i])
		}
	case string:
		if u, e := url.Parse(x); e == nil && u.Host != "" {
			u.User = nil
			u.RawQuery = ""
			u.ForceQuery = false
			u.Fragment = ""
			return u.String()
		}
	}
	return v
}

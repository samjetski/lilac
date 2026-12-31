// SPDX-License-Identifier: GPL-3.0-or-later

// Package client plans native client configuration without gateway or credential-store access.
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/samjetski/lilac/internal/edit"
	"github.com/samjetski/lilac/internal/model"
	"github.com/samjetski/lilac/internal/targetio"
	"github.com/tailscale/hujson"
)

type Target = targetio.Target
type Transport = targetio.Transport
type Observation = targetio.Observation

func NewTransport(t Target) (Transport, error) { return targetio.NewTransport(t) }

const CredentialPlaceholder = "<lilac-managed-client-key>"

type PlanOptions struct {
	GatewayURL, Model, BackgroundModel, KeyPlaceholder, SettingsPath string
	Sources                                                          []string
	Models                                                           []model.Model
}
type FileChange struct {
	Path         string
	Before       []byte `json:"-"`
	After        []byte `json:"-"`
	ExpectedHash string
	Changed      bool
	Mode         uint32
	Kind         string
}
type Plan struct {
	Files          []FileChange
	Models         []model.Model
	SelectedModel  string
	DefaultedModel bool // Defer to an existing guest selection when packaging a kit.
	Warnings       []string
	ManagedPatch   map[string]any
	credentialPath string
	placeholder    string
}

func hash(b []byte, exists bool) string {
	if !exists {
		return "missing"
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
func object(b []byte) (map[string]any, error) {
	if _, err := edit.MergeJSONC(b, []byte(`{}`)); err != nil {
		return nil, err
	}
	v, err := hujson.Parse(bytes.Clone(b))
	if err != nil {
		return nil, errors.New("invalid JSON configuration")
	}
	v.Standardize()
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(v.Pack()))
	d.UseNumber()
	err = d.Decode(&m)
	return m, err
}
func merge(b, patch []byte) ([]byte, error) { r, e := edit.MergeJSONC(b, patch); return r.Bytes, e }
func remove(b []byte, keys ...string) ([]byte, error) {
	r, e := edit.RemoveJSONC(b, keys)
	return r.Bytes, e
}

// PlanClaude observes files and resolves host sources once. It never calls Apply.
// All returned documents have been prepared and validated before execution begins.
func PlanClaude(ctx context.Context, t Transport, obs Observation, opts PlanOptions) (Plan, error) {
	settings := opts.SettingsPath
	if settings == "" {
		settings = "~/.claude/settings.json"
	}
	return planConfigFiles(ctx, t, obs, opts, settings, []string{"settings.json"}, "claude-settings", patchClaude)
}

type configReader interface {
	Read(context.Context, string) ([]byte, bool, error)
}

func planConfigFiles(ctx context.Context, t configReader, obs Observation, opts PlanOptions, settings string, primaryNames []string, kindName string, patchSettings func([]byte, PlanOptions, *Plan) ([]byte, error)) (Plan, error) {
	var p Plan
	settings, err := targetio.ResolvePath(obs.Home, settings)
	if err != nil {
		return p, err
	}
	if kindName == "claude-settings" {
		p.credentialPath = settings
		p.placeholder = opts.KeyPlaceholder
		if p.placeholder == "" {
			p.placeholder = CredentialPlaceholder
		}
	}
	overlays, err := sources(opts.Sources)
	if err != nil {
		return Plan{}, err
	}
	root := path.Dir(settings)
	// The native settings source always maps to the selected primary settings path.
	inputs := map[string][][]byte{settings: nil}
	mapped := map[string]bool{}
	for rel, parts := range overlays {
		if kindName == "opencode-settings" {
			for _, part := range strings.Split(rel, "/") {
				if strings.HasSuffix(part, ".lilac-key") || part == "auth.json" {
					return Plan{}, &UserError{"OpenCode configuration sources cannot include credential files"}
				}
			}
		}
		dest := path.Join(root, rel)
		for _, name := range primaryNames {
			if rel == name {
				dest = settings
				break
			}
		}
		if mapped[dest] {
			return Plan{}, errors.New("source paths collide with selected settings path")
		}
		mapped[dest] = true
		inputs[dest] = append(inputs[dest], parts...)
	}
	paths := make([]string, 0, len(inputs))
	for dest := range inputs {
		paths = append(paths, dest)
	}
	sort.Strings(paths)
	for _, dest := range paths {
		for parent := path.Dir(dest); parent != "/"; parent = path.Dir(parent) {
			if _, ok := inputs[parent]; ok {
				return Plan{}, errors.New("source file and directory destinations conflict")
			}
		}
	}
	for _, dest := range paths {
		if err := ctx.Err(); err != nil {
			return Plan{}, err
		}
		before, exists, err := t.Read(ctx, dest)
		if err != nil {
			return Plan{}, err
		}
		structured := dest == settings || strings.HasSuffix(dest, ".json") || strings.HasSuffix(dest, ".jsonc")
		after := bytes.Clone(before)
		kind := "text"
		if structured {
			kind = "json"
			if !exists {
				after = []byte(`{}`)
			}
			if _, err = object(after); err != nil {
				return Plan{}, fmt.Errorf("invalid target JSON configuration: %s", dest)
			}
		}
		for _, src := range inputs[dest] {
			if structured {
				v, e := hujson.Parse(bytes.Clone(src))
				if e != nil {
					return Plan{}, errors.New("invalid source JSON")
				}
				v.Standardize()
				after, err = merge(after, v.Pack())
				if err != nil {
					return Plan{}, err
				}
			} else {
				after = bytes.Clone(src)
			}
		}
		if dest == settings {
			kind = kindName
			after, err = patchSettings(after, opts, &p)
			if err != nil {
				return Plan{}, err
			}
		}
		p.Files = append(p.Files, FileChange{Path: dest, Before: bytes.Clone(before), After: after, ExpectedHash: hash(before, exists), Changed: !exists || !bytes.Equal(before, after), Mode: 0600, Kind: kind})
	}
	return p, nil
}

func patchClaude(b []byte, opts PlanOptions, p *Plan) ([]byte, error) {
	obj, err := object(b)
	if err != nil {
		return nil, err
	}
	if helper, ok := obj["apiKeyHelper"]; ok && helper != nil && helper != "" {
		return nil, &UserError{"apiKeyHelper conflicts with gateway authentication; remove it explicitly before setup"}
	}
	if env, ok := obj["env"]; ok {
		if _, ok := env.(map[string]any); !ok {
			return nil, errors.New("Claude env must be an object")
		}
		if headers, exists := env.(map[string]any)["ANTHROPIC_CUSTOM_HEADERS"]; exists {
			text, ok := headers.(string)
			if !ok {
				return nil, errors.New("ANTHROPIC_CUSTOM_HEADERS must be a string")
			}
			for _, line := range strings.Split(text, "\n") {
				name, _, _ := strings.Cut(line, ":")
				if strings.EqualFold(strings.TrimSpace(name), "Authorization") || strings.EqualFold(strings.TrimSpace(name), "x-litellm-api-key") {
					return nil, errors.New("ANTHROPIC_CUSTOM_HEADERS contains conflicting authentication headers; remove them explicitly before setup")
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, m := range opts.Models {
		if !CompatibleChatModel(m, "claude") {
			continue
		}
		if m.ID == "" || seen[m.ID] {
			return nil, errors.New("catalogue requires unique nonempty public model IDs")
		}
		seen[m.ID] = true
		m.SupportedClients = appendPreserveNil(m.SupportedClients)
		p.Models = append(p.Models, m)
	}
	sort.Slice(p.Models, func(i, j int) bool { return p.Models[i].ID < p.Models[j].ID })
	if len(p.Models) == 0 {
		return nil, &UserError{"gateway has no Claude-compatible models; add a native LiteLLM route and reload the gateway"}
	}
	selected := opts.Model
	if selected == "" {
		if v, ok := obj["model"]; ok && v != nil {
			var valid bool
			selected, valid = v.(string)
			if !valid {
				return nil, errors.New("existing model is invalid; select --model explicitly")
			}
		}
	}
	if selected != "" && !seen[selected] {
		return nil, &UserError{"selected or existing model is not served for Claude; select --model explicitly"}
	}
	if selected == "" {
		p.DefaultedModel = true
		selected = p.Models[0].ID
	}
	p.SelectedModel = selected
	rows := []map[string]string{}
	for _, m := range p.Models {
		rows = append(rows, claudePickerRow(m))
	}
	limit, anthropicSelection := claudeContext(p.Models, selected)
	env := map[string]string{"ANTHROPIC_BASE_URL": opts.GatewayURL, "ANTHROPIC_AUTH_TOKEN": p.placeholder}
	existingEnv, _ := obj["env"].(map[string]any)
	if _, exists := existingEnv["ANTHROPIC_DEFAULT_HAIKU_MODEL"]; anthropicSelection && !exists && opts.BackgroundModel == "" {
		opts.BackgroundModel = selected
	}
	if opts.BackgroundModel != "" {
		if !seen[opts.BackgroundModel] {
			return nil, &UserError{"background model is not served for Claude; select a compatible gateway alias"}
		}
		env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = opts.BackgroundModel
	}
	if limit != "" {
		env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] = limit
	} else {
		b, err = remove(b, "env", "CLAUDE_CODE_MAX_CONTEXT_TOKENS")
		if err != nil {
			return nil, err
		}
		p.Warnings = append(p.Warnings, "Context override omitted (and stale managed CLAUDE_CODE_MAX_CONTEXT_TOKENS removed): no suitable client-wide context limit.")
	}
	if e, ok := obj["env"].(map[string]any); ok {
		if _, ok := e["ANTHROPIC_API_KEY"]; ok {
			b, err = remove(b, "env", "ANTHROPIC_API_KEY")
			if err != nil {
				return nil, err
			}
			p.Warnings = append(p.Warnings, "Removed managed authentication conflict env.ANTHROPIC_API_KEY; gateway authentication uses env.ANTHROPIC_AUTH_TOKEN.")
		}
	}
	picker := map[string]any{"options": rows}
	existingPicker, _ := obj["modelPicker"].(map[string]any)
	if _, exists := existingPicker["replaceBuiltInOptions"]; anthropicSelection && !exists {
		picker["replaceBuiltInOptions"] = true
	}
	patch, err := json.Marshal(map[string]any{"env": env, "model": selected, "modelPicker": picker})
	if err != nil {
		return nil, errors.New("invalid Claude patch")
	}
	return merge(b, patch)
}

func claudePickerRow(m model.Model) map[string]string {
	label := m.Label
	if label == "" {
		label = m.ID
	}
	row := map[string]string{"model": m.ID, "label": label}
	if m.AnthropicModel != "" && m.AnthropicModel != m.ID {
		row["behavesAs"] = m.AnthropicModel
	}
	if m.Description != "" {
		row["description"] = m.Description
	}
	return row
}

func claudeContext(models []model.Model, selected string) (string, bool) {
	minimum := int64(0)
	maximum := int64(0)
	anthropicSelection := false
	known := true
	for _, m := range models {
		if m.ID == selected && m.AnthropicModel != "" {
			anthropicSelection = true
		}
		maximum = max(maximum, m.ContextTokens)
		if m.ContextTokens <= 0 {
			known = false
		} else if minimum == 0 || m.ContextTokens < minimum {
			minimum = m.ContextTokens
		}
	}
	if known && minimum > 0 && (!anthropicSelection || minimum == maximum) {
		return strconv.FormatInt(minimum, 10), anthropicSelection
	}
	return "", anthropicSelection
}

// CompatibleChatModel reports whether the public gateway group passes the
// native client's selection filters; it does not imply successful inference.
func CompatibleChatModel(m model.Model, name string) bool {
	mode := strings.ToLower(strings.TrimSpace(m.Mode))
	if mode != "" && mode != "chat" && mode != "completion" {
		return false
	}
	for _, c := range m.SupportedClients {
		if c == name {
			return true
		}
	}
	return m.SupportedClients == nil
}
func appendPreserveNil(s []string) []string {
	if s == nil {
		return nil
	}
	return append([]string{}, s...)
}

// Materialize returns a copy, changing only the primary managed credential slot.
// Before/After are never serialized, including on the materialized plan.
func Materialize(p Plan, key string) (Plan, error) {
	if key == "" || !utf8.ValidString(key) || strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return Plan{}, errors.New("nonempty UTF-8 client key without whitespace or control characters required")
	}
	out := p
	out.Files = append([]FileChange(nil), p.Files...)
	found := false
	for i, f := range out.Files {
		if f.Path == p.credentialPath && f.Kind == "opencode-key" {
			out.Files[i].After = []byte(key)
			out.Files[i].Changed = f.ExpectedHash == "missing" || !bytes.Equal(f.Before, out.Files[i].After)
			found = true
			continue
		}
		if f.Path != p.credentialPath || f.Kind != "claude-settings" {
			continue
		}
		obj, err := object(f.After)
		if err != nil {
			return Plan{}, err
		}
		env, ok := obj["env"].(map[string]any)
		if !ok || env["ANTHROPIC_AUTH_TOKEN"] != p.placeholder {
			return Plan{}, errors.New("managed credential slot missing or modified")
		}
		patch, _ := json.Marshal(map[string]any{"env": map[string]string{"ANTHROPIC_AUTH_TOKEN": key}})
		out.Files[i].After, err = merge(f.After, patch)
		if err != nil {
			return Plan{}, err
		}
		out.Files[i].Changed = f.ExpectedHash == "missing" || !bytes.Equal(f.Before, out.Files[i].After)
		found = true
	}
	if !found {
		return Plan{}, errors.New("managed credential slot missing")
	}
	return out, nil
}

// ExistingKey reads only the primary observed native token; adoption is the caller's decision.
func ExistingKey(p Plan) (string, error) {
	for _, f := range p.Files {
		if f.Path == p.credentialPath && f.ExpectedHash != "missing" {
			if f.Kind == "opencode-key" {
				return string(f.Before), nil
			}
			o, e := object(f.Before)
			if e != nil {
				return "", e
			}
			env, _ := o["env"].(map[string]any)
			s, _ := env["ANTHROPIC_AUTH_TOKEN"].(string)
			return s, nil
		}
	}
	return "", nil
}

func sources(roots []string) (map[string][][]byte, error) {
	result := map[string][][]byte{}
	for _, root := range roots {
		for _, part := range strings.Split(filepath.ToSlash(root), "/") {
			if part == ".." {
				return nil, errors.New("source path traversal")
			}
		}
		if strings.HasPrefix(root, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, errors.New("source home unavailable")
			}
			root = filepath.Join(home, root[2:])
		}
		// Check every ancestor, not just the final directory.
		absolute, err := filepath.Abs(root)
		if err != nil {
			return nil, errors.New("invalid source directory")
		}
		for at := absolute; at != filepath.Dir(at); at = filepath.Dir(at) {
			info, e := os.Lstat(at)
			if e != nil || info.Mode()&os.ModeSymlink != 0 {
				return nil, errors.New("source path missing, unreadable, or symlinked")
			}
		}
		info, err := os.Stat(absolute)
		if err != nil || !info.IsDir() {
			return nil, errors.New("source must be a directory")
		}
		err = filepath.WalkDir(absolute, func(file string, d fs.DirEntry, e error) error {
			if e != nil {
				return errors.New("source directory unreadable")
			}
			if d.Type()&os.ModeSymlink != 0 {
				return errors.New("source symlinks are unsupported")
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return errors.New("unsupported source file type")
			}
			rel, e := filepath.Rel(absolute, file)
			if e != nil || !filepath.IsLocal(rel) {
				return errors.New("source path traversal")
			}
			for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
				if strings.HasPrefix(part, ".lilac-") {
					return errors.New("reserved source path")
				}
			}
			b, e := os.ReadFile(file)
			if e != nil {
				return errors.New("source file unreadable")
			}
			if !utf8.Valid(b) {
				return errors.New("source file is not UTF-8")
			}
			if strings.HasSuffix(rel, ".json") || strings.HasSuffix(rel, ".jsonc") {
				if _, e = object(b); e != nil {
					return errors.New("invalid or unsupported source JSON object")
				}
			}
			result[filepath.ToSlash(rel)] = append(result[filepath.ToSlash(rel)], b)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

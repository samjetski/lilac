// SPDX-License-Identifier: GPL-3.0-or-later

// Package config resolves optional, selector-based preferences entirely in memory.
package config

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/lexer"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
)

// Target identifies a delivery target. Local targets have no name; SSH and sbx
// targets require a nonempty logical name, without whitespace or glob syntax.
type Target struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// Resolution contains flattened preferences for the selected client. Origins
// uses dotted fields, including config_sources.0, config_sources.1, etc. Sources
// are selector strings. The config_sources origin is its last append or reset.
type Resolution struct {
	Target    Target            `json:"target"`
	Client    string            `json:"client"`
	Selectors []string          `json:"selectors"`
	Values    map[string]any    `json:"values"`
	Origins   map[string]string `json:"origins"`
	Trace     []Contribution    `json:"trace"`
}

// Contribution records an application in chronological order, retaining earlier
// values even after replacement. Operation is set, append, or reset. Appends
// identify the resulting dotted list index. A reset records the explicit boolean
// control (including false); true clears the list before this block's appends.
// Reset controls appear only in Trace, never Values or Origins.
type Contribution struct {
	Field     string `json:"field"`
	Value     any    `json:"value"`
	Source    string `json:"source"`
	Operation string `json:"operation"`
}

type entry struct {
	key   string
	value ast.Node
}

type block struct {
	selector string
	rank     int
	matched  bool
	fields   []entry
}

// Resolve validates the entire preferences document, then applies global, kind,
// matching glob (in declaration order), and exact blocks. Defaults are empty.
// The schema is clients: {selector: {gateway_url, probe_url, python, claude, opencode}}.
// Client mappings merge field-by-field; config_sources concatenate, optionally
// cleared by that block's config_sources_reset. Only the chosen client is folded
// into Values. All strings, including source paths, remain literal.
// statusline and statusline_python are Claude-only preferences.
//
// Selectors are *, local, ssh, sbx, ssh:<pattern>, or sbx:<pattern>. Patterns use
// case-sensitive path.Match grammar (*, ?, bracket classes, backslash escapes).
// A slash is a separator: * and ? do not cross it; use e.g. ssh:team/* for names
// containing a slash. Patterns containing metacharacters or escapes are glob
// blocks; literal selectors are exact blocks. YAML aliases, anchors, tags, merge
// keys, null mappings, and multiple documents are deliberately unsupported.
func Resolve(data []byte, target Target, client string) (Resolution, error) {
	r := Resolution{Target: target, Client: client, Selectors: []string{},
		Values: map[string]any{}, Origins: map[string]string{}, Trace: []Contribution{}}
	if err := validateTarget(target); err != nil {
		return Resolution{}, err
	}
	if client != "claude" && client != "opencode" {
		return Resolution{}, fmt.Errorf("unknown client %q", client)
	}
	tokens := lexer.Tokenize(string(data))
	// The parser can omit empty documents between consecutive headers. Count
	// actual YAML tokens, not text lines (which might be inside scalar values).
	headers := 0
	for _, tok := range tokens {
		if tok.Type == token.DocumentHeaderType {
			headers++
		}
	}
	if headers > 1 {
		return Resolution{}, fmt.Errorf("preferences: multiple YAML documents are not allowed")
	}
	f, err := parser.Parse(tokens, 0)
	if err != nil {
		return Resolution{}, fmt.Errorf("preferences: %w", err)
	}
	if len(f.Docs) > 1 {
		return Resolution{}, fmt.Errorf("preferences: multiple YAML documents are not allowed")
	}
	if len(f.Docs) == 0 || f.Docs[0].Body == nil {
		return r, nil
	}
	root, err := mapping(f.Docs[0].Body, "preferences")
	if err != nil {
		return Resolution{}, err
	}
	var blocks []block
	for _, e := range root {
		if e.key != "clients" {
			return Resolution{}, fmt.Errorf("unknown preference %q", e.key)
		}
		selectors, err := mapping(e.value, "clients")
		if err != nil {
			return Resolution{}, err
		}
		for _, s := range selectors {
			rank, matched, err := matchSelector(s.key, target)
			if err != nil {
				return Resolution{}, err
			}
			fields, err := validateBlock(s.value, "clients."+s.key, "")
			if err != nil {
				return Resolution{}, err
			}
			blocks = append(blocks, block{s.key, rank, matched, fields})
		}
	}
	for rank := 0; rank < 4; rank++ {
		for _, b := range blocks {
			if b.rank != rank || !b.matched {
				continue
			}
			r.Selectors = append(r.Selectors, b.selector)
			for _, e := range b.fields {
				if e.key == "claude" || e.key == "opencode" {
					if e.key == client {
						fields, _ := mapping(e.value, "") // already validated
						r.apply(fields, b.selector)
					}
				} else {
					r.set(e.key, scalar(e.value), b.selector)
				}
			}
		}
	}
	return r, nil
}

func validateTarget(t Target) error {
	switch t.Kind {
	case "local":
		if t.Name != "" {
			return fmt.Errorf("local target must not have a name")
		}
	case "ssh", "sbx":
		if t.Name == "" || strings.ContainsAny(t.Name, "*?[]\\ \t\r\n") {
			return fmt.Errorf("%s target requires a literal, nonempty name without whitespace", t.Kind)
		}
	default:
		return fmt.Errorf("unknown target kind %q", t.Kind)
	}
	return nil
}

func matchSelector(s string, t Target) (int, bool, error) {
	if s == "*" {
		return 0, true, nil
	}
	if s == "local" || s == "ssh" || s == "sbx" {
		return 1, s == t.Kind, nil
	}
	kind, pattern, ok := strings.Cut(s, ":")
	if !ok || (kind != "ssh" && kind != "sbx") || pattern == "" || strings.ContainsAny(pattern, " \t\r\n") {
		return 0, false, fmt.Errorf("invalid selector %q", s)
	}
	matched, err := path.Match(pattern, t.Name)
	if err != nil {
		return 0, false, fmt.Errorf("invalid selector %q: %w", s, err)
	}
	rank := 3
	if strings.ContainsAny(pattern, "*?[]\\") {
		rank = 2
	}
	return rank, kind == t.Kind && matched, nil
}

func mapping(n ast.Node, where string) ([]entry, error) {
	m, ok := n.(*ast.MappingNode)
	if !ok {
		return nil, fmt.Errorf("%s must be a mapping", where)
	}
	entries := make([]entry, 0, len(m.Values))
	seen := map[string]bool{}
	for _, v := range m.Values {
		key, ok := v.Key.(*ast.StringNode)
		if !ok {
			return nil, fmt.Errorf("%s keys must be strings", where)
		}
		if seen[key.Value] {
			return nil, fmt.Errorf("%s: duplicate key %q", where, key.Value)
		}
		seen[key.Value] = true
		entries = append(entries, entry{key.Value, v.Value})
	}
	return entries, nil
}

func validateBlock(n ast.Node, where, client string) ([]entry, error) {
	fields, err := mapping(n, where)
	if err != nil {
		return nil, err
	}
	for _, e := range fields {
		field := where + "." + e.key
		want := ""
		if client == "" {
			switch e.key {
			case "gateway_url", "probe_url", "python":
				want = "string"
			case "claude", "opencode":
				if _, err := validateBlock(e.value, field, e.key); err != nil {
					return nil, err
				}
				continue
			}
		} else {
			switch e.key {
			case "config_sources_reset":
				want = "boolean"
			case "statusline":
				if client == "claude" {
					want = "boolean"
				}
			case "statusline_python":
				if client == "claude" {
					want = "string"
				}
			case "config_sources":
				want = "list of strings"
			}
		}
		valid := false
		switch want {
		case "string":
			_, valid = stringValue(e.value)
		case "boolean":
			_, valid = e.value.(*ast.BoolNode)
		case "list of strings":
			if seq, ok := e.value.(*ast.SequenceNode); ok {
				valid = true
				for i, item := range seq.Values {
					if _, ok := stringValue(item); !ok {
						return nil, fmt.Errorf("%s.%d must be a string", field, i)
					}
				}
			}
		default:
			return nil, fmt.Errorf("unknown preference %q", field)
		}
		if !valid {
			return nil, fmt.Errorf("%s must be a %s", field, want)
		}
	}
	return fields, nil
}

func stringValue(n ast.Node) (string, bool) {
	switch s := n.(type) {
	case *ast.StringNode:
		return s.Value, true
	case *ast.LiteralNode:
		return s.Value.Value, true
	}
	return "", false
}

func scalar(n ast.Node) any {
	if s, ok := stringValue(n); ok {
		return s
	}
	return n.(*ast.BoolNode).Value
}

func (r *Resolution) set(field string, value any, source string) {
	r.Values[field] = value
	r.Origins[field] = source
	r.Trace = append(r.Trace, Contribution{field, value, source, "set"})
}

func (r *Resolution) apply(fields []entry, source string) {
	// Reset belongs only to this block, and is applied before its list regardless
	// of YAML field order. It must never be inherited by a later block.
	for _, e := range fields {
		if e.key != "config_sources_reset" {
			continue
		}
		reset := scalar(e.value).(bool)
		r.Trace = append(r.Trace, Contribution{e.key, reset, source, "reset"})
		if reset {
			for key := range r.Origins {
				if strings.HasPrefix(key, "config_sources.") {
					delete(r.Origins, key)
				}
			}
			r.Values["config_sources"] = []string{}
			r.Origins["config_sources"] = source
		}
	}
	for _, e := range fields {
		switch e.key {
		case "config_sources_reset":
			continue
		case "config_sources":
			sources, _ := r.Values[e.key].([]string)
			if sources == nil {
				sources = []string{}
			}
			items := e.value.(*ast.SequenceNode).Values
			if len(items) == 0 {
				r.Trace = append(r.Trace, Contribution{e.key, []string{}, source, "append"})
			}
			for _, item := range items {
				field := "config_sources." + strconv.Itoa(len(sources))
				value := scalar(item).(string)
				sources = append(sources, value)
				r.Origins[field] = source
				r.Trace = append(r.Trace, Contribution{field, value, source, "append"})
			}
			r.Values[e.key] = sources
			r.Origins[e.key] = source
		default:
			r.set(e.key, scalar(e.value), source)
		}
	}
}

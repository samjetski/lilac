// SPDX-License-Identifier: GPL-3.0-or-later

// Package edit implements bounded, in-memory native configuration edits.
// Callers own observation, hashes and writes; errors never return partial output.
package edit

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tailscale/hujson"
)

// Result retains the original bytes on a semantic no-op.
type Result struct {
	Bytes   []byte
	Changed bool
}

// MergeJSON recursively merges objects, replaces lists/scalars, and treats null
// as a value, never as removal. Both root values must be objects.
func MergeJSON(input, patch []byte) (Result, error) { return mergeJSON(input, patch, false) }

// MergeJSONC edits a HuJSON AST, preserving untouched syntax and outer comments.
// Patches are ordinary JSON. Replacing internally commented containers is unsafe.
func MergeJSONC(input, patch []byte) (Result, error) { return mergeJSON(input, patch, true) }

// RemoveJSON removes a single object member. Paths are literal keys, not pointers.
func RemoveJSON(input []byte, path []string) (Result, error) { return removeJSON(input, path, false) }

// RemoveJSONC rejects removal if it would discard any comments.
func RemoveJSONC(input []byte, path []string) (Result, error) { return removeJSON(input, path, true) }

func parseJSON(b []byte, comments bool) (hujson.Value, error) {
	if !utf8.Valid(b) || (!comments && !json.Valid(b)) {
		return hujson.Value{}, errors.New("invalid JSON")
	}
	v, err := hujson.Parse(b)
	if err != nil {
		return v, errors.New("invalid JSON syntax")
	}
	if err = uniqueJSON(&v); err != nil {
		return v, err
	}
	return v, nil
}

func uniqueJSON(v *hujson.Value) error {
	for n := range v.All() {
		if literal, ok := n.Value.(hujson.Literal); ok {
			if literal.Kind() == '"' && !validSurrogates(literal) {
				return errors.New("unpaired JSON surrogate")
			}
			if literal.Kind() == '0' {
				if i := bytes.IndexAny(literal, "eE"); i >= 0 {
					exp, ok := new(big.Int).SetString(string(literal[i+1:]), 10)
					if !ok || exp.Abs(exp).Cmp(big.NewInt(1000000)) > 0 {
						return errors.New("JSON exponent outside supported range")
					}
				}
			}
		}
		if o, ok := n.Value.(*hujson.Object); ok {
			seen := map[string]bool{}
			for _, m := range o.Members {
				key := m.Name.Value.(hujson.Literal).String()
				if seen[key] {
					return errors.New("duplicate JSON key")
				}
				seen[key] = true
			}
		}
	}
	return nil
}

// encoding/json accepts unpaired surrogates by replacing them with U+FFFD.
// Reject those lossy strings, including member names, before comparing values.
func validSurrogates(literal []byte) bool {
	for i := 1; i < len(literal)-1; i++ {
		if literal[i] != '\\' {
			continue
		}
		i++
		if literal[i] != 'u' {
			continue
		}
		r, _ := strconv.ParseUint(string(literal[i+1:i+5]), 16, 16)
		i += 4
		if r >= 0xdc00 && r <= 0xdfff {
			return false
		}
		if r >= 0xd800 && r <= 0xdbff {
			if i+6 >= len(literal) || literal[i+1] != '\\' || literal[i+2] != 'u' {
				return false
			}
			low, _ := strconv.ParseUint(string(literal[i+3:i+7]), 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func mergeJSON(input, patch []byte, comments bool) (Result, error) {
	v, err := parseJSON(input, comments)
	if err != nil {
		return Result{}, err
	}
	p, err := parseJSON(patch, false)
	if err != nil {
		return Result{}, err
	}
	if v.Value.Kind() != '{' || p.Value.Kind() != '{' {
		return Result{}, errors.New("merge requires object roots")
	}
	changed, err := mergeValue(&v, p)
	if err != nil {
		return Result{}, err
	}
	return finishJSON(input, v, changed, comments)
}

func member(o *hujson.Object, key string) int {
	for i, m := range o.Members {
		if m.Name.Value.(hujson.Literal).String() == key {
			return i
		}
	}
	return -1
}

func mergeValue(dst *hujson.Value, src hujson.Value) (bool, error) {
	d, dok := dst.Value.(*hujson.Object)
	s, sok := src.Value.(*hujson.Object)
	if dok && sok {
		changed := false
		for _, m := range s.Members {
			i := member(d, m.Name.Value.(hujson.Literal).String())
			if i < 0 {
				m = hujson.ObjectMember{Name: m.Name.Clone(), Value: m.Value.Clone()}
				// Carry the existing trailing-comma convention to the new last member.
				if len(d.Members) > 0 && d.Members[len(d.Members)-1].Value.AfterExtra != nil {
					m.Value.AfterExtra = hujson.Extra{}
				}
				d.Members = append(d.Members, m)
				changed = true
			} else {
				c, err := mergeValue(&d.Members[i].Value, m.Value)
				if err != nil {
					return false, err
				}
				changed = changed || c
			}
		}
		return changed, nil
	}
	if equalJSON(*dst, src) {
		return false, nil
	}
	if innerComments(*dst) {
		return false, errors.New("unsafe replacement of commented container")
	}
	dst.Value = src.Clone().Value
	return true, nil
}

func hasComments(v hujson.Value) bool {
	return bytes.Contains(v.Pack(), []byte("/")) && commentsInExtras(&v)
}
func commentsInExtras(v *hujson.Value) bool {
	for n := range v.All() {
		if bytes.ContainsAny(n.BeforeExtra, "/") || bytes.ContainsAny(n.AfterExtra, "/") {
			return true
		}
		switch x := n.Value.(type) {
		case *hujson.Object:
			if bytes.ContainsAny(x.AfterExtra, "/") {
				return true
			}
		case *hujson.Array:
			if bytes.ContainsAny(x.AfterExtra, "/") {
				return true
			}
		}
	}
	return false
}
func innerComments(v hujson.Value) bool {
	v.BeforeExtra = nil
	v.AfterExtra = nil
	return commentsInExtras(&v)
}

func removeJSON(input []byte, path []string, comments bool) (Result, error) {
	v, err := parseJSON(input, comments)
	if err != nil {
		return Result{}, err
	}
	if len(path) == 0 {
		return Result{}, errors.New("empty removal path")
	}
	n := &v
	for j, key := range path {
		o, ok := n.Value.(*hujson.Object)
		if !ok {
			return Result{}, errors.New("removal traverses non-object")
		}
		i := member(o, key)
		if i < 0 {
			return Result{Bytes: input}, nil
		}
		if j == len(path)-1 {
			m := o.Members[i]
			if hasComments(m.Name) || hasComments(m.Value) {
				return Result{}, errors.New("unsafe removal of commented member")
			}
			trailing := o.Members[len(o.Members)-1].Value.AfterExtra != nil
			o.Members = append(o.Members[:i], o.Members[i+1:]...)
			if !trailing && len(o.Members) > 0 {
				last := &o.Members[len(o.Members)-1].Value
				o.AfterExtra = append(append(hujson.Extra{}, last.AfterExtra...), o.AfterExtra...)
				last.AfterExtra = nil
			}
			return finishJSON(input, v, true, comments)
		}
		n = &o.Members[i].Value
	}
	panic("unreachable")
}

func finishJSON(input []byte, v hujson.Value, changed, comments bool) (Result, error) {
	if !changed {
		return Result{Bytes: input}, nil
	}
	b := v.Pack()
	if _, err := parseJSON(b, comments); err != nil {
		return Result{}, errors.New("edit produced unsafe syntax")
	}
	return Result{Bytes: b, Changed: true}, nil
}

func equalJSON(a, b hujson.Value) bool {
	if a.Value.Kind() != b.Value.Kind() {
		return false
	}
	switch x := a.Value.(type) {
	case *hujson.Object:
		y := b.Value.(*hujson.Object)
		if len(x.Members) != len(y.Members) {
			return false
		}
		for _, m := range x.Members {
			i := member(y, m.Name.Value.(hujson.Literal).String())
			if i < 0 || !equalJSON(m.Value, y.Members[i].Value) {
				return false
			}
		}
		return true
	case *hujson.Array:
		y := b.Value.(*hujson.Array)
		if len(x.Elements) != len(y.Elements) {
			return false
		}
		for i := range x.Elements {
			if !equalJSON(x.Elements[i], y.Elements[i]) {
				return false
			}
		}
		return true
	case hujson.Literal:
		y := b.Value.(hujson.Literal)
		if x.Kind() == '0' {
			return decimalKey(string(x)) == decimalKey(string(y))
		}
		if x.Kind() == '"' {
			return x.String() == y.String()
		}
		return bytes.Equal(x, y)
	}
	return false
}

// Canonical coefficient/exponent comparison avoids float64 and exponent expansion.
func decimalKey(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign = "-"
		s = s[1:]
	}
	exp := new(big.Int)
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		exp.SetString(s[i+1:], 10)
		s = s[:i]
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		exp.Sub(exp, big.NewInt(int64(len(s)-i-1)))
		s = s[:i] + s[i+1:]
	}
	s = strings.TrimLeft(s, "0")
	if s == "" {
		return "0"
	}
	n := len(s)
	s = strings.TrimRight(s, "0")
	exp.Add(exp, big.NewInt(int64(n-len(s))))
	return sign + s + "e" + exp.String()
}

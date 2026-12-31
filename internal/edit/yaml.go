// SPDX-License-Identifier: GPL-3.0-or-later

package edit

import (
	"bytes"
	"errors"
	"io"
	"strconv"

	yaml "go.yaml.in/yaml/v4"
)

// SetYAML replaces/adds one mapping value, or replaces an existing sequence item.
// Paths use literal mapping keys and zero-based decimal sequence indexes. Parents
// must exist. The replacement is one YAML value. Anchors/aliases in the edited
// subtree or on its traversal path are rejected, even for apparent no-ops.
func SetYAML(input []byte, path []string, replacement []byte) (Result, error) {
	doc, err := parseYAML(input)
	if err != nil {
		return Result{}, err
	}
	src, err := parseYAML(replacement)
	if err != nil {
		return Result{}, err
	}
	if len(path) == 0 {
		return Result{}, errors.New("empty YAML path")
	}
	if anchored(src) {
		return Result{}, errors.New("replacement contains anchor or alias")
	}
	n := doc.Content[0]
	for i, key := range path {
		if n.Anchor != "" || n.Kind == yaml.AliasNode {
			return Result{}, errors.New("edit traverses anchor or alias")
		}
		last := i == len(path)-1
		var next *yaml.Node
		switch n.Kind {
		case yaml.MappingNode:
			for j := 0; j < len(n.Content); j += 2 {
				if n.Content[j].Value == key {
					next = n.Content[j+1]
					break
				}
			}
			if next == nil && last {
				n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, src.Content[0])
				return encodeYAML(doc)
			}
		case yaml.SequenceNode:
			j, e := strconv.Atoi(key)
			if e == nil && j >= 0 && j < len(n.Content) && strconv.Itoa(j) == key {
				next = n.Content[j]
			}
		default:
			return Result{}, errors.New("YAML path traverses scalar")
		}
		if next == nil {
			return Result{}, errors.New("YAML path missing")
		}
		if last {
			if anchored(next) {
				return Result{}, errors.New("edited subtree contains anchor or alias")
			}
			if equalYAML(next, src.Content[0]) {
				return Result{Bytes: input}, nil
			}
			if descendantComments(next) {
				return Result{}, errors.New("unsafe replacement of commented YAML container")
			}
			r := *src.Content[0]
			r.HeadComment = next.HeadComment
			r.LineComment = next.LineComment
			r.FootComment = next.FootComment
			*next = r
			return encodeYAML(doc)
		}
		n = next
	}
	panic("unreachable")
}

func parseYAML(b []byte) (*yaml.Node, error) {
	d := yaml.NewDecoder(bytes.NewReader(b))
	var n, extra yaml.Node
	if err := d.Decode(&n); err != nil {
		return nil, errors.New("invalid YAML")
	}
	if err := d.Decode(&extra); err != io.EOF {
		return nil, errors.New("multiple YAML documents unsupported")
	}
	if len(n.Content) != 1 {
		return nil, errors.New("empty YAML")
	}
	if err := validateYAML(&n); err != nil {
		return nil, err
	}
	return &n, nil
}

func validateYAML(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				return errors.New("only string YAML keys supported; merge keys unsupported")
			}
			if seen[k.Value] {
				return errors.New("duplicate YAML key")
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if err := validateYAML(c); err != nil {
			return err
		}
	}
	return nil
}

func anchored(n *yaml.Node) bool {
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return true
	}
	for _, c := range n.Content {
		if anchored(c) {
			return true
		}
	}
	return false
}
func descendantComments(n *yaml.Node) bool {
	for _, c := range n.Content {
		if c.HeadComment != "" || c.LineComment != "" || c.FootComment != "" || descendantComments(c) {
			return true
		}
	}
	return false
}
func equalYAML(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !equalYAML(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}
func encodeYAML(n *yaml.Node) (Result, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(n); err != nil {
		return Result{}, err
	}
	if err := e.Close(); err != nil {
		return Result{}, err
	}
	if _, err := parseYAML(b.Bytes()); err != nil {
		return Result{}, err
	}
	return Result{Bytes: b.Bytes(), Changed: true}, nil
}

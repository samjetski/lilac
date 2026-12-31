// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"path"
	"strconv"

	"github.com/samjetski/lilac/internal/model"
)

// MetadataChange describes a managed field without exposing private target text.
type MetadataChange struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	Value  any    `json:"value"` // null means remove the field.
}

// Keep numeric budgets and the adapter's validated capability shapes useful
// in previews. Never echo a private label, description or arbitrary env value.
func previousMetadata(field string, old any) any {
	if old == nil {
		return nil
	}
	switch field {
	case "limit":
		limits, _ := old.(map[string]any)
		safe := map[string]int64{}
		for key, value := range limits {
			n, ok := value.(json.Number)
			if !ok {
				return "<set>"
			}
			i, err := n.Int64()
			if err != nil {
				return "<set>"
			}
			safe[key] = i
		}
		return safe
	case "variants", "package", "capabilities":
		// MessageRoute already checked the complete model field against the
		// adapter's generated values, including nested keys.
		return old
	case "CLAUDE_CODE_MAX_CONTEXT_TOKENS":
		if text, ok := old.(string); ok {
			if n, err := strconv.ParseInt(text, 10, 64); err == nil && n > 0 {
				return n
			}
		}
	}
	return "<set>"
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// RefreshModel updates an existing public alias. Unlike setup this doesn't
// import sources, reconcile the whole lineup or choose a default model.
func RefreshModel(before []byte, agent, filename, origin, alias string, catalogue []model.Model) ([]byte, []MetadataChange, error) {
	return refreshModel(before, agent, "{file:./"+path.Base(filename)+".lilac-key}", origin, alias, catalogue)
}

// PreviewKitModel compares the captured settings overlay, not the guest file.
func PreviewKitModel(before []byte, agent, origin, alias string, catalogue []model.Model) ([]MetadataChange, error) {
	_, changes, err := refreshModel(before, agent, ProxySentinel, origin, alias, catalogue)
	return changes, err
}

func refreshModel(before []byte, agent, keyRef, origin, alias string, catalogue []model.Model) ([]byte, []MetadataChange, error) {
	doc, err := object(before)
	if err != nil {
		return nil, nil, err
	}
	_, token, _, err := nativeRoute(doc, agent, keyRef, origin, alias)
	if err != nil || agent == "claude" && (token == "" || keyRef == ProxySentinel && token != ProxySentinel) {
		return nil, nil, errors.New("native route no longer matches binding")
	}
	var models []model.Model
	var selected model.Model
	for _, m := range catalogue {
		if CompatibleChatModel(m, agent) {
			models = append(models, m)
			if m.ID == alias {
				selected = m
			}
		}
	}
	if selected.ID == "" {
		return nil, nil, errors.New("model is not served for this client")
	}
	if agent == "claude" {
		return refreshClaude(before, doc, selected, models)
	}
	if agent != "opencode" {
		return nil, nil, errors.New("unsupported client")
	}
	providers, _ := doc["providers"].(map[string]any)
	provider, _ := providers["lilac"].(map[string]any)
	entries, _ := provider["models"].(map[string]any)
	entry, _ := entries[alias].(map[string]any)
	if entry == nil {
		return nil, nil, errors.New("model not configured in the Lilac provider")
	}
	next := openCodeEntry(selected)
	var changes []MetadataChange
	for _, field := range []string{"name", "package", "limit", "capabilities", "variants"} {
		old, exists := entry[field]
		value, keep := next[field]
		if exists != keep || !sameJSON(old, value) {
			changes = append(changes, MetadataChange{field, previousMetadata(field, old), value})
		}
	}
	pruned, err := pruneOpenCodeEntry(before, alias, entry, next)
	if err != nil {
		return nil, nil, err
	}
	patch, _ := json.Marshal(map[string]any{"providers": map[string]any{"lilac": map[string]any{"models": map[string]any{alias: next}}}})
	after, err := merge(pruned, patch)
	if err == nil && bytes.Equal(before, after) {
		changes = nil
	}
	return after, changes, err
}

func refreshClaude(before []byte, doc map[string]any, m model.Model, models []model.Model) ([]byte, []MetadataChange, error) {
	picker, _ := doc["modelPicker"].(map[string]any)
	rows, _ := picker["options"].([]any)
	next := claudePickerRow(m)
	known := map[string]bool{}
	for _, item := range models {
		known[item.ID] = true
	}
	var changes []MetadataChange
	found := false
	defaultModel, _ := doc["model"].(string)
	managedLineup := known[defaultModel]
	for _, value := range rows {
		row, _ := value.(map[string]any)
		id, _ := row["model"].(string)
		if !known[id] {
			managedLineup = false
		}
		if id != m.ID {
			continue
		}
		if found {
			return nil, nil, errors.New("ambiguous Claude picker alias")
		}
		found = true
		for _, k := range []string{"label", "description", "behavesAs"} {
			v, keep := next[k]
			old, exists := row[k]
			if !keep && exists {
				delete(row, k)
				changes = append(changes, MetadataChange{k, previousMetadata(k, old), nil})
			}
			if keep && old != v {
				row[k] = v
				changes = append(changes, MetadataChange{k, previousMetadata(k, old), v})
			}
		}
	}
	if !found {
		return nil, nil, errors.New("model not configured in Claude picker")
	}
	patch := map[string]any{}
	if len(changes) > 0 {
		patch["modelPicker"] = map[string]any{"options": rows}
	}
	// A custom picker/default can have a different budget. Updating one Lilac
	// alias is not authority to change a global override for such a lineup.
	if !managedLineup {
		raw, _ := json.Marshal(patch)
		after, err := merge(before, raw)
		return after, changes, err
	}
	limit, _ := claudeContext(models, defaultModel)
	const field = "CLAUDE_CODE_MAX_CONTEXT_TOKENS"
	env, _ := doc["env"].(map[string]any)
	old, exists := env[field]
	if limit == "" && exists {
		var err error
		before, err = remove(before, "env", field)
		if err != nil {
			return nil, nil, err
		}
		changes = append(changes, MetadataChange{field, previousMetadata(field, old), nil})
	} else if limit != "" && old != limit {
		patch["env"] = map[string]string{field: limit}
		changes = append(changes, MetadataChange{field, previousMetadata(field, old), limit})
	}
	raw, _ := json.Marshal(patch)
	after, err := merge(before, raw)
	return after, changes, err
}

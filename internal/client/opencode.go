// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/samjetski/lilac/internal/model"
)

var configFilename = regexp.MustCompile(`^[a-zA-Z0-9_.-]+\.jsonc?$`)

const anthropicPackage = "@opencode/ai/providers/anthropic-compatible"

func effortVariant(level string) map[string]any {
	return map[string]any{"id": level, "body": map[string]any{"thinking": map[string]string{"type": "adaptive"}, "output_config": map[string]string{"effort": level}}}
}

// Never overwrite user variants when refreshing a generated model entry.
func managedEfforts(value any) bool {
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return false
	}
	for _, item := range items {
		obj, _ := item.(map[string]any)
		level, _ := obj["id"].(string)
		if level != "low" && level != "xhigh" && level != "max" {
			return false
		}
		got, _ := json.Marshal(item)
		want, _ := json.Marshal(effortVariant(level))
		if !bytes.Equal(got, want) {
			return false
		}
	}
	return true
}

func managedModelField(entry map[string]any, field string) bool {
	switch field {
	case "name":
		_, ok := entry[field].(string)
		return ok
	case "limit":
		limits, _ := entry[field].(map[string]any)
		if len(limits) == 0 {
			return false
		}
		for k := range limits {
			if k != "input" && k != "output" && k != "context" {
				return false
			}
		}
		return true
	case "package":
		return entry[field] == anthropicPackage
	case "variants":
		return entry["package"] == anthropicPackage && managedEfforts(entry[field])
	case "capabilities":
		caps, _ := entry[field].(map[string]any)
		if len(caps) == 0 {
			return false
		}
		for k, v := range caps {
			switch k {
			case "tools":
				if _, ok := v.(bool); !ok {
					return false
				}
			case "input":
				input, _ := v.([]any)
				if !(len(input) == 1 || len(input) == 2 && input[1] == "image") || input[0] != "text" {
					return false
				}
			default:
				return false
			}
		}
		return true
	default:
		return false
	}
}

// Remove fields that a recursive JSON merge cannot remove. Refuse to adopt
// custom model settings even when the catalogue no longer serves an entry.
func pruneOpenCodeEntry(b []byte, id string, old, next map[string]any) ([]byte, error) {
	base := []string{"providers", "lilac", "models", id}
	for field := range old {
		if !managedModelField(old, field) {
			return nil, &UserError{"existing lilac model has custom settings; reconcile before setup"}
		}
	}
	if next == nil {
		return remove(b, base...)
	}
	var err error
	for field, value := range old {
		desired, keep := next[field]
		if !keep {
			b, err = remove(b, append(base, field)...)
		} else if current, ok := value.(map[string]any); ok {
			fields, _ := desired.(map[string]any)
			for key := range current {
				if _, keep := fields[key]; !keep {
					b, err = remove(b, append(base, field, key)...)
					if err != nil {
						return nil, err
					}
				}
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

// Report only structural metadata; native config can contain arbitrary secrets.
func OpenCodeSummary(b []byte) (map[string]any, error) {
	obj, err := object(b)
	if err != nil {
		return nil, &UserError{"invalid OpenCode configuration"}
	}
	providers, _ := obj["providers"].(map[string]any)
	provider, present := providers["lilac"].(map[string]any)
	models, _ := provider["models"].(map[string]any)
	return map[string]any{"lilac_provider_present": present, "configured_gateway_models": len(models)}, nil
}

// PlanOpenCode delivers the provider key separately from the JSONC config.
func PlanOpenCode(ctx context.Context, t Transport, obs Observation, opts PlanOptions) (Plan, error) {
	settings := opts.SettingsPath
	if settings == "" {
		root := obs.XDGConfigHome
		if !path.IsAbs(root) {
			root = path.Join(obs.Home, ".config")
		}
		base := path.Join(root, "opencode", "opencode.json")
		_, jsonExists, err := t.Read(ctx, base)
		if err != nil {
			return Plan{}, err
		}
		_, jsoncExists, err := t.Read(ctx, base+"c")
		if err != nil {
			return Plan{}, err
		}
		if jsonExists && jsoncExists {
			return Plan{}, &UserError{"both opencode.json and opencode.jsonc exist; select one with --settings"}
		}
		settings = base + "c"
		if jsonExists {
			settings = base
		}
	}
	name := path.Base(settings)
	if !configFilename.MatchString(name) || name == "auth.json" || name == "cli.json" {
		return Plan{}, &UserError{"choose an OpenCode JSON/JSONC server configuration file"}
	}
	opts.SettingsPath = settings
	p, err := planConfigFiles(ctx, t, obs, opts, settings, []string{"opencode.json", "opencode.jsonc"}, "opencode-settings", patchOpenCode)
	if err != nil {
		return Plan{}, err
	}
	for _, f := range p.Files {
		if f.Kind == "opencode-settings" {
			p.credentialPath = f.Path + ".lilac-key"
		}
	}
	before, exists, err := t.Read(ctx, p.credentialPath)
	if err != nil {
		return Plan{}, err
	}
	slot := FileChange{Path: p.credentialPath, Before: before, ExpectedHash: hash(before, exists),
		After: []byte(CredentialPlaceholder), Changed: true, Mode: 0600, Kind: "opencode-key"}
	p.Files = append([]FileChange{slot}, p.Files...)
	return p, nil
}

func openCodeEntry(m model.Model) map[string]any {
	entry := map[string]any{}
	caps := map[string]any{}
	if m.Tools != nil {
		caps["tools"] = *m.Tools
	}
	if m.Vision != nil {
		input := []string{"text"}
		if *m.Vision {
			input = append(input, "image")
		}
		caps["input"] = input
	}
	if len(caps) > 0 {
		entry["capabilities"] = caps
	}
	if m.AnthropicModel != "" {
		entry["package"] = anthropicPackage
		if len(m.AnthropicEfforts) > 0 {
			var variants []map[string]any
			for _, level := range m.AnthropicEfforts {
				variants = append(variants, effortVariant(level))
			}
			entry["variants"] = variants
		}
	}
	limits := map[string]any{}
	if m.WindowTokens > 0 {
		limits["context"] = m.WindowTokens
	}
	if m.ContextTokens > 0 {
		limits["input"] = m.ContextTokens
	}
	if m.OutputTokens > 0 {
		limits["output"] = m.OutputTokens
	}
	if len(limits) > 0 {
		entry["limit"] = limits
	}
	if m.Label != "" {
		entry["name"] = m.Label
	}
	return entry
}

func patchOpenCode(b []byte, opts PlanOptions, p *Plan) ([]byte, error) {
	obj, err := object(b)
	if err != nil {
		return nil, err
	}
	// Don't silently replace a user-defined provider, including a V1 definition.
	for _, field := range []string{"provider", "providers"} {
		value, exists := obj[field]
		if !exists {
			continue
		}
		providers, ok := value.(map[string]any)
		if !ok {
			return nil, &UserError{"expected an OpenCode provider map"}
		}
		if _, exists := providers["lilac"]; exists && field == "provider" {
			return nil, &UserError{"the OpenCode provider ID lilac is already configured; preview cannot assume ownership"}
		}
	}
	models := map[string]any{}
	for _, m := range opts.Models {
		if !CompatibleChatModel(m, "opencode") {
			continue
		}
		if strings.TrimSpace(m.ID) == "" || strings.ContainsAny(m.ID, "#{}") {
			return nil, &UserError{"gateway model ID is empty or contains an OpenCode variant or substitution delimiter"}
		}
		if _, exists := models[m.ID]; exists {
			return nil, &UserError{"gateway catalogue has duplicate public model IDs"}
		}
		models[m.ID] = openCodeEntry(m)
		p.Models = append(p.Models, m)
	}
	if len(models) == 0 {
		return nil, &UserError{"gateway has no OpenCode-compatible chat models"}
	}
	sort.Slice(p.Models, func(i, j int) bool { return p.Models[i].ID < p.Models[j].ID })
	endpoint := strings.TrimRight(opts.GatewayURL, "/")
	if !strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/v1"
	}
	credential := "{file:./" + path.Base(opts.SettingsPath) + ".lilac-key}"
	if opts.KeyPlaceholder == ProxySentinel {
		credential = ProxySentinel
	}
	provider := map[string]any{
		"name": "Lilac (LiteLLM)", "package": "@opencode/ai/providers/openai-compatible",
		"settings": map[string]string{"baseURL": endpoint, "apiKey": credential}, "models": models,
	}
	providers, _ := obj["providers"].(map[string]any)
	if existing, present := providers["lilac"]; present {
		current, ok := existing.(map[string]any)
		if !ok {
			return nil, &UserError{"expected an object for the existing lilac provider"}
		}
		currentModels, modelsOK := current["models"].(map[string]any)
		// Accept catalogue drift only inside the previously generated provider.
		// Never adopt a different endpoint, runtime or credential reference.
		current["models"] = models
		switch current["name"] {
		case "LiteLLM", "Lilac": // Display names generated by earlier releases.
			current["name"] = provider["name"]
		}
		before, _ := json.Marshal(current)
		after, _ := json.Marshal(provider)
		if !modelsOK || !bytes.Equal(before, after) {
			return nil, &UserError{"the OpenCode provider ID lilac is already configured differently; cannot assume ownership"}
		}
		for id, old := range currentModels {
			entry, ok := old.(map[string]any)
			if !ok {
				return nil, &UserError{"invalid model in existing lilac provider"}
			}
			next, _ := models[id].(map[string]any)
			b, err = pruneOpenCodeEntry(b, id, entry, next)
			if err != nil {
				return nil, err
			}
		}
	}
	patch := map[string]any{"providers": map[string]any{"lilac": provider}}
	if _, exists := obj["$schema"]; !exists {
		patch["$schema"] = "https://opencode.ai/config.json"
	}
	selected := opts.Model
	if value, present := obj["model"]; present && value != nil {
		if _, ok := value.(string); !ok {
			return nil, &UserError{"expected OpenCode model to be a string"}
		}
	}
	if current, ok := obj["model"].(string); selected == "" && ok && strings.HasPrefix(current, "lilac/") {
		selected = strings.TrimPrefix(current, "lilac/")
	}
	if selected == "" && obj["model"] == nil {
		p.DefaultedModel = true
		selected = p.Models[0].ID
	}
	if selected != "" {
		if _, ok := models[selected]; !ok {
			return nil, &UserError{"selected model is absent from the OpenCode-compatible gateway catalogue"}
		}
		p.SelectedModel = "lilac/" + selected
		patch["model"] = p.SelectedModel
	} else {
		p.Warnings = append(p.Warnings, "Existing OpenCode default model preserved; use --model to select a gateway model.")
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	p.ManagedPatch = patch
	return merge(b, body)
}

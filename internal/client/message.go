// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/samjetski/lilac/internal/targetio"
)

// ValidateSources exercises the same destination mapping and merge rules as
// setup, against an empty tree without contacting a client or applying files.
func ValidateSources(ctx context.Context, agent string, roots []string) error {
	if len(roots) == 0 {
		return nil
	}
	settings := "~/.claude/settings.json"
	names := []string{"settings.json"}
	if agent == "opencode" {
		settings = "~/.config/opencode/opencode.json"
		names = []string{"opencode.json", "opencode.jsonc"}
	}
	_, err := planConfigFiles(ctx, emptyConfig{}, Observation{Home: "/home/agent"}, PlanOptions{Sources: roots}, settings, names, agent+"-settings", func(b []byte, _ PlanOptions, _ *Plan) ([]byte, error) { return b, nil })
	return err
}

// MessageRoute reads only the native slots that Lilac owns. A custom provider,
// credential helper or unrelated default must not silently become a paid route.
func MessageRoute(settings []byte, agent, filename, origin, model string) (selected, token string, options targetio.MessageOptions, err error) {
	doc, err := object(settings)
	if err != nil {
		return "", "", options, errors.New("invalid native settings")
	}
	return nativeRoute(doc, agent, "{file:./"+path.Base(filename)+".lilac-key}", origin, model)
}

func nativeRoute(doc map[string]any, agent, keyRef, origin, model string) (selected, token string, options targetio.MessageOptions, err error) {
	defaultModel, _ := doc["model"].(string)
	conflict := errors.New("native route differs from the recorded Lilac gateway")
	if agent == "claude" {
		env, _ := doc["env"].(map[string]any)
		if env["ANTHROPIC_BASE_URL"] != origin || env["ANTHROPIC_API_KEY"] != nil || env["ANTHROPIC_CUSTOM_HEADERS"] != nil || doc["apiKeyHelper"] != nil {
			return "", "", options, conflict
		}
		token, _ = env["ANTHROPIC_AUTH_TOKEN"].(string)
		if model == "" {
			model = defaultModel
		}
		picker, _ := doc["modelPicker"].(map[string]any)
		rows, _ := picker["options"].([]any)
		for _, value := range rows {
			row, _ := value.(map[string]any)
			if row["model"] == model {
				options.BehavesAs, _ = row["behavesAs"].(string)
				break
			}
		}
	} else {
		providers, _ := doc["providers"].(map[string]any)
		p, _ := providers["lilac"].(map[string]any)
		s, _ := p["settings"].(map[string]any)
		base := strings.TrimRight(origin, "/")
		if !strings.HasSuffix(base, "/v1") {
			base += "/v1"
		}
		if len(p) != 4 || p["package"] != "@opencode/ai/providers/openai-compatible" || s["baseURL"] != base || s["apiKey"] != keyRef || len(s) != 2 {
			return "", "", options, conflict
		}
		if model == "" {
			if strings.HasPrefix(defaultModel, "lilac/") {
				model = strings.TrimPrefix(defaultModel, "lilac/")
			}
		}
		models, _ := p["models"].(map[string]any)
		if _, ok := models[model]; model != "" && !ok {
			return "", "", options, errors.New("model not configured on the native provider")
		}
		if model != "" {
			entry, ok := models[model].(map[string]any)
			if !ok {
				return "", "", options, conflict
			}
			options.Anthropic = entry["package"] == anthropicPackage
			for field := range entry {
				if !managedModelField(entry, field) {
					return "", "", options, conflict
				}
			}
		}
	}
	return model, token, options, nil
}

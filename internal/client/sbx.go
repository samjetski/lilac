// SPDX-License-Identifier: GPL-3.0-or-later

package client

import (
	"context"
	"errors"
)

const ProxySentinel = "proxy-managed"

// A kit captures overlays before a guest exists. Only the install hook may
// observe and merge with the eventual guest's files.
type emptyConfig struct{}

func (emptyConfig) Read(context.Context, string) ([]byte, bool, error) { return nil, false, nil }

func PlanSandbox(ctx context.Context, name string, opts PlanOptions) (Plan, error) {
	obs := Observation{Home: "/home/agent"}
	opts.KeyPlaceholder = ProxySentinel
	if name == "claude" {
		return planConfigFiles(ctx, emptyConfig{}, obs, opts, "~/.claude/settings.json", []string{"settings.json"}, "claude-settings", patchClaude)
	}
	if name != "opencode" {
		return Plan{}, errors.New("unsupported sandbox client")
	}
	opts.SettingsPath = "~/.config/opencode/opencode.json"
	return planConfigFiles(ctx, emptyConfig{}, obs, opts, opts.SettingsPath, []string{"opencode.json", "opencode.jsonc"}, "opencode-settings", patchOpenCode)
}

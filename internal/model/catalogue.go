// SPDX-License-Identifier: GPL-3.0-or-later

// Package model contains the control-plane values shared by adapters.
package model

// Model is a public gateway model group, not an individual deployment.
type Model struct {
	ID            string `json:"id"`
	Label         string `json:"label,omitempty"`
	Description   string `json:"description,omitempty"`
	Mode          string `json:"mode,omitempty"`
	ContextTokens int64  `json:"context_tokens,omitempty"`
	// An explicitly reported total window, distinct from the legacy input limit above.
	WindowTokens    int64  `json:"window_tokens,omitempty"`
	UpstreamModel   string `json:"upstream_model,omitempty"`
	UpstreamVersion string `json:"upstream_version,omitempty"`
	OutputTokens    int64  `json:"output_tokens,omitempty"`
	// Set only for an explicitly Anthropic-routed, unanimous deployment model.
	AnthropicModel   string   `json:"anthropic_model,omitempty"`
	AnthropicEfforts []string `json:"anthropic_adaptive_efforts,omitempty"`
	Tools            *bool    `json:"supports_tools,omitempty"`
	Vision           *bool    `json:"supports_vision,omitempty"`
	// Nil means unrestricted; a non-nil empty list means no compatible client.
	SupportedClients []string `json:"supported_clients"`
}

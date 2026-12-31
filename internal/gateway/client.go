// SPDX-License-Identifier: GPL-3.0-or-later

// Package gateway manages a native LiteLLM gateway and its administrative API.
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/samjetski/lilac/internal/model"
)

type Client struct {
	HTTP     *http.Client
	base     string
	adminKey string
}

var anthropicDeployment = regexp.MustCompile(`^anthropic/claude-(?:(?:opus|sonnet|haiku|fable)-[0-9]+(?:-[0-9]+)*|[0-9]+(?:-[0-9]+)*-(?:opus|sonnet|haiku))(?:-[0-9]{8})?$`)

type Catalogue struct {
	Models          []model.Model `json:"models"`
	Warnings        []string      `json:"warnings"`
	MissingMetadata []string      `json:"-"`
}

// Claude's context override is client-wide; incomplete metadata on another
// served route can change the proposed value for the selected binding.
func (c Catalogue) CanRefresh(agent, alias string) bool {
	return !slices.Contains(c.MissingMetadata, alias) && (agent != "claude" || len(c.MissingMetadata) == 0)
}

type Key struct {
	Value string `json:"-"`
	ID    string `json:"id"`
}

// HTTPError identifies a gateway HTTP failure without retaining a response body,
// URL, credentials, or transport diagnostics. Use errors.As to inspect Status.
type HTTPError struct {
	Status int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("gateway request failed (HTTP %d)", e.Status)
}

func NewClient(baseURL, adminKey string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid gateway URL: require HTTP(S) without credentials, query or fragment")
	}
	return &Client{HTTP: &http.Client{Timeout: 15 * time.Second}, base: strings.TrimRight(u.String(), "/"), adminKey: adminKey}, nil
}

// request deliberately never returns response bodies, URLs, or transport errors.
func (c *Client) request(ctx context.Context, method, path, key string, body, result any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(data))
	if err != nil {
		return 0, errors.New("create gateway request failed")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	h := c.HTTP
	if h == nil {
		h = &http.Client{Timeout: 15 * time.Second}
	}
	// Do not forward credentials to redirect destinations, including same-host redirects.
	copyHTTP := *h
	copyHTTP.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := copyHTTP.Do(req)
	if err != nil {
		return 0, errors.New("gateway request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, &HTTPError{Status: resp.StatusCode}
	}
	if result != nil {
		b, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024+1))
		if err != nil || len(b) > 4*1024*1024 || json.Unmarshal(b, result) != nil {
			return resp.StatusCode, errors.New("invalid gateway response")
		}
	}
	return resp.StatusCode, nil
}

func (c *Client) GenerateKey(ctx context.Context, alias string) (Key, error) {
	var result struct {
		Key string `json:"key"`
		ID  string `json:"token_id"`
	}
	_, err := c.request(ctx, "POST", "/key/generate", c.adminKey, map[string]any{"key_alias": alias, "metadata": map[string]string{"managed_by": "lilac", "binding": alias}}, &result)
	if err != nil {
		return Key{}, err
	}
	if result.Key == "" {
		return Key{}, errors.New("gateway returned no virtual key")
	}
	if strings.IndexFunc(result.Key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return Key{}, errors.New("gateway returned a malformed virtual key")
	}
	return Key{Value: result.Key, ID: result.ID}, nil
}

func (c *Client) CheckKey(ctx context.Context, key string) error {
	_, err := c.request(ctx, "GET", "/v1/models", key, nil, nil)
	return err
}

func (c *Client) DeleteKey(ctx context.Context, key string) error {
	_, err := c.request(ctx, "POST", "/key/delete", c.adminKey, map[string]any{"keys": []string{key}}, nil)
	return err
}

// DeleteKeyAlias revokes keys matching an exact alias. Use only the exact
// lilac-generated alias persisted before minting; the caller owns namespace and
// ownership checks. LiteLLM can delete multiple keys sharing that alias.
func (c *Client) DeleteKeyAlias(ctx context.Context, alias string) error {
	if strings.TrimSpace(alias) == "" || strings.IndexFunc(alias, unicode.IsControl) >= 0 {
		return errors.New("invalid gateway key alias")
	}
	_, err := c.request(ctx, "POST", "/key/delete", c.adminKey, map[string]any{"key_aliases": []string{alias}}, nil)
	var missing *HTTPError
	if errors.As(err, &missing) && missing.Status == http.StatusNotFound {
		// A generation may have been interrupted before the server created a key.
		// Do not infer absence from a generic 404 (a proxy may hide the endpoint).
		var listed struct {
			Keys  *[]json.RawMessage `json:"keys"`
			Total *int               `json:"total_count"`
		}
		query := url.Values{"search": {alias}, "return_full_object": {"true"}, "size": {"1"}}
		if _, e := c.request(ctx, "GET", "/key/list?"+query.Encode(), c.adminKey, nil, &listed); e == nil && listed.Keys != nil && listed.Total != nil && *listed.Total == 0 && len(*listed.Keys) == 0 {
			return nil
		}
	}
	return err
}

func (c *Client) Catalogue(ctx context.Context) (Catalogue, error) {
	return c.catalogue(ctx, false)
}

// DiagnosticCatalogue preserves served-model evidence when optional metadata
// cannot be read. Setup still uses the strict Catalogue contract.
func (c *Client) DiagnosticCatalogue(ctx context.Context) (Catalogue, error) {
	return c.catalogue(ctx, true)
}

type deploymentInfo struct {
	Upstream    string          `json:"lilac_upstream_model"`
	Version     string          `json:"lilac_upstream_version"`
	Window      int64           `json:"lilac_context_window"`
	Tools       *bool           `json:"supports_function_calling"`
	Vision      *bool           `json:"supports_vision"`
	Provider    string          `json:"litellm_provider"`
	Adaptive    bool            `json:"supports_adaptive_thinking"`
	Low         bool            `json:"supports_low_reasoning_effort"`
	XHigh       bool            `json:"supports_xhigh_reasoning_effort"`
	Max         bool            `json:"supports_max_reasoning_effort"`
	Context     int64           `json:"max_input_tokens"`
	Output      int64           `json:"max_output_tokens"`
	Clients     json.RawMessage `json:"supported_clients"`
	Mode        string          `json:"mode"`
	Label       string          `json:"display_name"`
	Description string          `json:"description"`
}

func (c *Client) catalogue(ctx context.Context, diagnostic bool) (Catalogue, error) {
	out := Catalogue{Models: []model.Model{}, Warnings: []string{}}
	var served struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if _, err := c.request(ctx, "GET", "/v1/models", c.adminKey, nil, &served); err != nil {
		return out, err
	}
	if diagnostic && served.Data == nil {
		return out, errors.New("invalid gateway model list")
	}
	// Inspect only the deployment model, never return raw litellm_params.
	var info struct {
		Data []struct {
			Name   string `json:"model_name"`
			Params struct {
				Model string `json:"model"`
			} `json:"litellm_params"`
			Info *deploymentInfo `json:"model_info"`
		} `json:"data"`
	}
	status, err := c.request(ctx, "GET", "/model/info", c.adminKey, nil, &info)
	if err != nil {
		if status != http.StatusNotFound && !diagnostic {
			return out, err
		}
		out.Warnings = append(out.Warnings, "Gateway model metadata is unavailable")
		info.Data = nil
	}
	groups := map[string]model.Model{}
	for _, d := range info.Data {
		if d.Info == nil {
			out.MissingMetadata = append(out.MissingMetadata, d.Name)
			d.Info = &deploymentInfo{}
		}
		anthropic := ""
		var efforts []string
		if (d.Info.Provider == "" || d.Info.Provider == "anthropic") && anthropicDeployment.MatchString(d.Params.Model) {
			anthropic = strings.TrimPrefix(d.Params.Model, "anthropic/")
			if d.Info.Adaptive {
				for _, level := range []struct {
					id        string
					supported bool
				}{{"low", d.Info.Low}, {"xhigh", d.Info.XHigh}, {"max", d.Info.Max}} {
					if level.supported {
						efforts = append(efforts, level.id)
					}
				}
			}
		}
		clients, valid := supported(d.Info.Clients)
		if !valid {
			out.Warnings = append(out.Warnings, "Invalid supported_clients metadata; affected model group is restricted to no clients")
		}
		m, exists := groups[d.Name]
		if !exists {
			// Only offer effort controls explicitly identified by the gateway.
			m = model.Model{ID: d.Name, AnthropicModel: anthropic, OutputTokens: max(0, d.Info.Output), ContextTokens: d.Info.Context, SupportedClients: clients, Mode: d.Info.Mode, Label: d.Info.Label, Description: d.Info.Description}
			m.AnthropicEfforts = efforts
			m.Tools, m.Vision = d.Info.Tools, d.Info.Vision
			m.WindowTokens = max(0, d.Info.Window)
			if safeModelText(d.Info.Upstream) {
				m.UpstreamModel = d.Info.Upstream
				if safeModelText(d.Info.Version) {
					m.UpstreamVersion = d.Info.Version
				}
			}
		} else {
			m.WindowTokens = max(0, min(m.WindowTokens, d.Info.Window))
			if m.UpstreamModel != d.Info.Upstream {
				m.UpstreamModel = ""
			}
			if m.UpstreamModel == "" || m.UpstreamVersion != d.Info.Version {
				m.UpstreamVersion = ""
			}
			m.Tools = groupSupport(m.Tools, d.Info.Tools)
			m.Vision = groupSupport(m.Vision, d.Info.Vision)
			m.AnthropicEfforts = slices.DeleteFunc(m.AnthropicEfforts, func(level string) bool { return !slices.Contains(efforts, level) })
			if m.AnthropicModel != anthropic {
				m.AnthropicModel = ""
				m.AnthropicEfforts = nil
			}
			m.OutputTokens = max(0, min(m.OutputTokens, d.Info.Output))
			if d.Info.Context <= 0 || m.ContextTokens <= 0 {
				m.ContextTokens = 0
			} else if d.Info.Context < m.ContextTokens {
				m.ContextTokens = d.Info.Context
			}
			m.SupportedClients = intersection(m.SupportedClients, clients)
			if m.Mode != d.Info.Mode {
				// A mixed/unknown mode must not become an unrestricted chat route.
				m.Mode = ""
				m.SupportedClients = []string{}
				out.Warnings = append(out.Warnings, "Conflicting deployment modes; affected model group is restricted to no clients")
			}
			if m.Label != d.Info.Label {
				m.Label = ""
			}
			if m.Description != d.Info.Description {
				m.Description = ""
			}
		}
		if m.ContextTokens < 0 {
			m.ContextTokens = 0
		}
		groups[d.Name] = m
	}
	seen := map[string]bool{}
	for _, d := range served.Data {
		if d.ID == "" || seen[d.ID] {
			continue
		}
		seen[d.ID] = true
		m, ok := groups[d.ID]
		if !ok {
			m = model.Model{ID: d.ID}
			out.MissingMetadata = append(out.MissingMetadata, d.ID)
		}
		out.Models = append(out.Models, m)
	}
	return out, nil
}

// A known non-supporting deployment rules out a group-wide feature; an
// unknown deployment prevents a positive claim.
func groupSupport(a, b *bool) *bool {
	if a != nil && !*a {
		return a
	}
	if b != nil && !*b {
		return b
	}
	if a == nil || b == nil {
		return nil
	}
	return a
}

func supported(raw json.RawMessage) ([]string, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var values []string
	var scalar string
	if json.Unmarshal(raw, &scalar) == nil && string(raw) != "null" {
		values = []string{scalar}
	} else if json.Unmarshal(raw, &values) != nil || values == nil {
		return []string{}, false
	}
	out := []string{}
	for _, v := range values {
		if v == "" || strings.IndexFunc(v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return []string{}, false
		}
		if !contains(out, v) {
			out = append(out, v)
		}
	}
	return out, true
}
func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
func intersection(a, b []string) []string {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	out := []string{}
	for _, v := range a {
		if contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}

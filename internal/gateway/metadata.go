// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samjetski/lilac/internal/edit"
	yaml "go.yaml.in/yaml/v4"
)

type MetadataOptions struct {
	Alias, Source, Group, Subscription string
	Replace                            bool
}
type NativeField struct {
	Field  string `json:"field"`
	Action string `json:"action"`
	Before any    `json:"before"`
	Value  any    `json:"upstream_value"`
}
type NativeMetadata struct {
	Alias         string        `json:"alias"`
	Upstream      string        `json:"upstream"`
	Source        string        `json:"source"`
	Observed      time.Time     `json:"observed_at"`
	Fields        []NativeField `json:"fields"`
	before, after []byte
}

type nativeRoute struct {
	Alias  string `yaml:"model_name"`
	Params struct {
		Model    string `yaml:"model"`
		Base     string `yaml:"api_base"`
		BaseURL  string `yaml:"base_url"`
		Provider string `yaml:"custom_llm_provider"`
	} `yaml:"litellm_params"`
	Info map[string]any `yaml:"model_info"`
}

func routeForMetadata(data []byte, alias string) (int, nativeRoute, error) {
	var config struct {
		Routes []nativeRoute `yaml:"model_list"`
	}
	if ValidateNative(data) != nil || yaml.Unmarshal(data, &config) != nil {
		return 0, nativeRoute{}, errors.New("cannot read native model routes")
	}
	index := -1
	for i, r := range config.Routes {
		if r.Alias == alias {
			if index >= 0 {
				return 0, nativeRoute{}, errors.New("refresh requires one native deployment for this alias")
			}
			index = i
		}
	}
	if index < 0 {
		return 0, nativeRoute{}, errors.New("alias not in native model_list")
	}
	return index, config.Routes[index], nil
}

func planFields(p *NativeMetadata, index int, existing map[string]any, values map[string]any, replace bool) error {
	p.after = p.before
	if len(values) == 0 {
		return errors.New("upstream reported no supported metadata for this deployment")
	}
	path := []string{"model_list", strconv.Itoa(index), "model_info"}
	for _, field := range slices.Sorted(maps.Keys(values)) {
		value := values[field]
		action := "add"
		var prior any
		if current, present := existing[field]; present {
			switch current.(type) {
			case bool, int, int64:
				prior = current
			default:
				prior = "<set>"
			}
			// YAML decodes small integers as int; JSON normalizes native integer widths.
			before, err := json.Marshal(current)
			after, _ := json.Marshal(value)
			switch {
			case err == nil && bytes.Equal(before, after):
				action = "unchanged"
			case !replace:
				action = "preserve"
			default:
				action = "replace"
			}
		}
		p.Fields = append(p.Fields, NativeField{field, action, prior, value})
		if action == "preserve" || action == "unchanged" {
			continue
		}
		if existing == nil {
			r, err := edit.SetYAML(p.after, path, []byte("{}"))
			if err != nil {
				return errors.New("cannot safely add native model_info")
			}
			p.after = r.Bytes
			existing = map[string]any{}
		}
		payload, _ := json.Marshal(value)
		r, err := edit.SetYAML(p.after, append(path, field), payload)
		if err != nil {
			return errors.New("cannot safely edit native model_info field")
		}
		p.after = r.Bytes
	}
	return nil
}

func PlanNativeMetadata(ctx context.Context, dir string, o MetadataOptions) (NativeMetadata, error) {
	p := NativeMetadata{Alias: o.Alias, Source: o.Source}
	data, err := readSafe(filepath.Join(dir, "litellm-config.yaml"))
	if err != nil {
		return p, errors.New("native gateway configuration unavailable")
	}
	index, route, err := routeForMetadata(data, o.Alias)
	if err != nil {
		return p, err
	}
	provider, id, ok := strings.Cut(route.Params.Model, "/")
	if !ok || !safeModelText(id) || strings.HasPrefix(id, "os.environ/") || route.Params.Provider != "" || route.Params.BaseURL != "" {
		return p, errors.New("refresh requires an explicit native provider/model and unambiguous API base")
	}
	env, err := environment(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, errors.New("cannot read gateway environment")
	}
	get := func(name string) string {
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return env[name]
	}
	base := route.Params.Base
	if name, ref := strings.CutPrefix(base, "os.environ/"); ref {
		base = get(name)
		if base == "" {
			return p, errors.New("route API base environment reference is unset")
		}
	}
	values := map[string]any{}
	switch o.Source {
	case "anthropic":
		if base == "" {
			base = get("ANTHROPIC_API_BASE")
		}
		if provider != "anthropic" || base != "" && strings.TrimRight(base, "/") != "https://api.anthropic.com" {
			return p, errors.New("route does not identify the official Anthropic API")
		}
		list, err := ListAnthropicModels(ctx, dir)
		if err != nil {
			return p, err
		}
		for _, m := range list {
			if m.ID == id {
				values = anthropicMetadata(m)
				break
			}
		}
	case "foundry":
		if provider != "azure" && provider != "azure_ai" {
			return p, errors.New("expected an Azure deployment route")
		}
		u, e := url.Parse(base)
		if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" {
			return p, errors.New("expected a Foundry HTTPS API base")
		}
		account, domain, _ := strings.Cut(strings.ToLower(u.Hostname()), ".")
		if !slices.Contains([]string{"openai.azure.com", "services.ai.azure.com", "cognitiveservices.azure.com"}, domain) {
			return p, errors.New("cannot identify Foundry account from the API base")
		}
		list, err := ListFoundryModels(ctx, o.Group, account, o.Subscription)
		if err != nil {
			return p, err
		}
		for _, m := range list {
			if m.ID == id {
				if !strings.EqualFold(m.State, "Succeeded") {
					return p, errors.New("Foundry deployment is not confirmed provisioned")
				}
				// ARM's deployment name is the route. These informational
				// fields must not replace litellm_params.model or pricing IDs.
				if m.Model != "" {
					values["lilac_upstream_model"] = m.Model
				}
				if m.Version != "" {
					values["lilac_upstream_version"] = m.Version
				}
				if m.Chat != nil && *m.Chat {
					values["mode"] = "chat"
				}
				break
			}
		}
	case "omlx":
		if provider != "hosted_vllm" && provider != "openai" {
			return p, errors.New("expected an OpenAI-compatible oMLX route")
		}
		if base == "" || omlxRoot(base) != omlxRoot(get("OMLX_LOCAL_API_BASE")) {
			return p, errors.New("route API base must match OMLX_LOCAL_API_BASE")
		}
		list, err := ListOMLXModels(ctx, dir, base)
		if err != nil {
			return p, err
		}
		for _, m := range list {
			if m.ID == id && m.Context > 0 {
				values["lilac_context_window"] = m.Context
				break
			}
		}
	default:
		return p, errors.New("select --source anthropic, foundry or omlx")
	}
	p.before, p.Upstream, p.Observed = data, id, time.Now().UTC()
	if err = planFields(&p, index, route.Info, values, o.Replace); err != nil {
		return NativeMetadata{}, err
	}
	return p, nil
}

func anthropicMetadata(m AnthropicModel) map[string]any {
	values := map[string]any{"mode": "chat"}
	if m.Input > 0 {
		values["max_input_tokens"] = m.Input
	}
	if m.Output > 0 {
		values["max_output_tokens"] = m.Output
	}
	if m.Capabilities == nil {
		return values
	}
	add := func(field string, s *anthropicSupport) {
		if s != nil && s.Supported != nil {
			values[field] = *s.Supported
		}
	}
	add("supports_vision", m.Capabilities.Image)
	if t := m.Capabilities.Thinking; t != nil {
		if t.Supported != nil {
			values["supports_reasoning"] = *t.Supported
		}
		if t.Types != nil {
			add("supports_adaptive_thinking", t.Types.Adaptive)
		}
	}
	if e := m.Capabilities.Effort; e != nil && e.Supported {
		add("supports_low_reasoning_effort", e.Low)
		add("supports_xhigh_reasoning_effort", e.XHigh)
		add("supports_max_reasoning_effort", e.Max)
	}
	return values
}

// Commit performs the pre-image check while the caller holds the shared
// setup lock. A preview or semantic no-op must not replace the file.
func (p NativeMetadata) Commit(dir string) error {
	if p.before == nil || p.after == nil {
		return errors.New("missing native metadata plan")
	}
	target := filepath.Join(dir, "litellm-config.yaml")
	current, err := readSafe(target)
	if err != nil || !bytes.Equal(current, p.before) {
		return errors.New("native configuration changed; preview again")
	}
	if bytes.Equal(current, p.after) {
		return nil
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm()&0200 == 0 {
		return errors.New("native configuration is not writable")
	}
	return replaceFile(target, p.after, info.Mode().Perm(), p.before)
}

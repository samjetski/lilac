// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"
)

// DiscoveredModel identifies an upstream entry, never a Lilac public alias.
// Foundry versions belong to the model, not the deployment or Azure API.
type DiscoveredModel struct {
	ID      string `json:"id"`
	Model   string `json:"model,omitempty"`
	Version string `json:"version,omitempty"`
	Format  string `json:"format,omitempty"`
	State   string `json:"provisioning_state,omitempty"`
	Chat    *bool  `json:"chat_completion,omitempty"`
	Type    string `json:"model_type,omitempty"`
	Context int64  `json:"context_window,omitempty"`
}

func safeModelText(s string) bool {
	return strings.TrimSpace(s) != "" && len(s) <= 1024 && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validateDiscovered(rows []DiscoveredModel) error {
	seen := map[string]bool{}
	for _, m := range rows {
		if !safeModelText(m.ID) || seen[m.ID] || m.Context < 0 {
			return errors.New("invalid upstream model metadata")
		}
		for _, v := range []string{m.Model, m.Version, m.Format, m.State, m.Type} {
			if v != "" && !safeModelText(v) {
				return errors.New("invalid upstream model metadata")
			}
		}
		seen[m.ID] = true
	}
	slices.SortFunc(rows, func(a, b DiscoveredModel) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

// Foundry deployment enumeration is an ARM operation. It uses the operator's
// existing az session; a data-plane key or regional catalogue is insufficient.
func ListFoundryModels(ctx context.Context, group, account, subscription string) ([]DiscoveredModel, error) {
	for _, s := range []string{group, account} {
		if !safeModelText(s) || strings.HasPrefix(s, "-") {
			return nil, errors.New("valid --resource-group and --account are required")
		}
	}
	args := []string{"cognitiveservices", "account", "deployment", "list", "--resource-group", group, "--name", account}
	if subscription != "" {
		if !safeModelText(subscription) || strings.HasPrefix(subscription, "-") {
			return nil, errors.New("invalid Azure subscription")
		}
		args = append(args, "--subscription", subscription)
	}
	args = append(args, "--only-show-errors", "--output", "json", "--query", "[].{id:name,model:properties.model.name,version:properties.model.version,format:properties.model.format,provisioning_state:properties.provisioningState,chat:properties.capabilities.chatCompletion}")
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "az", args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, errors.New("cannot run Azure CLI; install az and sign in")
	}
	// An Azure CLI child can inherit stdout. Bound the read even if that
	// child outlives the timed-out parent.
	stopClose := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stopClose()
	const limit = 4 << 20
	raw, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	if readErr != nil || len(raw) > limit {
		cancel()
	}
	if err = cmd.Wait(); err != nil || readErr != nil || len(raw) > limit {
		return nil, errors.New("Azure deployment lookup failed; check az login, subscription and account access")
	}
	var items []struct {
		DiscoveredModel
		ChatFlag json.RawMessage `json:"chat"`
	}
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return nil, errors.New("invalid Azure deployment list")
	}
	rows := make([]DiscoveredModel, 0, len(items))
	for _, item := range items {
		switch strings.ToLower(string(item.ChatFlag)) {
		case "true", `"true"`:
			v := true
			item.DiscoveredModel.Chat = &v
		case "false", `"false"`:
			v := false
			item.DiscoveredModel.Chat = &v
		}
		rows = append(rows, item.DiscoveredModel)
	}
	if err := validateDiscovered(rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func ListOMLXModels(ctx context.Context, dir, base string) ([]DiscoveredModel, error) {
	env, err := environment(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot read gateway environment file")
	}
	get := func(name string) string {
		if value, ok := os.LookupEnv(name); ok {
			return value
		}
		return env[name]
	}
	configured, key := get("OMLX_LOCAL_API_BASE"), get("OMLX_LOCAL_API_KEY")
	if base == "" {
		base = configured
	} else if key != "" && configured != "" && omlxRoot(base) != omlxRoot(configured) {
		return nil, errors.New("oMLX bearer key is configured for another API base; select the matching endpoint and key")
	}
	if base == "" {
		return nil, errors.New("provide --base-url or OMLX_LOCAL_API_BASE")
	}
	base = omlxRoot(base) + "/v1"
	c, err := NewClient(base, "")
	if err != nil {
		return nil, errors.New("invalid oMLX base URL")
	}
	var page struct {
		Data []struct {
			ID     string `json:"id"`
			Type   string `json:"model_type"`
			Window int64  `json:"max_model_len"`
		} `json:"data"`
	}
	status, err := c.request(ctx, http.MethodGet, "/models", key, nil, &page)
	if err != nil {
		if status >= 300 {
			return nil, fmt.Errorf("oMLX model lookup failed (HTTP %d)", status)
		}
		return nil, errors.New("oMLX model lookup failed")
	}
	if page.Data == nil {
		return nil, errors.New("invalid oMLX model list")
	}
	rows := make([]DiscoveredModel, 0, len(page.Data))
	for _, m := range page.Data {
		rows = append(rows, DiscoveredModel{ID: m.ID, Type: m.Type, Context: m.Window})
	}
	if err := validateDiscovered(rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func omlxRoot(base string) string { return strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1") }

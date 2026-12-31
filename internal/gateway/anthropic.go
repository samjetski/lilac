// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"time"
)

var anthropicID = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.-]{0,126}$`)

// AnthropicModel describes availability at the upstream, not a served Lilac alias.
type AnthropicModel struct {
	ID           string `json:"id"`
	DisplayName  string `json:"display_name"`
	Input        int64  `json:"max_input_tokens,omitempty"`
	Output       int64  `json:"max_tokens,omitempty"`
	Lifecycle    string `json:"lifecycle,omitempty"`
	Capabilities *struct {
		Image    *anthropicSupport `json:"image_input,omitempty"`
		Thinking *struct {
			Supported *bool `json:"supported,omitempty"`
			Types     *struct {
				Adaptive *anthropicSupport `json:"adaptive,omitempty"`
			} `json:"types,omitempty"`
		} `json:"thinking,omitempty"`
		Effort *struct {
			Supported bool              `json:"supported"`
			Low       *anthropicSupport `json:"low,omitempty"`
			Medium    *anthropicSupport `json:"medium,omitempty"`
			High      *anthropicSupport `json:"high,omitempty"`
			XHigh     *anthropicSupport `json:"xhigh,omitempty"`
			Max       *anthropicSupport `json:"max,omitempty"`
		} `json:"effort,omitempty"`
	} `json:"capabilities,omitempty"`
}
type anthropicSupport struct {
	Supported *bool `json:"supported,omitempty"`
}

func ListAnthropicModels(ctx context.Context, dir string) ([]AnthropicModel, error) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		env, err := environment(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("cannot read gateway environment file")
		}
		key = env["ANTHROPIC_API_KEY"]
	}
	if key == "" {
		return nil, errors.New("set ANTHROPIC_API_KEY in the gateway .env or invoking environment")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return anthropicModels(ctx, &client, "https://api.anthropic.com/v1/models", key)
}

func anthropicModels(ctx context.Context, client *http.Client, endpoint, key string) ([]AnthropicModel, error) {
	models := []AnthropicModel{}
	seen := map[string]bool{}
	cursor := ""
	for {
		q := url.Values{"limit": {"1000"}}
		if cursor != "" {
			q.Set("after_id", cursor)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
		if err != nil {
			return nil, errors.New("cannot construct Anthropic catalogue request")
		}
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
		res, err := client.Do(req)
		if err != nil {
			return nil, errors.New("Anthropic catalogue unavailable")
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			return nil, fmt.Errorf("Anthropic catalogue returned HTTP %d", res.StatusCode)
		}
		const limit = 8 << 20
		raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
		res.Body.Close()
		var page struct {
			Data []AnthropicModel `json:"data"`
			More *bool            `json:"has_more"`
			Last string           `json:"last_id"`
		}
		if err != nil || len(raw) > limit || json.Unmarshal(raw, &page) != nil || page.Data == nil || page.More == nil {
			return nil, errors.New("invalid Anthropic catalogue response")
		}
		for _, m := range page.Data {
			if m.ID == "" || seen[m.ID] || len(models) >= 10000 {
				return nil, errors.New("invalid or oversized Anthropic catalogue")
			}
			seen[m.ID] = true
			models = append(models, m)
		}
		if !*page.More {
			return models, nil
		}
		if len(page.Data) == 0 || page.Last != page.Data[len(page.Data)-1].ID {
			return nil, errors.New("invalid Anthropic catalogue cursor")
		}
		cursor = page.Last
	}
}

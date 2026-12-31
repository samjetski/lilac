// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnthropicDiscovery(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.Header.Get("x-api-key") != "private" || r.Header.Get("anthropic-version") != "2023-06-01" {
				t.Error("invalid upstream request")
			}
			if r.URL.Query().Get("after_id") == "" || invalid {
				fmt.Fprint(w, `{"data":[{"id":"first","max_input_tokens":100,"max_tokens":20}],"has_more":true,"last_id":"first"}`)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"next","capabilities":{"image_input":{"supported":true}}}],"has_more":false}`)
		}))
		list, err := anthropicModels(context.Background(), server.Client(), server.URL, "private")
		server.Close()
		if invalid {
			if err == nil || list != nil {
				t.Fatal("accepted repeated page")
			}
			continue
		}
		if err != nil || len(list) != 2 || list[0].Output != 20 || (list[1].Capabilities.Image.Supported == nil || !*list[1].Capabilities.Image.Supported) {
			t.Fatal(list, err)
		}
	}
}

func TestAnthropicBootstrap(t *testing.T) {
	dir := tempRoot(t)
	id := "claude-sonnet-4-6"
	if _, err := Init(dir, InitOptions{AnthropicModel: id}); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "litellm-config.yaml")
	assertRoute := func() {
		t.Helper()
		raw, err := os.ReadFile(config)
		if err != nil || !strings.Contains(string(raw), "model: anthropic/"+id) || !strings.Contains(string(raw), "os.environ/ANTHROPIC_API_KEY") {
			t.Fatal("missing native route", err)
		}
	}
	assertRoute()
	r, err := Init(dir, InitOptions{AnthropicModel: "claude-opus-5-5"})
	if err != nil || len(r.Files) != 0 || len(r.Steps) == 0 {
		t.Fatal(r, err)
	}
	assertRoute()
	if _, err = Init(dir, InitOptions{AnthropicModel: id + "\nextra: field"}); err == nil {
		t.Fatal("accepted malformed model ID")
	}
}

func TestAnthropicGroupEvidence(t *testing.T) {
	for _, other := range []string{"anthropic/claude-sonnet-4-6", "openai/claude-sonnet-4-6", ""} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				fmt.Fprint(w, `{"data":[{"id":"coding"}]}`)
				return
			}
			fmt.Fprintf(w, `{"data":[
{"model_name":"coding","litellm_params":{"model":"anthropic/claude-sonnet-4-6"},"model_info":{"max_output_tokens":2048,"supports_vision":true,"supports_adaptive_thinking":true,"supports_max_reasoning_effort":true,"supports_low_reasoning_effort":true}},
{"model_name":"coding","litellm_params":{"model":%q},"model_info":{"max_output_tokens":1024,"supports_adaptive_thinking":true,"supports_low_reasoning_effort":true}}]}`, other)
		}))
		c, _ := NewClient(server.URL, "fixture")
		catalogue, err := c.Catalogue(context.Background())
		server.Close()
		if err != nil || len(catalogue.Models) != 1 {
			t.Fatal(catalogue, err)
		}
		m := catalogue.Models[0]
		if m.OutputTokens != 1024 || m.Vision != nil {
			t.Fatal(m)
		}
		if other == "anthropic/claude-sonnet-4-6" {
			if m.AnthropicModel != "claude-sonnet-4-6" || strings.Join(m.AnthropicEfforts, ",") != "low" {
				t.Fatal(m)
			}
		} else if m.AnthropicModel != "" || len(m.AnthropicEfforts) != 0 {
			t.Fatal("guessed provider", m)
		}
	}
}

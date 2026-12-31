// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeOMLXRefresh(t *testing.T) {
	dir := tempRoot(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "litellm-config.yaml")
	initial := []byte(`# preserve this comment
model_list:
  - model_name: coding
    litellm_params:
      model: hosted_vllm/served-alias
      api_base: os.environ/OMLX_LOCAL_API_BASE
      api_key: os.environ/OMLX_LOCAL_API_KEY
  - model_name: other
    litellm_params: {model: openai/keep}
    model_info: {display_name: keep}
`)
	if err := os.WriteFile(file, initial, 0600); err != nil {
		t.Fatal(err)
	}
	window := 16000
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer ephemeral-fixture" {
			t.Error("unexpected oMLX lookup")
		}
		fmt.Fprintf(w, `{"data":[{"id":"served-alias","max_model_len":%d}]}`, window)
	}))
	defer server.Close()
	t.Setenv("OMLX_LOCAL_API_KEY", "ephemeral-fixture")
	t.Setenv("OMLX_LOCAL_API_BASE", server.URL+"/v1")
	options := MetadataOptions{Alias: "coding", Source: "omlx"}
	plan := func(action string) NativeMetadata {
		t.Helper()
		p, err := PlanNativeMetadata(context.Background(), dir, options)
		if err != nil || p.Upstream != "served-alias" || len(p.Fields) != 1 || p.Fields[0].Action != action || p.Fields[0].Value != int64(window) {
			t.Fatalf("plan: %v %+v", err, p.Fields)
		}
		raw, _ := json.Marshal(p)
		if bytes.Contains(raw, []byte("ephemeral-fixture")) || bytes.Contains(raw, []byte("litellm_params")) {
			t.Fatal("metadata report exposed route configuration")
		}
		return p
	}
	p := plan("add")
	unchanged, _ := os.ReadFile(file)
	if !bytes.Equal(initial, unchanged) {
		t.Fatal("preview wrote native source")
	}
	if err := p.Commit(dir); err != nil {
		t.Fatal(err)
	}
	current, _ := os.ReadFile(file)
	for _, s := range []string{"# preserve this comment", "openai/keep", "OMLX_LOCAL_API_KEY", "lilac_context_window: 16000"} {
		if !strings.Contains(string(current), s) {
			t.Fatal("lost expected source field", s)
		}
	}
	if bytes.Contains(current, []byte("max_input_tokens")) || bytes.Contains(current, []byte("max_output_tokens")) {
		t.Fatal("inferred input/output from total window")
	}
	info, _ := os.Stat(file)
	if err := plan("unchanged").Commit(dir); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(file)
	if !os.SameFile(info, after) {
		t.Fatal("no-op replaced source")
	}
	window = 20000
	if err := plan("preserve").Commit(dir); err != nil {
		t.Fatal(err)
	}
	options.Replace = true
	p = plan("replace")
	if err := os.WriteFile(file, append(current, []byte("# concurrent edit\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(dir); err == nil {
		t.Fatal("overwrote concurrent edit")
	}
	if err := plan("replace").Commit(dir); err != nil {
		t.Fatal(err)
	}
	plan("unchanged")
	server.Close()
	before, _ := os.ReadFile(file)
	if _, err := PlanNativeMetadata(context.Background(), dir, options); err == nil {
		t.Fatal("accepted failed discovery")
	}
	final, _ := os.ReadFile(file)
	if !bytes.Equal(before, final) {
		t.Fatal("failed fetch changed source")
	}
}

func TestRefreshRejectsMixedNativeGroup(t *testing.T) {
	data := []byte("model_list:\n- model_name: coding\n- model_name: coding\n")
	if _, _, err := routeForMetadata(data, "coding"); err == nil {
		t.Fatal("accepted ambiguous deployment")
	}
}

func TestFoundryRefreshUsesDeploymentNotCatalogueModel(t *testing.T) {
	dir := tempRoot(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "litellm-config.yaml")
	source := "model_list:\n  - model_name: coding\n    litellm_params:\n      model: azure/deployment-blue\n      api_base: https://fixture-resource.openai.azure.com\n"
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "az"), []byte(`#!/bin/sh
test "$7 $8" = "--name fixture-resource" || exit 1
printf '%s' '[{"id":"deployment-green","model":"other","provisioning_state":"Succeeded"},{"id":"deployment-blue","model":"model-family","version":"2024-01-01","provisioning_state":"Succeeded","chat":"true"}]'
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	p, err := PlanNativeMetadata(context.Background(), dir, MetadataOptions{Alias: "coding", Source: "foundry", Group: "resource-group"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Upstream != "deployment-blue" || len(p.Fields) != 3 || bytes.Contains(p.after, []byte("deployment-green")) || !bytes.Contains(p.after, []byte("lilac_upstream_model:")) {
		t.Fatal(p.Fields)
	}
}

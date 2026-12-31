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

func TestFoundryDeploymentDiscovery(t *testing.T) {
	dir := t.TempDir()
	az := filepath.Join(dir, "az")
	if err := os.WriteFile(az, []byte(`#!/bin/sh
test "$1 $2 $3 $4 $5 $6 $7 $8 $9" = "cognitiveservices account deployment list --resource-group group --name account --subscription" || exit 1
test "${10}" = sandbox || exit 1
printf '%s' '[{"id":"coding","model":"upstream","version":"42","provisioning_state":"Succeeded","chat":"true"},{"id":"embedding","chat":false},{"id":"unknown"}]'
`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	list, err := ListFoundryModels(context.Background(), "group", "account", "sandbox")
	if err != nil || len(list) != 3 || list[0].Model != "upstream" || list[0].Version != "42" || !*list[0].Chat || *list[1].Chat || list[2].Chat != nil {
		t.Fatal(list, err)
	}
	if _, err := ListFoundryModels(context.Background(), "--help", "account", ""); err == nil {
		t.Fatal("accepted option as resource group")
	}
}

func TestOMLXDiscovery(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OMLX_LOCAL_API_KEY", "fixture-only")
	var response string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/models" || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture-only" {
			t.Error("unexpected discovery request")
		}
		fmt.Fprint(w, response)
	}))
	defer server.Close()
	t.Setenv("OMLX_LOCAL_API_BASE", server.URL+"/api")
	response = `{"data":[{"id":"deployed-alias","model_type":"vlm","max_model_len":32768},{"id":"unreported","max_model_len":null}]}`
	list, err := ListOMLXModels(context.Background(), dir, "")
	if err != nil || len(list) != 2 || list[0].Context != 32768 || list[1].Context != 0 {
		t.Fatal(list, err)
	}
	for _, response = range []string{`{"data":[{"id":"same"},{"id":"same"}]}`, `{"detail":"fixture-only"}`, `{"data":[{"id":"bad\nline"}]}`} {
		if _, err := ListOMLXModels(context.Background(), dir, server.URL+"/api/v1/"); err == nil || strings.Contains(err.Error(), "fixture-only") {
			t.Fatal("accepted invalid metadata or leaked credential")
		}
	}
}

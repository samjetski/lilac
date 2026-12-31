// SPDX-License-Identifier: GPL-3.0-or-later

//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samjetski/lilac/internal/registry"
)

func TestClientPublicHelpAndValidation(t *testing.T) {
	s := newSandbox(t)
	r := s.run(t, nil, "client", "setup", "--help")
	success(t, r)
	contains(t, r.stdout, "--local", "--ssh", "--sbx", "--activate-kit", "--revoke-kit", "--gateway-url", "--probe-url", "--config-source", "--target-python", "--ssh-config", "--timeout", "--dry-run", "--adopt-key", "--create-key")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"client", "setup", "claude"}, "at least one"},
		{[]string{"client", "setup", "claude", "--local=false"}, "--local must be true"},
		{[]string{"client", "setup", "opencode", "--install"}, "at least one"},
		{[]string{"client", "setup", "unknown", "--local"}, "specify one client: claude or opencode"},
		{[]string{"client", "setup", "claude", "--local", "--timeout=31m"}, "at most 30m"},
		{[]string{"client", "setup", "claude", "--ssh=example", "--probe-url=http://127.0.0.1:4000", "--dry-run"}, "requires --gateway-url"},
	} {
		failure(t, s.run(t, nil, tc.args...), tc.want)
	}
}

func TestClientReadOnlyMissingRegistry(t *testing.T) {
	s := newSandbox(t)
	dir := filepath.Join(s.root, "absent", "state")
	r := s.run(t, nil, "client", "list", "--dir", dir, "--json")
	success(t, r)
	equal(t, strings.TrimSpace(r.stdout), "[]")
	failure(t, s.run(t, nil, "client", "inspect", "--id=missing", "--dir", dir), "binding not found")
}

func TestClientReadOnlyAmbiguousInspection(t *testing.T) {
	s := newSandbox(t)
	p := filepath.Join(s.config, registry.Filename)
	ctx := context.Background()
	if e := registry.Initialise(ctx, p); e != nil {
		t.Fatal(e)
	}
	var ids []string
	for _, settings := range []string{"/home/example/a.json", "/home/example/b.json"} {
		r, e := registry.BeginAttempt(ctx, p, registry.ClientRecord{Kind: "local", Target: "local", Client: "claude", Home: "/home/example", SettingsPath: settings, GatewayURL: "http://localhost:4000"}, time.Now())
		if e != nil {
			t.Fatal(e)
		}
		if e = registry.FinishAttempt(ctx, p, r.ID, time.Now(), true, false, ""); e != nil {
			t.Fatal(e)
		}
		ids = append(ids, r.ID)
	}
	r := s.run(t, nil, "client", "inspect", "claude", "--local", "--json")
	if r.code != 1 || !strings.Contains(r.stderr, "ambiguous") || strings.Count(r.stderr, "Error:") != 1 {
		t.Fatal(r)
	}
	contains(t, r.stdout, ids...)
	var report map[string]any
	if e := json.Unmarshal([]byte(r.stdout), &report); e != nil {
		t.Fatal(e)
	}
	r = s.run(t, nil, "client", "inspect", "--id", ids[0], "--json")
	success(t, r)
	contains(t, r.stdout, ids[0], "recorded")
	r = s.run(t, nil, "client", "list", "--json")
	success(t, r)
	contains(t, r.stdout, ids...)
}

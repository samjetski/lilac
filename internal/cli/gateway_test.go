// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/gateway"
	"github.com/spf13/cobra"
)

func TestGatewayOutputModes(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "gateway")
	if _, err := gateway.Init(dir, gateway.InitOptions{}); err != nil {
		t.Fatal(err)
	}
	docker := filepath.Join(parent, "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\necho raw-stdout\necho raw-stderr >&2\nexit \"${DOCKER_TEST_EXIT:-0}\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", parent+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, tc := range []struct {
		name     string
		flags    []string
		json     bool
		progress bool
		raw      bool
		silent   bool
		failure  bool
	}{
		{name: "default", progress: true},
		{name: "verbose", flags: []string{"-v"}, progress: true, raw: true},
		{name: "quiet", flags: []string{"-q"}, silent: true},
		{name: "json verbose", flags: []string{"--verbose"}, json: true, progress: true, raw: true},
		{name: "json quiet", flags: []string{"--quiet"}, json: true},
		{name: "dry run", flags: []string{"--dry-run", "-v"}},
		{name: "exclusive", flags: []string{"-q", "-v"}, failure: true, silent: true},
		{name: "quiet failure", flags: []string{"-q"}, failure: true, silent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DOCKER_TEST_EXIT", "0")
			if tc.name == "quiet failure" {
				t.Setenv("DOCKER_TEST_EXIT", "1")
			}
			cmd := newGateway(&options{directory: dir, json: tc.json})
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			var out, stderr bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&stderr)
			cmd.SetArgs(append([]string{"stop"}, tc.flags...))
			err := cmd.Execute()
			if (err != nil) != tc.failure {
				t.Fatalf("error = %v", err)
			}
			if strings.Contains(stderr.String(), "Stopping gateway containers") != tc.progress {
				t.Fatalf("unexpected progress: %q", stderr.String())
			}
			for _, raw := range []string{"raw-stdout", "raw-stderr"} {
				if strings.Contains(stderr.String(), raw) != tc.raw || strings.Contains(out.String(), raw) {
					t.Fatalf("raw output routing: stdout=%q stderr=%q", out.String(), stderr.String())
				}
			}
			if tc.json && !json.Valid(out.Bytes()) {
				t.Fatalf("invalid JSON: %q", out.String())
			}
			if tc.silent && (out.Len() != 0 || stderr.Len() != 0) {
				t.Fatalf("unexpected output: %q %q", out.String(), stderr.String())
			}
		})
	}
}

func TestGatewayProgressTerminal(t *testing.T) {
	var out bytes.Buffer
	p := newProgress(&out, true, "Gateway operation")
	p.phaseChanged("Starting gateway containers")
	p.phaseChanged("Waiting for gateway readiness")
	p.finish(nil, "Gateway ready")
	if !strings.Contains(out.String(), "\r\x1b[2K") || !strings.Contains(out.String(), "Gateway ready. Total:") {
		t.Fatal(out.String())
	}
}

func TestGatewayConstructors(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "gateway")
	run := func(args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		opts := &options{}
		root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().StringVar(&opts.directory, "dir", "", "")
		root.PersistentFlags().BoolVar(&opts.json, "json", false, "")
		root.AddCommand(newInit(opts), newGateway(opts))
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(append([]string{"--dir", dir, "--json"}, args...))
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatalf("%s: %v", out.String(), err)
		}
		return result
	}
	if r := run("init", "--dry-run"); r["dry_run"] != true {
		t.Fatal(r)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("preview created directory")
	}
	run("init", "--port", "4343")
	if r := run("init"); r["files"] != nil {
		t.Fatal("not a no-op", r)
	}
	for _, a := range []string{"start", "reload", "stop", "restart", "apply"} {
		if r := run("gateway", a, "--dry-run"); r["action"] != a || r["dry_run"] != true {
			t.Fatal(r)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "runtime")); !os.IsNotExist(err) {
		t.Fatal("preview staged")
	}
}

func TestGatewayTimeoutAndStatusHelp(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"start", "apply", "reload", "restart"} {
		for _, value := range []string{"0s", "-1s", "nonsense"} {
			cmd := newGateway(&options{directory: parent})
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs([]string{action, "--timeout", value, "--dry-run"})
			if err := cmd.Execute(); err == nil || (value != "nonsense" && !strings.Contains(err.Error(), "positive")) {
				t.Fatalf("%s %s: %v", action, value, err)
			}
		}
		cmd := newGateway(&options{directory: parent})
		sub, _, err := cmd.Find([]string{action})
		if err != nil {
			t.Fatal(err)
		}
		if sub.Flags().Lookup("timeout").DefValue != "2m0s" {
			t.Fatal("wrong timeout default")
		}
		if err := sub.ParseFlags([]string{"--timeout", "10m"}); err != nil {
			t.Fatal(err)
		}
	}
	cmd := newGateway(&options{})
	status, _, err := cmd.Find([]string{"status"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status.Long, "readiness only") || !strings.Contains(status.Long, "container inventory") {
		t.Fatal(status.Long)
	}
}

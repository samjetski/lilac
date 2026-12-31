// SPDX-License-Identifier: GPL-3.0-or-later

//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var binary string

func TestMain(m *testing.M) {
	os.Exit(runSuite(m))
}

func runSuite(m *testing.M) int {
	dir, err := os.MkdirTemp("", "cli-integration-build-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	binary = filepath.Join(dir, "lilac")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-mod=readonly", "-ldflags", "-X main.version=v0.1.0-rc.1", "-o", binary, "./cmd/lilac")
	cmd.Dir = filepath.Join("..", "..")
	// Preserve the host's Go toolchain, cache and build environment. Dependencies
	// must already be available (go mod download); the test never downloads them.
	cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	if output, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build CLI: %v (context: %v)\n%s", err, ctx.Err(), output)
		return 1
	}
	return m.Run()
}

type sandbox struct {
	root, home, config string
}

func newSandbox(t *testing.T) sandbox {
	t.Helper()
	root := t.TempDir()
	s := sandbox{root, filepath.Join(root, "home"), filepath.Join(root, "preferences")}
	for _, dir := range []string{s.home, s.config, "work", "tmp", "bin", "xdg-config", "xdg-cache", "xdg-data", "xdg-state", "xdg-runtime"} {
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func writeConfig(t *testing.T, dir, data string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lilac.yaml"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

type fileState struct {
	Mode     fs.FileMode
	Size     int64
	Modified time.Time
	Hash     [32]byte
}

func snapshot(t *testing.T, root string) map[string]fileState {
	t.Helper()
	result := map[string]fileState{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		state := fileState{Mode: info.Mode(), Size: info.Size(), Modified: info.ModTime()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			state.Hash = sha256.Sum256(data)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		result[rel] = state
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

type result struct {
	stdout, stderr string
	code           int
}

func (s sandbox) run(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	before := snapshot(t, s.root)
	defer func() {
		if after := snapshot(t, s.root); !reflect.DeepEqual(before, after) {
			t.Errorf("CLI changed invocation filesystem\nbefore: %#v\nafter: %#v", before, after)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = filepath.Join(s.root, "work")
	// An allowlist avoids inheriting credentials, proxies, agent sockets, or
	// application-specific locations. An empty PATH also excludes remote helpers.
	vars := map[string]string{
		"HOME": s.home, "USERPROFILE": s.home, "LILAC_HOME": s.config,
		"XDG_CONFIG_HOME": filepath.Join(s.root, "xdg-config"),
		"XDG_CACHE_HOME":  filepath.Join(s.root, "xdg-cache"),
		"XDG_DATA_HOME":   filepath.Join(s.root, "xdg-data"),
		"XDG_STATE_HOME":  filepath.Join(s.root, "xdg-state"),
		"XDG_RUNTIME_DIR": filepath.Join(s.root, "xdg-runtime"),
		"XDG_CONFIG_DIRS": filepath.Join(s.root, "xdg-config"),
		"XDG_DATA_DIRS":   filepath.Join(s.root, "xdg-data"),
		"TMPDIR":          filepath.Join(s.root, "tmp"), "TMP": filepath.Join(s.root, "tmp"),
		"TEMP": filepath.Join(s.root, "tmp"), "PATH": filepath.Join(s.root, "bin"),
		"LANG": "C", "LC_ALL": "C", "TERM": "dumb",
	}
	for key, value := range env {
		vars[key] = value
	}
	for key, value := range vars {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("CLI timed out: %v", ctx.Err())
	}
	r := result{stdout: stdout.String(), stderr: stderr.String()}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("execute CLI: %v", err)
		}
		r.code = exit.ExitCode()
	}
	return r
}

func success(t *testing.T, r result) {
	t.Helper()
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("expected success on stdout, got status %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
}

func failure(t *testing.T, r result, diagnostic string) {
	t.Helper()
	if r.code != 1 || r.stdout != "" || !strings.HasPrefix(r.stderr, "Error: ") || !strings.Contains(r.stderr, diagnostic) {
		t.Fatalf("expected status 1 and diagnostic %q on stderr only; got %#v", diagnostic, r)
	}
	if strings.Contains(r.stderr, "Usage:") || strings.Count(r.stderr, "Error:") != 1 {
		t.Fatalf("spurious usage or duplicate error: %s", r.stderr)
	}
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v; want %#v", got, want)
	}
}

func contains(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("output missing %q:\n%s", part, text)
		}
	}
}

type contribution struct {
	Field     string `json:"field"`
	Value     any    `json:"value"`
	Source    string `json:"source"`
	Operation string `json:"operation"`
}

type explanation struct {
	SchemaVersion int    `json:"schema_version"`
	ConfigPath    string `json:"config_path"`
	ConfigExists  bool   `json:"config_exists"`
	Client        string `json:"client"`
	Target        struct {
		Kind string `json:"kind"`
		Name string `json:"name,omitempty"`
	} `json:"target"`
	Selectors []string          `json:"selectors"`
	Values    map[string]any    `json:"values"`
	Origins   map[string]string `json:"origins"`
	Trace     []contribution    `json:"trace"`
}

func decode(t *testing.T, r result) explanation {
	t.Helper()
	success(t, r)
	var report explanation
	d := json.NewDecoder(strings.NewReader(r.stdout))
	d.DisallowUnknownFields()
	if err := d.Decode(&report); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, r.stdout)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		t.Fatalf("extra output after JSON: %v", err)
	}
	equal(t, report.SchemaVersion, 1)
	return report
}

func TestHelpAndVersion(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"help"}, {"config", "--help"}, {"config", "explain", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			r := newSandbox(t).run(t, nil, args...)
			success(t, r)
			contains(t, r.stdout, "Usage:", "lilac", "--dir", "--json")
		})
	}
	t.Run("version text", func(t *testing.T) {
		r := newSandbox(t).run(t, nil, "version")
		success(t, r)
		equal(t, r.stdout, "lilac v0.1.0-rc.1\n")
	})
	t.Run("version JSON", func(t *testing.T) {
		r := newSandbox(t).run(t, nil, "version", "--json")
		success(t, r)
		var got map[string]string
		if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
			t.Fatal(err)
		}
		equal(t, got, map[string]string{"version": "v0.1.0-rc.1"})
	})
}

func TestInvalidArguments(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		diagnostic string
	}{
		{"unknown command", []string{"not-a-command"}, "unknown command"},
		{"unknown flag", []string{"--not-a-flag"}, "unknown flag"},
		{"version positional", []string{"version", "extra"}, "unknown command"},
		{"explain positional", []string{"config", "explain", "extra", "--client", "claude", "--local"}, "unknown command"},
		{"missing client", []string{"config", "explain", "--local"}, "required flag(s) \"client\""},
		{"missing target", []string{"config", "explain", "--client", "claude"}, "at least one of the flags"},
		{"local ssh", []string{"config", "explain", "--client", "claude", "--local", "--ssh", "dev-1"}, "[local ssh sbx] are set none of the others can be"},
		{"local sbx", []string{"config", "explain", "--client", "claude", "--local", "--sbx", "box-1"}, "[local ssh sbx] are set none of the others can be"},
		{"ssh sbx", []string{"config", "explain", "--client", "claude", "--ssh", "dev-1", "--sbx", "box-1"}, "[local ssh sbx] are set none of the others can be"},
		{"all targets", []string{"config", "explain", "--client", "claude", "--local", "--ssh", "dev-1", "--sbx", "box-1"}, "[local ssh sbx] are set none of the others can be"},
	} {
		t.Run(tc.name, func(t *testing.T) { failure(t, newSandbox(t).run(t, nil, tc.args...), tc.diagnostic) })
	}
	for _, tc := range []struct {
		name       string
		flags      []string
		diagnostic string
	}{
		{"false local", []string{"--local=false"}, "--local must be true"},
		{"empty ssh", []string{"--ssh="}, "cannot resolve preferences"},
		{"empty sbx", []string{"--sbx="}, "cannot resolve preferences"},
		{"invalid target", []string{"--ssh=dev-*"}, "cannot resolve preferences"},
		{"empty dir", []string{"--local", "--dir="}, "--dir must not be empty"},
		{"empty gateway", []string{"--local", "--gateway-url="}, "--gateway-url must not be empty"},
		{"empty probe", []string{"--local", "--probe-url="}, "--probe-url must not be empty"},
		{"invalid client", []string{"--local", "--client=other"}, "cannot resolve preferences"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"config", "explain", "--client", "claude"}, tc.flags...)
			failure(t, newSandbox(t).run(t, nil, args...), tc.diagnostic)
		})
	}
}

func TestConfigDirectoryPrecedence(t *testing.T) {
	for _, selection := range []string{"flag", "environment", "home", "relative flag"} {
		t.Run(selection, func(t *testing.T) {
			s := newSandbox(t)
			explicit := filepath.Join(s.root, "explicit")
			fallback := filepath.Join(s.home, ".lilac")
			for dir, marker := range map[string]string{explicit: "flag", s.config: "environment", fallback: "home", filepath.Join(s.root, "xdg-config"): "wrong-xdg"} {
				writeConfig(t, dir, "clients: {local: {claude: {config_sources: ["+marker+"]}}}\n")
			}
			args := []string{"config", "explain", "--client", "claude", "--local", "--json"}
			env := map[string]string{}
			wantDir, marker := s.config, "environment"
			switch selection {
			case "flag":
				args = append(args, "--dir", explicit)
				wantDir, marker = explicit, "flag"
			case "relative flag":
				args = append(args, "--dir", "../explicit")
				wantDir, marker = explicit, "flag"
			case "home":
				env["LILAC_HOME"] = ""
				wantDir, marker = fallback, "home"
			}
			r := decode(t, s.run(t, env, args...))
			if !filepath.IsAbs(r.ConfigPath) {
				t.Fatalf("config path is not absolute: %q", r.ConfigPath)
			}
			// Relative --dir may resolve through the physical working directory,
			// while TempDir retains a symlink alias (such as /var on macOS).
			gotPath, err := filepath.EvalSymlinks(r.ConfigPath)
			if err != nil {
				t.Fatal(err)
			}
			wantPath, err := filepath.EvalSymlinks(filepath.Join(wantDir, "lilac.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			equal(t, gotPath, wantPath)
			equal(t, r.ConfigExists, true)
			equal(t, r.Values, map[string]any{"config_sources": []any{marker}})
		})
	}
}

func TestMissingConfigIsReadOnly(t *testing.T) {
	for _, selection := range []string{"flag", "environment", "home"} {
		for _, target := range []string{"local", "ssh", "sbx"} {
			t.Run(selection+"/"+target, func(t *testing.T) {
				s := newSandbox(t)
				dir := filepath.Join(s.root, "absent", "preferences")
				env := map[string]string{"LILAC_HOME": dir}
				args := []string{"config", "explain", "--client", "opencode", "--" + target}
				name := ""
				if target != "local" {
					name = "example-1"
					args = append(args, name)
				}
				if selection == "flag" {
					args = append(args, "--dir", dir)
				}
				if selection == "home" {
					env["LILAC_HOME"] = ""
					dir = filepath.Join(s.home, ".lilac")
				}
				r := decode(t, s.run(t, env, append(args, "--json")...))
				equal(t, r.ConfigPath, filepath.Join(dir, "lilac.yaml"))
				equal(t, r.ConfigExists, false)
				equal(t, r.Client, "opencode")
				equal(t, r.Target.Kind, target)
				equal(t, r.Target.Name, name)
				equal(t, r.Selectors, []string{})
				equal(t, r.Values, map[string]any{})
				equal(t, r.Origins, map[string]string{})
				equal(t, r.Trace, []contribution{})
				text := s.run(t, env, args...)
				success(t, text)
				contains(t, text.stdout, "Config: "+r.ConfigPath+" (absent; using empty preferences)", "Client: opencode", "Target: "+target)
			})
		}
	}
}

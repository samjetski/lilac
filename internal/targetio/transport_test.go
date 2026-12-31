// SPDX-License-Identifier: GPL-3.0-or-later

package targetio

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestInstallCancellationStopsChild(t *testing.T) {
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	python, err := exec.LookPath(python)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(home, "claude"), []byte("#!/bin/sh\necho $$ > \"$HOME/child.pid\"\nexec sleep 30\n"), 0700); err != nil {
		t.Fatal(err)
	}
	tr, err := NewTransport(Target{Python: python})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := tr.(Installer).EnsureClient(ctx, "claude", false)
		done <- err
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var pid int
	for pid == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("version subprocess did not start")
		case <-ticker.C:
			b, err := os.ReadFile(filepath.Join(home, "child.pid"))
			if err == nil {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			}
		}
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("cancelled installation succeeded")
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer process.Release()
	if err := process.Signal(syscall.Signal(0)); err == nil {
		process.Kill()
		t.Fatal("installer child survived cancellation")
	}
}

func TestInstallationTransport(t *testing.T) {
	for _, kind := range []string{"local", "ssh"} {
		t.Run(kind, func(t *testing.T) {
			tr, err := NewTransportWithRunner(Target{Kind: kind, Name: "dev-host", Python: "/opt/python with spaces"},
				func(ctx context.Context, name string, args []string, input []byte) ([]byte, error) {
					var req struct {
						Op      string `json:"op"`
						DryRun  bool   `json:"dry_run"`
						Timeout int    `json:"timeout_seconds"`
					}
					if err := json.Unmarshal(input, &req); err != nil || req.Op != "install_claude" || !req.DryRun || req.Timeout < 59 || req.Timeout > 60 {
						t.Fatalf("bad request: %s", input)
					}
					deadline, ok := ctx.Deadline()
					if !ok || time.Until(deadline) < 50*time.Second {
						t.Fatal("installation inherited 30s helper limit")
					}
					if kind == "ssh" {
						if name != "ssh" || !strings.Contains(strings.Join(args, " "), "StrictHostKeyChecking=yes") ||
							!strings.Contains(args[len(args)-1], "'/opt/python with spaces'") {
							t.Fatal("incorrect SSH transport", name, args)
						}
					} else if name != "/opt/python with spaces" {
						t.Fatal(name)
					}
					return []byte(`{"version":1,"status":"ok","installation":{"path":"/home/test/.local/bin/claude","status":"planned"}}`), nil
				})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if r, err := tr.(Installer).EnsureClient(ctx, "claude", true); err != nil || r.Status != "planned" {
				t.Fatalf("%+v %v", r, err)
			}
		})
	}
}

func TestLocalTransportPreparedIO(t *testing.T) {
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	tr, e := NewTransport(Target{Python: python})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	dest := filepath.Join(root, "new", "nested", "settings.json")
	b, exists, e := tr.Read(ctx, dest)
	if e != nil || exists || len(b) != 0 {
		t.Fatalf("missing: %v %v", exists, e)
	}
	if _, e = os.Stat(filepath.Join(root, "new")); !os.IsNotExist(e) {
		t.Fatal("read created directory")
	}
	content := []byte("{ // host-validated JSONC\n\"ok\":true}\n")
	if e = tr.Apply(ctx, dest, content, "missing", 0600); e != nil {
		t.Fatal(e)
	}
	b, exists, e = tr.Read(ctx, dest)
	if e != nil || !exists || !bytes.Equal(b, content) {
		t.Fatalf("read: %v", e)
	}
	info, e := os.Stat(dest)
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe mode")
	}
	if e = tr.Apply(ctx, dest, []byte("different"), "missing", 0600); e == nil || !strings.Contains(e.Error(), "hash_mismatch") {
		t.Fatalf("race not rejected: %v", e)
	}
	link := filepath.Join(root, "link")
	if e = os.Symlink(dest, link); e != nil {
		t.Fatal(e)
	}
	if _, _, e = tr.Read(ctx, link); e == nil {
		t.Fatal("followed symlink")
	}
	hard := filepath.Join(root, "hard")
	if e = os.Link(dest, hard); e != nil {
		t.Fatal(e)
	}
	if _, _, e = tr.Read(ctx, hard); e == nil {
		t.Fatal("read hardlink")
	}
}

func TestSettingsRefreshDoesNotCrossIncarnations(t *testing.T) {
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	tr, err := NewTransport(Target{Python: python, ExpectedIdentity: "obsolete-incarnation", ExpectedUser: "user"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "settings.json")
	if err = os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if b, ok, err := tr.Read(context.Background(), path); err == nil || ok || len(b) > 0 {
		t.Fatal("read settings from replaced target")
	}
	if err := tr.Apply(context.Background(), path, []byte(`{"x":1}`), fmt.Sprintf("%x", sha256.Sum256([]byte("{}"))), 0600); err == nil || !strings.Contains(err.Error(), "target_changed") {
		t.Fatal("write not rejected for identity", err)
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "{}" {
		t.Fatal("replaced target was modified")
	}
}

func TestVerifyHTTP(t *testing.T) {
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	tr, err := NewTransport(Target{Python: python})
	if err != nil {
		t.Fatal(err)
	}
	v := tr.(Verifier)
	requests := make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.RequestURI() + " " + r.Header.Get("Authorization")
		switch r.Header.Get("Authorization") {
		case "Bearer redirect-key":
			w.Header().Set("Location", "/charged-endpoint")
			w.WriteHeader(http.StatusFound)
		case "Bearer rejected-key":
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte("sensitive-response-body"))
		default:
			w.Write([]byte(`{"data":[]}`))
		}
	}))
	defer server.Close()
	if err := v.Verify(context.Background(), server.URL+"/", "valid-key"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"redirect-key", "rejected-key"} {
		err := v.Verify(context.Background(), server.URL, key)
		if err == nil || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "sensitive-response-body") {
			t.Fatal("verification failure not sanitized")
		}
	}
	for _, key := range []string{"valid-key", "redirect-key", "rejected-key"} {
		select {
		case got := <-requests:
			if got != "GET /v1/models Bearer "+key {
				t.Fatalf("unexpected verification request: %q", got)
			}
		default:
			t.Fatal("missing request")
		}
	}
	for _, prefix := range []string{"/proxy", "/proxy/"} {
		if err := v.Verify(context.Background(), server.URL+prefix, "valid-key"); err != nil {
			t.Fatal(err)
		}
		if got := <-requests; got != "GET /proxy/v1/models Bearer valid-key" {
			t.Fatalf("gateway base prefix was lost: %q", got)
		}
	}
	for _, url := range []string{server.URL + "?query=secret", server.URL + "#fragment", strings.Replace(server.URL, "http://", "http://user:secret@", 1), server.URL + "\\v1", "file:///fixture"} {
		if err := v.Verify(context.Background(), url, "valid-key"); err == nil {
			t.Fatal("accepted invalid URL")
		}
	}
	if err := v.Verify(context.Background(), server.URL, "key\r\nInjected: value"); err == nil {
		t.Fatal("accepted header injection")
	}
	select {
	case <-requests:
		t.Fatal("redirect or invalid input issued an HTTP request")
	default:
	}
}

func TestCallDeadlineAndSecretStdin(t *testing.T) {
	tr, err := NewTransportWithRunner(Target{}, func(ctx context.Context, name string, args []string, input []byte) ([]byte, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 30*time.Second {
			t.Fatal("unbounded target call")
		}
		if strings.Contains(strings.Join(args, " "), "fixture-secret") || !bytes.Contains(input, []byte("fixture-secret")) {
			t.Fatal("credential must travel only on stdin")
		}
		return []byte(`{"version":1,"status":"ok"}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.(Verifier).Verify(context.Background(), "http://fixture", "fixture-secret"); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityWithMockedFiles(t *testing.T) {
	python := os.Getenv("PYTHON")
	if python == "" {
		python = "python3"
	}
	script := `
from unittest.mock import patch
import io
namespace = {"__name__": "fixture"}
exec(sys.stdin.read(), namespace)
identity = namespace["stable_identity"]
blob = b"\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + b"x" * 32
key = b"ssh-ed25519 " + namespace["base64"].b64encode(blob) + b" fixture-comment"
with patch("builtins.open", return_value=io.BytesIO(key)):
    assert identity() == "ssh-ed25519-sha256:" + namespace["hashlib"].sha256(blob).hexdigest()
with patch("builtins.open", side_effect=FileNotFoundError), patch("subprocess.run", side_effect=FileNotFoundError):
    assert identity() == ""
with patch("platform.system", return_value="Linux"), patch("builtins.open", side_effect=[FileNotFoundError(), io.StringIO("1234567890abcdef1234567890abcdef\n")]):
    assert identity().startswith("machine-id-sha256:")
`
	cmd := exec.Command(python, "-I", "-c", "import sys\n"+script)
	cmd.Stdin = strings.NewReader(Helper)
	if err := cmd.Run(); err != nil {
		t.Fatal("mocked identity assertions failed")
	}
}
func TestSSHCommandAndProtocol(t *testing.T) {
	called := false
	tr, e := NewTransportWithRunner(Target{Kind: "ssh", Name: "fixture-alias", Python: "/opt/py'thon/bin/python3"}, func(_ context.Context, name string, args []string, input []byte) ([]byte, error) {
		called = true
		if name != "ssh" || args[len(args)-2] != "fixture-alias" {
			t.Fatal("incorrect SSH argv")
		}
		command := args[len(args)-1]
		if !strings.HasPrefix(command, "'/opt/py'\"'\"'thon/bin/python3' -I -c '") {
			t.Fatal("unsafe quoting")
		}
		if !strings.Contains(strings.Join(args, " "), "StrictHostKeyChecking=yes") {
			t.Fatal("host key checking disabled")
		}
		if !bytes.Contains(input, []byte(`"op":"read"`)) {
			t.Fatal("missing stdin request")
		}
		return []byte(`{"version":1,"status":"ok","exists":false,"content_base64":""}`), nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = tr.Read(context.Background(), "/fixture/file"); e != nil {
		t.Fatal(e)
	}
	if !called {
		t.Fatal("runner unused")
	}
	for _, alias := range []string{"-option", "host*", "host\ncommand", "host name", "host[1]"} {
		if _, e = NewTransport(Target{Kind: "ssh", Name: alias}); e == nil {
			t.Fatal("unsafe alias")
		}
	}
}

func TestSSHConfigArgument(t *testing.T) {
	for _, config := range []string{"fixtures/ssh config 'quoted';$(command)", filepath.Join(t.TempDir(), "ssh config")} {
		t.Run(config, func(t *testing.T) {
			want, err := filepath.Abs(config)
			if err != nil {
				t.Fatal(err)
			}
			called := false
			tr, err := NewTransportWithRunner(Target{Kind: "ssh", Name: "fixture-alias", SSHConfig: config}, func(_ context.Context, name string, args []string, input []byte) ([]byte, error) {
				called = true
				if name != "ssh" {
					t.Fatal("incorrect executable")
				}
				if len(args) != 13 || args[7] != "UpdateHostKeys=no" || args[8] != "-F" || args[9] != want || args[10] != "--" || args[11] != "fixture-alias" {
					t.Fatalf("incorrect SSH config argv: %q", args[:len(args)-1])
				}
				if args[0] != "-o" || args[1] != "BatchMode=yes" || args[2] != "-o" || args[3] != "ConnectTimeout=10" || args[4] != "-o" || args[5] != "StrictHostKeyChecking=yes" {
					t.Fatal("SSH safeguards changed")
				}
				if strings.Contains(args[12], want) || bytes.Contains(input, []byte(want)) {
					t.Fatal("local SSH config leaked into remote command or protocol")
				}
				return []byte(`{"version":1,"status":"ok","exists":false,"content_base64":""}`), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := tr.Read(context.Background(), "/fixture/file"); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("runner unused")
			}
		})
	}
	for _, target := range []Target{
		{SSHConfig: "config"},
		{Kind: "local", SSHConfig: "config"},
		{Kind: "ssh", Name: "fixture", SSHConfig: "config\x00file"},
		{Kind: "ssh", Name: "fixture", SSHConfig: "config\nfile"},
		{Kind: "ssh", Name: "fixture", SSHConfig: "config\tfile"},
		{Kind: "ssh", Name: "fixture", SSHConfig: "config\u0085file"},
	} {
		if _, err := NewTransport(target); err == nil {
			t.Fatal("accepted invalid SSH config target")
		}
	}
}

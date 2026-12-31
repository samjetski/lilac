// SPDX-License-Identifier: GPL-3.0-or-later

package targetio

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Target struct {
	Kind, Name, Python, Settings, SSHConfig string
	// When refreshing a recorded binding, verify the user and target inside
	// each settings read/write, including after an SSH reconnect.
	ExpectedIdentity, ExpectedUser string
}
type Observation struct{ Home, User, Platform, Identity, XDGConfigHome, PythonVersion string }
type Transport interface {
	Observe(context.Context) (Observation, error)
	Read(context.Context, string) ([]byte, bool, error)
	Apply(context.Context, string, []byte, string, uint32) error
}

// Verifier is an optional read-only, target-side authentication capability.
type Verifier interface {
	Verify(context.Context, string, string) error
}

type Installation struct {
	Path          string `json:"path"`
	Status        string `json:"status"` // planned, present, installed
	Version       string `json:"version,omitempty"`
	VersionSource string `json:"version_source,omitempty"`
}

var clientVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+][A-Za-z0-9.+-]+)?$`)

var ErrOpenCodeV1 = errors.New("OpenCode V1 detected; lilac requires V2 and has left the executable untouched. Install V2 on the target, ensure opencode --version reports V2, and retry")

// Installer previews without downloading/executing code when dryRun is true.
type Installer interface {
	EnsureClient(context.Context, string, bool) (Installation, error)
}

// CommandRunner receives argv and a secret-bearing stdin payload; it must not log it.
type CommandRunner func(context.Context, string, []string, []byte) ([]byte, error)
type transport struct {
	target Target
	run    CommandRunner
}

func NewTransport(t Target) (Transport, error) { return NewTransportWithRunner(t, commandRunner) }
func NewTransportWithRunner(t Target, run CommandRunner) (Transport, error) {
	if t.Kind == "" {
		t.Kind = "local"
	}
	if t.Kind != "local" && t.Kind != "ssh" {
		return nil, errors.New("unsupported target kind")
	}
	if t.SSHConfig != "" {
		if t.Kind != "ssh" {
			return nil, errors.New("SSH config requires an SSH target")
		}
		if strings.IndexFunc(t.SSHConfig, unicode.IsControl) >= 0 {
			return nil, errors.New("invalid SSH config path")
		}
		absolute, err := filepath.Abs(t.SSHConfig)
		if err != nil {
			return nil, errors.New("cannot resolve SSH config path")
		}
		t.SSHConfig = absolute
	}
	if t.Kind == "ssh" {
		if t.Name == "" || strings.HasPrefix(t.Name, "-") || strings.ContainsAny(t.Name, "*?[]\\") || strings.IndexFunc(t.Name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return nil, errors.New("invalid SSH target alias")
		}
	}
	if t.Python == "" {
		t.Python = "python3"
	}
	if strings.ContainsAny(t.Python, "\x00\r\n") || strings.HasPrefix(t.Python, "-") {
		return nil, errors.New("invalid target Python")
	}
	if run == nil {
		return nil, errors.New("command runner required")
	}
	return &transport{t, run}, nil
}
func commandRunner(ctx context.Context, name string, args []string, input []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	// Let the installer helper terminate its subprocess group before exec's
	// bounded hard-kill fallback. SSH disconnects still have a target-side timeout.
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.Stdin = bytes.NewReader(input)
	return cmd.Output()
}
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func (t *transport) call(ctx context.Context, req any) (map[string]json.RawMessage, error) {
	if m, ok := req.(map[string]any); ok && (m["op"] == "read" || m["op"] == "write_prepared") && t.target.ExpectedIdentity != "" {
		m["bound_identity"] = t.target.ExpectedIdentity
		m["bound_user"] = t.target.ExpectedUser
	}
	return t.callWithTimeout(ctx, req, 30*time.Second)
}
func (t *transport) callWithTimeout(ctx context.Context, req any, timeout time.Duration) (map[string]json.RawMessage, error) {
	return t.callProgram(ctx, req, timeout, Helper)
}
func (t *transport) callProgram(ctx context.Context, req any, timeout time.Duration, program string) (map[string]json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	input, err := json.Marshal(req)
	if err != nil {
		return nil, errors.New("encode target request")
	}
	name := t.target.Python
	args := []string{"-I", "-c", program}
	if t.target.Kind == "ssh" {
		name = "ssh"
		args = []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no"}
		if t.target.SSHConfig != "" {
			args = append(args, "-F", t.target.SSHConfig)
		}
		args = append(args, "--", t.target.Name, shellQuote(t.target.Python)+" -I -c "+shellQuote(program))
	}
	out, runErr := t.run(ctx, name, args, input)
	var r map[string]json.RawMessage
	if json.Unmarshal(out, &r) != nil {
		return nil, errors.New("target helper unavailable; select Python 3.10+ with --target-python and check target connectivity")
	}
	var version int
	var status, code string
	json.Unmarshal(r["version"], &version)
	json.Unmarshal(r["status"], &status)
	json.Unmarshal(r["code"], &code)
	if version != 1 {
		return nil, errors.New("invalid target protocol")
	}
	if status == "error" { // Only bounded protocol identifiers may reach diagnostics.
		if code == "opencode_v1_detected" {
			return nil, ErrOpenCodeV1
		}
		if len(code) > 64 || strings.IndexFunc(code, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r == '_' || r >= '0' && r <= '9') }) >= 0 {
			code = "invalid_report"
		}
		return nil, errors.New("target helper: " + code)
	}
	if runErr != nil || (status != "ok" && status != "noop" && status != "applied") {
		return nil, errors.New("target helper execution failed")
	}
	return r, nil
}

func (t *transport) EnsureClient(ctx context.Context, name string, dryRun bool) (Installation, error) {
	if name != "claude" && name != "opencode" {
		return Installation{}, errors.New("unsupported installer")
	}
	timeout := 10 * time.Minute
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
		timeout = time.Until(deadline)
	}
	if timeout < time.Second {
		return Installation{}, context.DeadlineExceeded
	}
	r, err := t.callWithTimeout(ctx, map[string]any{
		"version": 1, "op": "install_" + name, "dry_run": dryRun,
		"timeout_seconds": int(timeout.Seconds()),
	}, timeout)
	if err != nil {
		return Installation{}, err
	}
	var result Installation
	if json.Unmarshal(r["installation"], &result) != nil || !path.IsAbs(result.Path) ||
		(result.Status != "planned" && result.Status != "present" && result.Status != "installed") ||
		(dryRun && result.Status == "installed") || (!dryRun && result.Status == "planned") {
		return result, errors.New("invalid installation report")
	}
	if result.Version != "" || result.VersionSource != "" {
		source := result.VersionSource
		metadata := source == "installer_receipt" || source == "homebrew" || source == "npm"
		if name != "opencode" || len(result.Version) > 80 || !clientVersion.MatchString(result.Version) ||
			(dryRun && (!metadata || result.Status != "present")) || (!dryRun && source != "executable") {
			return Installation{}, errors.New("invalid installation version report")
		}
	}
	return result, nil
}
func (t *transport) Verify(ctx context.Context, rootURL, key string) error {
	_, err := t.call(ctx, map[string]any{"version": 1, "op": "verify", "url": rootURL, "key": key})
	return err
}

type ModelVerifier interface {
	VerifyModel(context.Context, Observation, string, string, string) error
}

func (t *transport) VerifyModel(ctx context.Context, obs Observation, origin, key, model string) error {
	_, err := t.call(ctx, map[string]any{"version": 1, "op": "verify", "identity": obs.Identity, "user": obs.User, "url": origin, "key": key, "model": model})
	return err
}

type MessageOptions struct {
	Anthropic bool
	BehavesAs string
}

type MessageSender interface {
	SendTestMessage(context.Context, Observation, string, string, string, string, MessageOptions) error
}

func (t *transport) SendTestMessage(ctx context.Context, obs Observation, agent, model, origin, key string, options MessageOptions) error {
	_, err := t.callProgram(ctx, map[string]any{"version": 1, "op": "test_message", "anthropic": options.Anthropic, "behaves_as": options.BehavesAs, "identity": obs.Identity, "user": obs.User, "client": agent, "model": model, "url": origin, "key": key}, 50*time.Second, MessageHelper+"\n"+Helper)
	return err
}
func (t *transport) Observe(ctx context.Context) (Observation, error) {
	r, err := t.call(ctx, map[string]any{"version": 1, "op": "observe"})
	if err != nil {
		return Observation{}, err
	}
	var o Observation
	json.Unmarshal(r["home"], &o.Home)
	json.Unmarshal(r["user"], &o.User)
	json.Unmarshal(r["platform"], &o.Platform)
	json.Unmarshal(r["python_version"], &o.PythonVersion)
	json.Unmarshal(r["identity"], &o.Identity)
	json.Unmarshal(r["xdg_config_home"], &o.XDGConfigHome)
	if !path.IsAbs(o.Home) {
		return o, errors.New("invalid target home")
	}
	return o, nil
}
func (t *transport) Read(ctx context.Context, p string) ([]byte, bool, error) {
	r, err := t.call(ctx, map[string]any{"version": 1, "op": "read", "path": p})
	if err != nil {
		return nil, false, err
	}
	var exists bool
	var content string
	if json.Unmarshal(r["exists"], &exists) != nil || json.Unmarshal(r["content_base64"], &content) != nil {
		return nil, false, errors.New("invalid read report")
	}
	b, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		return nil, false, errors.New("invalid read content")
	}
	return b, exists, nil
}
func (t *transport) Apply(ctx context.Context, p string, b []byte, hash string, mode uint32) error {
	if !utf8.Valid(b) {
		return errors.New("prepared content is not UTF-8")
	}
	if mode != 0600 {
		return errors.New("prepared mode must be 0600")
	}
	if !path.IsAbs(p) {
		o, err := t.Observe(ctx)
		if err != nil {
			return err
		}
		p, err = ResolvePath(o.Home, p)
		if err != nil {
			return err
		}
	}
	_, err := t.call(ctx, map[string]any{"version": 1, "op": "write_prepared", "root": "/", "path": strings.TrimPrefix(p, "/"), "format": "text", "expected_sha256": hash, "mode": mode, "content_base64": base64.StdEncoding.EncodeToString(b), "create_parents": true})
	return err
}

// ResolvePath uses the observed canonical target home, never the host home.
func ResolvePath(home, p string) (string, error) {
	if p == "" || strings.ContainsRune(p, 0) {
		return "", errors.New("invalid target path")
	}
	if strings.HasPrefix(path.Base(p), ".lilac-") {
		return "", errors.New("reserved target path")
	}
	for _, s := range strings.Split(p, "/") {
		if s == ".." {
			return "", errors.New("target path traversal")
		}
	}
	if strings.HasPrefix(p, "~/") {
		p = path.Join(home, p[2:])
	} else if !path.IsAbs(p) {
		p = path.Join(home, p)
	}
	if !path.IsAbs(p) {
		return "", errors.New("absolute target home required")
	}
	return path.Clean(p), nil
}

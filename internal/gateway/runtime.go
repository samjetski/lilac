// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"
)

// Runner inherits the invoking environment (including Docker context selection).
// Output is discarded by default: Compose can print secrets.
type Runner interface {
	Run(context.Context, string, string, ...string) error
}
type ProcessRunner struct {
	Output io.Writer // Explicit opt-in to raw Compose output.
}

func (r ProcessRunner) Run(ctx context.Context, dir, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if r.Output != nil {
		cmd.Stdout = r.Output
		cmd.Stderr = r.Output
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd.Run()
}

// Runtime has no persisted control-plane state. Each invocation observes its root.
type Runtime struct {
	Runner   Runner
	HTTP     *http.Client
	Timeout  time.Duration
	Progress func(string)
	Verbose  bool
}

var projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func (r Runtime) Execute(ctx context.Context, dir, action string, dryRun bool) (Report, error) {
	report := Report{Action: action, DryRun: dryRun}
	if r.Timeout < 0 {
		return report, errors.New("gateway timeout must be positive")
	}
	var actions [][]string
	switch action {
	case "start", "apply":
		actions = [][]string{{"up", "-d"}}
	case "reload":
		actions = [][]string{{"restart", "--no-deps", "litellm"}}
	case "stop":
		actions = [][]string{{"down"}}
	case "restart":
		actions = [][]string{{"down"}, {"up", "-d"}}
	case "status":
	default:
		return report, errors.New("unknown gateway action")
	}
	var base, key string
	var err error
	if action != "stop" {
		base, err = URL(dir)
		if err != nil {
			return report, err
		}
		key, err = MasterKey(dir)
		if err != nil {
			return report, err
		}
	}
	if action == "status" {
		report.Ready = r.healthy(ctx, base, key)
		return report, nil
	}
	env, err := environment(dir)
	if err != nil {
		return report, err
	}
	project := env["COMPOSE_PROJECT_NAME"]
	if !projectName.MatchString(project) {
		return report, errors.New("missing or invalid Compose project identity in .env")
	}
	compose, err := readSafe(filepath.Join(dir, "docker-compose.yml"))
	if err != nil {
		return report, err
	}
	if err = ValidateNative(compose); err != nil {
		return report, err
	}
	var native []byte
	if action != "stop" {
		native, err = readSafe(filepath.Join(dir, "litellm-config.yaml"))
		if err != nil {
			return report, err
		}
		if err = ValidateNative(native); err != nil {
			return report, err
		}
		report.Files = []string{"runtime/config/litellm-config.yaml"}
	}
	report.Steps = append(report.Steps, "docker compose config --quiet")
	for _, a := range actions {
		s := "docker compose"
		for _, v := range a {
			s += " " + v
		}
		report.Steps = append(report.Steps, s)
	}
	if dryRun {
		return report, nil
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	runner := r.Runner
	if runner == nil {
		runner = ProcessRunner{}
	}
	prefix := []string{"compose", "--project-name", project, "--env-file", ".env", "-f", "docker-compose.yml"}
	run := func(args ...string) error {
		argv := append(append([]string{}, prefix...), args...)
		if runner.Run(ctx, dir, "docker", argv...) != nil {
			if r.Verbose {
				return errors.New("Docker Compose operation failed")
			}
			return errors.New("Docker Compose operation failed (output suppressed to protect credentials)")
		}
		return nil
	}
	progress := func(message string) {
		if r.Progress != nil {
			r.Progress(message)
		}
	}
	progress("Validating Compose configuration")
	if err = run("config", "--quiet"); err != nil {
		return report, err
	}
	if native != nil {
		progress("Preparing gateway configuration")
		if err = stage(dir, native); err != nil {
			return report, err
		}
	}
	for _, a := range actions {
		switch a[0] {
		case "up":
			progress("Starting gateway containers")
		case "down":
			progress("Stopping gateway containers")
		case "restart":
			progress("Restarting LiteLLM")
		}
		if err = run(a...); err != nil {
			return report, err
		}
	}
	if action == "stop" {
		return report, nil
	}
	progress("Waiting for gateway readiness")
	for {
		if r.healthy(ctx, base, key) {
			report.Ready = true
			return report, nil
		}
		select {
		case <-ctx.Done():
			return report, errors.New("gateway readiness timed out")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (r Runtime) healthy(ctx context.Context, base, key string) bool {
	c, err := NewClient(base, key)
	if err != nil {
		return false
	}
	if r.HTTP != nil {
		c.HTTP = r.HTTP
	}
	_, err = c.request(ctx, "GET", "/health/readiness", key, nil, nil)
	return err == nil
}

func stage(dir string, data []byte) error {
	dir = filepath.Join(dir, "runtime", "config")
	if err := secureDir(dir); err != nil {
		return err
	}
	target := filepath.Join(dir, "litellm-config.yaml")
	if existing, err := readSafe(target); err == nil && bytes.Equal(existing, data) {
		return nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return replaceFile(target, data, 0600, nil)
}

func replaceFile(target string, data []byte, mode os.FileMode, expected []byte) error {
	f, err := os.CreateTemp(filepath.Dir(target), ".stage-*")
	if err != nil {
		return errors.New("create gateway configuration temporary file failed")
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return errors.New("write gateway configuration temporary file failed")
	}
	if expected != nil {
		current, err := readSafe(target)
		if err != nil || !bytes.Equal(current, expected) {
			return errors.New("gateway configuration changed before replacement")
		}
	}
	if err = os.Rename(f.Name(), target); err != nil {
		return errors.New("replace gateway configuration file failed")
	}
	return nil
}

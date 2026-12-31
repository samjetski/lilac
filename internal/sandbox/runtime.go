// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/google/uuid"
)

func run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "sbx", args...)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.New("sbx command failed; check sbx login, runtime and sandbox access")
	}
	return out, nil
}

type Runtime struct {
	Kit Kit
	ID  string
}

type instance struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Mounts []string `json:"mounts"`
}

func lookup(ctx context.Context, name string) (instance, error) {
	var found instance
	out, err := run(ctx, "ls", "--format", "json")
	if err != nil {
		return found, err
	}
	var rows []instance
	if json.Unmarshal(out, &rows) != nil {
		return found, errors.New("invalid sbx inventory")
	}
	for _, row := range rows {
		if row.Name == name {
			id, err := uuid.Parse(row.ID)
			if err != nil || id.String() != row.ID || found.ID != "" {
				return instance{}, errors.New("invalid or ambiguous sbx instance identity")
			}
			found = row
		}
	}
	if found.ID == "" {
		return found, errors.New("prepared sandbox does not exist; create it with the generated kit first")
	}
	return found, nil
}

// CheckCallback checks the live incarnation and writable mounts even on refresh:
// granting the sandbox write access to the host callback or state is unsafe.
func CheckCallback(ctx context.Context, name, id, dir string) error {
	row, err := lookup(ctx, name)
	if err != nil || row.ID != id {
		return errors.New("sandbox incarnation no longer matches")
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	sbx, err := exec.LookPath("sbx")
	if err != nil {
		return err
	}
	for _, mount := range row.Mounts {
		if strings.HasSuffix(mount, ":ro") {
			continue
		}
		src, _, ok := strings.Cut(mount, ":")
		if !ok || !filepath.IsAbs(src) {
			return errors.New("cannot verify sandbox writable mount")
		}
		source, err := filepath.EvalSymlinks(src)
		if err != nil {
			return errors.New("cannot resolve sandbox writable mount")
		}
		for _, p := range []string{dir, bin, sbx, os.TempDir()} {
			absolute, err := filepath.EvalSymlinks(p)
			if err != nil {
				return errors.New("cannot resolve protected host path")
			}
			rel, err := filepath.Rel(source, absolute)
			if err != nil || rel == "." || filepath.IsLocal(rel) {
				return errors.New("sandbox writable mount exposes the host callback, state or temporary directory")
			}
		}
	}
	return nil
}

func Connect(ctx context.Context, k Kit) (Runtime, error) {
	row, err := lookup(ctx, k.Name)
	r := Runtime{Kit: k, ID: row.ID}
	if err != nil {
		return r, err
	}
	out, err := run(ctx, "exec", k.Name, "cat", "/home/agent/.local/state/lilac/sbx/"+k.ID+"/ready")
	if err != nil || string(out) != k.ID {
		return r, errors.New("sandbox does not report successful setup of this kit")
	}
	out, err = run(ctx, "secret", "ls", "--global", "--service", k.Service(), "--json")
	var listing struct {
		Secrets []json.RawMessage `json:"secrets"`
	}
	if err != nil || json.Unmarshal(out, &listing) != nil || listing.Secrets == nil || len(listing.Secrets) != 0 {
		return r, errors.New("cannot establish absence of a global sbx secret for this kit")
	}
	return r, nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func (r Runtime) Register(ctx context.Context, dir, binding string) error {
	executable, err := os.Executable()
	if err != nil {
		return errors.New("cannot resolve host lilac binary")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return errors.New("cannot resolve host state directory")
	}
	callback := quote(executable) + " --dir " + quote(root) + " credential get --binding " + quote(binding) + " --non-interactive --sbx-instance " + quote(r.ID)
	if runtime.GOOS == "linux" {
		address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
		if !strings.HasPrefix(address, "unix:") || strings.ContainsAny(address, ";\r\n") {
			return errors.New("sandbox callback requires a local Secret Service session bus")
		}
		// sandboxd need not have inherited the terminal's bus. This address
		// selects a local socket; never capture the calling environment.
		callback = "/usr/bin/env " + quote("DBUS_SESSION_BUS_ADDRESS="+address) + " " + callback
	}
	if err := CheckCallback(ctx, r.Kit.Name, r.ID, root); err != nil {
		return err
	}
	_, err = run(ctx, "secret", "set", r.Kit.Service(), "--sandbox", r.Kit.Name, "--command", callback, "--refresh", "on-demand")
	return err
}

func (r Runtime) Verify(ctx context.Context) error {
	model := r.Kit.Model
	if r.Kit.Client == "opencode" {
		model = strings.TrimPrefix(model, "lilac/")
	}
	out, err := r.guestCatalogue(ctx, model, false)
	if err != nil || strings.TrimSpace(string(out)) != "listed" {
		return errors.New("could not verify guest model catalogue")
	}
	if row, e := lookup(ctx, r.Kit.Name); e != nil || row.ID != r.ID {
		return errors.New("sandbox instance changed during verification")
	}
	return nil
}

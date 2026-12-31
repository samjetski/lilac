// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/sandbox"
)

func TestSandboxKitFromCLI(t *testing.T) {
	for _, agent := range []string{"opencode", "claude"} {
		t.Run(agent, func(t *testing.T) {
			root := t.TempDir()
			args := []string{"setup", agent, "--sbx", "dev", "--dir", root, "--gateway-url", "https://gateway.example:4000", "--policy-resource", "gateway.example:4000", "--json", "--quiet"}
			d := clientTestDeps(&cliClientTransport{})
			out, err := runClientCLI(d, append(args, "--dry-run")...)
			if err != nil || !strings.Contains(out, `"planned"`) {
				t.Fatalf("preview: %s %v", out, err)
			}
			if files, _ := os.ReadDir(root); len(files) != 0 {
				t.Fatal("dry-run created files")
			}
			out, err = runClientCLI(d, args...)
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Status string
				Kit    sandbox.Kit
			}
			if json.Unmarshal([]byte(out), &report) != nil || report.Status != "prepared" || len(report.Kit.Files) != 1 {
				t.Fatal(out)
			}
			k := report.Kit
			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(home, k.Files[0])
			if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dest, []byte(`{"unrelated":"keep"}`), 0600); err != nil {
				t.Fatal(err)
			}
			python := os.Getenv("PYTHON")
			if python == "" {
				python = "python3"
			}
			hook := filepath.Join(k.Path(root), "kit", "payload", k.ID, "guest.py")
			for i := 0; i < 2; i++ {
				cmd := exec.Command(python, "-IB", hook)
				cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"))
				if b, e := cmd.CombinedOutput(); e != nil {
					t.Fatalf("guest: %s %v", b, e)
				}
			}
			body, err := os.ReadFile(dest)
			if err != nil || !strings.Contains(string(body), "proxy-managed") || !strings.Contains(string(body), `"unrelated":"keep"`) || strings.Contains(string(body), ".lilac-key") {
				t.Fatal("incorrect proxy-managed config", err)
			}
			if b, e := os.ReadFile(filepath.Join(home, ".local/state/lilac/sbx", k.ID, "ready")); e != nil || string(b) != k.ID {
				t.Fatal("missing ready marker")
			}
			if _, err := os.Stat(filepath.Join(root, "state.db")); err == nil {
				t.Fatal("preparation minted state")
			}
		})
	}
}

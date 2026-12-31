// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/gateway"
)

func TestConfigPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LILAC_HOME", "")
	for _, tc := range []struct {
		name, env, dir, want string
	}{
		{"default", "", "", filepath.Join(home, ".lilac")},
		{"environment", filepath.Join(home, "env"), "", filepath.Join(home, "env")},
		{"explicit", filepath.Join(home, "env"), filepath.Join(home, "explicit"), filepath.Join(home, "explicit")},
		{"relative", "", "relative-config", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LILAC_HOME", tc.env)
			want := tc.want
			if want == "" {
				want, _ = filepath.Abs(tc.dir)
			}
			for _, asJSON := range []bool{false, true} {
				var out bytes.Buffer
				cmd := NewCommand("test", &out, &out)
				args := []string{"config", "path"}
				if tc.dir != "" {
					args = append(args, "--dir", tc.dir)
				}
				if asJSON {
					args = append(args, "--json")
				}
				cmd.SetArgs(args)
				if err := cmd.Execute(); err != nil {
					t.Fatal(err)
				}
				expected := map[string]string{
					"preferences": filepath.Join(want, "lilac.yaml"),
					"litellm":     filepath.Join(want, "litellm-config.yaml"),
					"compose":     filepath.Join(want, "docker-compose.yml"),
					"environment": filepath.Join(want, ".env"),
				}
				if asJSON {
					var got map[string]string
					if err := json.Unmarshal(out.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					for key, value := range expected {
						if got[key] != value {
							t.Fatalf("%s: %q != %q", key, got[key], value)
						}
					}
				} else {
					for _, value := range expected {
						if !strings.Contains(out.String(), value+"\n") {
							t.Fatal(out.String())
						}
					}
				}
			}
			if _, err := os.Stat(want); !os.IsNotExist(err) {
				t.Fatalf("config path wrote directory: %v", err)
			}
		})
	}
	var out bytes.Buffer
	cmd := NewCommand("test", &out, &out)
	cmd.SetArgs([]string{"config", "path", "--dir", ""})
	if err := cmd.Execute(); err == nil {
		t.Fatal("accepted empty directory")
	}
}

func TestGatewayOpen(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "gateway")
	if _, err := gateway.Init(dir, gateway.InitOptions{Port: 4567}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LITELLM_PORT", "")
	for _, asJSON := range []bool{false, true} {
		var out bytes.Buffer
		cmd := newGatewayOpen(&options{directory: dir, json: asJSON}, func(_ context.Context, url string) error {
			if url != "http://127.0.0.1:4567/ui" {
				t.Fatalf("wrong browser URL: %s", url)
			}
			return nil
		})
		cmd.SetOut(&out)
		cmd.SetArgs(nil)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if asJSON && !json.Valid(out.Bytes()) {
			t.Fatal(out.String())
		}
	}
	t.Setenv("LITELLM_PORT", "4568")
	wantErr := errors.New("launcher failed")
	cmd := newGatewayOpen(&options{directory: dir}, func(_ context.Context, url string) error {
		if url != "http://127.0.0.1:4568/ui" {
			t.Fatal(url)
		}
		return wantErr
	})
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(nil)
	if err := cmd.Execute(); !errors.Is(err, wantErr) {
		t.Fatalf("lost launch error: %v", err)
	}
	t.Setenv("LITELLM_PORT", "invalid")
	cmd = newGatewayOpen(&options{directory: dir}, func(context.Context, string) error {
		t.Fatal("launched browser with invalid config")
		return nil
	})
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err == nil {
		t.Fatal("accepted invalid port")
	}
}

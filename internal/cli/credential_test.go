// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/spf13/cobra"
)

func credentialCommand(dir string, store func() (secrets.Store, error), args ...string) (string, error) {
	var out bytes.Buffer
	var opts options
	root := &cobra.Command{SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&out)
	root.PersistentFlags().StringVar(&opts.directory, "dir", "", "")
	root.PersistentFlags().BoolVar(&opts.json, "json", false, "")
	root.AddCommand(newCredential(&opts, store))
	base := []string{"credential", "get", "--binding", "binding", "--non-interactive"}
	if dir != "" {
		base = append(base, "--dir", dir)
	}
	root.SetArgs(append(base, args...))
	err := root.Execute()
	return out.String(), err
}

func credentialFixture(t *testing.T, dir string) (string, *secrets.Memory) {
	t.Helper()
	path := filepath.Join(dir, registry.Filename)
	if err := registry.Initialise(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lilac.yaml"), []byte("[invalid yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	m := secrets.NewMemory()
	return path, m
}

func publish(t *testing.T, path string, m *secrets.Memory, key, value string) {
	t.Helper()
	ctx := context.Background()
	a := registry.Active{KeyID: key, Ref: secrets.Ref{Service: "test-service", Account: key}}
	if err := m.Put(ctx, a.Ref, []byte(value)); err != nil {
		t.Fatal(err)
	}
	if err := registry.ChangeActive(ctx, path, "binding", a); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialRotationAndPrecedence(t *testing.T) {
	home := t.TempDir()
	env := t.TempDir()
	explicit := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LILAC_HOME", env)
	m := secrets.NewMemory()
	for _, dir := range []string{filepath.Join(home, ".lilac"), env, explicit} {
		path, _ := credentialFixture(t, dir)
		publish(t, path, m, dir, "token-"+filepath.Base(dir))
	}
	open := func() (secrets.Store, error) { return m, nil }
	for _, tc := range []struct{ arg, want string }{{explicit, explicit}, {"", env}, {"", filepath.Join(home, ".lilac")}} {
		if tc.want == filepath.Join(home, ".lilac") {
			t.Setenv("LILAC_HOME", "")
		}
		out, err := credentialCommand(tc.arg, open)
		if err != nil || out != "token-"+filepath.Base(tc.want) {
			t.Fatalf("output %q error %v", out, err)
		}
	}
	path := filepath.Join(explicit, registry.Filename)
	publish(t, path, m, "rotated", "new-token+=/!")
	out, err := credentialCommand(explicit, open)
	if err != nil || out != "new-token+=/!" {
		t.Fatalf("%q %v", out, err)
	}
	if err := registry.Revoke(context.Background(), path, "binding"); err != nil {
		t.Fatal(err)
	}
	out, err = credentialCommand(explicit, open)
	if out != "" || !errors.Is(err, registry.ErrRevoked) {
		t.Fatalf("%q %v", out, err)
	}
}

func TestCredentialErrorsAreSilent(t *testing.T) {
	dir := t.TempDir()
	path, m := credentialFixture(t, dir)
	open := func() (secrets.Store, error) { return m, nil }
	for _, value := range []string{"", "a b", "a\nb", "a\r", "a\x00b", "a\tb", "a\u00a0b", "\xff"} {
		publish(t, path, m, "key", value)
		out, err := credentialCommand(dir, open)
		if out != "" || err == nil || err.Error() != "credential is not a valid token" {
			t.Fatalf("%q %v", out, err)
		}
	}
	publish(t, path, m, "key", "valid-token")
	for _, failure := range []error{secrets.ErrLocked, secrets.ErrUnavailable, secrets.ErrNotFound, fmt.Errorf("private OS details: %w", secrets.ErrLocked), errors.New("private OS details")} {
		m.SetFailure(failure)
		out, err := credentialCommand(dir, open)
		if out != "" || err == nil || strings.Contains(err.Error(), "private") {
			t.Fatalf("%q %v", out, err)
		}
	}
	m.SetFailure(nil)
	for _, flags := range [][]string{{"--json"}, {"--timeout=0"}, {"--timeout=31s"}, {"--non-interactive=false"}, {"--binding="}, {"--dir="}} {
		out, err := credentialCommand(dir, open, flags...)
		if out != "" || err == nil {
			t.Fatalf("%v: %q %v", flags, out, err)
		}
	}
	out, err := credentialCommand(dir, func() (secrets.Store, error) { return nil, errors.New("private constructor details") })
	if out != "" || !errors.Is(err, secrets.ErrUnavailable) {
		t.Fatalf("%q %v", out, err)
	}
}

type blockedStore struct {
	*secrets.Memory
	release  <-chan struct{}
	finished chan<- struct{}
}

func (s blockedStore) Get(context.Context, secrets.Ref) ([]byte, error) {
	<-s.release
	defer close(s.finished)
	return []byte("late-token"), nil
}

func TestCredentialTimeout(t *testing.T) {
	for _, blockOpen := range []bool{false, true} {
		dir := t.TempDir()
		path, m := credentialFixture(t, dir)
		publish(t, path, m, "key", "token")
		release, finished := make(chan struct{}), make(chan struct{})
		open := func() (secrets.Store, error) {
			if blockOpen {
				<-release
				close(finished)
				return m, nil
			}
			return blockedStore{m, release, finished}, nil
		}
		start := time.Now()
		out, err := credentialCommand(dir, open, "--timeout=50ms")
		close(release)
		<-finished
		if out != "" || !errors.Is(err, errCredentialTimeout) || time.Since(start) > time.Second {
			t.Fatalf("%q %v", out, err)
		}
	}
}

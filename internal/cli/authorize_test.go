// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/spf13/cobra"
)

func authorizeCommand(dir string, auth func(context.Context, secrets.Ref) error, guard func() error, args ...string) (string, error) {
	var out bytes.Buffer
	var opts options
	root := &cobra.Command{SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&out)
	root.PersistentFlags().StringVar(&opts.directory, "dir", "", "")
	root.PersistentFlags().BoolVar(&opts.json, "json", false, "")
	root.AddCommand(newAuthorize(&opts, auth, guard))
	root.SetArgs(append([]string{"authorize", "--dir", dir, "--binding", "binding"}, args...))
	err := root.Execute()
	return out.String(), err
}

func TestAuthorizeExistingBinding(t *testing.T) {
	dir := t.TempDir()
	path, m := credentialFixture(t, dir)
	publish(t, path, m, "existing-key", "private-token")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	active, err := registry.ReadActive(context.Background(), path, "binding")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	out, err := authorizeCommand(dir, func(_ context.Context, ref secrets.Ref) error {
		calls++
		if ref != active.Ref {
			t.Fatalf("wrong reference: %#v", ref)
		}
		return nil
	}, func() error { return nil }, "--json")
	var status map[string]string
	decodeErr := json.Unmarshal([]byte(out), &status)
	if err != nil || calls != 1 || decodeErr != nil || len(status) != 2 || status["status"] != "authorized" || status["binding_id"] != "binding" {
		t.Fatalf("%q %v calls=%d", out, err, calls)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("registry changed", err)
	}
	token, err := credentialCommand(dir, func() (secrets.Store, error) { return m, nil })
	if err != nil || token != "private-token" {
		t.Fatal("credential changed", err)
	}
}

func TestAuthorizeLegacyRegistryReadOnly(t *testing.T) {
	dir := t.TempDir()
	path, _ := credentialFixture(t, dir)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`DROP TABLE clients; DROP TABLE operations; DROP TABLE key_cleanup;
 INSERT INTO bindings(id,key_id,service,account,revoked) VALUES('binding','key','service','account',0);
 PRAGMA user_version=1;`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	_, err = authorizeCommand(dir, func(_ context.Context, ref secrets.Ref) error {
		calls++
		if ref != (secrets.Ref{Service: "service", Account: "account"}) {
			t.Fatal("wrong legacy reference")
		}
		return nil
	}, func() error { return nil })
	if err != nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("legacy registry changed", err)
	}
}

func TestAuthorizeGuardBeforeLookup(t *testing.T) {
	for _, reason := range []string{"SSH", "non-TTY", "wrong console UID"} {
		denied := errors.New(reason)
		out, err := authorizeCommand(t.TempDir(), func(context.Context, secrets.Ref) error { t.Fatal("authorization called"); return nil }, func() error { return denied })
		if out != "" || !errors.Is(err, denied) {
			t.Fatalf("%q %v", out, err)
		}
	}
}

func TestAuthorizeUnavailableBindingAndFlags(t *testing.T) {
	dir := t.TempDir()
	path, m := credentialFixture(t, dir)
	auth := func(context.Context, secrets.Ref) error { t.Fatal("authorization called"); return nil }
	guard := func() error { return nil }
	for _, args := range [][]string{nil, {"--binding="}, {"--timeout=0"}, {"--timeout=11m"}} {
		out, err := authorizeCommand(dir, auth, guard, args...)
		if out != "" || err == nil {
			t.Fatalf("%q %v", out, err)
		}
	}
	publish(t, path, m, "key", "token")
	if err := registry.Revoke(context.Background(), path, "binding"); err != nil {
		t.Fatal(err)
	}
	out, err := authorizeCommand(dir, auth, guard)
	if out != "" || err == nil {
		t.Fatalf("%q %v", out, err)
	}
}

func TestAuthorizeSanitizedError(t *testing.T) {
	dir := t.TempDir()
	path, m := credentialFixture(t, dir)
	publish(t, path, m, "key", "private-token")
	out, err := authorizeCommand(dir, func(context.Context, secrets.Ref) error { return errors.New("private-token native detail") }, func() error { return nil }, "--json")
	if out != "" || !errors.Is(err, secrets.ErrUnavailable) {
		t.Fatalf("%q %v", out, err)
	}
}

func TestAuthorizePreservesNumericSecurityStatusOnly(t *testing.T) {
	dir := t.TempDir()
	path, m := credentialFixture(t, dir)
	publish(t, path, m, "key", "private-token")
	out, err := authorizeCommand(dir, func(context.Context, secrets.Ref) error {
		return fmt.Errorf("private-token native detail: %w", &secrets.SecurityStatusError{Code: -67050})
	}, func() error { return nil })
	if out != "" || !errors.Is(err, secrets.ErrUnavailable) ||
		err.Error() != "credential store unavailable (macOS Security status -67050)" {
		t.Fatalf("unsafe or missing diagnostic: %q %v", out, err)
	}
}

func TestAuthorizeDeadline(t *testing.T) {
	dir := t.TempDir()
	path, m := credentialFixture(t, dir)
	publish(t, path, m, "key", "token")
	release, finished := make(chan struct{}), make(chan struct{})
	start := time.Now()
	out, err := authorizeCommand(dir, func(context.Context, secrets.Ref) error {
		<-release
		close(finished)
		return nil
	}, func() error { return nil }, "--timeout=100ms")
	close(release)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("worker did not finish")
	}
	if out != "" || !errors.Is(err, errAuthorizeTimeout) || time.Since(start) > time.Second {
		t.Fatalf("%q %v", out, err)
	}
}

func TestAuthorizeRegisteredAndSSHRejected(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "test")
	cmd := newCredential(&options{}, func() (secrets.Store, error) { t.Fatal("opened store"); return nil, nil })
	cmd.SetArgs([]string{"authorize", "--binding", "binding"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "local desktop terminal") {
		t.Fatalf("%v", err)
	}
}

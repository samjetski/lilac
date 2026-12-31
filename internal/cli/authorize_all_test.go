// SPDX-License-Identifier: GPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/spf13/cobra"
)

func runAuthorizeAll(t *testing.T, dir string, auth func(context.Context, secrets.Ref) error, flags ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	opts := &options{json: true}
	root := &cobra.Command{SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&out)
	root.PersistentFlags().StringVar(&opts.directory, "dir", "", "")
	root.AddCommand(newAuthorize(opts, auth, func() error { return nil }))
	root.SetArgs(append([]string{"authorize", "--dir", dir, "--all"}, flags...))
	err := root.Execute()
	return out.String(), err
}

func TestAuthorizeAllActiveReadOnly(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "legacy"}[legacy], func(t *testing.T) {
			dir := t.TempDir()
			path, _ := credentialFixture(t, dir)
			ctx := context.Background()
			active := func(key string) registry.Active {
				return registry.Active{KeyID: key, Ref: secrets.Ref{Service: "service", Account: key}}
			}
			for _, b := range []struct{ id, key string }{
				{"a", "old"}, {"a", "current"}, {"b", "current"}, {"c", "denied"}, {"d", "revoked"},
			} {
				if err := registry.ChangeActive(ctx, path, b.id, active(b.key)); err != nil {
					t.Fatal(err)
				}
			}
			if err := registry.Revoke(ctx, path, "d"); err != nil {
				t.Fatal(err)
			}
			if legacy {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec("PRAGMA user_version=1")
				db.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(path)
			calls := []string{}
			out, err := runAuthorizeAll(t, dir, func(_ context.Context, ref secrets.Ref) error {
				calls = append(calls, ref.Account)
				if ref.Account == "denied" {
					return errors.New("secret-raw-native-error")
				}
				return nil
			})
			var report struct {
				Authorized, Failed int
				Results            []authorizationResult
			}
			if err == nil || json.Unmarshal([]byte(out), &report) != nil ||
				report.Authorized != 2 || report.Failed != 1 || len(report.Results) != 3 {
				t.Fatalf("%s %v", out, err)
			}
			if strings.Join(calls, ",") != "current,denied" || strings.Contains(out, "secret") {
				t.Fatalf("unexpected calls/output: %v %s", calls, out)
			}
			after, _ := os.ReadFile(path)
			if !bytes.Equal(before, after) {
				t.Fatal("authorization changed registry")
			}
		})
	}
}

func TestAuthorizeAllEmptyAndFlags(t *testing.T) {
	dir := t.TempDir() + "/missing"
	auth := func(context.Context, secrets.Ref) error { t.Fatal("unexpected authorization"); return nil }
	out, err := runAuthorizeAll(t, dir, auth)
	if err != nil || !strings.Contains(out, `"authorized": 0`) {
		t.Fatalf("%s %v", out, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("created state")
	}
	for _, flags := range [][]string{{"--binding", "binding"}, {"--all=false"}} {
		if _, err := runAuthorizeAll(t, dir, auth, flags...); err == nil {
			t.Fatal("accepted conflicting or false selection", flags)
		}
	}
}

func TestAuthorizeAllDeadlineStopsFurtherPrompts(t *testing.T) {
	dir := t.TempDir()
	path, _ := credentialFixture(t, dir)
	for _, id := range []string{"a", "b"} {
		err := registry.ChangeActive(context.Background(), path, id, registry.Active{
			KeyID: id, Ref: secrets.Ref{Service: "service", Account: id}})
		if err != nil {
			t.Fatal(err)
		}
	}
	release, done := make(chan struct{}), make(chan struct{})
	defer close(release)
	out, err := runAuthorizeAll(t, dir, func(_ context.Context, ref secrets.Ref) error {
		defer close(done)
		if ref.Account != "a" {
			t.Error("started another prompt after deadline")
		}
		<-release
		return nil
	}, "--timeout=100ms")
	if err == nil || !strings.Contains(out, `"status": "not_attempted"`) ||
		!strings.Contains(out, "timed out") {
		t.Fatalf("%s %v", out, err)
	}
	select {
	case <-done:
		t.Fatal("native dialog unexpectedly completed")
	default:
	}
}

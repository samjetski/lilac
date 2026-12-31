// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/samjetski/lilac/internal/secrets"
)

func TestAtomicReplacement(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, path); err != nil {
		t.Fatal(err)
	}
	active := func(i int) Active {
		key := fmt.Sprint(i)
		return Active{KeyID: key, Ref: secrets.Ref{Service: "service-" + key, Account: "account-" + key}}
	}
	if err := ChangeActive(ctx, path, "binding", active(0)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for i := 1; i <= 50; i++ {
			// Concurrent rollback-journal access may fail closed as busy.
			if err := ChangeActive(ctx, path, "binding", active(i)); err != nil && !errors.Is(err, ErrUnavailable) {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 50; i++ {
		a, err := ReadActive(ctx, path, "binding")
		if errors.Is(err, ErrUnavailable) {
			continue
		}
		if err != nil || a.Ref.Service != "service-"+a.KeyID || a.Ref.Account != "account-"+a.KeyID {
			t.Errorf("incomplete reference: %+v %v", a, err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	// URI metacharacters must remain part of the filename.
	path := filepath.Join(t.TempDir(), "private ?#%", Filename)
	if err := Initialise(ctx, path); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{path: 0600, filepath.Dir(path): 0700} {
		st, err := os.Stat(p)
		if err != nil || st.Mode().Perm() != mode {
			t.Fatalf("permissions: %v %v", st, err)
		}
	}
	if err := Initialise(ctx, path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadActive(ctx, path, "binding"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	for _, key := range []string{"old", "new"} {
		a := Active{KeyID: key, Ref: secrets.Ref{Service: "test-service", Account: key}}
		if err := ChangeActive(ctx, path, "binding", a); err != nil {
			t.Fatal(err)
		}
		got, err := ReadActive(ctx, path, "binding")
		if err != nil || got != a {
			t.Fatalf("%+v %v", got, err)
		}
	}
	if err := Revoke(ctx, path, "binding"); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadActive(ctx, path, "binding"); !errors.Is(err, ErrRevoked) {
		t.Fatal(err)
	}
	if err := Revoke(ctx, path, "missing"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
}

func TestInitialiseRetryAndUnknownSchema(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"canceled", "empty-sqlite", "unknown", "future"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), Filename)
			if kind == "canceled" {
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				if err := Initialise(canceled, path); err == nil {
					t.Fatal("canceled setup succeeded")
				}
				if _, err := os.Stat(path); err != nil {
					t.Fatal("expected retryable stub", err)
				}
			} else {
				db, err := open(path, "rwc")
				if err != nil {
					t.Fatal(err)
				}
				statement := "VACUUM"
				if kind == "unknown" {
					statement = "CREATE TABLE unrelated (value TEXT); INSERT INTO unrelated VALUES ('metadata')"
				}
				if kind == "future" {
					statement = "PRAGMA user_version=3"
				}
				if _, err := db.Exec(statement); err != nil {
					t.Fatal(err)
				}
				db.Close()
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			err = Initialise(ctx, path)
			if kind == "unknown" || kind == "future" {
				if !errors.Is(err, ErrVersion) {
					t.Fatal(err)
				}
				after, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("rejected database changed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ReadActive(ctx, path, "missing"); !errors.Is(err, ErrMissing) {
				t.Fatal(err)
			}
		})
	}
}

func TestKeyHistoryAndIdentity(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, path); err != nil {
		t.Fatal(err)
	}
	old := Active{KeyID: "old", Ref: secrets.Ref{Service: "service", Account: "old"}}
	latest := Active{KeyID: "latest", Ref: secrets.Ref{Service: "service", Account: "latest"}}
	for _, a := range []Active{old, latest, latest} {
		if err := ChangeActive(ctx, path, "binding", a); err != nil {
			t.Fatal(err)
		}
	}
	changed := old
	changed.Ref.Account = "different"
	if err := ChangeActive(ctx, path, "binding", changed); !errors.Is(err, ErrKeyIdentity) {
		t.Fatal(err)
	}
	if got, err := ReadActive(ctx, path, "binding"); err != nil || got != latest {
		t.Fatalf("%+v %v", got, err)
	}
	if err := Revoke(ctx, path, "binding"); err != nil {
		t.Fatal(err)
	}
	db, err := open(path, "ro")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("SELECT key_id,service,account FROM binding_keys WHERE binding_id='binding' ORDER BY key_id")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	var got []Active
	for rows.Next() {
		var a Active
		if err := rows.Scan(&a.KeyID, &a.Ref.Service, &a.Ref.Account); err != nil {
			t.Fatal(err)
		}
		got = append(got, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	db.Close()
	if !reflect.DeepEqual(got, []Active{latest, old}) {
		t.Fatalf("history: %+v", got)
	}
	// Force publication failure after the history insert to verify shared rollback.
	db, err = open(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER reject_active BEFORE UPDATE ON bindings BEGIN SELECT RAISE(ABORT, 'test'); END`); err != nil {
		t.Fatal(err)
	}
	if err := ChangeActive(ctx, path, "binding", Active{KeyID: "failed", Ref: old.Ref}); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM binding_keys WHERE key_id='failed'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("failed publication retained history")
	}
	if _, err := ReadActive(ctx, path, "binding"); !errors.Is(err, ErrRevoked) {
		t.Fatal("failed publication changed revocation", err)
	}
}

func TestReaderNeverCreatesOrMigrates(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"absent", "corrupt", "future", "unversioned", "valid", "wal"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, Filename)
			want := ErrUnavailable
			switch kind {
			case "corrupt":
				if err := os.WriteFile(path, []byte("not sqlite"), 0600); err != nil {
					t.Fatal(err)
				}
			case "future", "unversioned", "valid", "wal":
				if err := Initialise(ctx, path); err != nil {
					t.Fatal(err)
				}
				db, err := open(path, "rw")
				if err != nil {
					t.Fatal(err)
				}
				stmt := "PRAGMA user_version=3"
				want = ErrVersion
				if kind == "unversioned" {
					stmt = "PRAGMA user_version=0"
				}
				if kind == "valid" {
					stmt = "PRAGMA user_version=1"
					want = ErrMissing
				}
				if kind == "wal" {
					stmt = "PRAGMA journal_mode=WAL"
					want = ErrUnavailable
				}
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
				db.Close()
			}
			before, _ := os.ReadFile(path)
			entries, _ := os.ReadDir(dir)
			if _, err := ReadActive(ctx, path, "missing"); !errors.Is(err, want) {
				t.Fatalf("got %v want %v", err, want)
			}
			after, _ := os.ReadFile(path)
			afterEntries, _ := os.ReadDir(dir)
			if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(entries, afterEntries) {
				t.Fatal("reader changed files")
			}
		})
	}
	path := filepath.Join(t.TempDir(), "absent", Filename)
	ReadActive(ctx, path, "missing")
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reader created directory")
	}
}

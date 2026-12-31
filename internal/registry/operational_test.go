// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/samjetski/lilac/internal/secrets"
)

func TestExplicitMigrationRetainsReferences(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	db, err := open(file, "rwc")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE bindings(id TEXT PRIMARY KEY NOT NULL,key_id TEXT NOT NULL,service TEXT NOT NULL,account TEXT NOT NULL,revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE binding_keys(binding_id TEXT NOT NULL,key_id TEXT NOT NULL,service TEXT NOT NULL,account TEXT NOT NULL,PRIMARY KEY(binding_id,key_id));
INSERT INTO bindings VALUES('binding','new','service','new',0),('revoked','old','service','old',1);
INSERT INTO binding_keys VALUES('binding','old','service','old'),('binding','new','service','new'),('revoked','old','service','old'); PRAGMA user_version=1;`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(file)
	entries, _ := os.ReadDir(filepath.Dir(file))
	if managed, err := IsKeyManaged(ctx, file, "binding", "old"); err != nil || managed {
		t.Fatalf("schema-1 ownership: %v %v", managed, err)
	}
	if managed, err := IsKeyManaged(ctx, file, "binding", "missing"); !errors.Is(err, ErrMissing) || managed {
		t.Fatalf("schema-1 missing key: %v %v", managed, err)
	}
	if err := MarkKeyManaged(ctx, file, "binding", "old"); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	if a, err := ReadActive(ctx, file, "binding"); err != nil || a.KeyID != "new" {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := ListClients(ctx, file); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	if err := ChangeActive(ctx, file, "binding", Active{KeyID: "other", Ref: secrets.Ref{Service: "s", Account: "a"}}); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(file)
	afterEntries, _ := os.ReadDir(filepath.Dir(file))
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(entries, afterEntries) {
		t.Fatal("schema 1 changed without Initialise")
	}
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"old", "new"} {
		if managed, err := IsKeyManaged(ctx, file, "binding", key); err != nil || managed {
			t.Fatalf("migrated ownership: %v %v", managed, err)
		}
	}
	if a, err := ReadActive(ctx, file, "binding"); err != nil || a.KeyID != "new" {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := ReadActive(ctx, file, "revoked"); !errors.Is(err, ErrRevoked) {
		t.Fatal(err)
	}
	db, err = open(file, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count, v int
	if err := db.QueryRow("SELECT count(*) FROM binding_keys").Scan(&count); err != nil || count != 3 {
		t.Fatalf("history %d %v", count, err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 2 {
		t.Fatalf("version %d %v", v, err)
	}
	if clients, err := ListClients(ctx, file); err != nil || len(clients) != 0 {
		t.Fatalf("%v %v", clients, err)
	}
}

func fixtureClient() ClientRecord {
	return ClientRecord{Kind: "ssh", Target: "ssh://example.invalid", Client: "claude", User: "tester", Home: "/home/tester", SettingsPath: "/home/tester/.claude/settings.json", GatewayURL: "https://gateway.invalid", TargetIdentity: "instance-one"}
}

func TestAttemptsSelectionAndIdentity(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 123, time.UTC)
	r, err := BeginAttempt(ctx, file, fixtureClient(), start)
	if err != nil || r.ID == "" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := BeginAttempt(ctx, file, fixtureClient(), start); !errors.Is(err, ErrAttemptPending) {
		t.Fatal(err)
	}
	if err := FinishAttempt(ctx, file, r.ID, start.Add(-time.Second), true, true, ""); !errors.Is(err, ErrTimestamp) {
		t.Fatal(err)
	}
	if err := FinishAttempt(ctx, file, r.ID, start.Add(time.Second), true, true, ""); err != nil {
		t.Fatal(err)
	}
	r, err = BeginAttempt(ctx, file, fixtureClient(), start.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := FinishAttempt(ctx, file, r.ID, start.Add(3*time.Second), false, false, "write_failed"); err != nil {
		t.Fatal(err)
	}
	got, err := GetClient(ctx, file, r.ID)
	if err != nil || got.Status != "failed" || got.LastError != "write_failed" || !got.LastSuccess.Equal(start.Add(time.Second)) || !got.LastVerified.Equal(start.Add(time.Second)) {
		t.Fatalf("%+v %v", got, err)
	}
	found, err := FindClient(ctx, file, r.Kind, r.Target, r.Client, r.SettingsPath)
	if err != nil || !reflect.DeepEqual(found, got) {
		t.Fatalf("%+v %v", found, err)
	}
	if _, err := BeginAttempt(ctx, file, fixtureClient(), start); !errors.Is(err, ErrTimestamp) {
		t.Fatal(err)
	}
	for _, field := range []string{"identity", "unknown-identity", "user", "id"} {
		changed := fixtureClient()
		want := ErrTargetChanged
		switch field {
		case "identity":
			changed.TargetIdentity = "replacement"
		case "unknown-identity":
			changed.TargetIdentity = ""
		case "user":
			changed.User = "other"
		case "id":
			changed.ID = "different"
			want = ErrInvalid
		}
		if _, err := BeginAttempt(ctx, file, changed, start.Add(4*time.Second)); !errors.Is(err, want) {
			t.Fatalf("%s: %v", field, err)
		}
	}
	other := fixtureClient()
	other.SettingsPath = "/home/other/.claude/settings.json"
	other.User = "other"
	second, err := BeginAttempt(ctx, file, other, start)
	if err != nil || second.ID == r.ID {
		t.Fatalf("%+v %v", second, err)
	}
	list, err := ListClients(ctx, file)
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	if _, err := GetClient(ctx, file, "missing"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	db, err := open(file, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM operations WHERE client_id=?", r.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("operations %d %v", count, err)
	}
}

func TestOperationalReadersDoNotTouchFiles(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"absent", "valid", "corrupt", "future", "wal"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, Filename)
			if kind == "corrupt" {
				if err := os.WriteFile(file, []byte("invalid"), 0600); err != nil {
					t.Fatal(err)
				}
			} else if kind != "absent" {
				if err := Initialise(ctx, file); err != nil {
					t.Fatal(err)
				}
				if kind == "future" || kind == "wal" {
					db, err := open(file, "rw")
					if err != nil {
						t.Fatal(err)
					}
					stmt := "PRAGMA user_version=3"
					if kind == "wal" {
						stmt = "PRAGMA journal_mode=WAL"
					}
					_, err = db.Exec(stmt)
					db.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			before, _ := os.ReadFile(file)
			st, _ := os.Stat(file)
			entries, _ := os.ReadDir(dir)
			_, listErr := ListClients(ctx, file)
			_, getErr := GetClient(ctx, file, "missing")
			_, findErr := FindClient(ctx, file, "ssh", "target", "claude", "/settings.json")
			_, cleanupErr := ListKeyCleanup(ctx, file)
			if kind == "valid" {
				if listErr != nil || cleanupErr != nil || !errors.Is(getErr, ErrMissing) || !errors.Is(findErr, ErrMissing) {
					t.Fatalf("%v %v %v %v", listErr, getErr, findErr, cleanupErr)
				}
			} else if kind == "absent" {
				if listErr != nil || getErr == nil || findErr == nil || cleanupErr == nil {
					t.Fatal("absent reader results")
				}
			} else {
				for _, err := range []error{listErr, getErr, findErr, cleanupErr} {
					if err == nil {
						t.Fatal("invalid registry accepted")
					}
				}
			}
			after, _ := os.ReadFile(file)
			afterST, _ := os.Stat(file)
			afterEntries, _ := os.ReadDir(dir)
			if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(entries, afterEntries) || st != nil && !st.ModTime().Equal(afterST.ModTime()) {
				t.Fatal("reader modified files")
			}
		})
	}
}

func TestPendingCleanupSurvivesFailure(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	old := Active{KeyID: "old", Ref: secrets.Ref{Service: "lilac-test", Account: "old"}}
	if err := ChangeActive(ctx, file, "binding", old); err != nil {
		t.Fatal(err)
	}
	ref := secrets.Ref{Service: "lilac-test", Account: "new"}
	for i := 0; i < 2; i++ {
		if err := RecordKeyCleanup(ctx, file, "binding", "new", ref, "delivery_failed"); err != nil {
			t.Fatal(err)
		}
	}
	if err := RecordKeyCleanup(ctx, file, "binding", "new", old.Ref, "delivery_failed"); !errors.Is(err, ErrKeyIdentity) {
		t.Fatal(err)
	}
	if a, err := ReadActive(ctx, file, "binding"); err != nil || a != old {
		t.Fatalf("%+v %v", a, err)
	}
	list, err := ListKeyCleanup(ctx, file)
	if err != nil || len(list) != 1 || list[0].Ref != ref {
		t.Fatalf("%+v %v", list, err)
	}
	if err := RecordKeyCleanup(ctx, file, "binding", "bad", ref, "raw stderr: secret"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := ResolveKeyCleanup(ctx, file, "binding", "new"); err != nil {
		t.Fatal(err)
	}
	if err := ResolveKeyCleanup(ctx, file, "binding", "new"); err != nil {
		t.Fatal(err)
	}
	if list, err := ListKeyCleanup(ctx, file); err != nil || len(list) != 0 {
		t.Fatalf("%+v %v", list, err)
	}
	db, err := open(file, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM binding_keys WHERE binding_id='binding'").Scan(&count); err != nil || count != 2 {
		t.Fatalf("retained %d %v", count, err)
	}
}

func TestConcurrentAttemptsHaveOneOwner(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := BeginAttempt(ctx, file, fixtureClient(), time.Now())
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	owners := 0
	for err := range results {
		if err == nil {
			owners++
		} else if !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrAttemptPending) {
			t.Fatal(err)
		}
	}
	if owners != 1 {
		t.Fatalf("owners %d", owners)
	}
}

func TestFinishRollbackAndUnpublishedCleanup(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC()
	record := fixtureClient()
	record.TargetIdentity = ""
	r, err := BeginAttempt(ctx, file, record, start)
	if err != nil || r.TargetIdentity != "" {
		t.Fatalf("unknown identity: %+v %v", r, err)
	}
	db, err := open(file, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER reject_finish BEFORE UPDATE ON clients BEGIN SELECT RAISE(ABORT,'private failure detail'); END;
CREATE TRIGGER reject_publish BEFORE INSERT ON bindings BEGIN SELECT RAISE(ABORT,'private failure detail'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := FinishAttempt(ctx, file, r.ID, start.Add(time.Second), true, true, ""); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	got, err := GetClient(ctx, file, r.ID)
	if err != nil || got.Status != "pending" || !got.LastSuccess.IsZero() || !got.LastVerified.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	var status string
	if err := db.QueryRow("SELECT status FROM operations WHERE client_id=?", r.ID).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("journal rollback: %s %v", status, err)
	}
	ref := secrets.Ref{Service: "lilac-test", Account: "retained"}
	if err := ChangeActive(ctx, file, r.ID, Active{KeyID: "new", Ref: ref}); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if err := RecordKeyCleanup(ctx, file, r.ID, "new", ref, "publish_failed"); err != nil {
		t.Fatal(err)
	}
	pending, err := ListKeyCleanup(ctx, file)
	if err != nil || len(pending) != 1 || pending[0].Ref != ref {
		t.Fatalf("%+v %v", pending, err)
	}
	if _, err := ReadActive(ctx, file, r.ID); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
}

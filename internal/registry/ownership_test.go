// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/samjetski/lilac/internal/secrets"
)

func TestKeyOwnershipRetainedAcrossRotation(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if err := Initialise(ctx, file); err != nil {
		t.Fatal(err)
	}
	check := func(binding, key string, want bool, wantErr error) {
		t.Helper()
		got, err := IsKeyManaged(ctx, file, binding, key)
		if got != want || !errors.Is(err, wantErr) {
			t.Fatalf("ownership %s/%s: %v %v", binding, key, got, err)
		}
	}
	if err := MarkKeyManaged(ctx, file, "binding", "generated"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	check("binding", "generated", false, ErrMissing)
	generated := Active{KeyID: "generated", Ref: secrets.Ref{Service: "lilac-test", Account: "generated"}}
	imported := Active{KeyID: "imported", Ref: secrets.Ref{Service: "lilac-test", Account: "imported"}}
	if err := ChangeActive(ctx, file, "binding", generated); err != nil {
		t.Fatal(err)
	}
	check("binding", "generated", false, nil)
	for i := 0; i < 2; i++ {
		if err := MarkKeyManaged(ctx, file, "binding", "generated"); err != nil {
			t.Fatal(err)
		}
	}
	// A repeated publication must not reset the ownership marker.
	for _, active := range []Active{generated, imported} {
		if err := ChangeActive(ctx, file, "binding", active); err != nil {
			t.Fatal(err)
		}
	}
	check("binding", "generated", true, nil)
	check("binding", "imported", false, nil)
	if err := MarkKeyManaged(ctx, file, "other", "generated"); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	if err := RecordKeyCleanup(ctx, file, "binding", generated.KeyID, generated.Ref, "rotation_cleanup"); err != nil {
		t.Fatal(err)
	}
	if err := Revoke(ctx, file, "binding"); err != nil {
		t.Fatal(err)
	}
	check("binding", "generated", true, nil)
	check("binding", "imported", false, nil)
	before, _ := os.ReadFile(file)
	entries, _ := os.ReadDir(filepath.Dir(file))
	check("binding", "generated", true, nil)
	check("binding", "absent", false, ErrMissing)
	after, _ := os.ReadFile(file)
	afterEntries, _ := os.ReadDir(filepath.Dir(file))
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(entries, afterEntries) {
		t.Fatal("ownership reads changed registry files")
	}
}

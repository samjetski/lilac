// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin && cgo

package secrets

import (
	"context"
	"errors"
	"testing"
)

func TestKeychainOperationUIPolicy(t *testing.T) {
	ref := Ref{Service: "test-service", Account: "existing-account"}
	var ops []int
	var policy []bool
	value := []byte("discard-me")
	k := keychain{query: func(_ context.Context, got Ref, op int, _ []byte, ui bool) ([]byte, error) {
		if got != ref {
			t.Fatal("changed reference")
		}
		ops = append(ops, op)
		policy = append(policy, ui)
		if ui {
			return value, ErrLocked
		}
		return nil, nil
	}}
	ctx := context.Background()
	if _, err := k.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := k.Put(ctx, ref, []byte("test")); err != nil {
		t.Fatal(err)
	}
	if err := k.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if err := k.authorize(ctx, ref); !errors.Is(err, ErrLocked) {
		t.Fatal(err)
	}
	if _, err := k.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}
	for i, op := range []int{0, 1, 2, 0, 0} {
		if ops[i] != op || policy[i] != (i == 3) {
			t.Fatalf("operation %d: op %d UI %v", i, ops[i], policy[i])
		}
	}
	for _, b := range value {
		if b != 0 {
			t.Fatal("authorization retained credential bytes")
		}
	}
}

// Status mapping is hermetic: no Security API is called by these tests.
func TestKeychainStatus(t *testing.T) {
	if keychainError(0) != nil {
		t.Fatal("success")
	}
	if !errors.Is(keychainError(-25300), ErrNotFound) {
		t.Fatal("missing")
	}
	if !errors.Is(keychainError(-25308), ErrLocked) {
		t.Fatal("interaction forbidden")
	}
	if !errors.Is(keychainError(-25293), ErrLocked) {
		t.Fatal("authorization")
	}
	if !errors.Is(keychainError(-4), ErrUnavailable) {
		t.Fatal("unavailable")
	}
	for code, err := range map[int]error{-25308: keychainError(-25308), -25293: keychainError(-25293), -25300: keychainError(-25300)} {
		var status *SecurityStatusError
		if !errors.As(SafeStoreError(err), &status) || status.Code != code {
			t.Fatal("lost native status", code)
		}
	}
}

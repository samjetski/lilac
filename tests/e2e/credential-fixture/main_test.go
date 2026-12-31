// SPDX-License-Identifier: GPL-3.0-or-later

//go:build e2e

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
)

func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	s := secrets.NewMemory()
	var current registry.Active
	revoked := false
	fail := false
	r := registryAPI{
		initialise: func(context.Context, string) error { return nil },
		change: func(_ context.Context, _, _ string, a registry.Active) error {
			if fail {
				return errors.New("injected")
			}
			current = a
			revoked = false
			return nil
		},
		read:   func(context.Context, string, string) (registry.Active, error) { return current, nil },
		revoke: func(context.Context, string, string) error { revoked = true; return nil },
	}
	a := registry.Active{KeyID: "one", Ref: secrets.Ref{Service: "fixture", Account: "one"}}
	b := registry.Active{KeyID: "two", Ref: secrets.Ref{Service: "fixture", Account: "two"}}
	for _, token := range [][]byte{nil, []byte(" "), []byte("bad\nvalue"), {0xff}} {
		if put(ctx, r, s, "", "", a, token) == nil {
			t.Fatal("accepted invalid token")
		}
	}
	if err := put(ctx, r, s, "", "", a, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if put(ctx, r, s, "", "", a, []byte("replacement")) == nil {
		t.Fatal("overwrote existing secret")
	}
	fail = true
	if put(ctx, r, s, "", "", b, []byte("second")) == nil {
		t.Fatal("publication unexpectedly passed")
	}
	if _, err := s.Get(ctx, b.Ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal("rollback failed")
	}
	fail = false
	if err := put(ctx, r, s, "", "", b, []byte("second")); err != nil {
		t.Fatal(err)
	}
	if err := remove(ctx, r, s, "", "", a); err != nil || revoked {
		t.Fatal("old deletion revoked current")
	}
	if err := remove(ctx, r, s, "", "", b); err != nil || !revoked {
		t.Fatal("active deletion did not revoke")
	}
}

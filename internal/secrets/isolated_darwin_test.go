// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin && cgo

package secrets

import (
	"context"
	"errors"
	"testing"
)

// No native API is called: invalid handles must never fall back to Open's
// default-store behavior, including after cleanup.
func TestIsolatedInvalidHandleFailsClosed(t *testing.T) {
	for _, closed := range []bool{false, true} {
		f := &isolatedKeychain{closed: closed}
		r := Ref{"test", "test"}
		ctx := context.Background()
		if _, e := f.Get(ctx, r); !errors.Is(e, ErrUnavailable) {
			t.Fatal(e)
		}
		for _, e := range []error{f.Put(ctx, r, nil), f.Delete(ctx, r), f.Lock(), f.Unlock(), f.Reopen()} {
			if !errors.Is(e, ErrUnavailable) {
				t.Fatal(e)
			}
		}
	}
}
func TestIsolatedRejectsRelativeParent(t *testing.T) {
	if _, e := OpenIsolated("relative-parent"); e == nil {
		t.Fatal("relative path accepted")
	}
}

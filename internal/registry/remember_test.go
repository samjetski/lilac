// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/samjetski/lilac/internal/secrets"
)

func TestRememberManagedKey(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), Filename)
	if e := Initialise(ctx, file); e != nil {
		t.Fatal(e)
	}
	imported := Active{KeyID: "imported", Ref: secrets.Ref{Service: "service", Account: "imported"}}
	if e := ChangeActive(ctx, file, "binding", imported); e != nil {
		t.Fatal(e)
	}
	if e := RememberManagedKey(ctx, file, "binding", imported); !errors.Is(e, ErrKeyIdentity) {
		t.Fatal("imported key promoted", e)
	}
	generated := Active{KeyID: "generated", Ref: secrets.Ref{Service: "service", Account: "generated"}}
	for i := 0; i < 2; i++ {
		if e := RememberManagedKey(ctx, file, "binding", generated); e != nil {
			t.Fatal(e)
		}
	}
	if active, e := ReadActive(ctx, file, "binding"); e != nil || active != imported {
		t.Fatal("active reference changed", e)
	}
	if managed, e := IsKeyManaged(ctx, file, "binding", "generated"); e != nil || !managed {
		t.Fatal("ownership not remembered", e)
	}
	generated.Ref.Account = "different"
	if e := RememberManagedKey(ctx, file, "binding", generated); !errors.Is(e, ErrKeyIdentity) {
		t.Fatal("conflicting identity accepted", e)
	}
}

// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
)

type sandboxGateway struct{ *fakeGateway }

func (g sandboxGateway) CheckKey(ctx context.Context, key string) error {
	if key == client.ProxySentinel {
		return &gateway.HTTPError{Status: 401}
	}
	return g.fakeGateway.CheckKey(ctx, key)
}

type sandboxProxy struct{ err error }

func (sandboxProxy) Register(context.Context, string, string) error { return nil }
func (p sandboxProxy) Verify(context.Context) error                 { return p.err }

func TestSandboxGrantLifecycle(t *testing.T) {
	s, g, _, _ := fixture(t)
	s.Gateway = sandboxGateway{g}
	ctx := context.Background()
	k := sandbox.Kit{ID: uuid.NewString(), Name: "same-name", Client: "opencode", Gateway: "http://guest:4000"}
	id := uuid.NewString()
	run := func(rotate bool, p sandboxProxy) (Report, error) {
		return s.ActivateSandbox(ctx, k, id, p, SetupOptions{CreateKey: rotate})
	}
	if _, err := run(false, sandboxProxy{errors.New("failed probe")}); err == nil || g.minted != 1 {
		t.Fatal("failed probe lost intent", err)
	}
	if r, err := run(false, sandboxProxy{}); err != nil || r.KeyAction != "reuse" || g.minted != 1 {
		t.Fatal("failed retry", err)
	}
	if r, err := run(true, sandboxProxy{}); err != nil || r.KeyAction != "rotate" || g.minted != 2 {
		t.Fatal("failed rotation", err)
	}
	if _, err := s.ActivateSandbox(ctx, k, uuid.NewString(), sandboxProxy{}, SetupOptions{}); !errors.Is(err, registry.ErrTargetChanged) {
		t.Fatal("accepted replacement", err)
	}
	for i := 0; i < 2; i++ {
		if err := s.RevokeSandbox(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := registry.ReadActive(ctx, s.db(), k.ID); !errors.Is(err, registry.ErrRevoked) {
		t.Fatal("active callback after revoke", err)
	}
	if _, err := run(false, sandboxProxy{}); err == nil || g.minted != 2 {
		t.Fatal("reactivated revoked service")
	}
}

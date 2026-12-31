// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
)

func TestUnknownIdentityBecomesKnownWithoutRotation(t *testing.T) {
	s, g, tr, o := fixture(t)
	tr.identity = ""
	r, err := s.Setup(context.Background(), tr, o)
	if err != nil || !strings.Contains(strings.Join(r.Warnings, " "), "identity is unknown") {
		t.Fatalf("missing initial warning: %+v %v", r, err)
	}
	tr.identity = "platform-uuid-sha256:" + strings.Repeat("a", 64)
	r, err = s.Setup(context.Background(), tr, o)
	if err != nil {
		t.Fatal(err)
	}
	record, err := s.Inspect(context.Background(), r.Binding)
	if err != nil || record.TargetIdentity != tr.identity {
		t.Fatalf("identity not recorded: %+v %v", record, err)
	}
	r, err = s.Setup(context.Background(), tr, o)
	if err != nil || strings.Contains(strings.Join(r.Warnings, " "), "identity is unknown") || g.minted != 1 {
		t.Fatalf("repeat warning or rotation: %+v %v", r, err)
	}
}

func TestManagedRotationCleansOldKey(t *testing.T) {
	s, g, tr, o := fixture(t)
	ctx := context.Background()
	r, e := s.Setup(ctx, tr, o)
	if e != nil {
		t.Fatal(e)
	}
	old, e := registry.ReadActive(ctx, s.db(), r.Binding)
	if e != nil {
		t.Fatal(e)
	}
	if managed, e := registry.IsKeyManaged(ctx, s.db(), r.Binding, old.KeyID); e != nil || !managed {
		t.Fatal("minted key not marked managed")
	}
	o.CreateKey = true
	r, e = s.Setup(ctx, tr, o)
	if e != nil || g.deleted != 1 {
		t.Fatalf("managed rotation: %v %+v", e, r)
	}
	if _, e = s.Store.Get(ctx, old.Ref); !errors.Is(e, secrets.ErrNotFound) {
		t.Fatal("old native key not deleted")
	}
	current, e := registry.ReadActive(ctx, s.db(), r.Binding)
	if e != nil || current == old {
		t.Fatal("active key not rotated")
	}
	if managed, e := registry.IsKeyManaged(ctx, s.db(), r.Binding, current.KeyID); e != nil || !managed {
		t.Fatal("rotated key not managed")
	}
}

func TestOwnershipMarkerFailureCleansUnusedKey(t *testing.T) {
	s, g, tr, o := fixture(t)
	ctx := context.Background()
	if e := registry.Initialise(ctx, s.db()); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", s.db())
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec(`CREATE TRIGGER reject_managed BEFORE UPDATE OF managed ON binding_keys WHEN NEW.managed=1 BEGIN SELECT RAISE(ABORT, 'secret-trigger-error'); END`)
	db.Close()
	if e != nil {
		t.Fatal(e)
	}
	r, e := s.Setup(ctx, tr, o)
	if e == nil || strings.Contains(e.Error(), "secret") || tr.writes != 0 || tr.verifies != 0 || g.deleted != 1 {
		t.Fatalf("marker failure mishandled: %v", e)
	}
	if _, e = registry.ReadActive(ctx, s.db(), r.Binding); !errors.Is(e, registry.ErrRevoked) {
		t.Fatal("unused binding not revoked")
	}
}

func TestDryRunEffectsMatchApply(t *testing.T) {
	for _, action := range []string{"create", "adopt", "reuse", "rotate"} {
		t.Run(action, func(t *testing.T) {
			s, _, tr, o := fixture(t)
			ctx := context.Background()
			if action == "reuse" || action == "rotate" {
				if _, e := s.Setup(ctx, tr, o); e != nil {
					t.Fatal(e)
				}
			}
			if action == "adopt" {
				tr.files["/home/test/.claude/settings.json"] = []byte(`{"env":{"ANTHROPIC_AUTH_TOKEN":"external-token"}}`)
				o.AdoptKey = true
			}
			o.CreateKey = action == "rotate"
			o.DryRun = true
			dry, e := s.Setup(ctx, tr, o)
			if e != nil {
				t.Fatal(e)
			}
			o.DryRun = false
			applied, e := s.Setup(ctx, tr, o)
			if e != nil {
				t.Fatal(e)
			}
			plannedActions, actualActions := []string{}, []string{}
			for _, effect := range dry.Effects {
				if effect.Status != "planned" {
					t.Fatalf("unexpected dry effect: %+v", effect)
				}
				plannedActions = append(plannedActions, effect.Action)
			}
			for _, effect := range applied.Effects {
				actualActions = append(actualActions, effect.Action)
			}
			if !reflect.DeepEqual(plannedActions, actualActions) {
				t.Fatalf("dry effects %v != apply %v", plannedActions, actualActions)
			}
			if action != "reuse" {
				probe, store := -1, -1
				for i, a := range plannedActions {
					if a == "probe_store" {
						probe = i
					}
					if a == "store_key" {
						store = i
					}
				}
				if probe < 0 || store <= probe {
					t.Fatal("missing store preflight")
				}
			}
			if !strings.Contains(strings.Join(plannedActions, ","), "verify_target_preflight") || !strings.Contains(strings.Join(plannedActions, ","), "verify_target_postwrite") {
				t.Fatal("hidden target verification")
			}
		})
	}
}

type failingReadTarget struct{ *fakeTarget }

func (t failingReadTarget) Read(context.Context, string) ([]byte, bool, error) {
	return nil, false, errors.New("secret-transport-error")
}

func TestPlannerSafeUserErrorsAndMaskedErrors(t *testing.T) {
	for _, kind := range []string{"model", "auth", "parser", "transport"} {
		t.Run(kind, func(t *testing.T) {
			s, g, tr, o := fixture(t)
			var transport client.Transport = tr
			switch kind {
			case "model":
				o.Model = "secret-invalid-model"
			case "auth":
				tr.files["/home/test/.claude/settings.json"] = []byte(`{"apiKeyHelper":"secret-helper"}`)
			case "parser":
				tr.files["/home/test/.claude/settings.json"] = []byte(`{"secret-malformed`)
			case "transport":
				transport = failingReadTarget{tr}
			}
			_, e := s.Setup(context.Background(), transport, o)
			if e == nil || strings.Contains(e.Error(), "secret") || g.minted != 0 {
				t.Fatalf("unsafe planning failure: %v", e)
			}
			var userError *client.UserError
			if kind == "model" || kind == "auth" {
				if !errors.As(e, &userError) {
					t.Fatalf("lost actionable diagnostic: %v", e)
				}
				if kind == "model" && !strings.Contains(e.Error(), "--model") {
					t.Fatal("missing model guidance")
				}
				if kind == "auth" && !strings.Contains(e.Error(), "apiKeyHelper") {
					t.Fatal("missing auth guidance")
				}
			} else if errors.As(e, &userError) || !strings.HasPrefix(e.Error(), "client planning failed;") {
				t.Fatalf("unmasked parser/transport error: %v", e)
			}
		})
	}
}

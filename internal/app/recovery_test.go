// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
)

func pendingAttempt(t *testing.T, s Service, tr *fakeTarget, o SetupOptions) registry.ClientRecord {
	t.Helper()
	ctx := context.Background()
	if e := registry.Initialise(ctx, s.db()); e != nil {
		t.Fatal(e)
	}
	rec, e := registry.BeginAttempt(ctx, s.db(), registry.ClientRecord{Kind: "local", Target: "local", Client: "claude", Home: "/home/test", User: "test", SettingsPath: "/home/test/.claude/settings.json", TargetIdentity: tr.identity, GatewayURL: o.GatewayURL}, s.now())
	if e != nil {
		t.Fatal(e)
	}
	return rec
}

func TestResumePendingAndDryRunImmutability(t *testing.T) {
	s, _, tr, o := fixture(t)
	s.Now = func() time.Time { return time.Unix(1000, 0) }
	rec := pendingAttempt(t, s, tr, o)
	ctx := context.Background()
	if _, e := s.Setup(ctx, tr, o); !errors.Is(e, registry.ErrAttemptPending) {
		t.Fatal(e)
	}
	// Remove the lock created by the preceding mutating call, while unowned.
	if e := os.Remove(filepath.Join(s.Dir, ".setup.lock")); e != nil {
		t.Fatal(e)
	}
	before, e := os.ReadFile(s.db())
	if e != nil {
		t.Fatal(e)
	}
	o.Resume = true
	o.DryRun = true
	r, e := s.Setup(ctx, tr, o)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(strings.Join(r.Warnings, " "), "Resume") {
		t.Fatal("missing recovery preview")
	}
	after, _ := os.ReadFile(s.db())
	if !bytes.Equal(before, after) {
		t.Fatal("dry resume mutated registry")
	}
	if _, e = os.Stat(filepath.Join(s.Dir, ".setup.lock")); !os.IsNotExist(e) {
		t.Fatal("dry resume created lock")
	}
	o.DryRun = false
	r, e = s.Setup(ctx, tr, o)
	if e != nil || r.Binding != rec.ID || r.ClientStatus != "succeeded" {
		t.Fatalf("resume failed: %v %+v", e, r)
	}
}

func TestResumeCannotResetLiveOwner(t *testing.T) {
	s, _, tr, o := fixture(t)
	rec := pendingAttempt(t, s, tr, o)
	unlock, e := lockSetup(s.Dir)
	if e != nil {
		t.Fatal(e)
	}
	defer unlock()
	o.Resume = true
	if _, e = s.Setup(context.Background(), tr, o); !errors.Is(e, ErrSetupBusy) {
		t.Fatal("live owner not protected", e)
	}
	current, e := s.Inspect(context.Background(), rec.ID)
	if e != nil || current.Status != "pending" {
		t.Fatal("live attempt reset", e)
	}
}

func TestPartialRotationRetryCleansSupersededKey(t *testing.T) {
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
	o.CreateKey = true
	tr.failVerify = tr.verifies + 2 // write B, then fail verification
	if _, e = s.Setup(ctx, tr, o); e == nil {
		t.Fatal("expected delivery failure")
	}
	pending, e := registry.ListKeyCleanup(ctx, s.db())
	if e != nil || len(pending) != 1 || pending[0].KeyID != old.KeyID || pending[0].Reason != "superseded_waiting_for_delivery" {
		t.Fatalf("lost obligation: %+v %v", pending, e)
	}
	o.CreateKey = false
	tr.failVerify = 0
	r, e = s.Setup(ctx, tr, o)
	if e != nil || r.KeyAction != "reuse" || g.minted != 2 || g.deleted != 1 {
		t.Fatalf("retry failed: %+v %v", r, e)
	}
	if _, e = s.Store.Get(ctx, old.Ref); !errors.Is(e, secrets.ErrNotFound) {
		t.Fatal("old key not removed", e)
	}
	pending, e = registry.ListKeyCleanup(ctx, s.db())
	if e != nil || len(pending) != 0 {
		t.Fatal("cleanup not resolved", e)
	}
}

type recoveryGateway struct {
	*fakeGateway
	beforeMint func(string)
	aliases    []string
	aliasFail  bool
	checkErr   error
}

func (g *recoveryGateway) GenerateKey(ctx context.Context, alias string) (gateway.Key, error) {
	if g.beforeMint != nil {
		g.beforeMint(alias)
	}
	return g.fakeGateway.GenerateKey(ctx, alias)
}
func (g *recoveryGateway) DeleteKeyAlias(_ context.Context, alias string) error {
	g.aliases = append(g.aliases, alias)
	if g.aliasFail {
		return errors.New("secret-alias-error")
	}
	return nil
}
func (g *recoveryGateway) CheckKey(ctx context.Context, key string) error {
	if g.checkErr != nil && key == "old-native" {
		return g.checkErr
	}
	return g.fakeGateway.CheckKey(ctx, key)
}

func orphanIntent(t *testing.T, s Service, binding string) registry.Active {
	t.Helper()
	id := uuid.NewString()
	a := registry.Active{KeyID: id, Ref: secrets.Ref{Service: "lilac.client." + binding, Account: id}}
	ctx := context.Background()
	if e := registry.RememberManagedKey(ctx, s.db(), binding, a); e != nil {
		t.Fatal(e)
	}
	if e := registry.RecordKeyCleanup(ctx, s.db(), binding, id, a.Ref, "inflight_generation"); e != nil {
		t.Fatal(e)
	}
	return a
}

func TestGenerationIntentAndOrphanAliasResume(t *testing.T) {
	s, g, tr, o := fixture(t)
	ctx := context.Background()
	rec := pendingAttempt(t, s, tr, o)
	orphan := orphanIntent(t, s, rec.ID)
	rg := &recoveryGateway{fakeGateway: g}
	s.Gateway = rg
	rg.beforeMint = func(alias string) {
		rows, e := registry.ListKeyCleanup(ctx, s.db())
		if e != nil {
			t.Fatal(e)
		}
		found := false
		for _, row := range rows {
			if alias == row.Binding+"-"+row.KeyID && row.Reason == "inflight_generation" {
				managed, e := registry.IsKeyManaged(ctx, s.db(), row.Binding, row.KeyID)
				if e != nil || !managed {
					t.Fatal("mint preceded durable ownership")
				}
				found = true
				if _, e = s.Store.Get(ctx, row.Ref); !errors.Is(e, secrets.ErrNotFound) {
					t.Fatal("unexpected native key before generation")
				}
			}
		}
		if !found {
			t.Fatal("mint preceded durable intent")
		}
	}
	o.Resume = true
	if _, e := s.Setup(ctx, tr, o); e != nil {
		t.Fatal(e)
	}
	if len(rg.aliases) != 1 || rg.aliases[0] != rec.ID+"-"+orphan.KeyID {
		t.Fatal("orphan alias not recovered", rg.aliases)
	}
	rows, e := registry.ListKeyCleanup(ctx, s.db())
	if e != nil || len(rows) != 0 {
		t.Fatal("intent unresolved", e)
	}
}

func TestResumeRetainsPublishedGeneration(t *testing.T) {
	s, g, tr, o := fixture(t)
	ctx := context.Background()
	r, e := s.Setup(ctx, tr, o)
	if e != nil {
		t.Fatal(e)
	}
	a, e := registry.ReadActive(ctx, s.db(), r.Binding)
	if e != nil {
		t.Fatal(e)
	}
	if e = registry.RecordKeyCleanup(ctx, s.db(), r.Binding, a.KeyID, a.Ref, "inflight_generation"); e != nil {
		t.Fatal(e)
	}
	rec, e := s.Inspect(ctx, r.Binding)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = registry.BeginAttempt(ctx, s.db(), rec, s.now()); e != nil {
		t.Fatal(e)
	}
	rg := &recoveryGateway{fakeGateway: g}
	s.Gateway = rg
	o.Resume = true
	r, e = s.Setup(ctx, tr, o)
	if e != nil || r.KeyAction != "reuse" || g.minted != 1 || g.deleted != 0 || len(rg.aliases) != 0 {
		t.Fatalf("published key was not retained: %v %+v", e, r)
	}
	rows, e := registry.ListKeyCleanup(ctx, s.db())
	if e != nil || len(rows) != 0 {
		t.Fatal("retained intent unresolved", e)
	}
}

func TestNormalURLUpdateReusesKey(t *testing.T) {
	s, g, tr, o := fixture(t)
	ctx := context.Background()
	r, e := s.Setup(ctx, tr, o)
	if e != nil {
		t.Fatal(e)
	}
	o.GatewayURL = "http://gateway:4001"
	r, e = s.Setup(ctx, tr, o)
	if e != nil || r.KeyAction != "reuse" || g.minted != 1 {
		t.Fatalf("URL update failed: %v %+v", e, r)
	}
	rec, e := s.Inspect(ctx, r.Binding)
	if e != nil || rec.GatewayURL != o.GatewayURL {
		t.Fatal("URL metadata stale", e)
	}
}

func TestCrossGatewayRotationRetainsUncertainOldKey(t *testing.T) {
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
	o.GatewayURL = "http://other-gateway:4000"
	o.CreateKey = true
	if _, e = s.Setup(ctx, tr, o); e != nil {
		t.Fatal(e)
	}
	o.CreateKey = false
	if _, e = s.Setup(ctx, tr, o); e != nil {
		t.Fatal(e)
	}
	if g.deleted != 0 {
		t.Fatal("old key revoked through uncertain gateway")
	}
	if _, e = s.Store.Get(ctx, old.Ref); e != nil {
		t.Fatal("old native key lost")
	}
	rows, e := registry.ListKeyCleanup(ctx, s.db())
	if e != nil || len(rows) != 1 || rows[0].KeyID != old.KeyID || rows[0].Reason != "cleanup_gateway_unknown" {
		t.Fatalf("lost gateway uncertainty: %+v %v", rows, e)
	}
}

func TestUnusableAliasCleanerRetainsIntent(t *testing.T) {
	for _, kind := range []string{"unsupported", "failed"} {
		t.Run(kind, func(t *testing.T) {
			s, g, tr, o := fixture(t)
			ctx := context.Background()
			rec := pendingAttempt(t, s, tr, o)
			old := orphanIntent(t, s, rec.ID)
			if kind == "failed" {
				s.Gateway = &recoveryGateway{fakeGateway: g, aliasFail: true}
			}
			o.Resume = true
			r, e := s.Setup(ctx, tr, o)
			if e != nil {
				t.Fatal(e)
			}
			rows, e := registry.ListKeyCleanup(ctx, s.db())
			if e != nil || len(rows) != 1 || rows[0].KeyID != old.KeyID {
				t.Fatal("orphan intent lost", e)
			}
			if !strings.Contains(strings.Join(r.Warnings, " "), "alias cleanup") {
				t.Fatal("missing alias cleanup warning")
			}
		})
	}
}

func TestLockFileValidationAndPermissions(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	unlock, e := lockSetup(root)
	if e != nil {
		t.Fatal(e)
	}
	unlock()
	for _, p := range []struct {
		path string
		mode os.FileMode
	}{{root, 0700}, {filepath.Join(root, ".setup.lock"), 0600}} {
		info, e := os.Stat(p.path)
		if e != nil || info.Mode().Perm() != p.mode {
			t.Fatalf("insecure permissions: %s %v", p.path, e)
		}
	}
	lock := filepath.Join(root, ".setup.lock")
	if e = os.Chmod(root, 0777); e != nil {
		t.Fatal(e)
	}
	if release, e := lockSetup(root); !errors.Is(e, ErrSetupLockUnavailable) {
		if release != nil {
			release()
		}
		t.Fatal("writable state root accepted", e)
	}
	if e = os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(lock, 0644); e != nil {
		t.Fatal(e)
	}
	if release, e := lockSetup(root); !errors.Is(e, ErrSetupLockUnavailable) {
		if release != nil {
			release()
		}
		t.Fatal("nonprivate lock accepted", e)
	}
	if e = os.Remove(lock); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(filepath.Join(root, "elsewhere"), lock); e != nil {
		t.Fatal(e)
	}
	if release, e := lockSetup(root); !errors.Is(e, ErrSetupLockUnavailable) {
		if release != nil {
			release()
		}
		t.Fatal("symlink lock accepted", e)
	}
}

type selectiveDeleteStore struct {
	secrets.Store
	ref  secrets.Ref
	fail bool
}

type boundedCleanupGateway struct {
	*fakeGateway
	t *testing.T
}

func (g boundedCleanupGateway) DeleteKey(ctx context.Context, key string) error {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 30*time.Second {
		g.t.Error("post-write cleanup has no bounded grace period")
	}
	return g.fakeGateway.DeleteKey(ctx, key)
}

func TestSuccessfulRotationBoundsCleanup(t *testing.T) {
	s, g, tr, o := fixture(t)
	s.Gateway = boundedCleanupGateway{g, t}
	if _, err := s.Setup(context.Background(), tr, o); err != nil {
		t.Fatal(err)
	}
	o.CreateKey = true
	if _, err := s.Setup(context.Background(), tr, o); err != nil {
		t.Fatal(err)
	}
	if g.deleted != 1 {
		t.Fatal("old key was not cleaned up")
	}
}

func (s *selectiveDeleteStore) Delete(ctx context.Context, r secrets.Ref) error {
	if s.fail && r == s.ref {
		return secrets.ErrLocked
	}
	return s.Store.Delete(ctx, r)
}

func TestNativeDeleteRetrySkipsGatewayDeletion(t *testing.T) {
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
	store := &selectiveDeleteStore{Store: s.Store, ref: old.Ref, fail: true}
	s.Store = store
	o.CreateKey = true
	if _, e = s.Setup(ctx, tr, o); e != nil {
		t.Fatal(e)
	}
	if g.deleted != 1 {
		t.Fatal("missing gateway deletion")
	}
	store.fail = false
	o.CreateKey = false
	if _, e = s.Setup(ctx, tr, o); e != nil {
		t.Fatal(e)
	}
	if g.deleted != 1 {
		t.Fatal("redundant gateway deletion")
	}
	rows, e := registry.ListKeyCleanup(ctx, s.db())
	if e != nil || len(rows) != 0 {
		t.Fatal("native cleanup unresolved", e)
	}
}

func TestCleanupDistinguishesRevocationAndNetwork(t *testing.T) {
	for _, kind := range []string{"401", "403", "network"} {
		t.Run(kind, func(t *testing.T) {
			s, g, tr, o := fixture(t)
			ctx := context.Background()
			r, e := s.Setup(ctx, tr, o)
			if e != nil {
				t.Fatal(e)
			}
			old := orphanIntent(t, s, r.Binding)
			if e = s.Store.Put(ctx, old.Ref, []byte("old-native")); e != nil {
				t.Fatal(e)
			}
			rg := &recoveryGateway{fakeGateway: g, checkErr: errors.New("network-secret")}
			if kind == "401" {
				rg.checkErr = &gateway.HTTPError{Status: 401}
			}
			if kind == "403" {
				rg.checkErr = &gateway.HTTPError{Status: 403}
			}
			s.Gateway = rg
			if _, e = s.Setup(ctx, tr, o); e != nil {
				t.Fatal(e)
			}
			rows, e := registry.ListKeyCleanup(ctx, s.db())
			if e != nil {
				t.Fatal(e)
			}
			if kind == "network" {
				if len(rows) != 1 {
					t.Fatal("network error lost cleanup")
				}
			} else if len(rows) != 0 {
				t.Fatal("revoked key not cleaned")
			}
			if g.deleted != 0 {
				t.Fatal("unnecessary or unsafe deletion")
			}
		})
	}
}

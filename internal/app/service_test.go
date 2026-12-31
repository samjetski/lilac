// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/model"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/samjetski/lilac/internal/targetio"
)

type fakeGateway struct {
	minted, deleted, checked int
	bad, deleteFail          bool
}

func (g *fakeGateway) Catalogue(context.Context) (gateway.Catalogue, error) {
	return gateway.Catalogue{Models: []model.Model{{ID: "chat", ContextTokens: 1000}, {ID: "embedding", Mode: "embedding"}}}, nil
}
func (g *fakeGateway) GenerateKey(context.Context, string) (gateway.Key, error) {
	g.minted++
	return gateway.Key{Value: "secret-minted-" + strings.Repeat("x", g.minted), ID: "must-not-persist-token-hash"}, nil
}
func (g *fakeGateway) CheckKey(context.Context, string) error {
	g.checked++
	if g.bad {
		return errors.New("secret-error")
	}
	return nil
}
func (g *fakeGateway) DeleteKey(context.Context, string) error {
	g.deleted++
	if g.deleteFail {
		return errors.New("secret-error")
	}
	return nil
}

type fakeTarget struct {
	files                                   map[string][]byte
	writes, failWrite, verifies, failVerify int
	identity                                string
}

func (t *fakeTarget) Observe(context.Context) (targetio.Observation, error) {
	return targetio.Observation{Home: "/home/test", User: "test", Identity: t.identity}, nil
}
func (t *fakeTarget) Read(_ context.Context, p string) ([]byte, bool, error) {
	b, ok := t.files[p]
	return bytes.Clone(b), ok, nil
}
func (t *fakeTarget) Apply(_ context.Context, p string, b []byte, _ string, _ uint32) error {
	t.writes++
	if t.writes == t.failWrite {
		return errors.New("secret-error")
	}
	t.files[p] = bytes.Clone(b)
	return nil
}
func (t *fakeTarget) Verify(context.Context, string, string) error {
	t.verifies++
	if t.verifies == t.failVerify {
		return errors.New("secret-error")
	}
	return nil
}
func fixture(t *testing.T) (Service, *fakeGateway, *fakeTarget, SetupOptions) {
	t.Helper()
	g := &fakeGateway{}
	tr := &fakeTarget{files: map[string][]byte{}, identity: "machine-1"}
	return Service{Dir: filepath.Join(t.TempDir(), "state"), Gateway: g, Store: secrets.NewMemory()}, g, tr, SetupOptions{Target: client.Target{Kind: "local"}, GatewayURL: "http://gateway:4000"}
}
func TestDryRunAndRepeat(t *testing.T) {
	s, g, tr, o := fixture(t)
	o.DryRun = true
	r, e := s.Setup(context.Background(), tr, o)
	if e != nil {
		t.Fatal(e)
	}
	if r.KeyAction != "create" || g.minted != 0 || tr.writes != 0 || tr.verifies != 0 {
		t.Fatalf("dry run effects: %+v", r)
	}
	if _, e := os.Stat(s.Dir); !os.IsNotExist(e) {
		t.Fatal("dry run created state")
	}
	o.DryRun = false
	r, e = s.Setup(context.Background(), tr, o)
	if e != nil {
		t.Fatal(e)
	}
	if r.Target.Name != "local" || r.ClientStatus != "succeeded" {
		t.Fatalf("bad report: %+v", r)
	}
	writes := tr.writes
	r, e = s.Setup(context.Background(), tr, o)
	if e != nil {
		t.Fatal(e)
	}
	if g.minted != 1 || tr.writes != writes || r.KeyAction != "reuse" || r.Files[0].Changed {
		t.Fatal("repeat was not idempotent")
	}
	b, _ := json.Marshal(r)
	if bytes.Contains(b, []byte("secret-minted")) {
		t.Fatal("report leaked key")
	}
	b, e = os.ReadFile(s.db())
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(b, []byte("secret-minted")) || bytes.Contains(b, []byte("must-not-persist")) {
		t.Fatal("registry leaked credential")
	}
}

func TestOpenCodePartialApplyRetainsKeyForRetry(t *testing.T) {
	s, g, tr, opts := fixture(t)
	ctx := context.Background()
	opts.Client = "opencode"
	opts.Target.Settings = "~/config/opencode.jsonc"
	const settings = "/home/test/config/opencode.jsonc"
	tr.files[settings] = []byte(`{"providers":{"other":{"headers":{"private":"SECRET-user-value"}}}}`)
	tr.failWrite = 2 // Sidecar published, configuration still untouched.
	if _, err := s.Setup(ctx, tr, opts); err == nil || g.deleted != 0 {
		t.Fatal("partial apply lost the retained credential")
	}
	key := tr.files[settings+".lilac-key"]
	if len(key) == 0 {
		t.Fatal("missing sidecar")
	}
	r, err := s.Setup(ctx, tr, opts)
	if err != nil || r.KeyAction != "reuse" || g.minted != 1 {
		t.Fatalf("retry failed: %v", err)
	}
	b, _ := json.Marshal(r)
	if bytes.Contains(b, key) || bytes.Contains(tr.files[settings], key) || bytes.Contains(b, []byte("SECRET-user-value")) {
		t.Fatal("credential or unrelated configuration leaked")
	}
	record, err := s.Inspect(ctx, r.Binding)
	if err != nil || record.Client != "opencode" || record.SettingsPath != settings {
		t.Fatal("wrong binding recorded")
	}
	writes := tr.writes
	if _, err := s.Setup(ctx, tr, opts); err != nil || tr.writes != writes {
		t.Fatal("repeat modified files")
	}
	if _, err := registry.BeginAttempt(ctx, s.db(), record, s.attemptTime(record.LastAttempt)); err != nil {
		t.Fatal(err)
	}
	opts.Resume = true
	if resumed, err := s.Setup(ctx, tr, opts); err != nil || resumed.Binding != record.ID || tr.writes != writes || g.minted != 1 {
		t.Fatalf("resume did not reuse the original OpenCode plan and credential: %v", err)
	}
}
func TestPlanAndStoreFailuresBeforeMint(t *testing.T) {
	for _, kind := range []string{"source", "store"} {
		t.Run(kind, func(t *testing.T) {
			s, g, tr, o := fixture(t)
			if kind == "source" {
				o.Sources = []string{filepath.Join(t.TempDir(), "missing")}
			} else {
				s.Store.(*secrets.Memory).SetFailure(secrets.ErrLocked)
			}
			_, e := s.Setup(context.Background(), tr, o)
			if e == nil || g.minted != 0 || tr.writes != 0 {
				t.Fatal("failure did not precede effects")
			}
		})
	}
}
func TestUnusedCleanupAndTracking(t *testing.T) {
	for _, cleanupFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "pending"}[cleanupFails], func(t *testing.T) {
			s, g, tr, o := fixture(t)
			tr.failVerify = 1
			g.deleteFail = cleanupFails
			r, e := s.Setup(context.Background(), tr, o)
			if e == nil || g.deleted != 1 || tr.writes != 0 {
				t.Fatal("unused key was not cleaned")
			}
			rec, e := s.Inspect(context.Background(), r.Binding)
			if e != nil || rec.Status != "failed" || !rec.LastSuccess.IsZero() || rec.LastAttempt.IsZero() {
				t.Fatalf("bad attempt: %+v %v", rec, e)
			}
			pending, e := registry.ListKeyCleanup(context.Background(), s.db())
			if e != nil {
				t.Fatal(e)
			}
			if cleanupFails {
				if len(pending) != 1 {
					t.Fatal("missing cleanup")
				}
				if _, e := s.Store.Get(context.Background(), pending[0].Ref); e != nil {
					t.Fatal("lost cleanup value")
				}
			} else {
				if len(pending) != 0 {
					t.Fatal("unexpected pending")
				}
				if _, e := registry.ReadActive(context.Background(), s.db(), r.Binding); !errors.Is(e, registry.ErrRevoked) {
					t.Fatal("unused binding not revoked")
				}
			}
		})
	}
}
func TestPartialWriteRetainsKey(t *testing.T) {
	s, g, tr, o := fixture(t)
	src := t.TempDir()
	src, _ = filepath.EvalSymlinks(src)
	if e := os.WriteFile(filepath.Join(src, "z.txt"), []byte("instructions"), 0600); e != nil {
		t.Fatal(e)
	}
	o.Sources = []string{src}
	tr.failWrite = 2
	r, e := s.Setup(context.Background(), tr, o)
	if e == nil || g.deleted != 0 {
		t.Fatal("partial key was deleted")
	}
	rec, e := s.Inspect(context.Background(), r.Binding)
	if e != nil || rec.Status != "failed" || !rec.LastSuccess.IsZero() {
		t.Fatal("incorrect success timestamp")
	}
	if _, e := registry.ReadActive(context.Background(), s.db(), r.Binding); e != nil {
		t.Fatal(e)
	}
	tr.failWrite = 0
	if _, e = s.Setup(context.Background(), tr, o); e != nil {
		t.Fatal(e)
	}
	if g.minted != 1 {
		t.Fatal("retry minted a new key")
	}
}
func TestExplicitAdoptionAndRotation(t *testing.T) {
	s, g, tr, o := fixture(t)
	tr.files["/home/test/.claude/settings.json"] = []byte(`{"env":{"ANTHROPIC_AUTH_TOKEN":"external-token"}}`)
	if _, e := s.Setup(context.Background(), tr, o); e == nil || g.checked != 0 || g.minted != 0 {
		t.Fatal("implicitly used existing token")
	}
	o.AdoptKey = true
	r, e := s.Setup(context.Background(), tr, o)
	if e != nil || r.KeyAction != "adopt" || g.minted != 0 {
		t.Fatalf("adoption: %v", e)
	}
	external, e := registry.ReadActive(context.Background(), s.db(), r.Binding)
	if e != nil {
		t.Fatal(e)
	}
	if managed, e := registry.IsKeyManaged(context.Background(), s.db(), r.Binding, external.KeyID); e != nil || managed {
		t.Fatal("adopted key must remain unmanaged")
	}
	o.AdoptKey = false
	g.bad = true
	if _, e = s.Setup(context.Background(), tr, o); e == nil || g.minted != 0 {
		t.Fatal("invalid key silently replaced")
	}
	o.CreateKey = true
	s.Store.(*secrets.Memory).SetFailure(secrets.ErrLocked)
	if _, e = s.Setup(context.Background(), tr, o); !errors.Is(e, ErrStoreAuthorization) || g.minted != 0 {
		t.Fatal("rotation bypassed native permission")
	}
	s.Store.(*secrets.Memory).SetFailure(nil)
	g.bad = false
	r, e = s.Setup(context.Background(), tr, o)
	if e != nil || r.KeyAction != "rotate" || g.minted != 1 || g.deleted != 0 {
		t.Fatalf("rotation: %v %+v", e, r)
	}
	value, e := s.Store.Get(context.Background(), external.Ref)
	if e != nil || string(value) != "external-token" {
		t.Fatal("external native key lost")
	}
	if managed, e := registry.IsKeyManaged(context.Background(), s.db(), r.Binding, external.KeyID); e != nil || managed {
		t.Fatal("external history lost or incorrectly marked managed")
	}
	if !strings.Contains(strings.Join(r.Warnings, " "), "unknown or external ownership") {
		t.Fatal("missing ownership warning")
	}
	pending, e := registry.ListKeyCleanup(context.Background(), s.db())
	if e != nil || len(pending) != 0 {
		t.Fatal("external key scheduled for cleanup")
	}
}

func TestForegroundRetainedKeyRetry(t *testing.T) {
	s, g, tr, o := fixture(t)
	ctx := context.Background()
	first, err := s.Setup(ctx, tr, o)
	if err != nil {
		t.Fatal(err)
	}
	active, err := registry.ReadActive(ctx, s.db(), first.Binding)
	if err != nil {
		t.Fatal(err)
	}
	value, err := s.Store.Get(ctx, active.Ref)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	o.ReadWithUI = func(_ context.Context, ref secrets.Ref) ([]byte, error) {
		calls++
		if ref != active.Ref {
			t.Fatal("requested UI for wrong item")
		}
		return value, nil
	}
	store := s.Store.(*secrets.Memory)
	store.SetFailure(secrets.ErrLocked)
	o.DryRun = true
	if _, err := s.Setup(ctx, tr, o); err != nil || calls != 0 {
		t.Fatalf("dry run: calls=%d err=%v", calls, err)
	}
	o.DryRun = false
	store.SetFailure(secrets.ErrNotFound)
	if _, err := s.Setup(ctx, tr, o); err == nil || calls != 0 {
		t.Fatalf("missing item: calls=%d err=%v", calls, err)
	}
	store.SetFailure(secrets.ErrLocked)
	r, err := s.Setup(ctx, tr, o)
	if err != nil || calls != 1 || r.KeyAction != "reuse" || g.minted != 1 {
		t.Fatalf("foreground retry: calls=%d action=%s err=%v", calls, r.KeyAction, err)
	}
}
func TestAdoptionFailureNeverRevokesExternal(t *testing.T) {
	s, g, tr, o := fixture(t)
	tr.files["/home/test/.claude/settings.json"] = []byte(`{"env":{"ANTHROPIC_AUTH_TOKEN":"external-token"}}`)
	tr.failVerify = 1
	o.AdoptKey = true
	if _, e := s.Setup(context.Background(), tr, o); e == nil || g.deleted != 0 {
		t.Fatal("adopted token revoked")
	}
}
func TestIdentityAndBlockedDryReuse(t *testing.T) {
	s, g, tr, o := fixture(t)
	if _, e := s.Setup(context.Background(), tr, o); e != nil {
		t.Fatal(e)
	}
	s.Store.(*secrets.Memory).SetFailure(secrets.ErrLocked)
	o.DryRun = true
	r, e := s.Setup(context.Background(), tr, o)
	if e != nil || r.KeyAction != "blocked_reuse" {
		t.Fatalf("blocked dry run: %v", e)
	}
	tr.identity = "replacement"
	o.DryRun = false
	if _, e := s.Setup(context.Background(), tr, o); !errors.Is(e, ErrTargetChanged) || g.minted != 1 {
		t.Fatal("target change not rejected")
	}
}
func TestRecursiveRedaction(t *testing.T) {
	b, _ := json.Marshal(redactedJSON([]byte(`{"nested":[{"PASSWORD":"hidden","api_key":"hidden","custom_headers":"hidden","url":"https://u:hidden@example.org/path?token=hidden"}],"authorization":"hidden"}`)))
	if bytes.Contains(b, []byte("hidden")) || bytes.Contains(b, []byte("u:")) {
		t.Fatalf("redaction failed: %s", b)
	}
}

func TestFailedRotationRestoresOldReference(t *testing.T) {
	s, g, tr, o := fixture(t)
	r, e := s.Setup(context.Background(), tr, o)
	if e != nil {
		t.Fatal(e)
	}
	old, e := registry.ReadActive(context.Background(), s.db(), r.Binding)
	if e != nil {
		t.Fatal(e)
	}
	o.CreateKey = true
	tr.failVerify = tr.verifies + 1
	if _, e = s.Setup(context.Background(), tr, o); e == nil {
		t.Fatal("expected preflight failure")
	}
	a, e := registry.ReadActive(context.Background(), s.db(), r.Binding)
	if e != nil || a != old {
		t.Fatalf("old reference not restored: %v", e)
	}
	if _, e = s.Store.Get(context.Background(), old.Ref); e != nil {
		t.Fatal("old key lost")
	}
	if g.deleted != 1 {
		t.Fatal("unused new key not deleted")
	}
	pending, e := registry.ListKeyCleanup(context.Background(), s.db())
	if e != nil || len(pending) != 0 {
		t.Fatal("restored old key left scheduled for cleanup", e)
	}
}

func TestPostWriteVerificationFailure(t *testing.T) {
	s, g, tr, o := fixture(t)
	tr.failVerify = 2
	r, e := s.Setup(context.Background(), tr, o)
	if e == nil || r.Verification.Status != "failed" || g.deleted != 0 {
		t.Fatal("post-write failure mishandled")
	}
	rec, e := s.Inspect(context.Background(), r.Binding)
	if e != nil || rec.Status != "failed" || !rec.LastSuccess.IsZero() || !rec.LastVerified.IsZero() {
		t.Fatalf("incorrect timestamps: %+v %v", rec, e)
	}
}

func TestRotationCleanupFailureRetainsHistory(t *testing.T) {
	s, g, tr, o := fixture(t)
	r, e := s.Setup(context.Background(), tr, o)
	if e != nil {
		t.Fatal(e)
	}
	old, e := registry.ReadActive(context.Background(), s.db(), r.Binding)
	if e != nil {
		t.Fatal(e)
	}
	g.deleteFail = true
	o.CreateKey = true
	r, e = s.Setup(context.Background(), tr, o)
	if e != nil || r.ClientStatus != "succeeded" {
		t.Fatal(e)
	}
	pending, e := registry.ListKeyCleanup(context.Background(), s.db())
	if e != nil || len(pending) != 1 || pending[0].Ref != old.Ref {
		t.Fatal("missing old cleanup reference")
	}
	if _, e = s.Store.Get(context.Background(), old.Ref); e != nil {
		t.Fatal("old value lost")
	}
}

type readOnlyStore struct {
	secrets.Store
	t *testing.T
}

func (s readOnlyStore) Put(context.Context, secrets.Ref, []byte) error {
	s.t.Fatal("dry run wrote native store")
	return nil
}
func (s readOnlyStore) Delete(context.Context, secrets.Ref) error {
	s.t.Fatal("dry run deleted native secret")
	return nil
}

func TestDryRunExistingDoesNotMutate(t *testing.T) {
	s, g, tr, o := fixture(t)
	if _, e := s.Setup(context.Background(), tr, o); e != nil {
		t.Fatal(e)
	}
	before, e := os.ReadFile(s.db())
	if e != nil {
		t.Fatal(e)
	}
	s.Store = readOnlyStore{s.Store, t}
	o.DryRun = true
	r, e := s.Setup(context.Background(), tr, o)
	if e != nil || r.KeyAction != "reuse" {
		t.Fatal(e)
	}
	after, e := os.ReadFile(s.db())
	if e != nil || !bytes.Equal(before, after) || tr.writes != 1 || g.minted != 1 {
		t.Fatal("dry run mutated state")
	}
}

func TestLegacyDryRunAndMigration(t *testing.T) {
	s, _, tr, o := fixture(t)
	if e := registry.Initialise(context.Background(), s.db()); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", s.db())
	if e != nil {
		t.Fatal(e)
	}
	_, e = db.Exec("DROP TABLE operations; DROP TABLE clients; DROP TABLE key_cleanup; ALTER TABLE binding_keys DROP COLUMN managed; PRAGMA user_version=1;")
	db.Close()
	if e != nil {
		t.Fatal(e)
	}
	before, e := os.ReadFile(s.db())
	if e != nil {
		t.Fatal(e)
	}
	o.DryRun = true
	r, e := s.Setup(context.Background(), tr, o)
	if e != nil || !r.MigrationNeeded {
		t.Fatalf("legacy dry run: %v", e)
	}
	after, e := os.ReadFile(s.db())
	if e != nil || !bytes.Equal(before, after) {
		t.Fatal("dry run migrated registry")
	}
	o.DryRun = false
	r, e = s.Setup(context.Background(), tr, o)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Inspect(context.Background(), r.Binding); e != nil {
		t.Fatal(e)
	}
}

type gatedTarget struct {
	*fakeTarget
	entered chan struct{}
	release chan struct{}
	first   bool
}

func (t *gatedTarget) Verify(ctx context.Context, url, key string) error {
	if !t.first {
		t.first = true
		close(t.entered)
		select {
		case <-t.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return t.fakeTarget.Verify(ctx, url, key)
}
func TestPendingAttemptRejectsConcurrentSetup(t *testing.T) {
	s, g, tr, o := fixture(t)
	gated := &gatedTarget{fakeTarget: tr, entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, e := s.Setup(context.Background(), gated, o); done <- e }()
	<-gated.entered
	_, e := s.Setup(context.Background(), tr, o)
	close(gated.release)
	firstErr := <-done
	if !errors.Is(e, ErrSetupBusy) || firstErr != nil || g.minted != 1 {
		t.Fatalf("concurrent setup: second=%v first=%v minted=%d", e, firstErr, g.minted)
	}
}

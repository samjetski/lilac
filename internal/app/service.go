// SPDX-License-Identifier: GPL-3.0-or-later

// Package app connects planning, gateway credentials, native storage and the
// operational registry. Callers supply already-resolved preferences.
package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
	"github.com/samjetski/lilac/internal/targetio"
)

type GatewayAPI interface {
	Catalogue(context.Context) (gateway.Catalogue, error)
	GenerateKey(context.Context, string) (gateway.Key, error)
	CheckKey(context.Context, string) error
	DeleteKey(context.Context, string) error
}
type Service struct {
	Dir      string
	Gateway  GatewayAPI
	Store    secrets.Store
	Now      func() time.Time
	Progress func(string)
	Trace    func(Effect)
}

func (s Service) phase(message string) {
	if s.Progress != nil {
		s.Progress(message)
	}
}

type SetupOptions struct {
	Client          string
	Target          client.Target
	GatewayURL      string
	Model           string
	BackgroundModel string
	Sources         []string
	DryRun          bool
	AdoptKey        bool
	CreateKey       bool
	Resume          bool
	Install         bool
	ReadWithUI      func(context.Context, secrets.Ref) ([]byte, error)
}

var ErrTargetChanged = registry.ErrTargetChanged
var ErrStoreAuthorization = errors.New("native credential store unavailable; unlock or authorize it in the foreground and retry")

type StoreOperationError struct {
	operation string
	cause     error
}

func (e *StoreOperationError) Error() string { return e.operation + ": " + e.cause.Error() }
func (e *StoreOperationError) Unwrap() error { return ErrStoreAuthorization }
func storeFailure(operation string, err error) error {
	return &StoreOperationError{operation, secrets.SafeStoreError(err)}
}

var ErrInstall = errors.New("Claude installation or executable verification failed; check target bash, curl/wget, download connectivity, launcher permissions and timeout")
var ErrOpenCodeInstall = errors.New("OpenCode V2 installation or verification failed; check the opencode version, target bash/curl/tar, launcher conflicts and download connectivity")

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}
func (s Service) db() string { return filepath.Join(s.Dir, registry.Filename) }
func (s Service) List(ctx context.Context) ([]registry.ClientRecord, error) {
	return registry.ListClients(ctx, s.db())
}
func (s Service) Inspect(ctx context.Context, id string) (registry.ClientRecord, error) {
	return registry.GetClient(ctx, s.db(), id)
}

// Setup plans, resolves the credential slot, then applies only changed files.
// Explicit installation re-plans afterward to retain native installer changes.
// Errors from secret-bearing collaborators are deliberately replaced by bounded
// diagnostics. Registry pending attempts serialize effects for each binding.
func (s Service) Setup(ctx context.Context, t client.Transport, o SetupOptions) (r Report, err error) {
	r = Report{DryRun: o.DryRun, ClientStatus: "planned", KeyAction: "unknown", Verification: Verification{"target_authentication_and_primary_settings", "unknown"}, Warnings: []string{}, Effects: []Effect{}, Files: []FileReport{}}
	r.onEffect = s.Trace
	defer func() { r.onEffect = nil }()
	fail := func(msg string) (Report, error) { return r, errors.New(msg) }
	if s.Gateway == nil || t == nil || s.Dir == "" {
		return fail("service directory, gateway and target transport required")
	}
	planner := client.PlanClaude
	installError := ErrInstall
	label := "Claude"
	if o.Client == "" {
		o.Client = "claude"
	}
	if o.Client == "opencode" {
		installError = ErrOpenCodeInstall
		label = "OpenCode"
		planner = client.PlanOpenCode
	} else if o.Client != "claude" {
		return fail("unsupported client")
	}
	if o.AdoptKey && o.CreateKey {
		return fail("choose --adopt-key or --create-key, not both")
	}
	u, e := url.Parse(o.GatewayURL)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fail("gateway URL must be HTTP(S) without credentials, query or fragment")
	}
	if o.Target.Kind == "" {
		o.Target.Kind = "local"
	}
	if o.Target.Kind == "local" {
		o.Target.Name = "local"
	}
	if o.Target.Kind != "local" && o.Target.Kind != "ssh" || o.Target.Name == "" {
		return fail("invalid target")
	}
	s.phase("Observing target")
	obs, e := t.Observe(ctx)
	if e != nil {
		return fail("target observation failed")
	}
	r.Target = TargetReport{o.Target.Kind, o.Target.Name, obs.Identity}
	s.phase("Fetching gateway models")
	cat, e := s.Gateway.Catalogue(ctx)
	if e != nil {
		return fail("gateway catalogue unavailable")
	}
	s.phase("Planning " + label + " configuration")
	p, e := planner(ctx, t, obs, client.PlanOptions{GatewayURL: o.GatewayURL, Model: o.Model, BackgroundModel: o.BackgroundModel, Sources: o.Sources, Models: cat.Models, SettingsPath: o.Target.Settings})
	if e != nil {
		var userError *client.UserError
		if errors.As(e, &userError) {
			return r, userError
		}
		return fail("client planning failed; check source files, target settings and model selection")
	}
	r.SelectedModel = p.SelectedModel
	r.Models = p.Models
	r.Warnings = append(r.Warnings, cat.Warnings...)
	r.Warnings = append(r.Warnings, p.Warnings...)
	if len(p.Models) < len(cat.Models) {
		r.Warnings = append(r.Warnings, "Models incompatible with "+label+" were filtered from the catalogue.")
	}
	r.files(p)
	if !o.DryRun {
		unlock, lockErr := lockSetup(s.Dir)
		if lockErr != nil {
			return r, lockErr
		}
		defer unlock()
	}
	record := registry.ClientRecord{Kind: o.Target.Kind, Target: o.Target.Name, Client: o.Client, User: obs.User, Home: obs.Home, GatewayURL: o.GatewayURL, TargetIdentity: obs.Identity, TargetPython: o.Target.Python}
	for _, f := range p.Files {
		if f.Kind == o.Client+"-settings" {
			record.SettingsPath = f.Path
		}
	}
	old, e := registry.FindClient(ctx, s.db(), record.Kind, record.Target, record.Client, record.SettingsPath)
	if e != nil {
		_, statErr := os.Stat(s.db())
		switch {
		case errors.Is(statErr, os.ErrNotExist), errors.Is(e, registry.ErrMissing):
		case errors.Is(e, registry.ErrVersion) && legacySchema(s.db()):
			r.MigrationNeeded = true
			r.Warnings = append(r.Warnings, "Registry migration required; new operational metadata will be created.")
		default:
			return r, e
		}
	} else {
		if old.TargetIdentity != "" && old.TargetIdentity != obs.Identity || old.User != "" && obs.User != "" && old.User != obs.User {
			return r, ErrTargetChanged
		}
		record.ID = old.ID
		r.Binding = old.ID
		if old.Status == "pending" && !o.Resume {
			return r, registry.ErrAttemptPending
		}
	}
	if obs.Identity == "" || old.ID != "" && old.TargetIdentity == "" {
		r.Warnings = append(r.Warnings, "Target identity is unknown; sameness cannot be verified.")
	}
	var installer targetio.Installer
	if o.Install {
		s.phase("Checking " + label + " installation")
		var ok bool
		installer, ok = t.(targetio.Installer)
		if !ok {
			return r, installError
		}
		installation, installErr := installer.EnsureClient(ctx, o.Client, true)
		if installErr != nil {
			return r, installError
		}
		r.Installation = &installation
		if o.Client == "opencode" && o.DryRun && installation.Status == "present" {
			if installation.Version == "" {
				r.Warnings = append(r.Warnings, "Existing OpenCode executable found; version unchecked during dry-run. Apply requires V2 and will not replace V1.")
			} else if !strings.HasPrefix(installation.Version, "2.") {
				r.Warnings = append(r.Warnings, "Installed version metadata indicates OpenCode "+installation.Version+"; apply requires V2 and will not replace the existing executable.")
			}
		}
		if installation.Status == "planned" {
			if o.Client == "opencode" {
				r.Warnings = append(r.Warnings, "OpenCode V2 will be installed from https://opencode.ai/v2/install. Add ~/.opencode/bin to the target PATH; lilac does not edit shell profiles.")
			} else {
				r.Warnings = append(r.Warnings, "Claude will be installed from https://claude.ai/install.sh (stable channel). Ensure ~/.local/bin is on the target PATH; lilac does not edit shell profiles.")
			}
		}
	}

	// Dry runs stop before Initialise/BeginAttempt and may only read native secrets.
	if o.DryRun {
		if o.Install {
			r.effect("ensure_"+o.Client+"_installed", r.Installation.Path, r.Installation.Status)
			r.effect("verify_"+o.Client+"_executable", r.Installation.Path, "planned")
		}
		if old.Status == "pending" && o.Resume {
			r.effect("resume_interrupted_attempt", "", "planned")
			r.Warnings = append(r.Warnings, "Resume will reconcile the interrupted attempt under the state lock; this preview does not acquire ownership or change state.")
		}
		a, key, e := s.retained(ctx, record.ID, nil)
		if errors.Is(e, ErrStoreAuthorization) {
			r.KeyAction = "blocked_reuse"
			r.Warnings = append(r.Warnings, e.Error())
		} else if e != nil {
			return r, e
		} else {
			key, action, e := s.choose(ctx, p, a, key, o)
			if e != nil {
				return r, e
			}
			r.KeyAction = action
			if key != "" && action != "create" && action != "rotate" {
				p, e = client.Materialize(p, key)
				if e != nil {
					return fail("credential materialization failed")
				}
				r.files(p)
			}
		}
		r.effect("registry_attempt", "", "planned")
		if r.KeyAction == "reuse" || r.KeyAction == "adopt" {
			r.effect("check_key", "", "planned")
		}
		if r.KeyAction == "create" || r.KeyAction == "rotate" || r.KeyAction == "adopt" {
			r.effect("probe_store", "", "planned")
		}
		if r.KeyAction == "create" || r.KeyAction == "rotate" {
			r.effect("remember_generation", "", "planned")
			r.effect("generate_key", "", "planned")
			r.effect("store_key", "", "planned")
			r.effect("publish_reference", "", "planned")
			r.effect("mark_key_managed", "", "planned")
		}
		if r.KeyAction == "adopt" {
			r.effect("store_key", "", "planned")
			r.effect("publish_reference", "", "planned")
		}
		_, canVerify := t.(targetio.Verifier)
		if canVerify {
			r.effect("verify_target_preflight", "", "planned")
		} else {
			r.Verification.Scope = "primary_settings"
		}
		for _, f := range p.Files {
			if f.Changed {
				r.effect("write_file", f.Path, "planned")
			}
			if f.Kind == "opencode-key" {
				r.effect("verify_target_key_file", f.Path, "planned")
			}
		}
		r.effect("verify_primary_settings", record.SettingsPath, "planned")
		if canVerify {
			r.effect("verify_target_postwrite", "", "planned")
		}
		if r.KeyAction == "rotate" {
			if managed, e := registry.IsKeyManaged(ctx, s.db(), record.ID, a.KeyID); e != nil {
				return r, e
			} else if managed {
				uncertain := old.GatewayURL != "" && old.GatewayURL != o.GatewayURL
				rows, cleanupErr := registry.ListKeyCleanup(ctx, s.db())
				if cleanupErr != nil {
					return r, cleanupErr
				}
				for _, row := range rows {
					if row.Binding == record.ID && row.KeyID == a.KeyID && row.Reason == "cleanup_gateway_unknown" {
						uncertain = true
					}
				}
				if uncertain {
					r.Warnings = append(r.Warnings, "Previous key gateway is uncertain; rotation will retain its native value and pending cleanup metadata.")
					r.effect("key_cleanup", "", "planned")
				} else {
					r.effect("delete_previous_key", "", "planned")
				}
			} else {
				r.Warnings = append(r.Warnings, unmanagedKeyWarning)
				r.effect("retain_previous_key", "", "planned")
			}
		}
		return r, nil
	}
	if e = registry.Initialise(ctx, s.db()); e != nil {
		return r, e
	}
	attemptFloor := old.LastAttempt
	if old.Status == "pending" && o.Resume {
		s.phase("Reconciling interrupted setup")
		// Never reset a live owner: the root flock is held through all effects.
		a, _, readErr := s.retained(ctx, old.ID, o.ReadWithUI)
		if readErr != nil {
			return r, readErr
		}
		s.reconcileKeys(ctx, &r, old.ID, a, false, old.GatewayURL == "" || old.GatewayURL == o.GatewayURL)
		p, e = planner(ctx, t, obs, client.PlanOptions{GatewayURL: o.GatewayURL, Model: o.Model, BackgroundModel: o.BackgroundModel, Sources: o.Sources, Models: cat.Models, SettingsPath: o.Target.Settings})
		if e != nil {
			var userError *client.UserError
			if errors.As(e, &userError) {
				return r, userError
			}
			return fail("client planning failed during recovery; inspect target settings and sources")
		}
		r.files(p)
		attemptFloor = s.attemptTime(old.LastAttempt)
		if e = registry.FinishAttempt(ctx, s.db(), old.ID, attemptFloor, false, false, "interrupted"); e != nil {
			return r, e
		}
		r.effect("resume_interrupted_attempt", "", "completed")
	}
	// Let BeginAttempt allocate/reuse the ID, including a concurrent first attach.
	record, e = registry.BeginAttempt(ctx, s.db(), record, s.attemptTime(attemptFloor))
	if e != nil {
		return r, e
	}
	r.Binding = record.ID
	r.ClientStatus = "pending"
	r.effect("registry_attempt", "", "completed")
	doneCtx := context.WithoutCancel(ctx)
	success, verified := false, false
	defer func() {
		s.phase("Recording setup result")
		doneCtx, cancel := context.WithTimeout(doneCtx, 30*time.Second)
		defer cancel()
		code := ""
		if !success {
			code = "setup_failed"
			r.ClientStatus = "failed"
		} else {
			r.ClientStatus = "succeeded"
		}
		if e := registry.FinishAttempt(doneCtx, s.db(), record.ID, s.attemptTime(record.LastAttempt), success, verified, code); e != nil {
			r.Warnings = append(r.Warnings, "Could not finish registry attempt; reconciliation required.")
			if err == nil {
				err = e
			}
			r.ClientStatus = "pending"
		}
	}()
	s.phase("Resolving client credential")
	active, key, e := s.retained(ctx, record.ID, o.ReadWithUI)
	if e != nil {
		return r, e
	}
	sameGateway := old.GatewayURL == "" || old.GatewayURL == o.GatewayURL
	if active.KeyID != "" && !sameGateway {
		managed, ownershipErr := registry.IsKeyManaged(ctx, s.db(), record.ID, active.KeyID)
		if ownershipErr != nil {
			return r, ownershipErr
		}
		if managed {
			if e = registry.RecordKeyCleanup(ctx, s.db(), record.ID, active.KeyID, active.Ref, "cleanup_gateway_unknown"); e != nil {
				return r, e
			}
		}
	}
	// A prior failed URL change can leave the registry's current URL updated.
	// Preserve its durable uncertainty until this exact key succeeds on delivery.
	if active.KeyID != "" {
		rows, cleanupErr := registry.ListKeyCleanup(ctx, s.db())
		if cleanupErr != nil {
			return r, cleanupErr
		}
		for _, row := range rows {
			if row.Binding == record.ID && row.KeyID == active.KeyID && row.Reason == "cleanup_gateway_unknown" {
				sameGateway = false
			}
		}
	}
	s.reconcileKeys(ctx, &r, record.ID, active, false, sameGateway)
	key, action, e := s.choose(ctx, p, active, key, o)
	if e != nil {
		return r, e
	}
	r.KeyAction = action
	if action == "reuse" || action == "adopt" {
		r.effect("check_key", "", "completed")
	}
	if o.Install {
		if r.Installation.Status == "present" {
			s.phase("Checking " + label + " executable")
		} else {
			if o.Client == "claude" {
				s.phase("Installing Claude Code")
			} else {
				s.phase("Installing OpenCode V2")
			}
		}
		installation, installErr := installer.EnsureClient(ctx, o.Client, false)
		if installErr != nil {
			r.effect("ensure_"+o.Client+"_installed", r.Installation.Path, "failed")
			if o.Client == "opencode" && errors.Is(installErr, targetio.ErrOpenCodeV1) {
				return r, targetio.ErrOpenCodeV1
			}
			return r, installError
		}
		r.Installation = &installation
		r.effect("ensure_"+o.Client+"_installed", installation.Path, installation.Status)
		r.effect("verify_"+o.Client+"_executable", installation.Path, "completed")
		// The native installer may touch client configuration. Re-observe it rather
		// than applying a plan based on pre-install contents.
		s.phase("Refreshing " + label + " configuration plan")
		p, e = planner(ctx, t, obs, client.PlanOptions{GatewayURL: o.GatewayURL, Model: o.Model, BackgroundModel: o.BackgroundModel, Sources: o.Sources, Models: cat.Models, SettingsPath: o.Target.Settings})
		if e != nil {
			return fail("client planning failed; check source files, target settings and model selection")
		}
		for _, f := range p.Files {
			if f.Kind == o.Client+"-settings" && f.Path != record.SettingsPath {
				return r, &client.UserError{Message: "installation changed the selected configuration path; inspect settings and retry"}
			}
		}
		r.files(p)
		// Recheck authentication if installation changed native settings.
		key, action, e = s.choose(ctx, p, active, key, o)
		if e != nil {
			return r, e
		}
		r.KeyAction = action
	}
	minted, published, stored := false, false, false
	superseded := false
	applied := 0
	var next registry.Active
	// Cleanup uses an uncancelled bounded context. A failed write can be ambiguous:
	// re-read it before deciding that a newly minted key is unused.
	defer func() {
		if success || !minted || applied > 0 {
			return
		}
		s.phase("Cleaning up unused credentials")
		doneCtx, cancel := context.WithTimeout(doneCtx, 30*time.Second)
		defer cancel()
		if s.Gateway.DeleteKey(doneCtx, key) != nil {
			if !stored {
				stored = s.Store.Put(doneCtx, next.Ref, []byte(key)) == nil
			}
			s.pending(doneCtx, &r, record.ID, next, "unused_gateway_delete_failed")
			return
		}
		r.effect("delete_unused_key", "", "completed")
		if published {
			var e error
			if active.KeyID != "" {
				e = registry.ChangeActive(doneCtx, s.db(), record.ID, active)
			} else {
				e = registry.Revoke(doneCtx, s.db(), record.ID)
			}
			if e != nil {
				r.Warnings = append(r.Warnings, "Credential reference reconciliation required.")
			} else if superseded {
				s.resolveCleanup(doneCtx, &r, record.ID, active.KeyID)
			}
		} else if superseded {
			s.resolveCleanup(doneCtx, &r, record.ID, active.KeyID)
		}
		if e := registry.RecordKeyCleanup(doneCtx, s.db(), record.ID, next.KeyID, next.Ref, "unused_native_delete_failed"); e != nil {
			r.Warnings = append(r.Warnings, "Could not persist unused key revocation; cleanup metadata retained.")
			return
		}
		if stored {
			if e := s.Store.Delete(doneCtx, next.Ref); e != nil && !errors.Is(e, secrets.ErrNotFound) {
				s.pending(doneCtx, &r, record.ID, next, "unused_native_delete_failed")
				return
			}
		}
		s.resolveCleanup(doneCtx, &r, record.ID, next.KeyID)
	}()
	if action != "reuse" {
		s.phase("Preparing client credential")
		if s.Store == nil {
			return r, storeFailure("open native store for credential creation", secrets.ErrUnavailable)
		}
		probe := secrets.Ref{Service: "lilac.client." + record.ID, Account: "probe-" + uuid.NewString()}
		if err := s.Store.Put(ctx, probe, []byte(uuid.NewString())); err != nil {
			return r, storeFailure("write native store probe", err)
		}
		if err := s.Store.Delete(doneCtx, probe); err != nil {
			return r, storeFailure("delete native store probe", err)
		}
		r.effect("probe_store", "", "completed")
		id := uuid.NewString()
		next = registry.Active{KeyID: id, Ref: secrets.Ref{Service: "lilac.client." + record.ID, Account: id}}
		if action == "create" || action == "rotate" {
			if e = registry.RememberManagedKey(ctx, s.db(), record.ID, next); e != nil {
				return r, e
			}
			if e = registry.RecordKeyCleanup(ctx, s.db(), record.ID, next.KeyID, next.Ref, "inflight_generation"); e != nil {
				return r, e
			}
			r.effect("remember_generation", "", "completed")
			k, e := s.Gateway.GenerateKey(ctx, record.ID+"-"+id)
			if e != nil {
				r.Warnings = append(r.Warnings, "Generation outcome unknown; durable alias cleanup intent retained.")
				return fail("gateway key generation failed")
			}
			// Own UUID deliberately avoids persisting remote token hashes or opaque IDs.
			key = k.Value
			minted = true
			r.effect("generate_key", "", "completed")
		}
		if e = s.Store.Put(ctx, next.Ref, []byte(key)); e != nil {
			return r, storeFailure("save client credential", e)
		}
		stored = true
		r.effect("store_key", "", "completed")
		// Reserve supersession before publication too, closing the crash gap
		// between switching the active reference and recording its predecessor.
		// If publication never happens, recovery sees A still active and cancels
		// the obligation. It is reaffirmed below after B is fully published.
		if minted && action == "rotate" {
			managed, ownershipErr := registry.IsKeyManaged(ctx, s.db(), record.ID, active.KeyID)
			if ownershipErr != nil {
				return r, ownershipErr
			}
			if managed {
				reason := "superseded_waiting_for_delivery"
				if !sameGateway {
					reason = "cleanup_gateway_unknown"
				}
				if e = registry.RecordKeyCleanup(ctx, s.db(), record.ID, active.KeyID, active.Ref, reason); e != nil {
					return r, e
				}
				superseded = true
			}
		}
		if e = registry.ChangeActive(ctx, s.db(), record.ID, next); e != nil {
			if !minted {
				s.pending(doneCtx, &r, record.ID, next, "adopt_publish_failed")
			}
			return r, e
		}
		published = true
		r.effect("publish_reference", "", "completed")
		if minted {
			if e = registry.MarkKeyManaged(ctx, s.db(), record.ID, next.KeyID); e != nil {
				return r, e
			}
			r.effect("mark_key_managed", "", "completed")
			if !s.resolveCleanup(ctx, &r, record.ID, next.KeyID) {
				return fail("could not resolve generation intent")
			}
		}
	}
	if action == "rotate" {
		managed, ownershipErr := registry.IsKeyManaged(ctx, s.db(), record.ID, active.KeyID)
		if ownershipErr != nil {
			return r, ownershipErr
		}
		if managed {
			reason := "superseded_waiting_for_delivery"
			if !sameGateway {
				reason = "cleanup_gateway_unknown"
			}
			if e = registry.RecordKeyCleanup(ctx, s.db(), record.ID, active.KeyID, active.Ref, reason); e != nil {
				return r, e
			}
			superseded = true
		}
	}
	p, e = client.Materialize(p, key)
	if e != nil {
		return fail("credential materialization failed")
	}
	r.files(p)
	verifier, canVerify := t.(targetio.Verifier)
	if canVerify {
		s.phase("Verifying target connectivity")
		if verifier.Verify(ctx, o.GatewayURL, key) != nil {
			r.effect("verify_target_preflight", "", "failed")
			r.Verification.Status = "failed"
			return fail("target authentication preflight failed")
		}
		r.effect("verify_target_preflight", "", "completed")
	} else {
		r.Verification.Scope = "primary_settings"
		r.Warnings = append(r.Warnings, "Target transport does not support authentication verification.")
	}
	s.phase("Applying " + label + " configuration")
	for _, f := range p.Files {
		if !f.Changed {
			continue
		}
		if t.Apply(ctx, f.Path, f.After, f.ExpectedHash, f.Mode) != nil {
			b, exists, re := t.Read(doneCtx, f.Path)
			if re != nil || exists && !bytes.Equal(b, f.Before) {
				applied++
			}
			r.effect("write_file", f.Path, "failed")
			if applied > 0 {
				r.Warnings = append(r.Warnings, "Target may be partially updated; credential retained for retry. No rollback was performed.")
			}
			return fail("target file application failed")
		}
		applied++
		r.effect("write_file", f.Path, "completed")
	}
	s.phase("Verifying " + label + " configuration")
	for _, f := range p.Files {
		if f.Kind == o.Client+"-settings" || f.Kind == "opencode-key" {
			action := "verify_primary_settings"
			if f.Kind == "opencode-key" {
				action = "verify_target_key_file"
			}
			b, exists, e := t.Read(ctx, f.Path)
			if e != nil || !exists || !bytes.Equal(b, f.After) {
				r.effect(action, f.Path, "failed")
				r.Verification.Status = "failed"
				r.Warnings = append(r.Warnings, "Post-write verification failed; target may be partially updated. No rollback was performed.")
				return fail("primary settings verification failed")
			}
			r.effect(action, f.Path, "completed")
		}
	}
	if canVerify && verifier.Verify(ctx, o.GatewayURL, key) != nil {
		r.effect("verify_target_postwrite", "", "failed")
		r.Verification.Status = "failed"
		r.Warnings = append(r.Warnings, "Post-write verification failed; target may be partially updated. No rollback was performed.")
		return fail("target authentication verification failed")
	}
	if canVerify {
		r.effect("verify_target_postwrite", "", "completed")
	}
	success = true
	verified = canVerify
	r.Verification.Status = "succeeded"
	if action == "rotate" {
		managed, ownershipErr := registry.IsKeyManaged(doneCtx, s.db(), record.ID, active.KeyID)
		if ownershipErr != nil {
			r.Warnings = append(r.Warnings, "Previous key ownership could not be read; key and native reference retained for reconciliation.")
			r.effect("retain_previous_key", "", "completed")
		} else if !managed {
			r.Warnings = append(r.Warnings, unmanagedKeyWarning)
			r.effect("retain_previous_key", "", "completed")
		}
	}
	current := active
	if published {
		current = next
	}
	cleanupCtx, cancelCleanup := context.WithTimeout(doneCtx, 30*time.Second)
	defer cancelCleanup()
	s.phase("Reconciling credential cleanup")
	s.reconcileKeys(cleanupCtx, &r, record.ID, current, true, sameGateway)
	return r, nil
}

const unmanagedKeyWarning = "Previous key has unknown or external ownership; it remains stored and tracked and was not revoked."

func (s Service) retained(ctx context.Context, id string, readWithUI func(context.Context, secrets.Ref) ([]byte, error)) (registry.Active, string, error) {
	if id == "" {
		return registry.Active{}, "", nil
	}
	a, e := registry.ReadActive(ctx, s.db(), id)
	if errors.Is(e, registry.ErrMissing) || errors.Is(e, registry.ErrRevoked) {
		return registry.Active{}, "", nil
	}
	if e != nil {
		return a, "", e
	}
	if s.Store == nil {
		return a, "", storeFailure("open native store for retained credential", secrets.ErrUnavailable)
	}
	b, e := s.Store.Get(ctx, a.Ref)
	if errors.Is(e, secrets.ErrLocked) && readWithUI != nil && ctx.Err() == nil {
		s.phase("Requesting macOS Keychain access")
		b, e = readWithUI(ctx, a.Ref)
		if ctx.Err() != nil {
			clear(b)
			return a, "", storeFailure("read retained client credential", ctx.Err())
		}
	}
	if e != nil {
		return a, "", storeFailure("read retained client credential", e)
	}
	defer clear(b)
	return a, string(b), nil
}
func (s Service) choose(ctx context.Context, p client.Plan, a registry.Active, key string, o SetupOptions) (string, string, error) {
	if a.KeyID != "" {
		if o.CreateKey {
			return "", "rotate", nil
		}
		if s.Gateway.CheckKey(ctx, key) != nil {
			return "", "", errors.New("retained key is invalid or unavailable; retry or explicitly use --create-key")
		}
		return key, "reuse", nil
	}
	existing, e := client.ExistingKey(p)
	if e != nil {
		return "", "", errors.New("existing authentication could not be inspected")
	}
	if o.CreateKey {
		return "", "create", nil
	}
	if existing != "" {
		if !o.AdoptKey {
			return "", "", errors.New("existing token requires explicit --adopt-key or --create-key")
		}
		if s.Gateway.CheckKey(ctx, existing) != nil {
			return "", "", errors.New("existing token could not be verified against gateway")
		}
		return existing, "adopt", nil
	}
	if o.AdoptKey {
		return "", "", errors.New("no existing token to adopt")
	}
	return "", "create", nil
}
func (s Service) pending(ctx context.Context, r *Report, binding string, a registry.Active, reason string) {
	r.Warnings = append(r.Warnings, "Key cleanup pending: "+reason)
	r.effect("key_cleanup", "", "pending")
	if registry.RecordKeyCleanup(ctx, s.db(), binding, a.KeyID, a.Ref, reason) != nil {
		r.Warnings = append(r.Warnings, "Could not persist key cleanup metadata; reconciliation required.")
	}
}
func legacySchema(file string) bool {
	abs, e := filepath.Abs(file)
	if e != nil {
		return false
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return false
	}
	defer db.Close()
	var v int
	return db.QueryRow("PRAGMA user_version").Scan(&v) == nil && v == 1
}

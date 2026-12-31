// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/client"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/sandbox"
	"github.com/samjetski/lilac/internal/secrets"
)

type SandboxProxy interface {
	Register(context.Context, string, string) error
	Verify(context.Context) error
}

// ActivateSandbox publishes a reference, not a key, to the sandbox runtime.
// Kit paths are unique per preparation. BeginAttempt pins that kit to one
// observed runtime UUID, including across failed attempts and name reuse.
func (s Service) ActivateSandbox(ctx context.Context, k sandbox.Kit, instance string, proxy SandboxProxy, opts SetupOptions) (r Report, err error) {
	r = Report{Target: TargetReport{"sbx", k.Name, instance}, ClientStatus: "prepared", SelectedModel: k.Model, Verification: Verification{"guest_proxy_models", "unknown"}}
	unlock, err := lockSetup(s.Dir)
	if err != nil {
		return r, err
	}
	defer unlock()
	db := s.db()
	if err = registry.Initialise(ctx, db); err != nil {
		return r, err
	}
	record := registry.ClientRecord{ID: k.ID, Kind: "sbx", Client: k.Client, Target: k.Name, TargetIdentity: instance, SettingsPath: filepath.Join(k.Path(s.Dir), "kit", "spec.yaml"), GatewayURL: k.Gateway}
	old, err := registry.FindClient(ctx, db, record.Kind, k.Name, k.Client, record.SettingsPath)
	if err != nil && !errors.Is(err, registry.ErrMissing) {
		return r, err
	}
	if old.ID != "" && (old.ID != k.ID || old.TargetIdentity != instance || old.GatewayURL != k.Gateway) {
		return r, registry.ErrTargetChanged
	}
	if old.Status == "revoked" {
		return r, errors.New("sandbox grant has been revoked; prepare a fresh kit")
	}
	if old.Status == "pending" && opts.Resume {
		if err = registry.FinishAttempt(ctx, db, k.ID, s.attemptTime(old.LastAttempt), false, false, "interrupted"); err != nil {
			return r, err
		}
	}
	record, err = registry.BeginAttempt(ctx, db, record, s.attemptTime(old.LastAttempt))
	if err != nil {
		return r, err
	}
	r.Binding = record.ID
	defer func() {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		ok := err == nil
		code := "setup_failed"
		r.ClientStatus = "failed"
		if ok {
			code = ""
			r.ClientStatus = "verified"
		}
		finish := registry.FinishAttempt(end, db, record.ID, s.attemptTime(record.LastAttempt), ok, ok, code)
		if err == nil {
			err = finish
		}
	}()
	var denied *gateway.HTTPError
	if e := s.Gateway.CheckKey(ctx, client.ProxySentinel); !errors.As(e, &denied) || (denied.Status != 401 && denied.Status != 403) {
		return r, errors.New("host gateway must reject the proxy sentinel before activation")
	}
	if s.Store == nil {
		return r, storeFailure("open native sandbox credential store", secrets.ErrUnavailable)
	}
	active, key, err := s.retained(ctx, k.ID, opts.ReadWithUI)
	if err != nil {
		return r, err
	}
	s.reconcileKeys(ctx, &r, k.ID, active, false, true)
	r.KeyAction = "reuse"
	if active.KeyID == "" || opts.CreateKey {
		probe := secrets.Ref{Service: "lilac.client." + k.ID, Account: "probe-" + uuid.NewString()}
		if e := s.Store.Put(ctx, probe, []byte(uuid.NewString())); e != nil {
			return r, storeFailure("write sandbox native store probe", e)
		}
		if e := s.Store.Delete(ctx, probe); e != nil {
			return r, storeFailure("delete sandbox native store probe", e)
		}
		r.KeyAction = "create"
		if active.KeyID != "" {
			r.KeyAction = "rotate"
		}
		id := uuid.NewString()
		next := registry.Active{KeyID: id, Ref: secrets.Ref{Service: "lilac.client." + k.ID, Account: id}}
		if err = registry.RememberManagedKey(ctx, db, k.ID, next); err != nil {
			return r, err
		}
		if err = registry.RecordKeyCleanup(ctx, db, k.ID, id, next.Ref, "inflight_generation"); err != nil {
			return r, err
		}
		issued, e := s.Gateway.GenerateKey(ctx, k.ID+"-"+id)
		if e != nil {
			return r, errors.New("sandbox gateway key generation failed; retry to reconcile")
		}
		key = issued.Value
		if e = s.Store.Put(ctx, next.Ref, []byte(key)); e != nil {
			return r, storeFailure("save sandbox client credential", e)
		}
		if active.KeyID != "" {
			if err = registry.RecordKeyCleanup(ctx, db, k.ID, active.KeyID, active.Ref, "superseded_waiting_for_delivery"); err != nil {
				return r, err
			}
		}
		if err = registry.ChangeActive(ctx, db, k.ID, next); err != nil {
			return r, err
		}
		active = next
	}
	if s.Gateway.CheckKey(ctx, key) != nil {
		return r, errors.New("retained sandbox key is unavailable at the host gateway")
	}
	if err = proxy.Register(ctx, s.Dir, k.ID); err != nil {
		return r, errors.New("sandbox-scoped callback registration failed; retained key remains available for retry")
	}
	r.effect("register_scoped_callback", "", "completed")
	if err = proxy.Verify(ctx); err != nil {
		r.Verification.Status = "failed"
		return r, errors.New("guest HTTPS gateway verification failed; check TLS trust, proxy mapping, scoped credential binding and selected model, then retry")
	}
	r.Verification.Status = "succeeded"
	s.reconcileKeys(ctx, &r, k.ID, active, true, true)
	return r, nil
}

// RevokeSandbox works after the sandbox disappears: disable the callback,
// then retire the gateway/native values from durable cleanup intents.
func (s Service) RevokeSandbox(ctx context.Context, k sandbox.Kit) error {
	unlock, err := lockSetup(s.Dir)
	if err != nil {
		return err
	}
	defer unlock()
	db := s.db()
	row, err := registry.FindClient(ctx, db, "sbx", k.Name, k.Client, filepath.Join(k.Path(s.Dir), "kit", "spec.yaml"))
	if err != nil {
		return err
	}
	if row.ID != k.ID || row.GatewayURL != k.Gateway {
		return registry.ErrTargetChanged
	}
	if err = registry.RetireSandbox(ctx, db, k.ID, s.attemptTime(row.LastAttempt)); err != nil {
		return err
	}
	var report Report
	s.reconcileKeys(ctx, &report, k.ID, registry.Active{}, true, true)
	pending, err := registry.ListKeyCleanup(ctx, db)
	if err != nil {
		return err
	}
	for _, item := range pending {
		if item.Binding == k.ID {
			return errors.New("sandbox credential cleanup remains pending; retry revocation")
		}
	}
	return nil
}

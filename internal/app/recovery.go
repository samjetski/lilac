// SPDX-License-Identifier: GPL-3.0-or-later

package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/samjetski/lilac/internal/gateway"
	"github.com/samjetski/lilac/internal/registry"
	"github.com/samjetski/lilac/internal/secrets"
)

type aliasCleaner interface {
	DeleteKeyAlias(context.Context, string) error
}

func (s Service) attemptTime(floor time.Time) time.Time {
	now := s.now()
	if now.Before(floor) {
		return floor
	}
	return now
}

func (s Service) resolveCleanup(ctx context.Context, r *Report, binding, keyID string) bool {
	if registry.ResolveKeyCleanup(ctx, s.db(), binding, keyID) != nil {
		r.Warnings = append(r.Warnings, "Could not resolve key cleanup metadata; reconciliation remains pending.")
		return false
	}
	return true
}

// reconcileKeys never deletes active or imported keys. Before delivery only
// orphan generation intents are eligible; superseded keys wait for verification.
func (s Service) reconcileKeys(ctx context.Context, r *Report, binding string, active registry.Active, delivered, sameGateway bool) {
	rows, err := registry.ListKeyCleanup(ctx, s.db())
	if err != nil {
		r.Warnings = append(r.Warnings, "Could not read pending key cleanup metadata.")
		return
	}
	for _, row := range rows {
		if row.Binding != binding {
			continue
		}
		if row.KeyID == active.KeyID {
			// The caller has successfully loaded the active native value. An intent
			// matching it is retained, not an orphan to revoke.
			if row.Reason == "inflight_generation" || row.Reason == "superseded_waiting_for_delivery" || delivered && row.Reason == "cleanup_gateway_unknown" {
				s.resolveCleanup(ctx, r, binding, row.KeyID)
			}
			continue
		}
		if !delivered && row.Reason != "inflight_generation" {
			continue
		}
		managed, e := registry.IsKeyManaged(ctx, s.db(), binding, row.KeyID)
		if e != nil || !managed {
			r.Warnings = append(r.Warnings, "Pending key ownership is unknown; cleanup metadata and native value retained.")
			continue
		}
		if !sameGateway || strings.Contains(row.Reason, "gateway_unknown") {
			r.Warnings = append(r.Warnings, "Previous key gateway is uncertain; retain its native value and cleanup metadata for reconciliation against the original gateway.")
			s.pending(ctx, r, binding, registry.Active{KeyID: row.KeyID, Ref: row.Ref}, "cleanup_gateway_unknown")
			continue
		}
		if s.Store == nil {
			r.Warnings = append(r.Warnings, ErrStoreAuthorization.Error())
			continue
		}
		nativeOnly := strings.Contains(row.Reason, "native_delete")
		if !nativeOnly {
			value, e := s.Store.Get(ctx, row.Ref)
			if errors.Is(e, secrets.ErrNotFound) {
				cleaner, ok := s.Gateway.(aliasCleaner)
				// Alias reconstruction is restricted to the app's generated UUID/ref shape.
				_, validID := uuid.Parse(row.KeyID)
				if !ok || validID != nil || row.Ref.Service != "lilac.client."+binding || row.Ref.Account != row.KeyID {
					r.Warnings = append(r.Warnings, "Generated key alias cleanup unavailable; intent remains pending.")
					continue
				}
				if cleaner.DeleteKeyAlias(ctx, binding+"-"+row.KeyID) != nil {
					r.Warnings = append(r.Warnings, "Generated key alias cleanup failed; intent remains pending.")
					continue
				}
			} else if e != nil {
				r.Warnings = append(r.Warnings, ErrStoreAuthorization.Error())
				continue
			} else {
				checkErr := s.Gateway.CheckKey(ctx, string(value))
				var httpErr *gateway.HTTPError
				revoked := errors.As(checkErr, &httpErr) && (httpErr.Status == 401 || httpErr.Status == 403)
				if checkErr != nil && !revoked {
					r.Warnings = append(r.Warnings, "Old key authentication unavailable; cleanup remains pending.")
					continue
				}
				if !revoked && s.Gateway.DeleteKey(ctx, string(value)) != nil {
					r.Warnings = append(r.Warnings, "Old gateway key deletion failed; cleanup remains pending.")
					continue
				}
			}
			// Persist revocation before removing the native value, so retries skip HTTP.
			if registry.RecordKeyCleanup(ctx, s.db(), binding, row.KeyID, row.Ref, "rotation_native_delete_pending") != nil {
				r.Warnings = append(r.Warnings, "Could not persist gateway revocation; native value and cleanup metadata retained.")
				continue
			}
		}
		if e := s.Store.Delete(ctx, row.Ref); e != nil && !errors.Is(e, secrets.ErrNotFound) {
			r.Warnings = append(r.Warnings, "Native key deletion failed; cleanup remains pending.")
			continue
		}
		if s.resolveCleanup(ctx, r, binding, row.KeyID) {
			r.effect("delete_previous_key", "", "completed")
		}
	}
}

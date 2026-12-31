// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"database/sql"
	"time"

	"github.com/samjetski/lilac/internal/secrets"
)

// KeyCleanupRecord retains references only. Resolution means the caller has
// completed cleanup; registry APIs never delete native secrets or revoke keys.
type KeyCleanupRecord struct {
	Binding   string      `json:"binding"`
	KeyID     string      `json:"key_id"`
	Ref       secrets.Ref `json:"ref"`
	Reason    string      `json:"reason"`
	CreatedAt time.Time   `json:"created_at"`
}

// RecordKeyCleanup durably retains even an unpublished key without changing the
// active callback reference. Re-recording a resolved key makes it pending again.
func RecordKeyCleanup(ctx context.Context, path, binding, keyID string, ref secrets.Ref, reason string) error {
	if !valid(binding, Active{KeyID: keyID, Ref: ref}) || reason == "" || !validCode(reason) {
		return ErrInvalid
	}
	return write(ctx, path, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO binding_keys(binding_id,key_id,service,account) VALUES(?,?,?,?) ON CONFLICT(binding_id,key_id) DO NOTHING", binding, keyID, ref.Service, ref.Account)
		if err != nil {
			return ErrUnavailable
		}
		var old secrets.Ref
		if err := tx.QueryRowContext(ctx, "SELECT service,account FROM binding_keys WHERE binding_id=? AND key_id=?", binding, keyID).Scan(&old.Service, &old.Account); err != nil {
			return ErrUnavailable
		}
		if old != ref {
			return ErrKeyIdentity
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO key_cleanup(binding_id,key_id,service,account,reason,created_at) VALUES(?,?,?,?,?,?)
ON CONFLICT(binding_id,key_id) DO UPDATE SET reason=excluded.reason,resolved_at=''`, binding, keyID, ref.Service, ref.Account, reason, stamp(time.Now()))
		if err != nil {
			return ErrUnavailable
		}
		return nil
	})
}

// ListKeyCleanup returns pending records; resolved tombstones remain in SQLite.
func ListKeyCleanup(ctx context.Context, path string) ([]KeyCleanupRecord, error) {
	result := []KeyCleanupRecord{}
	err := readOperational(ctx, path, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT binding_id,key_id,service,account,reason,created_at FROM key_cleanup WHERE resolved_at='' ORDER BY binding_id,key_id")
		if err != nil {
			return ErrUnavailable
		}
		defer rows.Close()
		for rows.Next() {
			var r KeyCleanupRecord
			var created string
			if err := rows.Scan(&r.Binding, &r.KeyID, &r.Ref.Service, &r.Ref.Account, &r.Reason, &created); err != nil {
				return ErrUnavailable
			}
			r.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
			if err != nil || !valid(r.Binding, Active{KeyID: r.KeyID, Ref: r.Ref}) {
				return ErrUnavailable
			}
			result = append(result, r)
		}
		if rows.Err() != nil {
			return ErrUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ResolveKeyCleanup is idempotent for a known record and retains its tombstone.
func ResolveKeyCleanup(ctx context.Context, path, binding, keyID string) error {
	return write(ctx, path, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, "UPDATE key_cleanup SET resolved_at=CASE WHEN resolved_at='' THEN ? ELSE resolved_at END WHERE binding_id=? AND key_id=?", stamp(time.Now()), binding, keyID)
		if err != nil {
			return ErrUnavailable
		}
		n, err := r.RowsAffected()
		if err != nil {
			return ErrUnavailable
		}
		if n == 0 {
			return ErrMissing
		}
		return nil
	})
}

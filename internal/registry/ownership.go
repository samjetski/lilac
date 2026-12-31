// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"database/sql"
	"errors"
)

// RememberManagedKey durably reserves an app-generated key identity without
// changing the active reference. Call before the gateway generation request.
// Existing imported identities must never be promoted to managed ownership.
func RememberManagedKey(ctx context.Context, path, binding string, a Active) error {
	if !valid(binding, a) {
		return ErrInvalid
	}
	return write(ctx, path, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO binding_keys(binding_id,key_id,service,account,managed) VALUES(?,?,?,?,1) ON CONFLICT(binding_id,key_id) DO NOTHING`, binding, a.KeyID, a.Ref.Service, a.Ref.Account)
		if err != nil {
			return ErrUnavailable
		}
		var service, account string
		var managed int
		if err := tx.QueryRowContext(ctx, `SELECT service,account,managed FROM binding_keys WHERE binding_id=? AND key_id=?`, binding, a.KeyID).Scan(&service, &account, &managed); err != nil {
			return ErrUnavailable
		}
		if service != a.Ref.Service || account != a.Ref.Account || managed != 1 {
			return ErrKeyIdentity
		}
		return nil
	})
}

// MarkKeyManaged records that lilac generated a known key. Orchestration calls
// this after generating, storing, and publishing the key with ChangeActive, but
// before the first target write. Imported/shared keys must not be marked.
// The marker belongs to the history row and survives rotation and revocation.
func MarkKeyManaged(ctx context.Context, path, bindingID, keyID string) error {
	return write(ctx, path, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "UPDATE binding_keys SET managed=1 WHERE binding_id=? AND key_id=?", bindingID, keyID)
		if err != nil {
			return ErrUnavailable
		}
		n, err := result.RowsAffected()
		if err != nil {
			return ErrUnavailable
		}
		if n == 0 {
			return ErrMissing
		}
		return nil
	})
}

// IsKeyManaged reads ownership without creating or migrating the registry.
// Schema-1 keys have unknown ownership and return false, never automatic consent
// to revoke. A missing history row returns ErrMissing in either schema.
func IsKeyManaged(ctx context.Context, path, bindingID, keyID string) (bool, error) {
	db, err := openRead(path)
	if err != nil {
		return false, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, ErrUnavailable
	}
	defer tx.Rollback()
	if err := version(ctx, tx, true); err != nil {
		return false, err
	}
	var v int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return false, ErrUnavailable
	}
	column := "managed"
	if v == 1 {
		column = "0"
	}
	var managed int
	err = tx.QueryRowContext(ctx, "SELECT "+column+" FROM binding_keys WHERE binding_id=? AND key_id=?", bindingID, keyID).Scan(&managed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrMissing
	}
	if err != nil || (managed != 0 && managed != 1) {
		return false, ErrUnavailable
	}
	return managed == 1, nil
}

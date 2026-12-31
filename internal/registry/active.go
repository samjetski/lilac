// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"database/sql"
	"errors"
	"os"
)

type ActiveBinding struct {
	ID string
	Active
}

// ListActive reads current non-revoked bindings, including legacy schema 1.
// It never creates or migrates a registry or includes superseded key references.
func ListActive(ctx context.Context, path string) ([]ActiveBinding, error) {
	result := []ActiveBinding{}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	db, err := openRead(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, ErrUnavailable
	}
	defer tx.Rollback()
	if err := version(ctx, tx, true); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,key_id,service,account FROM bindings WHERE revoked=0 ORDER BY id")
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var b ActiveBinding
		if err := rows.Scan(&b.ID, &b.KeyID, &b.Ref.Service, &b.Ref.Account); err != nil {
			return nil, ErrUnavailable
		}
		if !valid(b.ID, b.Active) {
			return nil, ErrInvalid
		}
		result = append(result, b)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return result, nil
}

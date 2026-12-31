// SPDX-License-Identifier: GPL-3.0-or-later

// Package registry stores credential references, never credential values.
package registry

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"github.com/samjetski/lilac/internal/secrets"
	_ "modernc.org/sqlite"
)

const Filename = "state.db"
const schemaVersion = 2

var (
	ErrUnavailable = errors.New("credential registry unavailable")
	ErrVersion     = errors.New("unsupported credential registry schema version; initialise with a compatible lilac version")
	ErrMissing     = errors.New("credential binding not found")
	ErrRevoked     = errors.New("credential binding revoked")
	ErrInvalid     = errors.New("invalid credential binding")
	ErrKeyIdentity = errors.New("credential key identity already has a different reference")
)

// Active identifies the key currently used by a binding. KeyID and Ref are metadata.
type Active struct {
	KeyID string
	Ref   secrets.Ref
}

func valid(id string, a Active) bool {
	return (secrets.Ref{Service: id, Account: a.KeyID}).Validate() == nil && a.Ref.Validate() == nil
}

func open(path, mode string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := url.Values{"mode": {mode}}
	if mode != "ro" {
		// Reserve the writer before reading state: deferred read-to-write lock
		// upgrades can otherwise make every competing writer fail as busy.
		q.Set("_txlock", "immediate")
		q.Set("_pragma", "busy_timeout(1000)")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, ErrUnavailable
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func version(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, legacy ...bool) error {
	var v int
	if err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return ErrUnavailable
	}
	if v != schemaVersion && !(len(legacy) > 0 && legacy[0] && v == 1) {
		return ErrVersion
	}
	return nil
}

// Initialise explicitly creates schema 2 or migrates schema 1. Empty version-0 databases
// can be retried after interrupted setup; nonempty databases are never reset.
// Future migrations belong in this write-side API.
// Newly created directories and files use 0700 and 0600 respectively.
func Initialise(ctx context.Context, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return ErrUnavailable
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return ErrUnavailable
	}
	if f != nil {
		if err := f.Close(); err != nil {
			return ErrUnavailable
		}
	}
	db, err := open(path, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	var v, objects int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return ErrUnavailable
	}
	if v == schemaVersion {
		return nil
	}
	if v != 0 && v != 1 {
		return ErrVersion
	}
	if v == 1 {
		// Reject a database merely labelled version 1 but missing its schema.
		for _, statement := range []string{
			"SELECT id,key_id,service,account,revoked FROM bindings LIMIT 0",
			"SELECT binding_id,key_id,service,account FROM binding_keys LIMIT 0",
		} {
			rows, err := tx.QueryContext(ctx, statement)
			if err != nil {
				return ErrUnavailable
			}
			rows.Close()
		}
	}
	if v == 0 {
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&objects); err != nil {
			return ErrUnavailable
		}
		if objects != 0 {
			return ErrVersion
		}
		_, err = tx.ExecContext(ctx, `CREATE TABLE bindings (
		id TEXT PRIMARY KEY NOT NULL, key_id TEXT NOT NULL,
		service TEXT NOT NULL, account TEXT NOT NULL,
		revoked INTEGER NOT NULL DEFAULT 0 CHECK (revoked IN (0,1))
	);
	CREATE TABLE binding_keys (
		binding_id TEXT NOT NULL, key_id TEXT NOT NULL,
		service TEXT NOT NULL, account TEXT NOT NULL,
		PRIMARY KEY (binding_id, key_id)
	); PRAGMA user_version = 1;`)
		if err != nil {
			return ErrUnavailable
		}
	}
	if _, err := tx.ExecContext(ctx, operationalSchema); err != nil {
		return ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return ErrUnavailable
	}
	return nil
}

// ChangeActive atomically creates or replaces the complete active reference and
// clears revocation. Write the new secret before publishing its reference here.
// All published references remain in binding_keys for later cleanup/revocation.
// Within a binding, a key ID must always identify the same service/account pair.
func ChangeActive(ctx context.Context, path, id string, a Active) error {
	if !valid(id, a) {
		return ErrInvalid
	}
	return write(ctx, path, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO binding_keys(binding_id,key_id,service,account) VALUES(?,?,?,?)
		ON CONFLICT(binding_id,key_id) DO NOTHING`, id, a.KeyID, a.Ref.Service, a.Ref.Account)
		if err != nil {
			return ErrUnavailable
		}
		var ref secrets.Ref
		if err := tx.QueryRowContext(ctx, "SELECT service,account FROM binding_keys WHERE binding_id=? AND key_id=?", id, a.KeyID).Scan(&ref.Service, &ref.Account); err != nil {
			return ErrUnavailable
		}
		if ref != a.Ref {
			return ErrKeyIdentity
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO bindings(id,key_id,service,account,revoked) VALUES(?,?,?,?,0)
		ON CONFLICT(id) DO UPDATE SET key_id=excluded.key_id, service=excluded.service, account=excluded.account, revoked=0`, id, a.KeyID, a.Ref.Service, a.Ref.Account)
		if err != nil {
			return ErrUnavailable
		}
		return nil
	})
}

// Revoke disables a binding without deleting its reference or native secret.
func Revoke(ctx context.Context, path, id string) error {
	return write(ctx, path, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, "UPDATE bindings SET revoked=1 WHERE id=?", id)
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

func write(ctx context.Context, path string, update func(*sql.Tx) error) error {
	db, err := open(path, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	if err := version(ctx, tx); err != nil {
		return err
	}
	if err := update(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return ErrUnavailable
	}
	return nil
}

// ReadActive opens mode=ro, verifies the schema, and closes all handles. It never
// creates directories, initialises/migrates a database, or uses immutable mode.
// Only rollback-journal databases are supported; reject WAL before SQLite can
// create shared-memory sidecars. Registry writers must not change journal mode.
func ReadActive(ctx context.Context, path, id string) (Active, error) {
	var a Active
	db, err := openRead(path)
	if err != nil {
		return a, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return a, ErrUnavailable
	}
	defer tx.Rollback()
	if err := version(ctx, tx, true); err != nil {
		return a, err
	}
	var revoked int
	err = tx.QueryRowContext(ctx, "SELECT key_id,service,account,revoked FROM bindings WHERE id=?", id).Scan(&a.KeyID, &a.Ref.Service, &a.Ref.Account, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return Active{}, ErrMissing
	}
	if err != nil {
		return Active{}, ErrUnavailable
	}
	if revoked != 0 {
		return Active{}, ErrRevoked
	}
	if !valid(id, a) {
		return Active{}, ErrInvalid
	}
	return a, nil
}

func openRead(path string) (*sql.DB, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	var header [20]byte
	_, err = f.ReadAt(header[:], 0)
	f.Close()
	if err != nil || string(header[:16]) != "SQLite format 3\x00" || header[18] != 1 || header[19] != 1 {
		return nil, ErrUnavailable
	}
	return open(path, "ro")
}

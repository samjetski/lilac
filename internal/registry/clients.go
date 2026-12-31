// SPDX-License-Identifier: GPL-3.0-or-later

package registry

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

const operationalSchema = `
ALTER TABLE binding_keys ADD COLUMN managed INTEGER NOT NULL DEFAULT 0 CHECK (managed IN (0,1));
CREATE TABLE clients (
 id TEXT PRIMARY KEY NOT NULL, kind TEXT NOT NULL, target TEXT NOT NULL,
 client TEXT NOT NULL, user TEXT NOT NULL, home TEXT NOT NULL,
 settings_path TEXT NOT NULL, gateway_url TEXT NOT NULL, target_identity TEXT NOT NULL,
 target_python TEXT NOT NULL DEFAULT '',
 last_attempt TEXT NOT NULL, last_success TEXT NOT NULL, last_verified TEXT NOT NULL,
 status TEXT NOT NULL, last_error TEXT NOT NULL,
 UNIQUE(kind,target,client,settings_path)
);
CREATE INDEX clients_user_location ON clients(kind,target,user,settings_path);
CREATE TABLE operations (
 id TEXT PRIMARY KEY NOT NULL, client_id TEXT NOT NULL REFERENCES clients(id),
 started_at TEXT NOT NULL, finished_at TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL, error_code TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX operations_pending ON operations(client_id) WHERE status='pending';
CREATE TABLE key_cleanup (
 binding_id TEXT NOT NULL, key_id TEXT NOT NULL, service TEXT NOT NULL,
 account TEXT NOT NULL, reason TEXT NOT NULL, created_at TEXT NOT NULL,
 resolved_at TEXT NOT NULL DEFAULT '', PRIMARY KEY(binding_id,key_id)
);
PRAGMA user_version=2;`

var (
	ErrTargetChanged  = errors.New("registry target identity or user changed; explicit replacement required")
	ErrAttemptPending = errors.New("registry attempt pending; reconcile and finish it before retrying")
	ErrTimestamp      = errors.New("registry operation timestamp precedes recorded operation")
)

// ClientRecord is operational metadata, not a saved configuration. Target is the
// logical locator; an empty TargetIdentity means unknown, never verified sameness.
type ClientRecord struct {
	ID             string    `json:"id"`
	Kind           string    `json:"kind"`
	Target         string    `json:"target"`
	Client         string    `json:"client"`
	User           string    `json:"user"`
	Home           string    `json:"home"`
	SettingsPath   string    `json:"settings_path"`
	GatewayURL     string    `json:"gateway_url"`
	TargetIdentity string    `json:"target_identity"`
	TargetPython   string    `json:"target_python,omitempty"`
	LastAttempt    time.Time `json:"last_attempt"`
	LastSuccess    time.Time `json:"last_success"`
	LastVerified   time.Time `json:"last_verified"`
	Status         string    `json:"status"`
	LastError      string    `json:"last_error"`
}

const clientColumns = `id,kind,target,client,user,home,settings_path,gateway_url,target_identity,target_python,last_attempt,last_success,last_verified,status,last_error`

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func scanClient(row interface{ Scan(...any) error }) (ClientRecord, error) {
	var r ClientRecord
	var attempt, success, verified string
	err := row.Scan(&r.ID, &r.Kind, &r.Target, &r.Client, &r.User, &r.Home, &r.SettingsPath, &r.GatewayURL, &r.TargetIdentity, &r.TargetPython, &attempt, &success, &verified, &r.Status, &r.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrMissing
	}
	if err != nil {
		return ClientRecord{}, ErrUnavailable
	}
	for _, p := range []struct {
		s    string
		dest *time.Time
	}{{attempt, &r.LastAttempt}, {success, &r.LastSuccess}, {verified, &r.LastVerified}} {
		if p.s != "" {
			*p.dest, err = time.Parse(time.RFC3339Nano, p.s)
			if err != nil {
				return ClientRecord{}, ErrUnavailable
			}
		}
	}
	return r, nil
}

func readOperational(ctx context.Context, file string, query func(*sql.Tx) error) error {
	db, err := openRead(file)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	if err := version(ctx, tx); err != nil {
		return err
	}
	return query(tx)
}

// FindClient selects an exact logical location, without asserting target identity.
func FindClient(ctx context.Context, path, kind, target, client, settings string) (ClientRecord, error) {
	var r ClientRecord
	err := readOperational(ctx, path, func(tx *sql.Tx) (err error) {
		r, err = scanClient(tx.QueryRowContext(ctx, "SELECT "+clientColumns+" FROM clients WHERE kind=? AND target=? AND client=? AND settings_path=?", kind, target, client, settings))
		return err
	})
	return r, err
}

func GetClient(ctx context.Context, path, id string) (ClientRecord, error) {
	var r ClientRecord
	err := readOperational(ctx, path, func(tx *sql.Tx) (err error) {
		r, err = scanClient(tx.QueryRowContext(ctx, "SELECT "+clientColumns+" FROM clients WHERE id=?", id))
		return err
	})
	return r, err
}

// ListClients returns an empty slice for an absent registry; it never creates it.
func ListClients(ctx context.Context, path string) ([]ClientRecord, error) {
	result := []ClientRecord{}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	err := readOperational(ctx, path, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT "+clientColumns+" FROM clients ORDER BY kind,target,client,settings_path,id")
		if err != nil {
			return ErrUnavailable
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanClient(rows)
			if err != nil {
				return err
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

func metadata(s string) bool {
	return len(s) <= 4096 && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// Codes are bounded identifiers supplied by the caller, never stderr or bodies.
func validCode(s string) bool {
	if len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

// BeginAttempt requires explicit Initialise first. An unfinished attempt must be
// reconciled with FinishAttempt before another can begin (including after a crash).
// Caller timestamps are retained exactly in UTC; stale timestamps are rejected.
// A previously known identity must be observed again; an absent observation is
// not evidence that it is safe to reuse the previous incarnation's binding.
func BeginAttempt(ctx context.Context, file string, record ClientRecord, at time.Time) (ClientRecord, error) {
	r := record
	if at.IsZero() || r.Kind == "" || r.Target == "" || r.Client == "" || !path.IsAbs(r.SettingsPath) || (r.Home != "" && !path.IsAbs(r.Home)) {
		return ClientRecord{}, ErrInvalid
	}
	for _, s := range []string{r.ID, r.Kind, r.Target, r.Client, r.User, r.Home, r.SettingsPath, r.GatewayURL, r.TargetIdentity, r.TargetPython} {
		if !metadata(s) {
			return ClientRecord{}, ErrInvalid
		}
	}
	if r.GatewayURL != "" {
		u, e := url.Parse(r.GatewayURL)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return ClientRecord{}, ErrInvalid
		}
	}
	err := write(ctx, file, func(tx *sql.Tx) error {
		old, err := scanClient(tx.QueryRowContext(ctx, "SELECT "+clientColumns+" FROM clients WHERE kind=? AND target=? AND client=? AND settings_path=?", r.Kind, r.Target, r.Client, r.SettingsPath))
		if err != nil && !errors.Is(err, ErrMissing) {
			return err
		}
		if err == nil {
			if old.TargetIdentity != "" && old.TargetIdentity != r.TargetIdentity || old.User != "" && r.User != "" && old.User != r.User {
				return ErrTargetChanged
			}
			if r.ID != "" && r.ID != old.ID {
				return ErrInvalid
			}
			if old.Status == "pending" {
				return ErrAttemptPending
			}
			var finished string
			if err := tx.QueryRowContext(ctx, "SELECT finished_at FROM operations WHERE client_id=? ORDER BY rowid DESC LIMIT 1", old.ID).Scan(&finished); err != nil {
				return ErrUnavailable
			}
			end, e := time.Parse(time.RFC3339Nano, finished)
			if e != nil {
				return ErrUnavailable
			}
			if at.Before(end) {
				return ErrTimestamp
			}
			r.ID = old.ID
			r.LastSuccess = old.LastSuccess
			r.LastVerified = old.LastVerified
			// User is an optional observation, not part of the logical locator.
			if r.User == "" {
				r.User = old.User
			}
		} else {
			if r.ID == "" {
				r.ID = uuid.NewString()
			}
			r.LastSuccess = time.Time{}
			r.LastVerified = time.Time{}
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM clients WHERE id=?", r.ID).Scan(&count); err != nil {
				return ErrUnavailable
			}
			if count != 0 {
				return ErrInvalid
			}
		}
		r.LastAttempt = at.UTC()
		r.Status = "pending"
		r.LastError = ""
		_, err = tx.ExecContext(ctx, `INSERT INTO clients (`+clientColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET user=excluded.user,home=excluded.home,gateway_url=excluded.gateway_url,target_identity=excluded.target_identity,target_python=excluded.target_python,last_attempt=excluded.last_attempt,status=excluded.status,last_error=''`, r.ID, r.Kind, r.Target, r.Client, r.User, r.Home, r.SettingsPath, r.GatewayURL, r.TargetIdentity, r.TargetPython, stamp(r.LastAttempt), stamp(r.LastSuccess), stamp(r.LastVerified), r.Status, r.LastError)
		if err != nil {
			return ErrUnavailable
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO operations(id,client_id,started_at,status) VALUES(?,?,?,'pending')", uuid.NewString(), r.ID, stamp(at))
		if err != nil {
			return ErrUnavailable
		}
		return nil
	})
	if err != nil {
		return ClientRecord{}, err
	}
	return r, nil
}

// RetireSandbox prevents future activation, including when an interrupted
// generation left a cleanup intent but no active binding. Keep all history.
func RetireSandbox(ctx context.Context, file, id string, at time.Time) error {
	return write(ctx, file, func(tx *sql.Tx) error {
		var managed int
		err := tx.QueryRowContext(ctx, `SELECT k.managed FROM bindings b LEFT JOIN binding_keys k
ON k.binding_id=b.id AND k.key_id=b.key_id AND k.service=b.service AND k.account=b.account
WHERE b.id=? AND b.revoked=0`, id).Scan(&managed)
		switch {
		case errors.Is(err, sql.ErrNoRows): // No published grant, or already retired.
		case err != nil || managed != 1:
			return ErrKeyIdentity
		default:
			_, err = tx.ExecContext(ctx, `INSERT INTO key_cleanup(binding_id,key_id,service,account,reason,created_at)
SELECT id,key_id,service,account,'sandbox_revocation',? FROM bindings WHERE id=?
ON CONFLICT(binding_id,key_id) DO UPDATE SET reason=excluded.reason,resolved_at=''`, stamp(at), id)
			if err != nil {
				return ErrUnavailable
			}
		}
		result, err := tx.ExecContext(ctx, "UPDATE clients SET status='revoked' WHERE id=? AND kind='sbx'", id)
		if err != nil {
			return ErrUnavailable
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return ErrMissing
		}
		_, err = tx.ExecContext(ctx, "UPDATE bindings SET revoked=1 WHERE id=?", id)
		if err != nil {
			return ErrUnavailable
		}
		_, err = tx.ExecContext(ctx, "UPDATE operations SET status='failed',error_code='revoked',finished_at=? WHERE client_id=? AND status='pending'", stamp(at), id)
		if err != nil {
			return ErrUnavailable
		}
		return nil
	})
}

func FinishAttempt(ctx context.Context, path, id string, at time.Time, success, verified bool, errorCode string) error {
	if at.IsZero() || !validCode(errorCode) || success && errorCode != "" {
		return ErrInvalid
	}
	return write(ctx, path, func(tx *sql.Tx) error {
		r, err := scanClient(tx.QueryRowContext(ctx, "SELECT "+clientColumns+" FROM clients WHERE id=?", id))
		if err != nil {
			return err
		}
		if r.Status != "pending" {
			return ErrInvalid
		}
		if at.Before(r.LastAttempt) {
			return ErrTimestamp
		}
		r.Status = "failed"
		if success {
			r.Status = "succeeded"
			r.LastSuccess = at.UTC()
		}
		if verified {
			r.LastVerified = at.UTC()
		}
		_, err = tx.ExecContext(ctx, "UPDATE operations SET finished_at=?,status=?,error_code=? WHERE client_id=? AND status='pending'", stamp(at), r.Status, errorCode, id)
		if err != nil {
			return ErrUnavailable
		}
		_, err = tx.ExecContext(ctx, "UPDATE clients SET last_success=?,last_verified=?,status=?,last_error=? WHERE id=?", stamp(r.LastSuccess), stamp(r.LastVerified), r.Status, errorCode, id)
		if err != nil {
			return ErrUnavailable
		}
		return nil
	})
}

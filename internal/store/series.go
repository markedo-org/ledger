package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"github.com/markedo-org/ledger/internal/types"
)

var (
	// ErrNoSeries is a create_task against a prefix the ledger has never been
	// given. It used to surface as "sql: no rows in result set", which reads as
	// a server fault and sent agents looking for a permission they did not have.
	ErrNoSeries = errors.New("no such series")
	// ErrSeriesCap is the ledger already holding its maximum number of series.
	ErrSeriesCap = errors.New("series cap reached")
)

// ListSeries returns the ledger's series in the order they were added, which
// keeps T first on every ledger that predates this.
func (s *Store) ListSeries(ctx context.Context, ledgerID string) ([]types.Series, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, ledger_id, prefix, next_n FROM series
		WHERE ledger_id = ? ORDER BY rowid ASC`, ledgerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]types.Series, 0)
	for rows.Next() {
		var ser types.Series
		if err := rows.Scan(&ser.ID, &ser.LedgerID, &ser.Prefix, &ser.NextN); err != nil {
			return nil, err
		}
		out = append(out, ser)
	}
	return out, rows.Err()
}

// CreateSeries adds a one-letter series to a ledger, numbered from 1. The cap
// is checked inside the same transaction as the insert so two admins racing
// for the last slot cannot both get it. An existing prefix is ErrConflict.
// makeDefault also points the ledger's default prefix at the new series.
func (s *Store) CreateSeries(ctx context.Context, ledgerID, prefix, actor string, max int, makeDefault bool) (types.Series, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out types.Series
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM series WHERE ledger_id = ? AND prefix = ?`,
			ledgerID, prefix).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return ErrConflict
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM series WHERE ledger_id = ?`, ledgerID).Scan(&n); err != nil {
			return err
		}
		if max > 0 && n >= max {
			return ErrSeriesCap
		}
		out = types.Series{ID: uuid.NewString(), LedgerID: ledgerID, Prefix: prefix, NextN: 1}
		if _, err := tx.ExecContext(ctx, `INSERT INTO series(id, ledger_id, prefix, next_n) VALUES (?,?,?,?)`,
			out.ID, ledgerID, prefix, 1); err != nil {
			return err
		}
		if makeDefault {
			if _, err := tx.ExecContext(ctx, `UPDATE ledgers SET default_prefix = ? WHERE id = ?`, prefix, ledgerID); err != nil {
				return err
			}
		}
		payload, _ := json.Marshal(map[string]any{"prefix": prefix, "default": makeDefault})
		_, err := tx.ExecContext(ctx, `INSERT INTO events(ledger_id, task_id, actor, kind, payload, created_at) VALUES (?,?,?,?,?,?)`,
			ledgerID, nil, actor, "series", string(payload), fmtTime(now()))
		return err
	})
	return out, err
}

// SetDefaultPrefix points create_task and next_task at an existing series when
// the caller passes no prefix. The series must already exist: a default that
// names nothing would turn every bare create into an error.
func (s *Store) SetDefaultPrefix(ctx context.Context, ledgerID, prefix, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM series WHERE ledger_id = ? AND prefix = ?`,
			ledgerID, prefix).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrNoSeries
		}
		res, err := tx.ExecContext(ctx, `UPDATE ledgers SET default_prefix = ? WHERE id = ?`, prefix, ledgerID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		payload, _ := json.Marshal(map[string]string{"default_prefix": prefix})
		_, err = tx.ExecContext(ctx, `INSERT INTO events(ledger_id, task_id, actor, kind, payload, created_at) VALUES (?,?,?,?,?,?)`,
			ledgerID, nil, actor, "default_prefix", string(payload), fmtTime(now()))
		return err
	})
}

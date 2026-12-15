package accounts

import (
	"database/sql"
	"encoding/json"
	"fmt"
)

// Store is the exim-facing adapter: export/import only needs Snapshot/Restore.
type Store struct{ M *Manager }

func (s Store) Snapshot() ([]byte, error) { return s.M.Snapshot() }
func (s Store) Restore(raw []byte) error  { return s.M.Restore(raw) }

// sqlitePersist implements Persister on top of the main SQLite DB.
type sqlitePersist struct{ db *sql.DB }

func NewSQLitePersister(db *sql.DB) Persister { return sqlitePersist{db: db} }

// Schema (created by the store's schema bootstrap):
//
//	CREATE TABLE IF NOT EXISTS accounts (
//	  user_id INTEGER PRIMARY KEY,
//	  data_json TEXT NOT NULL
//	);
const (
	loadSQL   = `SELECT data_json FROM accounts`
	upsertSQL = `INSERT INTO accounts(user_id, data_json) VALUES(?,?)
	             ON CONFLICT(user_id) DO UPDATE SET data_json=excluded.data_json`
	deleteSQL = `DELETE FROM accounts`
)

func (p sqlitePersist) LoadAccounts() (list []Account, pending []PendingAccount, err error) {
	rows, err := p.db.Query(loadSQL)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, nil, err
		}
		var rec struct {
			Account Account         `json:"account"`
			Pending *PendingAccount `json:"pending,omitempty"`
		}
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return nil, nil, fmt.Errorf("accounts: corrupt row: %w", err)
		}
		if rec.Pending != nil {
			pending = append(pending, *rec.Pending)
		} else {
			list = append(list, rec.Account)
		}
	}
	return list, pending, rows.Err()
}

func (p sqlitePersist) SaveAccounts(list []Account, pending []PendingAccount) error {
	tx, err := p.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(deleteSQL); err != nil {
		return err
	}
	for _, a := range list {
		raw, err := json.Marshal(map[string]any{"account": a})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(upsertSQL, a.UserID, string(raw)); err != nil {
			return err
		}
	}
	for i, p := range pending {
		raw, err := json.Marshal(map[string]any{"pending": p})
		if err != nil {
			return err
		}
		// negative synthetic keys keep pending rows out of real user id space
		if _, err := tx.Exec(upsertSQL, -(int64(i) + 1), string(raw)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/markedo-org/ledger/internal/store"
	_ "modernc.org/sqlite"
)

// A ledger written before default_prefix existed must open with T as its
// default, so every bare create keeps landing where it did before.
func TestMigrateDefaultPrefixKeepsOldLedgersOnT(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.sqlite")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE owners (id TEXT PRIMARY KEY, slug TEXT NOT NULL UNIQUE, max_ledgers INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL)`,
		`CREATE TABLE ledgers (id TEXT PRIMARY KEY, owner_id TEXT NOT NULL REFERENCES owners(id), slug TEXT NOT NULL, title TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, UNIQUE(owner_id, slug))`,
		`INSERT INTO owners VALUES ('o1', 'domainsbot', 8, '2026-01-01T00:00:00Z')`,
		`INSERT INTO ledgers(id, owner_id, slug, title, created_at) VALUES ('l1', 'o1', 'meridian', 'Meridian', '2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(path)
	if err != nil {
		t.Fatalf("open old db: %v", err)
	}
	defer s.Close()
	l, err := s.ResolveLedger(context.Background(), "domainsbot", "meridian")
	if err != nil {
		t.Fatal(err)
	}
	if l.DefaultPrefix != "T" || l.Prefix() != "T" {
		t.Fatalf("default prefix %q", l.DefaultPrefix)
	}
}

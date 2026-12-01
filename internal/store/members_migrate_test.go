package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/markedo-org/ledger/internal/store"
	"github.com/markedo-org/ledger/internal/types"
)

// Every live email-bound token becomes a member when the store opens, the way
// production's owner admins (lg@domainsbot.com and the rest) will on deploy.
func TestEmailTokensBecomeMembers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	boot, err := s.Bootstrap(ctx, "domainsbot", "meridian", "lg", "lgr_boot")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateToken(ctx, boot.Owner.ID, "lg", "", "admin", "lg@domainsbot.test", "lgr_a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateToken(ctx, boot.Owner.ID, "ann", boot.Ledger.ID, "write", "ann@example.test", "lgr_b"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateToken(ctx, boot.Owner.ID, "bot", boot.Ledger.ID, "write", "", "lgr_c"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateToken(ctx, boot.Owner.ID, "wide", "", "write", "wide@example.test", "lgr_d"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	// Make it look like a database from before 0.29, which never ran this.
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`DELETE FROM meta WHERE key = 'members_v1'`); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	for i := 0; i < 2; i++ { // opening twice must change nothing the second time
		s, err = store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		members, err := s.ListMembers(ctx, boot.Owner.ID)
		if err != nil || len(members) != 3 {
			t.Fatalf("pass %d members %+v %v", i, members, err)
		}
		byEmail := map[string]types.Member{}
		for _, m := range members {
			byEmail[m.Email] = m
		}
		if byEmail["lg@domainsbot.test"].Role != types.MemberAdmin {
			t.Fatalf("owner admin token's email should be an admin: %+v", byEmail)
		}
		if ann := byEmail["ann@example.test"]; ann.Role != types.MemberUser || ann.Ledgers["meridian"] != types.RoleWrite {
			t.Fatalf("ledger token's email should be a member on that ledger: %+v", ann)
		}
		if wide := byEmail["wide@example.test"]; wide.Ledgers["meridian"] != types.RoleWrite {
			t.Fatalf("an owner-wide write key's email should reach every board: %+v", wide)
		}
		if i == 0 {
			// An admin removes ann. The next start must not bring her back.
			if err := s.RemoveMember(ctx, boot.Owner.ID, byEmail["ann@example.test"].ID); err != nil {
				t.Fatal(err)
			}
		}
		_ = s.Close()
		if i == 0 {
			s, _ = store.Open(path)
			members, _ := s.ListMembers(ctx, boot.Owner.ID)
			for _, m := range members {
				if m.Email == "ann@example.test" {
					t.Fatal("a removed member came back on restart")
				}
			}
			_ = s.Close()
			return
		}
	}
}

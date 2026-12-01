package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/markedo-org/ledger/internal/types"
)

// ErrLastAdmin refuses to remove or demote an owner's only admin, which would
// leave nobody able to sign in and run the account.
var ErrLastAdmin = errors.New("last admin")

const memberLinkTTL = MagicTTL

// migrateEmailTokensToMembers gives every email that was bound to a live
// token a member row in that token's owner. Before members, the email on a
// token was the only way back into an account, so it is the record of who
// the people are. An owner-wide admin token makes its email an admin. A
// ledger-bound token makes a member with that role on that ledger. Running
// it again changes nothing.
func migrateEmailTokensToMembers(db *sql.DB) error {
	// Once only. Members are the source of truth afterwards: running this
	// again would bring back people an admin removed or demoted.
	var done int
	if err := db.QueryRow(`SELECT COUNT(*) FROM meta WHERE key = 'members_v1'`).Scan(&done); err != nil {
		return err
	}
	if done > 0 {
		return nil
	}
	// Grants made before 0.29 carry their client only on oauth_grants. Copy
	// it to the token row so they list as agents, and so removing the
	// member who approved them can find them.
	if _, err := db.Exec(`UPDATE tokens SET client_id = (SELECT g.client_id FROM oauth_grants g WHERE g.token_id = tokens.id)
		WHERE client_id = '' AND id IN (SELECT token_id FROM oauth_grants)`); err != nil {
		return err
	}
	if _, err := db.Exec(`UPDATE tokens SET client_name = 'ChatGPT' WHERE client_name = '' AND client_id LIKE 'https://chatgpt.com/%'`); err != nil {
		return err
	}
	rows, err := db.Query(`SELECT id, owner_id, COALESCE(ledger_id, ''), role, email, actor FROM tokens WHERE email != '' AND revoked_at = ''`)
	if err != nil {
		return err
	}
	type row struct{ id, owner, ledger, role, email, actor string }
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.owner, &r.ledger, &r.role, &r.email, &r.actor); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, r)
	}
	_ = rows.Close()
	for _, r := range all {
		var memberID, memberRole string
		err := db.QueryRow(`SELECT id, role FROM members WHERE owner_id = ? AND email = ?`, r.owner, r.email).Scan(&memberID, &memberRole)
		if err == sql.ErrNoRows {
			memberID = uuid.NewString()
			memberRole = types.MemberUser
			if r.role == types.RoleAdmin {
				memberRole = types.MemberAdmin
			}
			actor := r.actor
			if !types.ValidActor(actor) {
				actor = types.ActorFrom(strings.SplitN(r.email, "@", 2)[0], "member")
			}
			if _, err := db.Exec(`INSERT INTO members(id, owner_id, email, actor, role, created_at, created_by) VALUES (?,?,?,?,?,?,?)`,
				memberID, r.owner, r.email, actor, memberRole, fmtTime(now()), "migration"); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if r.role == types.RoleAdmin && memberRole != types.MemberAdmin {
			if _, err := db.Exec(`UPDATE members SET role = 'admin' WHERE id = ?`, memberID); err != nil {
				return err
			}
			memberRole = types.MemberAdmin
		}
		if memberRole != types.MemberAdmin && r.ledger != "" {
			if _, err := db.Exec(`INSERT OR IGNORE INTO member_ledgers(member_id, ledger_id, role) VALUES (?,?,?)`, memberID, r.ledger, r.role); err != nil {
				return err
			}
		}
		// An owner-wide write key reached every board, so its person does.
		if memberRole != types.MemberAdmin && r.ledger == "" {
			if _, err := db.Exec(`INSERT OR IGNORE INTO member_ledgers(member_id, ledger_id, role) SELECT ?, id, 'write' FROM ledgers WHERE owner_id = ?`, memberID, r.owner); err != nil {
				return err
			}
		}
		if _, err := db.Exec(`UPDATE tokens SET member_id = ? WHERE id = ? AND member_id = ''`, memberID, r.id); err != nil {
			return err
		}
	}
	_, err = db.Exec(`INSERT INTO meta(key, value) VALUES ('members_v1', ?)`, fmtTime(now()))
	return err
}

func scanMember(sc interface{ Scan(...any) error }) (types.Member, error) {
	var m types.Member
	var created string
	if err := sc.Scan(&m.ID, &m.OwnerID, &m.OwnerSlug, &m.Email, &m.Actor, &m.Role, &created, &m.CreatedBy); err != nil {
		return m, err
	}
	m.CreatedAt = parseTime(created)
	return m, nil
}

const memberCols = `m.id, m.owner_id, o.slug, m.email, m.actor, m.role, m.created_at, m.created_by`

func (s *Store) memberLedgers(ctx context.Context, memberID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT l.slug, ml.role FROM member_ledgers ml JOIN ledgers l ON l.id = ml.ledger_id
		WHERE ml.member_id = ? ORDER BY l.slug`, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var slug, role string
		if err := rows.Scan(&slug, &role); err != nil {
			return nil, err
		}
		out[slug] = role
	}
	return out, rows.Err()
}

// MemberByEmail is the member for an email in one owner, with its ledgers.
func (s *Store) MemberByEmail(ctx context.Context, ownerSlug, email string) (types.Member, error) {
	m, err := scanMember(s.db.QueryRowContext(ctx, `
		SELECT `+memberCols+` FROM members m JOIN owners o ON o.id = m.owner_id
		WHERE o.slug = ? AND m.email = ?`, ownerSlug, email))
	if err != nil {
		return m, err
	}
	m.Ledgers, err = s.memberLedgers(ctx, m.ID)
	return m, err
}

func (s *Store) MemberByID(ctx context.Context, ownerID, id string) (types.Member, error) {
	m, err := scanMember(s.db.QueryRowContext(ctx, `
		SELECT `+memberCols+` FROM members m JOIN owners o ON o.id = m.owner_id
		WHERE m.owner_id = ? AND m.id = ?`, ownerID, id))
	if err != nil {
		return m, err
	}
	m.Ledgers, err = s.memberLedgers(ctx, m.ID)
	return m, err
}

// MembershipsForEmail lists every owner an email belongs to.
func (s *Store) MembershipsForEmail(ctx context.Context, email string) ([]types.Member, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+memberCols+` FROM members m JOIN owners o ON o.id = m.owner_id
		WHERE m.email = ? ORDER BY o.slug`, email)
	if err != nil {
		return nil, err
	}
	var out []types.Member
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, m)
	}
	_ = rows.Close()
	for i := range out {
		if out[i].Ledgers, err = s.memberLedgers(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) ListMembers(ctx context.Context, ownerID string) ([]types.Member, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+memberCols+` FROM members m JOIN owners o ON o.id = m.owner_id
		WHERE m.owner_id = ? ORDER BY m.role = 'admin' DESC, m.email`, ownerID)
	if err != nil {
		return nil, err
	}
	var out []types.Member
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, m)
	}
	_ = rows.Close()
	for i := range out {
		if out[i].Ledgers, err = s.memberLedgers(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// MemberGrant is one change to a member: the owner role, or a role on a
// ledger. An empty LedgerID with Role admin or member sets the owner role. A
// LedgerID with an empty Role removes that ledger from the member.
type MemberGrant struct {
	LedgerID string
	Role     string
}

// UpsertMember adds a member or changes an existing one. Returning the member
// keeps a second invite of the same address idempotent.
func (s *Store) UpsertMember(ctx context.Context, ownerID, email, actor, createdBy string, g MemberGrant) (types.Member, error) {
	id, err := s.upsertMember(ctx, ownerID, email, actor, createdBy, g)
	if err == nil {
		err = s.capMemberAgents(ctx, ownerID, id)
	}
	if err != nil {
		return types.Member{}, err
	}
	return s.MemberByID(ctx, ownerID, id)
}

func (s *Store) upsertMember(ctx context.Context, ownerID, email, actor, createdBy string, g MemberGrant) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id string
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var role string
		err := tx.QueryRowContext(ctx, `SELECT id, role FROM members WHERE owner_id = ? AND email = ?`, ownerID, email).Scan(&id, &role)
		if err == sql.ErrNoRows {
			id = uuid.NewString()
			role = types.MemberUser
			if g.LedgerID == "" && g.Role == types.MemberAdmin {
				role = types.MemberAdmin
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO members(id, owner_id, email, actor, role, created_at, created_by) VALUES (?,?,?,?,?,?,?)`,
				id, ownerID, email, actor, role, fmtTime(now()), createdBy); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if g.LedgerID == "" {
			if g.Role == role || g.Role == "" {
				return nil
			}
			if role == types.MemberAdmin && g.Role != types.MemberAdmin {
				if err := lastAdminGuard(ctx, tx, ownerID, id); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, `UPDATE members SET role = ? WHERE id = ?`, g.Role, id)
			return err
		}
		if g.Role == "" {
			_, err := tx.ExecContext(ctx, `DELETE FROM member_ledgers WHERE member_id = ? AND ledger_id = ?`, id, g.LedgerID)
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO member_ledgers(member_id, ledger_id, role) VALUES (?,?,?)
			ON CONFLICT(member_id, ledger_id) DO UPDATE SET role = excluded.role`, id, g.LedgerID, g.Role)
		return err
	})
	return id, err
}

func lastAdminGuard(ctx context.Context, tx *sql.Tx, ownerID, memberID string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM members WHERE owner_id = ? AND role = 'admin' AND id != ?`, ownerID, memberID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrLastAdmin
	}
	return nil
}

// RemoveMember deletes a member, ends their sessions and revokes the agents
// they approved. Keys they created stay: a key belongs to the ledger it is
// bound to, and removing the person who typed the form should not stop CI.
func (s *Store) RemoveMember(ctx context.Context, ownerID, memberID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		var email, role string
		if err := tx.QueryRowContext(ctx, `SELECT email, role FROM members WHERE owner_id = ? AND id = ?`, ownerID, memberID).Scan(&email, &role); err != nil {
			return err
		}
		if role == types.MemberAdmin {
			if err := lastAdminGuard(ctx, tx, ownerID, memberID); err != nil {
				return err
			}
		}
		at := fmtTime(now())
		if _, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked_at = ? WHERE owner_id = ? AND member_id = ? AND client_id != '' AND revoked_at = ''`, at, ownerID, memberID); err != nil {
			return err
		}
		// An email left on a key would let the person sign in again by it.
		if _, err := tx.ExecContext(ctx, `UPDATE tokens SET email = '' WHERE owner_id = ? AND email = ?`, ownerID, email); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM member_ledgers WHERE member_id = ?`, memberID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM members WHERE id = ?`, memberID); err != nil {
			return err
		}
		// A session is per email, not per owner. Ending it is the safe side:
		// the person signs in again and keeps whatever other owners they had.
		_, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE email = ?`, email)
		return err
	})
}

// HasMember reports whether an email belongs to any owner.
func (s *Store) HasMember(ctx context.Context, email string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM members WHERE email = ?`, email).Scan(&n)
	return n > 0, err
}

// CreateMemberLink mints a one-time sign-in code for an email. A new link
// replaces any unused one for the same address and scope. ownerSlug scopes
// the session it makes to one owner; empty means every owner the address
// belongs to, which only a link mailed to that address may do.
func (s *Store) CreateMemberLink(ctx context.Context, email, ownerSlug string) (string, error) {
	code, err := newPrefixedCode("lgm_")
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM member_links WHERE email = ? AND owner_slug = ?`, email, ownerSlug); err != nil {
			return err
		}
		t := now()
		_, err := tx.ExecContext(ctx, `INSERT INTO member_links(id, code_hash, email, owner_slug, expires_at, created_at) VALUES (?,?,?,?,?,?)`,
			uuid.NewString(), HashToken(code), email, ownerSlug, fmtTime(t.Add(memberLinkTTL)), fmtTime(t))
		return err
	})
	return code, err
}

// PeekMemberLink reports the email on a live link without using it up. The
// confirm page shows it so a person knows which address they are signing in as.
func (s *Store) PeekMemberLink(ctx context.Context, plain string) (string, error) {
	var email, exp string
	err := s.db.QueryRowContext(ctx, `SELECT email, expires_at FROM member_links WHERE code_hash = ?`, HashToken(plain)).Scan(&email, &exp)
	if err != nil {
		return "", err
	}
	if !parseTime(exp).After(now()) {
		return "", sql.ErrNoRows
	}
	return email, nil
}

func (s *Store) ConsumeMemberLink(ctx context.Context, plain string) (email, ownerSlug string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err = s.withTx(ctx, func(tx *sql.Tx) error {
		var id, exp string
		if err := tx.QueryRowContext(ctx, `SELECT id, email, owner_slug, expires_at FROM member_links WHERE code_hash = ?`, HashToken(plain)).Scan(&id, &email, &ownerSlug, &exp); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM member_links WHERE id = ?`, id); err != nil {
			return err
		}
		if !parseTime(exp).After(now()) {
			return sql.ErrNoRows
		}
		return nil
	})
	return email, ownerSlug, err
}

func (s *Store) ReapMemberLinks(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `DELETE FROM member_links WHERE expires_at < ?`, fmtTime(now()))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// CreateMemberSession signs a person in by email. What the person may see
// is read from members on each request. ownerSlug, when set, confines the
// session to that owner.
func (s *Store) CreateMemberSession(ctx context.Context, email, ownerSlug, actor string, ttl time.Duration) (types.Session, string, error) {
	plain, err := NewSessionToken()
	if err != nil {
		return types.Session{}, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := now()
	sess := types.Session{ID: uuid.NewString(), Actor: actor, Email: email, OwnerSlug: ownerSlug, ExpiresAt: t.Add(ttl), CreatedAt: t}
	_, err = s.db.ExecContext(ctx, `INSERT INTO sessions(id, token_hash, actor, github_id, github_login, owner_slug, ledger_slug, role, token_id, email, expires_at, created_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		sess.ID, HashToken(plain), actor, "", "", ownerSlug, "", "", "", email, fmtTime(sess.ExpiresAt), fmtTime(sess.CreatedAt))
	return sess, plain, err
}

// ExpireTokenForTest moves a key's expiry. Tests only.
func (s *Store) ExpireTokenForTest(ctx context.Context, id string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE tokens SET expires_at = ? WHERE id = ?`, fmtTime(at), id)
	return err
}

// capMemberAgents disconnects agents a member approved that now reach further
// than the member does. Consent caps an agent at the person's role when they
// approve it; this keeps that true after the person is demoted, so a refresh
// token cannot outlive the reason it was granted. Keys the member made are
// left alone: a key belongs to its ledger.
func (s *Store) capMemberAgents(ctx context.Context, ownerID, memberID string) error {
	var role string
	if err := s.db.QueryRowContext(ctx, `SELECT role FROM members WHERE id = ?`, memberID).Scan(&role); err != nil {
		return err
	}
	if role == types.MemberAdmin {
		return nil
	}
	reach, err := s.memberLedgerIDs(ctx, memberID)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, COALESCE(ledger_id, ''), role FROM tokens
		WHERE owner_id = ? AND member_id = ? AND client_id != '' AND revoked_at = ''`, ownerID, memberID)
	if err != nil {
		return err
	}
	var kill []string
	for rows.Next() {
		var id, ledger, r string
		if err := rows.Scan(&id, &ledger, &r); err != nil {
			_ = rows.Close()
			return err
		}
		if ledger == "" || types.RoleRank(r) > types.RoleRank(reach[ledger]) {
			kill = append(kill, id)
		}
	}
	_ = rows.Close()
	if len(kill) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.withTx(ctx, func(tx *sql.Tx) error {
		for _, id := range kill {
			if _, err := tx.ExecContext(ctx, `UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at = ''`, fmtTime(now()), id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_access WHERE grant_id IN (SELECT id FROM oauth_grants WHERE token_id = ?)`, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) memberLedgerIDs(ctx context.Context, memberID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ledger_id, role FROM member_ledgers WHERE member_id = ?`, memberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			return nil, err
		}
		out[id] = role
	}
	return out, rows.Err()
}

// MarkAgentForTest makes a token row look like an OAuth connection. Tests only.
func (s *Store) MarkAgentForTest(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `UPDATE tokens SET client_id = 'https://client.test/c.json', client_name = 'Test' WHERE id = ?`, id)
	return err
}

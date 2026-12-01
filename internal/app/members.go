package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/markedo-org/ledger/internal/store"
	"github.com/markedo-org/ledger/internal/types"
)

// Members are the people in an owner. A member is an email address and a
// role: admin over the whole owner, or member with a role per ledger. There
// is no password. A person signs in with a one-time link to their address,
// and that sign-in covers every owner the address belongs to.
//
// This is what makes losing a token survivable: the account belongs to the
// people in it, not to whoever holds a particular secret.

// MemberInput adds or changes a member. Ledger empty with Role admin or
// member sets the owner role. Ledger set gives that ledger read, write or
// manage; Role empty takes the ledger away.
type MemberInput struct {
	Email  string
	Ledger string
	Role   string
}

func (a *App) ListMembers(ctx context.Context, tok types.Token, ownerSlug string) ([]types.Member, error) {
	if err := a.requireOwnerAdmin(tok); err != nil {
		return nil, err
	}
	o, err := a.resolveOwner(ctx, tok, ownerSlug)
	if err != nil {
		return nil, err
	}
	return a.Store.ListMembers(ctx, o.ID)
}

// PutMember invites a person or changes what they can reach. Owner admin
// only. Inviting sends a sign-in link when mail is on.
func (a *App) PutMember(ctx context.Context, tok types.Token, ownerSlug string, in MemberInput) (types.Member, error) {
	if err := a.requireOwnerAdmin(tok); err != nil {
		return types.Member{}, err
	}
	o, err := a.resolveOwner(ctx, tok, ownerSlug)
	if err != nil {
		return types.Member{}, err
	}
	email, err := NormalizeEmail(in.Email)
	if err != nil {
		return types.Member{}, err
	}
	if email == "" {
		return types.Member{}, fmt.Errorf("%w: email required", ErrInvalid)
	}
	role := strings.ToLower(strings.TrimSpace(in.Role))
	g := store.MemberGrant{Role: role}
	if ledger := strings.TrimSpace(in.Ledger); ledger != "" {
		l, err := a.Store.ResolveLedger(ctx, o.Slug, ledger)
		if err == sql.ErrNoRows {
			return types.Member{}, ErrNotFound
		}
		if err != nil {
			return types.Member{}, err
		}
		switch role {
		case "", types.RoleRead, types.RoleWrite, types.RoleManage:
		default:
			return types.Member{}, fmt.Errorf("%w: a ledger role is read, write or manage", ErrInvalid)
		}
		g.LedgerID = l.ID
	} else if role != types.MemberAdmin && role != types.MemberUser {
		return types.Member{}, fmt.Errorf("%w: an owner role is admin or member", ErrInvalid)
	}
	_, existed := a.Store.MemberByEmail(ctx, o.Slug, email)
	m, err := a.Store.UpsertMember(ctx, o.ID, email, types.ActorFrom(strings.SplitN(email, "@", 2)[0], "member"), memberLabel(tok), g)
	if errors.Is(err, store.ErrLastAdmin) {
		return m, fmt.Errorf("%w: %s is the last admin of %s; add another admin first", ErrPolicy, email, o.Slug)
	}
	if err != nil {
		return m, err
	}
	if existed == sql.ErrNoRows && a.MailEnabled() {
		if err := a.sendMemberLink(ctx, email, "You have been added to "+o.Slug+" on task-ledger. Sign in with this link."); err != nil {
			log.Printf("invite mail: %v", err)
		}
	}
	return m, nil
}

// RemoveMember takes a person out of an owner. Owner admin only. The last
// admin cannot be removed, so an owner can never end up with nobody able to
// run it.
func (a *App) RemoveMember(ctx context.Context, tok types.Token, ownerSlug, email string) error {
	if err := a.requireOwnerAdmin(tok); err != nil {
		return err
	}
	o, err := a.resolveOwner(ctx, tok, ownerSlug)
	if err != nil {
		return err
	}
	addr, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	m, err := a.Store.MemberByEmail(ctx, o.Slug, addr)
	if err == sql.ErrNoRows {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	err = a.Store.RemoveMember(ctx, o.ID, m.ID)
	if errors.Is(err, store.ErrLastAdmin) {
		return fmt.Errorf("%w: %s is the last admin of %s; add another admin first", ErrPolicy, addr, o.Slug)
	}
	return err
}

// sendMemberLink mails a one-time sign-in link to a member.
func (a *App) sendMemberLink(ctx context.Context, email, lead string) error {
	code, err := a.Store.CreateMemberLink(ctx, email, "")
	if err != nil {
		return err
	}
	link := a.publicBase() + "/login/email?code=" + code
	body := lead + " It expires in 15 minutes and works once.\n\n" + link + "\n\nIf you did not ask for this, ignore the message.\n"
	return a.Mail.Send(ctx, email, "Your task-ledger sign-in link", body)
}

// memberSignInURL mints a one-time sign-in URL without mailing it. The
// operator gets one when it creates an owner, so the hosted signup page can
// send the new admin straight to their board. Nobody has proved they own the
// address at that point, so the session it makes is confined to the new
// owner: signing up with someone else's address must not open their other
// owners. It is no more than the admin token the operator used to be handed.
func (a *App) memberSignInURL(ctx context.Context, email, ownerSlug string) (string, error) {
	code, err := a.Store.CreateMemberLink(ctx, email, ownerSlug)
	if err != nil {
		return "", err
	}
	return a.publicBase() + "/login/email?code=" + code, nil
}

// PeekMemberLink tells the confirm page which address a link signs in. It
// does not use the link up: mail scanners open links, and a link that a
// scanner could spend would never reach the person.
func (a *App) PeekMemberLink(ctx context.Context, code string) (string, error) {
	code = strings.TrimSpace(code)
	if !strings.HasPrefix(code, "lgm_") {
		return "", ErrUnauthorized
	}
	email, err := a.Store.PeekMemberLink(ctx, code)
	if err != nil {
		return "", ErrUnauthorized
	}
	return email, nil
}

// ConsumeMemberLink turns a link into a session for the email.
func (a *App) ConsumeMemberLink(ctx context.Context, code string) (types.Session, string, error) {
	email, owner, err := a.Store.ConsumeMemberLink(ctx, strings.TrimSpace(code))
	if err != nil {
		return types.Session{}, "", ErrUnauthorized
	}
	actor := types.ActorFrom(strings.SplitN(email, "@", 2)[0], "member")
	return a.Store.CreateMemberSession(ctx, email, owner, actor, SessionTTL)
}

// Access is what a browser session may do inside one owner. A member's
// rights are read from members on every request, so removing someone or
// changing their role takes effect at once rather than when the cookie ends.
type Access struct {
	Owner    types.Owner
	Actor    string
	Email    string
	MemberID string
	Admin    bool              // the whole owner
	Roles    map[string]string // ledger slug -> read|write|manage, when not Admin
	ledgers  map[string]types.Ledger
	tokenID  string
}

// RoleOn is the session's role on a ledger: manage for an admin, the ledger
// role for a member, empty when the ledger is out of reach.
func (x Access) RoleOn(ledger string) string {
	if x.Admin {
		return types.RoleManage
	}
	return x.Roles[ledger]
}

func (x Access) CanSee(ledger string) bool {
	if ledger == "" {
		return x.Admin || len(x.Roles) > 0
	}
	return x.RoleOn(ledger) != ""
}

func (x Access) CanManage(ledger string) bool { return x.RoleOn(ledger) == types.RoleManage }

// OwnerWide is an admin over the whole owner: members, new ledgers.
func (x Access) OwnerWide() bool { return x.Admin }

// Ledgers lists the ledgers the session reaches, by slug.
func (x Access) Ledgers() []string {
	out := make([]string, 0, len(x.ledgers))
	for slug := range x.ledgers {
		if x.CanSee(slug) {
			out = append(out, slug)
		}
	}
	sort.Strings(out)
	return out
}

// Token is the principal for acting on a ledger, or on the owner when ledger
// is empty. An admin acts as owner admin. A member acts with its ledger role.
func (x Access) Token(ledger string) types.Token {
	t := types.Token{ID: x.tokenID, Actor: x.Actor, Email: x.Email, OwnerID: x.Owner.ID, OwnerSlug: x.Owner.Slug, MemberID: x.MemberID}
	if x.Admin {
		t.Role = types.RoleAdmin
		return t
	}
	if l, ok := x.ledgers[ledger]; ok && x.Roles[ledger] != "" {
		t.Role = x.Roles[ledger]
		t.LedgerID = l.ID
		t.LedgerSlug = l.Slug
		return t
	}
	t.Role = types.RoleRead
	t.LedgerID = "-" // matches no ledger
	return t
}

// SessionAccess works out what a browser session may do in an owner.
func (a *App) SessionAccess(ctx context.Context, sess types.Session, ownerSlug string) (Access, error) {
	if sess.IsOperator() {
		return Access{}, ErrForbidden
	}
	o, err := a.Store.OwnerBySlug(ctx, ownerSlug)
	if err == sql.ErrNoRows {
		return Access{}, ErrNotFound
	}
	if err != nil {
		return Access{}, err
	}
	all, err := a.Store.ListLedgers(ctx, o.ID)
	if err != nil {
		return Access{}, err
	}
	x := Access{Owner: o, Actor: sess.Actor, Roles: map[string]string{}, ledgers: map[string]types.Ledger{}}
	for _, l := range all {
		x.ledgers[l.Slug] = l
	}
	if sess.Email != "" {
		if sess.OwnerSlug != "" && sess.OwnerSlug != ownerSlug {
			return Access{}, ErrForbidden
		}
		m, err := a.Store.MemberByEmail(ctx, ownerSlug, sess.Email)
		if err == sql.ErrNoRows {
			return Access{}, ErrForbidden
		}
		if err != nil {
			return Access{}, err
		}
		x.Email, x.MemberID, x.Actor = m.Email, m.ID, m.Actor
		x.Admin = m.Role == types.MemberAdmin
		for slug, role := range m.Ledgers {
			x.Roles[slug] = role
		}
		return x, nil
	}
	// A session signed in by pasting a key carries that key's reach. Reading
	// the key fresh means revoking it ends the session's rights now.
	tok := types.Token{OwnerSlug: sess.OwnerSlug, Role: sess.Role}
	if sess.TokenID != "" {
		live, err := a.Store.TokenByID(ctx, sess.TokenID)
		if err != nil {
			return Access{}, ErrUnauthorized
		}
		tok = live
		x.tokenID = live.ID
		x.MemberID = live.MemberID
	} else if sess.LedgerSlug != "" {
		tok.LedgerSlug = sess.LedgerSlug
		if l, ok := x.ledgers[sess.LedgerSlug]; ok {
			tok.LedgerID = l.ID
		}
	}
	if tok.OwnerSlug != ownerSlug {
		return Access{}, ErrForbidden
	}
	switch {
	case tok.Role == types.RoleAdmin:
		// Including a legacy admin key bound to one ledger: it could always
		// mint itself an owner-wide key, so it is an owner admin, and the
		// browser says so.
		x.Admin = true
	case tok.LedgerSlug != "":
		role := tok.Role
		if role == "" {
			role = types.RoleWrite
		}
		x.Roles[tok.LedgerSlug] = role
	default:
		// An owner-wide write key reaches every board to work tasks.
		for slug := range x.ledgers {
			x.Roles[slug] = types.RoleWrite
		}
	}
	return x, nil
}

// SessionOwners lists the owners a session reaches, for the signed-in home.
func (a *App) SessionOwners(ctx context.Context, sess types.Session) ([]types.Owner, error) {
	if sess.Email == "" {
		return a.OwnersForSession(ctx, sess)
	}
	ms, err := a.Store.MembershipsForEmail(ctx, sess.Email)
	if err != nil {
		return nil, err
	}
	out := make([]types.Owner, 0, len(ms))
	for _, m := range ms {
		if sess.OwnerSlug != "" && m.OwnerSlug != sess.OwnerSlug {
			continue
		}
		o, err := a.Store.OwnerBySlug(ctx, m.OwnerSlug)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, nil
}

// touchEvery is how stale last_used_at may get before a use writes it.
const touchEvery = 10 * time.Minute

func (a *App) touch(ctx context.Context, tok types.Token) {
	if tok.ID == "" {
		return
	}
	if tok.LastUsedAt != nil && time.Since(*tok.LastUsedAt) < touchEvery {
		return
	}
	if err := a.Store.TouchToken(ctx, tok.ID); err != nil {
		log.Printf("touch token: %v", err)
	}
}

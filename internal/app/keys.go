package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/markedo-org/ledger/internal/store"
	"github.com/markedo-org/ledger/internal/types"
)

// A key is a bearer token for a machine with nobody at the keyboard: CI, a
// server-side agent, a script. People sign in, and agents a person can click
// for connect with OAuth; keys are what is left. Each one is bound to a
// ledger unless an owner admin deliberately makes it owner-wide, names the
// agent that will hold it, and can expire.

// MaxKeyDays bounds a key's lifetime when one is asked for.
const MaxKeyDays = 3650

type CreateTokenInput struct {
	Actor  string
	Ledger string // empty: owner-scoped (owner admin only)
	Role   string
	Email  string
	// ExpiresInDays is the key's lifetime. Zero means it does not expire.
	ExpiresInDays int
}

type IssuedToken struct {
	Token types.Token
	Plain string
}

// CreateToken mints a key for an owner that already exists. Creating the
// owner in the first place goes through issueToken directly, because that one
// admin token is the whole point of provisioning an owner from a CLI.
func (a *App) CreateToken(ctx context.Context, tok types.Token, ownerSlug string, in CreateTokenInput) (IssuedToken, error) {
	// Without this the rest is theatre: an operator that can mint itself an
	// admin token for any owner still has root over every tenant, it just
	// takes one more call. An owner gets its admin at creation. If that is
	// lost, the way back is a member's email sign-in, not a host override.
	if tok.IsOperator() {
		r := strings.ToLower(strings.TrimSpace(in.Role))
		if r == types.RoleAdmin || r == types.RoleManage {
			return IssuedToken{}, fmt.Errorf("%w: the operator token cannot mint admin or manage keys for an existing owner; the owner's members do that after signing in", ErrForbidden)
		}
	}
	return a.issueToken(ctx, tok, ownerSlug, in)
}

func (a *App) issueToken(ctx context.Context, tok types.Token, ownerSlug string, in CreateTokenInput) (IssuedToken, error) {
	o, err := a.resolveOwner(ctx, tok, ownerSlug)
	if err != nil {
		return IssuedToken{}, err
	}
	actor := strings.ToLower(strings.TrimSpace(in.Actor))
	if !types.ValidActor(actor) {
		return IssuedToken{}, fmt.Errorf("%w: actor must be lowercase letters, digits, underscore or hyphen", ErrInvalid)
	}
	role := strings.ToLower(strings.TrimSpace(in.Role))
	if role == "" {
		role = types.RoleWrite
	}
	ledgerSlug := strings.TrimSpace(in.Ledger)
	// A manager mints for its own board, and only its own board.
	if !tok.IsOperator() && !tok.OwnerAdmin() {
		if tok.Role != types.RoleManage {
			return IssuedToken{}, fmt.Errorf("%w: minting keys needs manage on a ledger or owner admin", ErrForbidden)
		}
		if ledgerSlug == "" {
			ledgerSlug = tok.LedgerSlug
		}
		if ledgerSlug != tok.LedgerSlug {
			return IssuedToken{}, fmt.Errorf("%w: a ledger manager mints keys for %s only", ErrForbidden, tok.LedgerSlug)
		}
	}
	switch role {
	case types.RoleRead, types.RoleWrite, types.RoleManage:
	case types.RoleAdmin:
		// Admin of one ledger is manage. Old clients still ask for it.
		if ledgerSlug != "" {
			role = types.RoleManage
		} else if !tok.IsOperator() && !tok.OwnerAdmin() {
			return IssuedToken{}, fmt.Errorf("%w: only an owner admin mints owner-wide admin keys", ErrForbidden)
		}
	default:
		return IssuedToken{}, fmt.Errorf("%w: role must be read, write, manage, or admin", ErrInvalid)
	}
	if !tok.IsOperator() && !tok.OwnerAdmin() && types.RoleRank(role) > types.RoleRank(types.RoleManage) {
		return IssuedToken{}, fmt.Errorf("%w: a ledger manager cannot mint %s", ErrForbidden, role)
	}
	var ledgerID string
	if ledgerSlug != "" {
		l, err := a.Store.ResolveLedger(ctx, o.Slug, ledgerSlug)
		if err == sql.ErrNoRows {
			return IssuedToken{}, ErrNotFound
		}
		if err != nil {
			return IssuedToken{}, err
		}
		if l.OwnerID != o.ID {
			return IssuedToken{}, ErrForbidden
		}
		ledgerID = l.ID
	}
	// Owner-wide read would include every ledger under the owner. The point of
	// the role is to hand one board to a client and not the one next to it.
	if (role == types.RoleRead || role == types.RoleManage) && ledgerID == "" {
		return IssuedToken{}, fmt.Errorf("%w: a %s key must be bound to one ledger", ErrInvalid, role)
	}
	if in.ExpiresInDays < 0 || in.ExpiresInDays > MaxKeyDays {
		return IssuedToken{}, fmt.Errorf("%w: expires_in_days must be between 0 (never) and %d", ErrInvalid, MaxKeyDays)
	}
	var expires *time.Time
	if in.ExpiresInDays > 0 {
		t := time.Now().UTC().Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour)
		expires = &t
	}
	email, err := NormalizeEmail(in.Email)
	if err != nil {
		return IssuedToken{}, err
	}
	// An email makes a person a member. Adding people is an owner admin's
	// act, not a ledger manager's.
	if email != "" && !tok.OwnerAdmin() && !tok.IsOperator() {
		return IssuedToken{}, fmt.Errorf("%w: only an owner admin can put an email on a key; add the person as a member instead", ErrForbidden)
	}
	plain, err := store.NewToken()
	if err != nil {
		return IssuedToken{}, err
	}
	issued, err := a.Store.CreateTokenWith(ctx, store.TokenParams{
		OwnerID: o.ID, Actor: actor, LedgerID: ledgerID, Role: role, Email: email, Plain: plain,
		MemberID: tok.MemberID, ExpiresAt: expires,
	})
	if errors.Is(err, store.ErrConflict) {
		return IssuedToken{}, fmt.Errorf("%w: email already bound to a token", ErrConflict)
	}
	if err != nil {
		return IssuedToken{}, err
	}
	// An email on a key used to be how its holder signed in to the board.
	// Sign-in is per person now, so the address becomes a member with the
	// same reach as the key.
	if email != "" {
		var grants []store.MemberGrant
		switch {
		case role == types.RoleAdmin:
			grants = []store.MemberGrant{{Role: types.MemberAdmin}}
		case ledgerID != "":
			grants = []store.MemberGrant{{LedgerID: ledgerID, Role: role}}
		default:
			// An owner-wide write key reaches every board, so its person
			// does too.
			all, err := a.Store.ListLedgers(ctx, o.ID)
			if err != nil {
				return IssuedToken{}, err
			}
			grants = []store.MemberGrant{{Role: types.MemberUser}}
			for _, l := range all {
				grants = append(grants, store.MemberGrant{LedgerID: l.ID, Role: types.RoleWrite})
			}
		}
		for _, g := range grants {
			if _, err := a.Store.UpsertMember(ctx, o.ID, email, actor, memberLabel(tok), g); err != nil {
				return IssuedToken{}, err
			}
		}
	}
	return IssuedToken{Token: issued, Plain: plain}, nil
}

// ListTokens lists keys and connected agents. An owner admin sees every one
// under the owner. A ledger manager sees the ones bound to its ledger.
func (a *App) ListTokens(ctx context.Context, tok types.Token, ownerSlug string) ([]types.TokenInfo, error) {
	o, err := a.resolveOwner(ctx, tok, ownerSlug)
	if err != nil {
		return nil, err
	}
	if tok.IsOperator() {
		return nil, a.requireOwnerAdmin(tok)
	}
	all, err := a.Store.ListTokens(ctx, o.ID)
	if err != nil {
		return nil, err
	}
	if tok.OwnerAdmin() {
		return all, nil
	}
	if tok.Role != types.RoleManage {
		return nil, fmt.Errorf("%w: listing keys needs manage on a ledger or owner admin", ErrForbidden)
	}
	return filterTokens(all, tok.LedgerSlug), nil
}

// ListLedgerTokens is the keys and agents bound to one ledger, for whoever
// manages it.
func (a *App) ListLedgerTokens(ctx context.Context, tok types.Token, owner, ledger string) ([]types.TokenInfo, error) {
	l, err := a.manageLedger(ctx, tok, owner, ledger)
	if err != nil {
		return nil, err
	}
	all, err := a.Store.ListTokens(ctx, l.OwnerID)
	if err != nil {
		return nil, err
	}
	return filterTokens(all, l.Slug), nil
}

func filterTokens(all []types.TokenInfo, ledger string) []types.TokenInfo {
	out := make([]types.TokenInfo, 0)
	for _, t := range all {
		if t.LedgerSlug == ledger {
			out = append(out, t)
		}
	}
	return out
}

// RevokeToken kills a key or disconnects an agent for good. It refuses to
// revoke the token making the request, which is not squeamishness: a token
// cannot be un-revoked and the plaintext is gone, so revoking the one in your
// own hand can lock you out. Mint the replacement first, then revoke.
func (a *App) RevokeToken(ctx context.Context, tok types.Token, ownerSlug, tokenID string) (types.TokenInfo, error) {
	if tok.IsOperator() {
		return types.TokenInfo{}, a.requireOwnerAdmin(tok)
	}
	o, err := a.resolveOwner(ctx, tok, ownerSlug)
	if err != nil {
		return types.TokenInfo{}, err
	}
	tokenID = strings.TrimSpace(tokenID)
	if tokenID == "" {
		return types.TokenInfo{}, fmt.Errorf("%w: token id is required", ErrInvalid)
	}
	if tokenID == tok.ID {
		return types.TokenInfo{}, fmt.Errorf("%w: that is the token you are using. Mint the replacement first, then revoke this one with the new token", ErrInvalid)
	}
	target, err := a.Store.TokenInfoByID(ctx, o.ID, tokenID)
	if err == sql.ErrNoRows {
		return types.TokenInfo{}, ErrNotFound
	}
	if err != nil {
		return types.TokenInfo{}, err
	}
	if !tok.OwnerAdmin() {
		if tok.Role != types.RoleManage || target.LedgerSlug == "" || target.LedgerSlug != tok.LedgerSlug {
			return types.TokenInfo{}, fmt.Errorf("%w: revoking needs owner admin, or manage on the ledger the key is bound to", ErrForbidden)
		}
		// A manager runs a board, not the people above it.
		if types.RoleRank(target.Role) > types.RoleRank(types.RoleManage) {
			return types.TokenInfo{}, fmt.Errorf("%w: only an owner admin revokes an admin key", ErrForbidden)
		}
	}
	info, err := a.Store.RevokeToken(ctx, o.ID, tokenID)
	if err == sql.ErrNoRows {
		return types.TokenInfo{}, ErrNotFound
	}
	return info, err
}

// memberLabel is what "created by" records for an act: the member's email
// when a person is behind it, the actor otherwise.
func memberLabel(tok types.Token) string {
	if tok.Email != "" {
		return tok.Email
	}
	return tok.Actor
}

package app

import (
	"context"
	"fmt"

	"github.com/markedo-org/ledger/internal/types"
)

// Who may do what, in one place.
//
//	read    one ledger: list and get
//	write   one ledger (or, for old tokens, every ledger): work tasks
//	manage  one ledger: everything about it, including its series,
//	        settings, reset, and the keys and agents bound to it
//	admin   the whole owner: every ledger, new ledgers, members
//
// The operator provisions owners and is inside none of them.

// canManage reports whether tok has full control of l.
func canManage(tok types.Token, l types.Ledger) bool {
	if tok.IsOperator() || tok.OwnerID != l.OwnerID {
		return false
	}
	if tok.OwnerAdmin() {
		return true
	}
	return tok.Role == types.RoleManage && tok.LedgerID == l.ID
}

// manageLedger resolves a ledger the caller must have full control of.
func (a *App) manageLedger(ctx context.Context, tok types.Token, owner, ledger string) (types.Ledger, error) {
	if tok.IsOperator() {
		return types.Ledger{}, fmt.Errorf("%w: the operator token provisions owners and ledgers, it does not manage them", ErrForbidden)
	}
	l, err := a.Ledger(ctx, tok, owner, ledger)
	if err != nil {
		return l, err
	}
	if !canManage(tok, l) {
		return l, fmt.Errorf("%w: manage role required on %s/%s", ErrForbidden, l.OwnerSlug, l.Slug)
	}
	return l, nil
}

// requireOwnerAdmin is for acts over the whole owner: members, new ledgers,
// owner-wide keys.
func (a *App) requireOwnerAdmin(tok types.Token) error {
	if tok.OwnerAdmin() {
		return nil
	}
	if tok.IsOperator() {
		return fmt.Errorf("%w: the operator token provisions owners and ledgers, it is not an admin of this one", ErrForbidden)
	}
	return fmt.Errorf("%w: owner admin role required", ErrForbidden)
}

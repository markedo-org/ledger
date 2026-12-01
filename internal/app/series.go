package app

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/markedo-org/ledger/internal/store"
	"github.com/markedo-org/ledger/internal/types"
)

// A series is the letter in front of a handle. Every ledger is born with T.
// An owner admin adds more, up to MaxSeriesPerLedger, so one board can carry
// two numbering schemes (M-001 next to T-450) without a second ledger. Agents
// never mint a series by passing a new prefix: a typo would become a permanent
// series, and tasks cannot be deleted.

func normalizePrefix(prefix string) (string, error) {
	p := strings.ToUpper(strings.TrimSpace(prefix))
	if !types.ValidPrefix(p) {
		return "", fmt.Errorf("%w: series prefix must be one letter A-Z", ErrInvalid)
	}
	return p, nil
}

// ListSeries is readable by any token that can see the ledger, read tokens
// included, so an agent can find out which prefixes exist before it creates.
func (a *App) ListSeries(ctx context.Context, tok types.Token, owner, ledger string) (types.Ledger, []types.Series, error) {
	l, err := a.Ledger(ctx, tok, owner, ledger)
	if err != nil {
		return l, nil, err
	}
	ser, err := a.Store.ListSeries(ctx, l.ID)
	return l, ser, err
}

// CreateSeries adds a series to a ledger. Owner admin only. makeDefault also
// makes it the series a create_task without a prefix lands in.
func (a *App) CreateSeries(ctx context.Context, tok types.Token, owner, ledger, prefix string, makeDefault bool) (types.Ledger, []types.Series, error) {
	if err := a.requireAdmin(tok); err != nil {
		return types.Ledger{}, nil, err
	}
	p, err := normalizePrefix(prefix)
	if err != nil {
		return types.Ledger{}, nil, err
	}
	l, err := a.Ledger(ctx, tok, owner, ledger)
	if err != nil {
		return l, nil, err
	}
	if err := a.requireWritable(ctx, l); err != nil {
		return l, nil, err
	}
	_, err = a.Store.CreateSeries(ctx, l.ID, p, tok.Actor, MaxSeriesPerLedger, makeDefault)
	switch {
	case errors.Is(err, store.ErrConflict):
		return l, nil, fmt.Errorf("%w: series %s already exists on %s/%s", ErrConflict, p, l.OwnerSlug, l.Slug)
	case errors.Is(err, store.ErrSeriesCap):
		return l, nil, fmt.Errorf("%w: a ledger may have %d series or fewer", ErrPolicy, MaxSeriesPerLedger)
	case err != nil:
		return l, nil, err
	}
	return a.ListSeries(ctx, tok, owner, ledger)
}

// SetDefaultSeries points bare create_task and next_task calls at an existing
// series. Owner admin only.
func (a *App) SetDefaultSeries(ctx context.Context, tok types.Token, owner, ledger, prefix string) (types.Ledger, []types.Series, error) {
	if err := a.requireAdmin(tok); err != nil {
		return types.Ledger{}, nil, err
	}
	p, err := normalizePrefix(prefix)
	if err != nil {
		return types.Ledger{}, nil, err
	}
	l, err := a.Ledger(ctx, tok, owner, ledger)
	if err != nil {
		return l, nil, err
	}
	if err := a.requireWritable(ctx, l); err != nil {
		return l, nil, err
	}
	if err := a.Store.SetDefaultPrefix(ctx, l.ID, p, tok.Actor); err != nil {
		if errors.Is(err, store.ErrNoSeries) {
			return l, nil, a.noSeriesError(ctx, l, p)
		}
		return l, nil, err
	}
	return a.ListSeries(ctx, tok, owner, ledger)
}

// ResolvePrefix turns an optional prefix into the one a call should use: the
// caller's letter when given, the ledger's default otherwise.
func (a *App) ResolvePrefix(ctx context.Context, tok types.Token, owner, ledger, prefix string) (string, error) {
	if strings.TrimSpace(prefix) != "" {
		return normalizePrefix(prefix)
	}
	l, err := a.Ledger(ctx, tok, owner, ledger)
	if err != nil {
		return "", err
	}
	return l.Prefix(), nil
}

// noSeriesError says which series do exist and who can add one, because the
// agent that hits it cannot fix it and has to tell a human exactly what to ask.
func (a *App) noSeriesError(ctx context.Context, l types.Ledger, prefix string) error {
	have := []string{}
	if ser, err := a.Store.ListSeries(ctx, l.ID); err == nil {
		for _, s := range ser {
			have = append(have, s.Prefix)
		}
	}
	return fmt.Errorf("%w: series %s does not exist on %s/%s (series: %s). An owner admin adds it with create_series",
		ErrInvalid, prefix, l.OwnerSlug, l.Slug, strings.Join(have, ", "))
}

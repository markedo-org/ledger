package app_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/store"
	"github.com/markedo-org/ledger/internal/types"
)

func writeToken(t *testing.T, a *app.App, admin types.Token, actor string) types.Token {
	t.Helper()
	ctx := context.Background()
	issued, err := a.CreateToken(ctx, admin, "markedo", app.CreateTokenInput{Actor: actor, Ledger: "meta", Role: "write"})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := a.Auth(ctx, issued.Plain)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func prefixes(ser []types.Series) string {
	out := make([]string, 0, len(ser))
	for _, s := range ser {
		out = append(out, s.Prefix)
	}
	return strings.Join(out, ",")
}

// The bug this closes: create_task with prefix M on a ledger that only had T
// came back as "series M: sql: no rows in result set", and nothing could add M.
func TestUnknownSeriesIsRefusedWithWhatExists(t *testing.T) {
	a, admin := boot(t)
	w := writeToken(t, a, admin, "meridian")
	_, _, err := a.Create(context.Background(), w, "markedo", "meta", app.CreateInput{
		Prefix: "M", Title: "x", IdempotencyKey: "k",
	})
	if !errors.Is(err, app.ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
	msg := err.Error()
	if strings.Contains(msg, "sql") || !strings.Contains(msg, "series M does not exist") || !strings.Contains(msg, "(series: T)") || !strings.Contains(msg, "create_series") {
		t.Fatalf("unhelpful error: %s", msg)
	}
}

func TestCreateSeriesAllocatesItsOwnNumbers(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	w := writeToken(t, a, admin, "meridian")
	for i := 0; i < 2; i++ {
		if _, _, err := a.Create(ctx, w, "markedo", "meta", app.CreateInput{Title: "t", IdempotencyKey: "t" + string(rune('a'+i))}); err != nil {
			t.Fatal(err)
		}
	}
	l, ser, err := a.CreateSeries(ctx, admin, "markedo", "meta", "m", false)
	if err != nil {
		t.Fatal(err)
	}
	if prefixes(ser) != "T,M" || l.Prefix() != "T" {
		t.Fatalf("series %s default %s", prefixes(ser), l.Prefix())
	}
	m, _, err := a.Create(ctx, w, "markedo", "meta", app.CreateInput{Prefix: "m", Title: "m", IdempotencyKey: "m1"})
	if err != nil || m.Handle != "M-001" {
		t.Fatalf("M create: %+v %v", m, err)
	}
	bare, _, err := a.Create(ctx, w, "markedo", "meta", app.CreateInput{Title: "bare", IdempotencyKey: "b1"})
	if err != nil || bare.Handle != "T-003" {
		t.Fatalf("bare create should stay on T: %+v %v", bare, err)
	}
}

func TestDefaultSeriesTakesBareCreatesAndNext(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	w := writeToken(t, a, admin, "parallax")
	if _, _, err := a.Create(ctx, w, "markedo", "meta", app.CreateInput{Title: "old", IdempotencyKey: "old"}); err != nil {
		t.Fatal(err)
	}
	l, _, err := a.CreateSeries(ctx, admin, "markedo", "meta", "P", true)
	if err != nil || l.Prefix() != "P" {
		t.Fatalf("default: %v %s", err, l.Prefix())
	}
	p, _, err := a.Create(ctx, w, "markedo", "meta", app.CreateInput{Title: "new", IdempotencyKey: "new"})
	if err != nil || p.Handle != "P-001" {
		t.Fatalf("bare create should land in P: %+v %v", p, err)
	}
	prefix, err := a.ResolvePrefix(ctx, w, "markedo", "meta", "")
	if err != nil || prefix != "P" {
		t.Fatalf("resolve: %s %v", prefix, err)
	}
	got, err := a.Next(ctx, w, "markedo", "meta", prefix, time.Minute)
	if err != nil || got.Handle != "P-001" {
		t.Fatalf("next in default series: %+v %v", got, err)
	}
	if _, _, err := a.SetDefaultSeries(ctx, admin, "markedo", "meta", "t"); err != nil {
		t.Fatal(err)
	}
	back, _, err := a.Create(ctx, w, "markedo", "meta", app.CreateInput{Title: "back", IdempotencyKey: "back"})
	if err != nil || back.Handle != "T-002" {
		t.Fatalf("default back to T: %+v %v", back, err)
	}
	if _, _, err := a.SetDefaultSeries(ctx, admin, "markedo", "meta", "Q"); !errors.Is(err, app.ErrInvalid) {
		t.Fatalf("default to a missing series must be refused, got %v", err)
	}
	if _, err := a.Next(ctx, w, "markedo", "meta", "Q", time.Minute); !errors.Is(err, app.ErrInvalid) {
		t.Fatalf("next on a missing series must say so, got %v", err)
	}
}

func TestCreateSeriesGuards(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	w := writeToken(t, a, admin, "meridian")
	if _, _, err := a.CreateSeries(ctx, w, "markedo", "meta", "M", false); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("write token must not add a series: %v", err)
	}
	if _, _, err := a.SetDefaultSeries(ctx, w, "markedo", "meta", "T"); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("write token must not move the default: %v", err)
	}
	for _, bad := range []string{"", "MM", "1", "é"} {
		if _, _, err := a.CreateSeries(ctx, admin, "markedo", "meta", bad, false); !errors.Is(err, app.ErrInvalid) {
			t.Fatalf("prefix %q: %v", bad, err)
		}
	}
	if _, _, err := a.CreateSeries(ctx, admin, "markedo", "meta", "T", false); !errors.Is(err, app.ErrConflict) {
		t.Fatalf("duplicate T: %v", err)
	}
	for _, p := range []string{"A", "B", "C", "D"} {
		if _, _, err := a.CreateSeries(ctx, admin, "markedo", "meta", p, false); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	if _, _, err := a.CreateSeries(ctx, admin, "markedo", "meta", "E", false); !errors.Is(err, app.ErrPolicy) {
		t.Fatalf("sixth series must hit the cap: %v", err)
	}
	_, ser, err := a.ListSeries(ctx, w, "markedo", "meta")
	if err != nil || prefixes(ser) != "T,A,B,C,D" {
		t.Fatalf("list as write token: %s %v", prefixes(ser), err)
	}
}

func TestResetRestartsEverySeries(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	if _, _, err := a.CreateSeries(ctx, admin, "markedo", "meta", "M", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Create(ctx, admin, "markedo", "meta", app.CreateInput{Title: "m", IdempotencyKey: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.ResetLedger(ctx, admin, "markedo", "meta", "markedo/meta"); err != nil {
		t.Fatal(err)
	}
	m, _, err := a.Create(ctx, admin, "markedo", "meta", app.CreateInput{Title: "m", IdempotencyKey: "m2"})
	if err != nil || m.Handle != "M-001" {
		t.Fatalf("after reset: %+v %v", m, err)
	}
}

func storeParams(ownerID, actor, ledgerID, role, memberID string) store.TokenParams {
	return store.TokenParams{OwnerID: ownerID, Actor: actor, LedgerID: ledgerID, Role: role, Plain: "lgr_" + actor, MemberID: memberID}
}

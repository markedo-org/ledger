package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/types"
)

func mint(t *testing.T, a *app.App, by types.Token, in app.CreateTokenInput) types.Token {
	t.Helper()
	ctx := context.Background()
	issued, err := a.CreateToken(ctx, by, "markedo", in)
	if err != nil {
		t.Fatalf("mint %+v: %v", in, err)
	}
	tok, err := a.Auth(ctx, issued.Plain)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// The point of manage: an agent given one board can run all of it, and
// nothing outside it.
func TestManageRunsOneBoardAndNothingElse(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	if err := a.Store.SetMaxLedgers(ctx, admin.OwnerID, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateLedger(ctx, admin, "markedo", app.CreateLedgerInput{Slug: "other"}); err != nil {
		t.Fatal(err)
	}
	m := mint(t, a, admin, app.CreateTokenInput{Actor: "meridian", Ledger: "meta", Role: types.RoleManage})

	if _, _, err := a.CreateSeries(ctx, m, "markedo", "meta", "M", true); err != nil {
		t.Fatalf("series: %v", err)
	}
	title := "Meridian"
	days := 14
	if _, err := a.PatchLedger(ctx, m, "markedo", "meta", &title, &days, nil); err != nil {
		t.Fatalf("settings: %v", err)
	}
	ci := mint(t, a, m, app.CreateTokenInput{Actor: "ci-meta", Role: types.RoleWrite, ExpiresInDays: 30})
	if ci.LedgerSlug != "meta" || ci.ExpiresAt == nil {
		t.Fatalf("manager key should default to its ledger and carry expiry: %+v", ci)
	}
	if keys, err := a.ListLedgerTokens(ctx, m, "markedo", "meta"); err != nil || len(keys) < 2 {
		t.Fatalf("list own keys: %d %v", len(keys), err)
	}
	if _, err := a.RevokeToken(ctx, m, "markedo", ci.ID); err != nil {
		t.Fatalf("revoke own key: %v", err)
	}
	if _, _, err := a.ResetLedger(ctx, m, "markedo", "meta", "markedo/meta"); err != nil {
		t.Fatalf("reset: %v", err)
	}

	forbidden := map[string]error{}
	_, _, forbidden["series elsewhere"] = a.CreateSeries(ctx, m, "markedo", "other", "X", false)
	_, forbidden["key elsewhere"] = a.CreateToken(ctx, m, "markedo", app.CreateTokenInput{Actor: "x", Ledger: "other"})
	_, forbidden["new ledger"] = a.CreateLedger(ctx, m, "markedo", app.CreateLedgerInput{Slug: "third"})
	_, forbidden["members"] = a.ListMembers(ctx, m, "markedo")
	_, _, forbidden["reset elsewhere"] = a.ResetLedger(ctx, m, "markedo", "other", "markedo/other")
	for what, err := range forbidden {
		if !errors.Is(err, app.ErrForbidden) {
			t.Errorf("%s: want forbidden, got %v", what, err)
		}
	}
	// Asking for admin as a manager yields manage on its own board, never an
	// owner-wide key.
	if k := mint(t, a, m, app.CreateTokenInput{Actor: "x", Role: types.RoleAdmin}); k.Role != types.RoleManage || k.LedgerSlug != "meta" {
		t.Errorf("manager minted %s on %q", k.Role, k.LedgerSlug)
	}
	// The admin key that minted the manager is not the manager's to revoke.
	if _, err := a.RevokeToken(ctx, m, "markedo", admin.ID); !errors.Is(err, app.ErrForbidden) {
		t.Errorf("revoke owner key: %v", err)
	}
}

func TestWriteCannotManage(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	w := mint(t, a, admin, app.CreateTokenInput{Actor: "worker", Ledger: "meta", Role: types.RoleWrite})
	if _, _, err := a.CreateSeries(ctx, w, "markedo", "meta", "M", false); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("series: %v", err)
	}
	if _, err := a.CreateToken(ctx, w, "markedo", app.CreateTokenInput{Actor: "x", Ledger: "meta"}); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("mint: %v", err)
	}
	title := "x"
	if _, err := a.PatchLedger(ctx, w, "markedo", "meta", &title, nil, nil); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("settings: %v", err)
	}
}

func TestExpiredKeyStopsWorkingAndUseIsRecorded(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	issued, err := a.CreateToken(ctx, admin, "markedo", app.CreateTokenInput{Actor: "ci", Ledger: "meta", ExpiresInDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Auth(ctx, issued.Plain); err != nil {
		t.Fatal(err)
	}
	keys, _ := a.ListTokens(ctx, admin, "markedo")
	used := false
	for _, k := range keys {
		used = used || (k.ID == issued.Token.ID && k.LastUsedAt != nil)
	}
	if !used {
		t.Fatal("last_used_at not recorded")
	}
	if err := a.Store.ExpireTokenForTest(ctx, issued.Token.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Auth(ctx, issued.Plain); !errors.Is(err, app.ErrUnauthorized) {
		t.Fatalf("expired key authenticated: %v", err)
	}
	if _, err := a.CreateToken(ctx, admin, "markedo", app.CreateTokenInput{Actor: "ci", Ledger: "meta", ExpiresInDays: app.MaxKeyDays + 1}); !errors.Is(err, app.ErrInvalid) {
		t.Fatalf("absurd expiry: %v", err)
	}
}

func TestMembersAndTheLastAdmin(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	lg, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "LG@Example.com", Role: types.MemberAdmin})
	if err != nil || lg.Role != types.MemberAdmin || lg.Email != "lg@example.com" {
		t.Fatalf("admin member %+v %v", lg, err)
	}
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "ann@example.com", Ledger: "meta", Role: types.RoleManage}); err != nil {
		t.Fatal(err)
	}
	members, err := a.ListMembers(ctx, admin, "markedo")
	if err != nil || len(members) != 2 {
		t.Fatalf("members %+v %v", members, err)
	}
	if err := a.RemoveMember(ctx, admin, "markedo", "lg@example.com"); !errors.Is(err, app.ErrPolicy) {
		t.Fatalf("removing the only admin must be refused: %v", err)
	}
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "backup@example.com", Role: types.MemberAdmin}); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveMember(ctx, admin, "markedo", "lg@example.com"); err != nil {
		t.Fatalf("remove with a second admin: %v", err)
	}
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "x@example.com", Role: "owner"}); !errors.Is(err, app.ErrInvalid) {
		t.Fatalf("bad role: %v", err)
	}
}

func TestMemberSessionReachIsLiveAndAgentsGoWithTheMember(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "ann@example.com", Ledger: "meta", Role: types.RoleManage}); err != nil {
		t.Fatal(err)
	}
	sess, _, err := a.Store.CreateMemberSession(ctx, "ann@example.com", "", "ann", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	x, err := a.SessionAccess(ctx, sess, "markedo")
	if err != nil || !x.CanManage("meta") || x.OwnerWide() {
		t.Fatalf("access %+v %v", x, err)
	}
	// What a member does in the browser is recorded as them.
	tok := x.Token("meta")
	if _, _, err := a.CreateSeries(ctx, tok, "markedo", "meta", "A", false); err != nil {
		t.Fatalf("member manages: %v", err)
	}
	key, err := a.CreateToken(ctx, tok, "markedo", app.CreateTokenInput{Actor: "ann-ci", Ledger: "meta"})
	if err != nil {
		t.Fatal(err)
	}
	keys, _ := a.ListTokens(ctx, admin, "markedo")
	for _, k := range keys {
		if k.ID == key.Token.ID && k.CreatedBy != "ann@example.com" {
			t.Fatalf("created_by %q", k.CreatedBy)
		}
	}
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "ann@example.com", Ledger: "meta", Role: types.RoleRead}); err != nil {
		t.Fatal(err)
	}
	if x, _ := a.SessionAccess(ctx, sess, "markedo"); x.CanManage("meta") || x.RoleOn("meta") != types.RoleRead {
		t.Fatalf("demotion should apply at once: %+v", x)
	}
	if err := a.RemoveMember(ctx, admin, "markedo", "ann@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SessionAccess(ctx, sess, "markedo"); err == nil {
		t.Fatal("removed member still has access")
	}
	// The key she made belongs to the board and keeps working.
	if _, err := a.Auth(ctx, key.Plain); err != nil {
		t.Fatalf("key made by a removed member should survive: %v", err)
	}
}

func TestCreateOwnerMakesAnAdminMemberNotAToken(t *testing.T) {
	a, _ := boot(t)
	ctx := context.Background()
	a.PublicURL = "https://ledger.example"
	op := types.Token{Actor: "operator", Role: types.RoleOperator}
	created, err := a.CreateOwner(ctx, op, app.CreateOwnerInput{Slug: "acme", Ledger: "inbox", Email: "Boss@Acme.test"})
	if err != nil {
		t.Fatal(err)
	}
	if created.Token != nil || created.WriteToken != nil {
		t.Fatal("no actor was asked for, so no token should be minted")
	}
	if created.Admin == nil || created.Admin.Email != "boss@acme.test" || created.Admin.Role != types.MemberAdmin {
		t.Fatalf("admin %+v", created.Admin)
	}
	if created.SignInURL == "" {
		t.Fatal("no sign-in url")
	}
	code := created.SignInURL[len("https://ledger.example/login/email?code="):]
	sess, _, err := a.ConsumeMemberLink(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	x, err := a.SessionAccess(ctx, sess, "acme")
	if err != nil || !x.OwnerWide() || !x.CanManage("inbox") {
		t.Fatalf("new admin access %+v %v", x, err)
	}
}

func TestLegacyLedgerBoundAdminKeepsOwnerPowers(t *testing.T) {
	// The bootstrap token is an admin with a home ledger. Production has one
	// that is an owner's only admin, so it must not be demoted.
	a, admin := boot(t)
	ctx := context.Background()
	if admin.LedgerSlug == "" || admin.Role != types.RoleAdmin {
		t.Skip("bootstrap token shape changed")
	}
	if err := a.Store.SetMaxLedgers(ctx, admin.OwnerID, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateLedger(ctx, admin, "markedo", app.CreateLedgerInput{Slug: "next"}); err != nil {
		t.Fatalf("legacy admin creates ledgers: %v", err)
	}
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "lg@example.com", Role: types.MemberAdmin}); err != nil {
		t.Fatalf("legacy admin adds members: %v", err)
	}
	// A ledger-scoped admin request today is manage.
	k := mint(t, a, admin, app.CreateTokenInput{Actor: "agent", Ledger: "next", Role: types.RoleAdmin})
	if k.Role != types.RoleManage {
		t.Fatalf("ledger-scoped admin should mint as manage, got %s", k.Role)
	}
}

// Review findings, 2026-12-01.
func TestRemovedMemberCannotComeBackThroughAKeyEmail(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	mailer := &fakeMail{}
	a.Mail = mailer
	if _, err := a.CreateToken(ctx, admin, "markedo", app.CreateTokenInput{Actor: "bob", Ledger: "meta", Role: types.RoleManage, Email: "bob@example.test"}); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveMember(ctx, admin, "markedo", "bob@example.test"); err != nil {
		t.Fatal(err)
	}
	mailer.n = 0
	if err := a.RequestMagicLink(ctx, "bob@example.test"); err != nil {
		t.Fatal(err)
	}
	if mailer.n != 0 {
		t.Fatalf("a removed member was mailed a sign-in link: %s", mailer.body)
	}
}

func TestManagerCannotAddPeopleThroughKeyEmail(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	m := mint(t, a, admin, app.CreateTokenInput{Actor: "meridian", Ledger: "meta", Role: types.RoleManage})
	if _, err := a.CreateToken(ctx, m, "markedo", app.CreateTokenInput{Actor: "x", Role: types.RoleManage, Email: "friend@example.test"}); !errors.Is(err, app.ErrForbidden) {
		t.Fatalf("manager put an email on a key: %v", err)
	}
}

func TestDemotingAMemberDisconnectsTheirStrongerAgents(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	m, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "carol@example.test", Ledger: "meta", Role: types.RoleManage})
	if err != nil {
		t.Fatal(err)
	}
	// Two agents carol approved: one manage, one read.
	strong, err := a.Store.CreateTokenWith(ctx, storeParams(admin.OwnerID, "carol-agent", admin.LedgerID, types.RoleManage, m.ID))
	if err != nil {
		t.Fatal(err)
	}
	weak, err := a.Store.CreateTokenWith(ctx, storeParams(admin.OwnerID, "carol-reader", admin.LedgerID, types.RoleRead, m.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.MarkAgentForTest(ctx, strong.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.MarkAgentForTest(ctx, weak.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "carol@example.test", Ledger: "meta", Role: types.RoleRead}); err != nil {
		t.Fatal(err)
	}
	keys, _ := a.ListTokens(ctx, admin, "markedo")
	for _, k := range keys {
		switch k.ID {
		case strong.ID:
			if !k.Revoked() {
				t.Error("a manage agent outlived its approver's demotion to read")
			}
		case weak.ID:
			if k.Revoked() {
				t.Error("a read agent was disconnected though it is within the new role")
			}
		}
	}
}

// Signup hands its sign-in link to whoever filled in the form, before anyone
// has proved the address. Using someone else's address must not open their
// existing owners.
func TestSignupLinkCannotOpenTheAddressesOtherOwners(t *testing.T) {
	a, admin := boot(t)
	ctx := context.Background()
	a.PublicURL = "https://ledger.example"
	if _, err := a.PutMember(ctx, admin, "markedo", app.MemberInput{Email: "victim@example.test", Role: types.MemberAdmin}); err != nil {
		t.Fatal(err)
	}
	op := types.Token{Actor: "operator", Role: types.RoleOperator}
	created, err := a.CreateOwner(ctx, op, app.CreateOwnerInput{Slug: "evil", Ledger: "x", Email: "victim@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	code := created.SignInURL[len("https://ledger.example/login/email?code="):]
	sess, _, err := a.ConsumeMemberLink(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SessionAccess(ctx, sess, "markedo"); err == nil {
		t.Fatal("a signup link reached another owner of the same address")
	}
	if owners, _ := a.SessionOwners(ctx, sess); len(owners) != 1 || owners[0].Slug != "evil" {
		t.Fatalf("owners %+v", owners)
	}
	if x, err := a.SessionAccess(ctx, sess, "evil"); err != nil || !x.OwnerWide() {
		t.Fatalf("own new owner %+v %v", x, err)
	}
}

package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/types"
)

func (r *agentRig) get(path string) (int, string) {
	r.t.Helper()
	res, err := r.client.Get(r.srv.URL + path)
	if err != nil {
		r.t.Fatal(err)
	}
	return res.StatusCode, mustBody(r.t, res)
}

func (r *agentRig) post(path, csrfFrom string, vals url.Values) (int, string) {
	r.t.Helper()
	_, page := r.get(csrfFrom)
	vals.Set("csrf", attr(page, `name="csrf" value="`))
	res, err := r.client.PostForm(r.srv.URL+path, vals)
	if err != nil {
		r.t.Fatal(err)
	}
	return res.StatusCode, mustBody(r.t, res)
}

// A person with manage on one board runs it from the browser: series, keys,
// reset. They do not see the owner's people or other boards' settings.
func TestBrowserManagerRunsTheBoard(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	if err := r.st.SetMaxLedgers(ctx, r.admin.OwnerID, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.CreateLedger(ctx, r.admin, "domainsbot", app.CreateLedgerInput{Slug: "parallax"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.PutMember(ctx, r.admin, "domainsbot", app.MemberInput{Email: "ann@example.test", Ledger: "meridian", Role: types.RoleManage}); err != nil {
		t.Fatal(err)
	}
	r.signIn("ann@example.test")
	settings := "/domainsbot/meridian/settings"

	code, page := r.get(settings)
	if code != http.StatusOK || !strings.Contains(page, r.srv.URL+"/domainsbot/meridian/mcp") || !strings.Contains(page, "Add a series") {
		t.Fatalf("settings %d %s", code, page)
	}
	code, page = r.post(settings+"/series", settings, url.Values{"prefix": {"m"}, "default": {"1"}})
	if code != http.StatusOK || !strings.Contains(page, "Added series M-") || !strings.Contains(page, "M-001") {
		t.Fatalf("add series %d %s", code, page)
	}
	code, page = r.post(settings+"/keys", settings, url.Values{"actor": {"ci-meridian"}, "role": {"write"}, "expires_in_days": {"90"}})
	key := page
	if i := strings.Index(key, `<pre class="secret"><code>`); i >= 0 {
		key = key[i+len(`<pre class="secret"><code>`):]
		key = key[:strings.Index(key, "<")]
	}
	if code != http.StatusOK || !strings.HasPrefix(key, "lgr_") || !strings.Contains(page, "ci-meridian") {
		t.Fatalf("create key %d %s", code, page)
	}
	if _, err := r.a.Auth(ctx, key); err != nil {
		t.Fatalf("browser-made key: %v", err)
	}
	if code, page = r.get(settings); strings.Contains(page, key) {
		t.Fatal("a key must be shown once")
	}
	code, page = r.post(settings+"/reset", settings, url.Values{"confirm": {"domainsbot/meridian"}})
	if code != http.StatusOK || !strings.Contains(page, "Reset.") {
		t.Fatalf("reset %d %s", code, page)
	}

	if code, _ := r.get("/domainsbot/parallax/settings"); code == http.StatusOK {
		t.Fatal("a manager of one board opened another board's settings")
	}
	if code, _ := r.get("/domainsbot/parallax"); code == http.StatusOK {
		t.Fatal("a member saw a board they were not given")
	}
	_, page = r.get("/domainsbot")
	if strings.Contains(page, `id="members"`) || strings.Contains(page, "parallax") {
		t.Fatalf("owner page leaked people or boards: %s", page)
	}
}

func TestBrowserAdminAddsPeople(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	if _, err := r.a.PutMember(ctx, r.admin, "domainsbot", app.MemberInput{Email: "lg@domainsbot.test", Role: types.MemberAdmin}); err != nil {
		t.Fatal(err)
	}
	r.signIn("lg@domainsbot.test")
	code, page := r.post("/domainsbot/members", "/domainsbot", url.Values{"email": {"backup@domainsbot.test"}, "access": {"admin"}})
	if code != http.StatusOK || !strings.Contains(page, "backup@domainsbot.test") {
		t.Fatalf("invite %d %s", code, page)
	}
	code, page = r.post("/domainsbot/members", "/domainsbot", url.Values{"email": {"ann@example.test"}, "access": {"ledger"}, "ledger": {"meridian"}, "role": {"read"}})
	if code != http.StatusOK || !strings.Contains(page, "ann@example.test") {
		t.Fatalf("invite member %d %s", code, page)
	}
	code, page = r.post("/domainsbot/members", "/domainsbot", url.Values{"email": {"backup@domainsbot.test"}, "action": {"remove"}})
	if code != http.StatusOK || strings.Contains(page, ">backup@domainsbot.test<") {
		t.Fatalf("remove %d %s", code, page)
	}
}

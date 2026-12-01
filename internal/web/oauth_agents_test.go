package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/store"
	"github.com/markedo-org/ledger/internal/types"
)

type agentRig struct {
	t      *testing.T
	a      *app.App
	st     *store.Store
	srv    *httptest.Server
	admin  types.Token
	client *http.Client
}

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	plain, err := store.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Bootstrap(context.Background(), "domainsbot", "meridian", "lg", plain); err != nil {
		t.Fatal(err)
	}
	a := app.New(st)
	s, err := New(a)
	if err != nil {
		t.Fatal(err)
	}
	s.Auth.RequireHTML = true // as on task-ledger.com
	httpSrv := httptest.NewServer(s.Handler())
	t.Cleanup(httpSrv.Close)
	a.PublicURL = httpSrv.URL
	admin, err := a.Auth(context.Background(), plain)
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	return &agentRig{t: t, a: a, st: st, srv: httpSrv, admin: admin, client: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}
}

// signIn signs a member in the way a person does: open the emailed link,
// see who it is for, press Continue.
func (r *agentRig) signIn(email string) {
	r.t.Helper()
	ctx := context.Background()
	code, err := r.st.CreateMemberLink(ctx, email, "")
	if err != nil {
		r.t.Fatal(err)
	}
	res, err := r.client.Get(r.srv.URL + "/login/email?code=" + code)
	if err != nil {
		r.t.Fatal(err)
	}
	page := mustBody(r.t, res)
	if !strings.Contains(page, email) || !strings.Contains(page, "/login/email/confirm") {
		r.t.Fatalf("confirm page: %s", page)
	}
	// Opening the link must not spend it: scanners open links too.
	if _, err := r.a.PeekMemberLink(ctx, code); err != nil {
		r.t.Fatalf("GET spent the link: %v", err)
	}
	form := url.Values{"csrf": {attr(page, `name="csrf" value="`)}, "code": {code}}
	res, err = r.client.PostForm(r.srv.URL+"/login/email/confirm", form)
	if err != nil {
		r.t.Fatal(err)
	}
	mustBody(r.t, res)
	if res.StatusCode != http.StatusFound {
		r.t.Fatalf("confirm %d", res.StatusCode)
	}
}

func pkcePair() (verifier, challenge string) {
	verifier = strings.Repeat("v", 60)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestAgentConnectsWithManageAndRunsItsBoard(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	if _, err := r.a.PutMember(ctx, r.admin, "domainsbot", app.MemberInput{Email: "lg@domainsbot.test", Role: types.MemberAdmin}); err != nil {
		t.Fatal(err)
	}
	resource := r.srv.URL + "/domainsbot/meridian/mcp"

	// An unauthenticated MCP call tells the client where to sign in.
	res, err := http.Post(resource, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	mustBody(t, res)
	if res.StatusCode != http.StatusUnauthorized || !strings.Contains(res.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/domainsbot/meridian/mcp") {
		t.Fatalf("challenge %d %q", res.StatusCode, res.Header.Get("WWW-Authenticate"))
	}
	res, err = http.Get(r.srv.URL + "/.well-known/oauth-protected-resource/domainsbot/meridian/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if body := mustBody(t, res); !strings.Contains(body, `"resource":"`+resource+`"`) {
		t.Fatalf("resource metadata: %s", body)
	}

	// Dynamic registration, loopback redirect without a port.
	res, err = http.Post(r.srv.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"Claude Code","redirect_uris":["http://127.0.0.1/callback"],"token_endpoint_auth_method":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		ClientID string `json:"client_id"`
	}
	if body := mustBody(t, res); res.StatusCode != http.StatusCreated || json.Unmarshal([]byte(body), &reg) != nil || reg.ClientID == "" {
		t.Fatalf("register %d %s", res.StatusCode, body)
	}
	if res, _ := http.Post(r.srv.URL+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["http://evil.test/cb"]}`)); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("plain http redirect off loopback must be refused: %d", res.StatusCode)
	}

	r.signIn("lg@domainsbot.test")
	verifier, challenge := pkcePair()
	redirect := "http://127.0.0.1:54321/callback" // the client picked a port
	q := url.Values{
		"response_type": {"code"}, "client_id": {reg.ClientID}, "redirect_uri": {redirect},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
		"resource": {resource}, "state": {"s1"},
	}
	res, err = r.client.Get(r.srv.URL + "/oauth/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	page := mustBody(t, res)
	if !strings.Contains(page, "Connect Claude Code") || !strings.Contains(page, `value="manage"`) || !strings.Contains(page, `value="claude-meridian"`) {
		t.Fatalf("consent: %s", page)
	}
	if strings.Contains(page, "All of domainsbot") {
		t.Fatal("a per-ledger resource must not offer the whole owner")
	}
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "form-action 'self' http://127.0.0.1:54321") {
		t.Fatalf("CSP blocks the loopback return: %s", res.Header.Get("Content-Security-Policy"))
	}
	approve := url.Values{
		"csrf": {attr(page, `name="csrf" value="`)}, "pending": {attr(page, `name="pending" value="`)},
		"target": {"domainsbot/meridian"}, "role": {"manage"}, "actor": {"claude-meridian"},
	}
	res, err = r.client.PostForm(r.srv.URL+"/oauth/authorize", approve)
	if err != nil {
		t.Fatal(err)
	}
	mustBody(t, res)
	loc, _ := url.Parse(res.Header.Get("Location"))
	if res.StatusCode != http.StatusFound || loc == nil || loc.Host != "127.0.0.1:54321" || loc.Query().Get("state") != "s1" {
		t.Fatalf("callback %d %v", res.StatusCode, loc)
	}
	tokRes, err := http.PostForm(r.srv.URL+"/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "code_verifier": {verifier},
		"client_id": {reg.ClientID}, "redirect_uri": {redirect}, "resource": {resource},
	})
	if err != nil {
		t.Fatal(err)
	}
	var issued struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Scope   string `json:"scope"`
	}
	if body := mustBody(t, tokRes); tokRes.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &issued) != nil || issued.Scope != "ledger:manage offline_access" {
		t.Fatalf("token %d %s", tokRes.StatusCode, body)
	}

	// The agent runs its board through its own endpoint.
	list := mcpCallAt(t, resource, issued.Access, "tools/list", nil)
	for _, want := range []string{"create_series", "set_ledger", "create_token", "reset_ledger", "create_task"} {
		if !strings.Contains(list, `"`+want+`"`) {
			t.Fatalf("manage agent is missing %s: %s", want, list)
		}
	}
	for _, not := range []string{"create_ledger", "create_owner", "set_max_ledgers"} {
		if strings.Contains(list, `"`+not+`"`) {
			t.Fatalf("manage agent should not see %s", not)
		}
	}
	out := mcpCallAt(t, resource, issued.Access, "tools/call", map[string]any{"name": "create_series", "arguments": map[string]any{"prefix": "M", "default": true}})
	if !strings.Contains(out, `"default_prefix":"M"`) {
		t.Fatalf("create_series: %s", out)
	}
	out = mcpCallAt(t, resource, issued.Access, "tools/call", map[string]any{"name": "create_task", "arguments": map[string]any{"title": "first", "idempotency_key": "k1"}})
	if !strings.Contains(out, "M-001") {
		t.Fatalf("create_task: %s", out)
	}
	out = mcpCallAt(t, resource, issued.Access, "tools/call", map[string]any{"name": "list_tasks", "arguments": map[string]any{"ledger": "copernicus"}})
	if !strings.Contains(out, "serves domainsbot/meridian only") {
		t.Fatalf("a per-ledger endpoint must refuse another ledger: %s", out)
	}

	// The token is for this endpoint only.
	req, _ := http.NewRequest(http.MethodPost, r.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer "+issued.Access)
	req.Header.Set("Content-Type", "application/json")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	mustBody(t, res)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("access token used on another resource: %d", res.StatusCode)
	}

	// The board shows the agent, and who approved it.
	keys, err := r.a.ListLedgerTokens(ctx, r.admin, "domainsbot", "meridian")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, k := range keys {
		if k.Actor == "claude-meridian" {
			found = k.Kind == "agent" && k.ClientName == "Claude Code" && k.Role == types.RoleManage && k.CreatedBy == "lg@domainsbot.test" && k.LastUsedAt != nil
		}
	}
	if !found {
		t.Fatalf("agent row: %+v", keys)
	}

	// Refresh rotates. Presenting the old refresh token again means it was
	// copied: the connection is revoked.
	refresh := func(tok string) (int, string) {
		res, err := http.PostForm(r.srv.URL+"/oauth/token", url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {tok}, "client_id": {reg.ClientID}, "resource": {resource},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, mustBody(t, res)
	}
	code, body := refresh(issued.Refresh)
	var next struct {
		Access string `json:"access_token"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &next) != nil {
		t.Fatalf("refresh %d %s", code, body)
	}
	if code, _ := refresh(issued.Refresh); code == http.StatusOK {
		t.Fatal("replayed refresh token worked")
	}
	if _, err := r.a.Auth(ctx, next.Access); err == nil {
		t.Fatal("a replayed refresh token should revoke the whole connection")
	}
}

func TestConsentCannotExceedThePersonsOwnRole(t *testing.T) {
	r := newAgentRig(t)
	ctx := context.Background()
	if _, err := r.a.PutMember(ctx, r.admin, "domainsbot", app.MemberInput{Email: "ann@example.test", Ledger: "meridian", Role: types.RoleWrite}); err != nil {
		t.Fatal(err)
	}
	r.a.FetchClient = func(_ context.Context, id string) (app.OAuthClient, error) {
		return app.OAuthClient{ID: id, Name: "Codex", Host: "example.test", RedirectURIs: []string{"http://localhost/cb"}}, nil
	}
	r.signIn("ann@example.test")
	_, challenge := pkcePair()
	q := url.Values{
		"response_type": {"code"}, "client_id": {"https://example.test/codex.json"}, "redirect_uri": {"http://localhost:9999/cb"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "resource": {r.srv.URL + "/mcp"},
	}
	res, err := r.client.Get(r.srv.URL + "/oauth/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	page := mustBody(t, res)
	if !strings.Contains(page, `value="write"`) || strings.Contains(page, `value="manage"`) || strings.Contains(page, "All of domainsbot") {
		t.Fatalf("a writer should be offered up to write only: %s", page)
	}
	approve := url.Values{
		"csrf": {attr(page, `name="csrf" value="`)}, "pending": {attr(page, `name="pending" value="`)},
		"target": {"domainsbot/meridian"}, "role": {"manage"}, "actor": {"codex-meridian"},
	}
	res, err = r.client.PostForm(r.srv.URL+"/oauth/authorize", approve)
	if err != nil {
		t.Fatal(err)
	}
	if body := mustBody(t, res); res.StatusCode == http.StatusFound || !strings.Contains(body, "not available") {
		t.Fatalf("forged role accepted: %d %s", res.StatusCode, body)
	}
}

func TestUnknownClientCannotStartAConnection(t *testing.T) {
	r := newAgentRig(t)
	if _, err := r.a.PutMember(context.Background(), r.admin, "domainsbot", app.MemberInput{Email: "lg@domainsbot.test", Role: types.MemberAdmin}); err != nil {
		t.Fatal(err)
	}
	_, challenge := pkcePair()
	// Anonymous callers are sent to sign in before any client is resolved.
	anon, err := http.Get(r.srv.URL + "/oauth/authorize?client_id=https%3A%2F%2Fexample.test%2Fc.json")
	if err != nil {
		t.Fatal(err)
	}
	mustBody(t, anon)
	r.signIn("lg@domainsbot.test")
	q := url.Values{
		"response_type": {"code"}, "client_id": {"made-up"}, "redirect_uri": {"https://evil.test/cb"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
	}
	res, err := r.client.Get(r.srv.URL + "/oauth/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	body := mustBody(t, res)
	if res.StatusCode != http.StatusOK || strings.Contains(res.Header.Get("Location"), "evil.test") || !strings.Contains(body, "cannot be connected") {
		t.Fatalf("unknown client %d %s", res.StatusCode, body)
	}
}

func TestRedirectRules(t *testing.T) {
	cases := []struct {
		req  string
		reg  []string
		want bool
	}{
		{"http://127.0.0.1:5000/cb", []string{"http://127.0.0.1/cb"}, true},
		{"http://localhost:5000/cb", []string{"http://localhost:3000/cb"}, true},
		{"http://127.0.0.1:5000/other", []string{"http://127.0.0.1/cb"}, false},
		{"http://localhost:5000/cb", []string{"http://127.0.0.1/cb"}, false},
		{"https://chatgpt.com/connector_platform_oauth_redirect", []string{"https://chatgpt.com/connector_platform_oauth_redirect"}, true},
		{"https://chatgpt.com:8443/connector_platform_oauth_redirect", []string{"https://chatgpt.com/connector_platform_oauth_redirect"}, false},
		{"http://evil.test/cb", []string{"http://evil.test/cb"}, false},
		{"cursor://anysphere.cursor-mcp/oauth/callback", []string{"cursor://anysphere.cursor-mcp/oauth/callback"}, true},
		{"javascript:alert(1)", []string{"javascript:alert(1)"}, false},
	}
	for _, c := range cases {
		if got := app.RedirectAllowed(c.req, c.reg); got != c.want {
			t.Errorf("RedirectAllowed(%q, %v) = %v", c.req, c.reg, got)
		}
	}
}

func TestClientMetadataRefusesPrivateTargets(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := app.New(st)
	for _, id := range []string{
		"http://example.com/client.json",
		"https://127.0.0.1/client.json",
		"https://localhost/client.json",
		"https://10.0.0.1/client.json",
		"https://169.254.169.254/latest/meta-data",
		"https://example.com:8443/client.json",
		"https://example.com/",
	} {
		if _, err := a.ResolveClient(context.Background(), id); err == nil {
			t.Errorf("%s was fetched", id)
		}
	}
}

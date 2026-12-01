package web

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/types"
)

// The OAuth authorization server for MCP clients. The domain rules live in
// internal/app; this file is transport and the consent screen.

func (s *Server) oauthProtectedResource(c *gin.Context) {
	res := s.App.OAuthResource()
	if res == "" {
		c.String(http.StatusNotFound, "OAuth is not configured")
		return
	}
	if owner, ledger := c.Param("owner"), c.Param("ledger"); owner != "" {
		if _, err := s.App.PublicLedger(c.Request.Context(), owner, ledger); err != nil {
			c.String(http.StatusNotFound, "no such ledger")
			return
		}
		res = s.App.LedgerMCPURL(owner, ledger)
	}
	c.JSON(http.StatusOK, gin.H{
		"resource":                 res,
		"resource_name":            "task-ledger",
		"authorization_servers":    []string{s.App.Issuer()},
		"scopes_supported":         app.OAuthScopes,
		"bearer_methods_supported": []string{"header"},
	})
}

func (s *Server) oauthAuthorizationServer(c *gin.Context) {
	iss := s.App.Issuer()
	if iss == "" {
		c.String(http.StatusNotFound, "OAuth is not configured")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/oauth/authorize",
		"token_endpoint":                                 iss + "/oauth/token",
		"registration_endpoint":                          iss + "/oauth/register",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"client_id_metadata_document_supported":          true,
		"scopes_supported":                               app.OAuthScopes,
		"authorization_response_iss_parameter_supported": true,
	})
}

// oauthRegister is Dynamic Client Registration for public clients.
func (s *Server) oauthRegister(c *gin.Context) {
	if s.App.Issuer() == "" {
		c.String(http.StatusNotFound, "OAuth is not configured")
		return
	}
	var in struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_client_metadata", "error_description": "body must be JSON"})
		return
	}
	if in.TokenEndpointAuthMethod != "" && in.TokenEndpointAuthMethod != "none" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_client_metadata", "error_description": "only public clients (token_endpoint_auth_method none) are supported"})
		return
	}
	for _, g := range in.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_client_metadata", "error_description": "grant_types are authorization_code and refresh_token"})
			return
		}
	}
	cl, err := s.App.RegisterClient(c.Request.Context(), in.ClientName, in.RedirectURIs)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_redirect_uri", "error_description": strings.TrimPrefix(err.Error(), "invalid: ")})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, gin.H{
		"client_id":                  cl.ID,
		"client_name":                cl.Name,
		"redirect_uris":              cl.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

func (s *Server) oauthAuthorize(c *gin.Context) {
	if s.App.OAuthResource() == "" {
		c.String(http.StatusNotFound, "OAuth is not configured")
		return
	}
	ctx := c.Request.Context()
	// Sign in first. Resolving a client can fetch a URL, and that should not
	// be something an anonymous caller can make this server do.
	sess, ok := s.sessionFrom(c)
	if !ok || sess.IsOperator() {
		next := c.Request.URL.RequestURI()
		c.Redirect(http.StatusFound, "/login?next="+url.QueryEscape(next))
		return
	}
	clientID := c.Query("client_id")
	redirectURI := c.Query("redirect_uri")
	client, err := s.App.ResolveClient(ctx, clientID)
	if err != nil || !app.RedirectAllowed(redirectURI, client.RedirectURIs) {
		if err != nil {
			log.Printf("oauth client %q: %v", clientID, err)
		}
		s.renderConsent(c, consentView{Message: "That app cannot be connected: it did not identify itself in a way this server can check."})
		return
	}
	if c.Query("response_type") != "code" || c.Query("code_challenge_method") != "S256" {
		s.oauthErrorRedirect(c, redirectURI, c.Query("state"), "invalid_request")
		return
	}
	id, err := s.App.BeginOAuth(ctx, app.OAuthStart{
		ClientID: clientID, ClientName: client.Name, RedirectURI: redirectURI,
		CodeChallenge: c.Query("code_challenge"), Resource: c.Query("resource"),
		Scope: c.Query("scope"), State: c.Query("state"),
	})
	if err != nil {
		log.Printf("oauth begin: %v", err)
		s.oauthErrorRedirect(c, redirectURI, c.Query("state"), "invalid_request")
		return
	}
	p, err := s.App.OAuthPending(ctx, id)
	if err != nil {
		s.renderConsent(c, consentView{Message: "That connection request has expired. Start it again from the app."})
		return
	}
	targets, err := s.App.ConsentTargets(ctx, sess, p)
	if err != nil || len(targets) == 0 {
		msg := "You are signed in, but not to anything this app can connect to."
		if owner, ledger, _ := s.App.ParseResource(p.Resource); ledger != "" {
			msg = "You do not have access to " + owner + "/" + ledger + ". Ask an admin of " + owner + " to add you."
		}
		s.renderConsent(c, consentView{Message: msg})
		return
	}
	s.allowReturn(c, redirectURI)
	s.renderConsent(c, newConsentView(client, redirectURI, id, targets, sess))
}

func (s *Server) oauthAuthorizePost(c *gin.Context) {
	ctx := c.Request.Context()
	pendingID := c.PostForm("pending")
	p, perr := s.App.OAuthPending(ctx, pendingID)
	if perr == nil {
		s.allowReturn(c, p.RedirectURI)
	}
	if !s.checkCSRF(c) {
		s.renderConsent(c, consentView{Message: "That approval could not be completed. Start the connection again."})
		return
	}
	if perr != nil {
		s.renderConsent(c, consentView{Message: "That approval was already sent, or the request expired. If the app did not connect, start again from the app."})
		return
	}
	if c.PostForm("deny") != "" {
		loc, err := s.App.DenyOAuth(ctx, pendingID)
		if err != nil {
			s.renderConsent(c, consentView{Message: "That connection request has expired. Start it again from the app."})
			return
		}
		c.Redirect(http.StatusFound, loc)
		return
	}
	sess, ok := s.sessionFrom(c)
	if !ok {
		c.Redirect(http.StatusFound, "/login")
		return
	}
	loc, err := s.App.ConsentOAuth(ctx, sess, app.ConsentInput{
		PendingID: pendingID,
		Target:    c.PostForm("target"),
		Role:      c.PostForm("role"),
		Actor:     c.PostForm("actor"),
	})
	if err != nil {
		log.Printf("oauth consent: %v", err)
		msg := "That connection could not be approved. Start it again from the app."
		switch {
		case errors.Is(err, app.ErrInvalid):
			msg = strings.TrimPrefix(err.Error(), "invalid: ") + ". Start the connection again from the app."
		case errors.Is(err, app.ErrForbidden):
			msg = "That choice is not available to you. Start the connection again from the app."
		}
		s.renderConsent(c, consentView{Message: msg})
		return
	}
	c.Redirect(http.StatusFound, loc)
}

func (s *Server) oauthErrorRedirect(c *gin.Context, redirectURI, state, code string) {
	u, err := url.Parse(redirectURI)
	if err != nil || !app.ValidRedirectShape(redirectURI) {
		s.renderConsent(c, consentView{Message: "That app cannot be connected."})
		return
	}
	q := u.Query()
	q.Set("error", code)
	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", s.App.Issuer())
	u.RawQuery = q.Encode()
	c.Redirect(http.StatusFound, u.String())
}

func (s *Server) oauthToken(c *gin.Context) {
	if err := c.Request.ParseForm(); err != nil {
		oauthTokenError(c, "invalid_request")
		return
	}
	resource := c.Request.PostForm.Get("resource")
	clientID := c.Request.PostForm.Get("client_id")
	var out app.OAuthTokens
	var err error
	switch c.Request.PostForm.Get("grant_type") {
	case "authorization_code":
		out, err = s.App.ExchangeOAuthCode(c.Request.Context(),
			c.Request.PostForm.Get("code"),
			c.Request.PostForm.Get("code_verifier"),
			clientID,
			c.Request.PostForm.Get("redirect_uri"),
			resource)
	case "refresh_token":
		out, err = s.App.RefreshOAuth(c.Request.Context(),
			c.Request.PostForm.Get("refresh_token"),
			clientID,
			resource)
	default:
		oauthTokenError(c, "unsupported_grant_type")
		return
	}
	if err != nil {
		oauthTokenError(c, "invalid_grant")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.JSON(http.StatusOK, gin.H{
		"access_token":  out.Access,
		"token_type":    "Bearer",
		"expires_in":    out.Expires,
		"refresh_token": out.Refresh,
		"scope":         out.Scope,
	})
}

func oauthTokenError(c *gin.Context, code string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusBadRequest, gin.H{"error": code})
}

// allowReturn widens form-action on the consent page to the client's
// redirect origin. Chrome applies form-action to the whole redirect chain
// after a form submit, so 'self' alone drops the 302 back to the client and
// the code never arrives. The global policy stays 'self'.
func (s *Server) allowReturn(c *gin.Context, redirectURI string) {
	u, err := url.Parse(redirectURI)
	if err != nil || !app.ValidRedirectShape(redirectURI) {
		return
	}
	src := u.Scheme + ":"
	if u.Host != "" {
		src = u.Scheme + "://" + u.Host
	}
	if strings.ContainsAny(src, " ;'\"") {
		return
	}
	h := c.Writer.Header()
	csp := h.Get("Content-Security-Policy")
	const from = "form-action 'self'"
	if !strings.Contains(csp, from) || strings.Contains(csp, from+" "+src) {
		return
	}
	h.Set("Content-Security-Policy", strings.Replace(csp, from, from+" "+src, 1))
}

type consentRole struct {
	Name, Label, Hint string
	Default           bool
}

type consentView struct {
	Message      string
	Pending      string
	ClientName   string
	ClientHost   string
	Registered   bool
	RedirectHost string
	Targets      []app.ConsentTarget
	Roles        []consentRole
	Actor        string
	Signed       string
}

var roleText = map[string][2]string{
	types.RoleRead:   {"Read", "List and read tasks. Cannot change anything."},
	types.RoleWrite:  {"Work", "Create, claim, note and close tasks."},
	types.RoleManage: {"Manage", "Everything on this board: tasks, series, settings, keys, and reset."},
	types.RoleAdmin:  {"Owner admin", "Every board in the owner, new boards, and keys. Give this only to an agent that runs the account."},
}

func newConsentView(client app.OAuthClient, redirectURI, pending string, targets []app.ConsentTarget, sess types.Session) consentView {
	v := consentView{Pending: pending, ClientName: client.Name, ClientHost: client.Host, Registered: client.Registered, Targets: targets}
	if u, err := url.Parse(redirectURI); err == nil {
		v.RedirectHost = u.Host
		if v.RedirectHost == "" {
			v.RedirectHost = u.Scheme + ":"
		}
	}
	have := map[string]bool{}
	for _, t := range targets {
		for _, r := range t.Roles {
			have[r] = true
		}
	}
	def := types.RoleWrite
	if !have[def] {
		for _, r := range []string{types.RoleRead, types.RoleManage, types.RoleAdmin} {
			if have[r] {
				def = r
				break
			}
		}
	}
	for _, r := range []string{types.RoleRead, types.RoleWrite, types.RoleManage, types.RoleAdmin} {
		if have[r] {
			v.Roles = append(v.Roles, consentRole{Name: r, Label: roleText[r][0], Hint: roleText[r][1], Default: r == def})
		}
	}
	base := types.ActorFrom(strings.Fields(client.Name + " agent")[0], "agent")
	if len(targets) > 0 && targets[0].Ledger != "" {
		v.Actor = types.ActorFrom(base+"-"+targets[0].Ledger, base)
	} else {
		v.Actor = base
	}
	v.Signed = sess.Email
	if v.Signed == "" {
		v.Signed = sess.Actor
	}
	return v
}

func (s *Server) renderConsent(c *gin.Context, v consentView) {
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	_ = s.tmpl.ExecuteTemplate(c.Writer, "oauth", s.page(c, gin.H{
		"Title": "Connect an agent · task-ledger",
		"V":     v,
		"Gate":  true,
	}))
}

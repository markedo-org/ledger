package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/markedo-org/ledger/internal/store"
	"github.com/markedo-org/ledger/internal/types"
)

// task-ledger is its own OAuth 2.1 authorization server for MCP clients.
//
// A person signs in (email link, or a pasted key on a self-host without
// mail), an agent asks to connect, and the person picks the ledger, the role
// and the name the agent will act under. The role can be anything up to the
// person's own on that ledger. The grant is a token row like any key, with no
// plaintext kept: the client holds a one-hour access token and a rotating
// refresh token that resolve to it. Revoke the row to disconnect.
//
// Clients identify themselves with a Client ID Metadata Document (an https
// URL, which the MCP spec prefers) or by Dynamic Client Registration.

const (
	OAuthAccessTTL  = time.Hour
	OAuthCodeTTL    = 5 * time.Minute
	OAuthPendingTTL = 10 * time.Minute
)

// OAuthScopes is what the server advertises. A client asking for a ledger
// scope caps the role the person can grant it; asking for none leaves the
// choice entirely to the person.
var OAuthScopes = []string{"ledger:read", "ledger:write", "ledger:manage", "ledger:admin", "offline_access"}

func (a *App) Issuer() string {
	return strings.TrimRight(strings.TrimSpace(a.PublicURL), "/")
}

// OAuthResource is the owner-wide MCP endpoint, /mcp.
func (a *App) OAuthResource() string {
	iss := a.Issuer()
	if iss == "" {
		return ""
	}
	return iss + "/mcp"
}

// LedgerMCPURL is the MCP endpoint for one ledger. A config that names it
// holds no secret: the client signs in with OAuth, or sends a key.
func (a *App) LedgerMCPURL(owner, ledger string) string {
	return a.publicBase() + "/" + owner + "/" + ledger + "/mcp"
}

// ResourceMetadataURL is where RFC 9728 metadata for a resource lives.
func (a *App) ResourceMetadataURL(resource string) string {
	iss := a.Issuer()
	if iss == "" || !strings.HasPrefix(resource, iss+"/") {
		return ""
	}
	return iss + "/.well-known/oauth-protected-resource" + strings.TrimPrefix(resource, iss)
}

// OAuthResourceMetadataURL is the metadata for the owner-wide endpoint.
func (a *App) OAuthResourceMetadataURL() string { return a.ResourceMetadataURL(a.OAuthResource()) }

// WWWAuthenticate is the challenge for the owner-wide endpoint.
func (a *App) WWWAuthenticate() string { return a.WWWAuthenticateFor(a.OAuthResource()) }

// WWWAuthenticateFor points a client at the metadata for the endpoint it hit,
// which is how it learns where to sign in and which resource to ask for.
func (a *App) WWWAuthenticateFor(resource string) string {
	const realm = `Bearer realm="task-ledger"`
	meta := a.ResourceMetadataURL(resource)
	if meta == "" {
		return realm
	}
	return realm + `, resource_metadata="` + meta + `"`
}

// ParseResource splits a resource URL into owner and ledger. The owner-wide
// endpoint has both empty.
func (a *App) ParseResource(resource string) (owner, ledger string, ok bool) {
	iss := a.Issuer()
	if iss == "" {
		return "", "", false
	}
	if resource == iss+"/mcp" {
		return "", "", true
	}
	rest, found := strings.CutPrefix(resource, iss+"/")
	if !found {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[2] != "mcp" || !types.ValidSlug(parts[0]) || !types.ValidSlug(parts[1]) {
		return "", "", false
	}
	return parts[0], parts[1], true
}

type OAuthStart struct {
	ClientID      string
	ClientName    string
	RedirectURI   string
	CodeChallenge string
	Resource      string
	Scope         string
	State         string
}

// BeginOAuth records an authorization request until the person decides.
func (a *App) BeginOAuth(ctx context.Context, in OAuthStart) (string, error) {
	if a.OAuthResource() == "" {
		return "", fmt.Errorf("%w: LEDGER_PUBLIC_URL is not set", ErrInvalid)
	}
	if in.Resource == "" {
		in.Resource = a.OAuthResource()
	}
	owner, ledger, ok := a.ParseResource(in.Resource)
	if !ok {
		return "", fmt.Errorf("%w: resource", ErrInvalid)
	}
	if ledger != "" {
		if _, err := a.Store.ResolveLedger(ctx, owner, ledger); err != nil {
			return "", fmt.Errorf("%w: resource names no ledger", ErrInvalid)
		}
	}
	if !validPKCE(in.CodeChallenge) {
		return "", fmt.Errorf("%w: code_challenge", ErrInvalid)
	}
	scope, err := normalizeScope(in.Scope)
	if err != nil {
		return "", err
	}
	if len(in.State) > 512 || len(in.ClientID) > 512 || len(in.RedirectURI) > 512 || len(in.ClientName) > 200 {
		return "", fmt.Errorf("%w: parameter too long", ErrInvalid)
	}
	id, err := store.NewPrefixedSecret("lgp_")
	if err != nil {
		return "", err
	}
	err = a.Store.InsertOAuthPending(ctx, store.OAuthPending{
		ID: id, ClientID: in.ClientID, ClientName: in.ClientName, RedirectURI: in.RedirectURI,
		CodeChallenge: in.CodeChallenge, Resource: in.Resource,
		Scope: scope, State: in.State, ExpiresAt: time.Now().UTC().Add(OAuthPendingTTL),
	})
	return id, err
}

func (a *App) OAuthPending(ctx context.Context, id string) (store.OAuthPending, error) {
	p, err := a.Store.OAuthPending(ctx, id, time.Now().UTC())
	if err == sql.ErrNoRows {
		return p, ErrUnauthorized
	}
	return p, err
}

// ConsentTarget is one thing a person can connect an agent to: a ledger, or
// the whole owner (Ledger empty), with the roles they may grant there.
type ConsentTarget struct {
	Owner  string
	Ledger string
	Title  string
	Roles  []string
}

func (t ConsentTarget) Key() string {
	if t.Ledger == "" {
		return t.Owner + "/*"
	}
	return t.Owner + "/" + t.Ledger
}

// ConsentTargets lists what this session may connect the pending client to.
// A per-ledger resource offers that ledger only. The owner-wide endpoint
// offers every ledger the person reaches, and the whole owner to an admin.
func (a *App) ConsentTargets(ctx context.Context, sess types.Session, p store.OAuthPending) ([]ConsentTarget, error) {
	fixedOwner, fixedLedger, ok := a.ParseResource(p.Resource)
	if !ok {
		return nil, ErrInvalid
	}
	capRole := scopeCap(p.Scope)
	var owners []types.Owner
	if fixedOwner != "" {
		o, err := a.Store.OwnerBySlug(ctx, fixedOwner)
		if err != nil {
			return nil, ErrNotFound
		}
		owners = []types.Owner{o}
	} else {
		var err error
		if owners, err = a.SessionOwners(ctx, sess); err != nil {
			return nil, err
		}
	}
	var out []ConsentTarget
	for _, o := range owners {
		x, err := a.SessionAccess(ctx, sess, o.Slug)
		if err != nil {
			continue
		}
		for _, slug := range x.Ledgers() {
			if fixedLedger != "" && slug != fixedLedger {
				continue
			}
			roles := rolesUpTo(x.RoleOn(slug), capRole)
			if len(roles) == 0 {
				continue
			}
			out = append(out, ConsentTarget{Owner: o.Slug, Ledger: slug, Title: x.ledgers[slug].Title, Roles: roles})
		}
		if fixedLedger == "" && x.Admin && types.RoleRank(capRole) >= types.RoleRank(types.RoleAdmin) {
			out = append(out, ConsentTarget{Owner: o.Slug, Roles: []string{types.RoleAdmin}})
		}
	}
	return out, nil
}

// rolesUpTo is every ledger role from read up to both the person's own role
// and the client's requested cap.
func rolesUpTo(have, capRole string) []string {
	var out []string
	for _, r := range []string{types.RoleRead, types.RoleWrite, types.RoleManage} {
		if types.RoleRank(r) <= types.RoleRank(have) && types.RoleRank(r) <= types.RoleRank(capRole) {
			out = append(out, r)
		}
	}
	return out
}

type ConsentInput struct {
	PendingID string
	Target    string // owner/ledger, or owner/* for the whole owner
	Role      string
	Actor     string
}

// ConsentOAuth mints a one-time code for what the person chose. Everything
// is checked again against the session, not against what the form offered.
func (a *App) ConsentOAuth(ctx context.Context, sess types.Session, in ConsentInput) (string, error) {
	p, err := a.OAuthPending(ctx, in.PendingID)
	if err != nil {
		return "", err
	}
	targets, err := a.ConsentTargets(ctx, sess, p)
	if err != nil {
		return "", err
	}
	var target *ConsentTarget
	for i := range targets {
		if targets[i].Key() == in.Target {
			target = &targets[i]
		}
	}
	if target == nil {
		return "", fmt.Errorf("%w: that ledger is not yours to share", ErrForbidden)
	}
	role := strings.ToLower(strings.TrimSpace(in.Role))
	allowed := false
	for _, r := range target.Roles {
		allowed = allowed || r == role
	}
	if !allowed {
		return "", fmt.Errorf("%w: role %s is not available here", ErrForbidden, role)
	}
	actor := strings.ToLower(strings.TrimSpace(in.Actor))
	if !types.ValidActor(actor) {
		return "", fmt.Errorf("%w: the agent name must start with a letter and use lowercase letters, digits, hyphen or underscore", ErrInvalid)
	}
	x, err := a.SessionAccess(ctx, sess, target.Owner)
	if err != nil {
		return "", err
	}
	ledgerID := ""
	if target.Ledger != "" {
		ledgerID = x.ledgers[target.Ledger].ID
	}
	code, err := store.NewPrefixedSecret("lgc_")
	if err != nil {
		return "", err
	}
	if err := a.Store.InsertOAuthCode(ctx, code, store.OAuthCode{
		ClientID: p.ClientID, RedirectURI: p.RedirectURI, CodeChallenge: p.CodeChallenge,
		Resource: p.Resource, OwnerID: x.Owner.ID, LedgerID: ledgerID, Actor: actor,
		Role: role, MemberID: x.MemberID, ClientName: p.ClientName,
		State: p.State, ExpiresAt: time.Now().UTC().Add(OAuthCodeTTL),
	}); err != nil {
		return "", err
	}
	if err := a.Store.DeleteOAuthPending(ctx, in.PendingID); err != nil {
		return "", err
	}
	return a.oauthRedirect(p.RedirectURI, code, p.State, "")
}

func (a *App) DenyOAuth(ctx context.Context, pendingID string) (string, error) {
	p, err := a.OAuthPending(ctx, pendingID)
	if err != nil {
		return "", err
	}
	if err := a.Store.DeleteOAuthPending(ctx, pendingID); err != nil {
		return "", err
	}
	return a.oauthRedirect(p.RedirectURI, "", p.State, "access_denied")
}

type OAuthTokens struct {
	Access  string
	Refresh string
	Expires int
	Scope   string
}

func (a *App) ExchangeOAuthCode(ctx context.Context, code, verifier, clientID, redirectURI, resource string) (OAuthTokens, error) {
	c, err := a.Store.OAuthCode(ctx, strings.TrimSpace(code), time.Now().UTC())
	if err != nil {
		return OAuthTokens{}, ErrUnauthorized
	}
	if subtle.ConstantTimeCompare([]byte(c.ClientID), []byte(clientID)) != 1 ||
		subtle.ConstantTimeCompare([]byte(c.RedirectURI), []byte(redirectURI)) != 1 ||
		(resource != "" && resource != c.Resource) {
		return OAuthTokens{}, ErrUnauthorized
	}
	if !pkceS256(verifier, c.CodeChallenge) {
		return OAuthTokens{}, ErrUnauthorized
	}
	return a.issueOAuthPair(c.Role, func(keyPlain, accessPlain, refreshPlain string, exp time.Time) error {
		_, err := a.Store.CompleteOAuthGrant(ctx, code, keyPlain, accessPlain, refreshPlain, exp)
		return err
	})
}

func (a *App) RefreshOAuth(ctx context.Context, refresh, clientID, resource string) (OAuthTokens, error) {
	refresh = strings.TrimSpace(refresh)
	boundClient, boundResource, role, err := a.Store.OAuthRefreshBound(ctx, refresh)
	if err != nil {
		// A rotated-out refresh token presented again means two parties hold
		// the grant. Kill it; the rightful client signs in again.
		if replayed, rerr := a.Store.RevokeReplayedRefresh(ctx, refresh); rerr == nil && replayed {
			return OAuthTokens{}, fmt.Errorf("%w: refresh token reused; the connection was revoked", ErrUnauthorized)
		}
		return OAuthTokens{}, ErrUnauthorized
	}
	if subtle.ConstantTimeCompare([]byte(boundClient), []byte(clientID)) != 1 || (resource != "" && boundResource != resource) {
		return OAuthTokens{}, ErrUnauthorized
	}
	return a.issueOAuthPair(role, func(_, accessPlain, refreshPlain string, exp time.Time) error {
		return a.Store.RotateOAuthRefresh(ctx, refresh, refreshPlain, accessPlain, exp)
	})
}

func (a *App) issueOAuthPair(role string, save func(keyPlain, accessPlain, refreshPlain string, exp time.Time) error) (OAuthTokens, error) {
	keyPlain, err := store.NewToken()
	if err != nil {
		return OAuthTokens{}, err
	}
	accessPlain, err := store.NewPrefixedSecret("lga_")
	if err != nil {
		return OAuthTokens{}, err
	}
	refreshPlain, err := store.NewPrefixedSecret("lgf_")
	if err != nil {
		return OAuthTokens{}, err
	}
	exp := time.Now().UTC().Add(OAuthAccessTTL)
	if err := save(keyPlain, accessPlain, refreshPlain, exp); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return OAuthTokens{}, ErrUnauthorized
		}
		return OAuthTokens{}, err
	}
	// keyPlain is the grant's token row. It is hashed into tokens and then
	// dropped. Nothing in this function returns it.
	if role == "" {
		role = types.RoleRead
	}
	return OAuthTokens{Access: accessPlain, Refresh: refreshPlain, Expires: int(OAuthAccessTTL.Seconds()), Scope: "ledger:" + role + " offline_access"}, nil
}

func (a *App) oauthRedirect(redirectURI, code, state, errCode string) (string, error) {
	u, err := url.Parse(redirectURI)
	if err != nil || !ValidRedirectShape(redirectURI) {
		return "", fmt.Errorf("%w: redirect_uri", ErrInvalid)
	}
	q := u.Query()
	if errCode != "" {
		q.Set("error", errCode)
	} else {
		q.Set("code", code)
	}
	if state != "" {
		q.Set("state", state)
	}
	q.Set("iss", a.Issuer())
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// normalizeScope keeps the scopes we know and refuses the rest.
func normalizeScope(scope string) (string, error) {
	var out []string
	for _, part := range strings.Fields(scope) {
		known := false
		for _, s := range OAuthScopes {
			known = known || s == part
		}
		if !known {
			return "", fmt.Errorf("%w: scope %s", ErrInvalid, part)
		}
		out = append(out, part)
	}
	return strings.Join(out, " "), nil
}

// scopeCap is the highest role a requested scope allows. No ledger scope
// means the client left it to the person.
func scopeCap(scope string) string {
	best := ""
	for _, part := range strings.Fields(scope) {
		if r, ok := strings.CutPrefix(part, "ledger:"); ok && types.RoleRank(r) > types.RoleRank(best) {
			best = r
		}
	}
	if best == "" {
		return types.RoleAdmin
	}
	return best
}

func validPKCE(s string) bool {
	if len(s) < 43 || len(s) > 128 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_', r == '~':
		default:
			return false
		}
	}
	return true
}

func pkceS256(verifier, challenge string) bool {
	if !validPKCE(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	if len(got) != len(challenge) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

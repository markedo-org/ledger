package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/markedo-org/ledger/internal/store"
)

// OAuthClient is an agent harness that wants to connect: Claude Code,
// Codex, OpenClaw, Cursor, ChatGPT, or anything else that speaks MCP OAuth.
type OAuthClient struct {
	ID           string
	Name         string
	Host         string // where the metadata came from, shown on the consent screen
	RedirectURIs []string
	Registered   bool // came from Dynamic Client Registration, not a metadata URL
}

// ResolveClient identifies a client. An https client_id is a Client ID
// Metadata Document, fetched and checked. Anything else must be an id this
// server issued at registration.
func (a *App) ResolveClient(ctx context.Context, clientID string) (OAuthClient, error) {
	if strings.HasPrefix(clientID, "https://") {
		if a.FetchClient != nil {
			return a.FetchClient(ctx, clientID)
		}
		return a.clientMetadata(ctx, clientID)
	}
	if !strings.HasPrefix(clientID, "lgd_") {
		return OAuthClient{}, fmt.Errorf("%w: unknown client", ErrForbidden)
	}
	c, err := a.Store.OAuthClientByID(ctx, clientID)
	if err == sql.ErrNoRows {
		return OAuthClient{}, fmt.Errorf("%w: unknown client", ErrForbidden)
	}
	if err != nil {
		return OAuthClient{}, err
	}
	return OAuthClient{ID: c.ID, Name: c.Name, Host: "registered client", RedirectURIs: c.RedirectURIs, Registered: true}, nil
}

// RegisterClient is Dynamic Client Registration (RFC 7591) for public
// clients. The MCP spec now prefers metadata documents, but some harnesses
// still register, and refusing them would leave those users on pasted keys.
func (a *App) RegisterClient(ctx context.Context, name string, redirects []string) (OAuthClient, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "MCP client"
	}
	if len([]rune(name)) > 100 {
		return OAuthClient{}, fmt.Errorf("%w: client_name must be 100 characters or fewer", ErrInvalid)
	}
	if len(redirects) == 0 || len(redirects) > 10 {
		return OAuthClient{}, fmt.Errorf("%w: between 1 and 10 redirect_uris", ErrInvalid)
	}
	for _, r := range redirects {
		if len(r) > 512 || !ValidRedirectShape(r) {
			return OAuthClient{}, fmt.Errorf("%w: redirect_uri %q must be https, http on loopback, or an app scheme", ErrInvalid, r)
		}
	}
	id, err := store.NewPrefixedSecret("lgd_")
	if err != nil {
		return OAuthClient{}, err
	}
	if err := a.Store.InsertOAuthClient(ctx, store.OAuthClient{ID: id, Name: name, RedirectURIs: redirects}); err != nil {
		return OAuthClient{}, err
	}
	return OAuthClient{ID: id, Name: name, Host: "registered client", RedirectURIs: redirects, Registered: true}, nil
}

// ValidRedirectShape accepts the redirect URIs a native or web client may
// use (RFC 8252): https anywhere, http only on a loopback address, or an
// app's own scheme such as cursor://. Schemes a browser would run or open
// locally are refused even if a client registers them.
func ValidRedirectShape(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" || u.User != nil || u.Scheme == "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Host != ""
	case "http":
		return isLoopbackHost(u.Hostname())
	}
	if deniedSchemes[u.Scheme] {
		return false
	}
	for i, r := range u.Scheme {
		ok := (r >= 'a' && r <= 'z') || (i > 0 && ((r >= '0' && r <= '9') || r == '+' || r == '.' || r == '-'))
		if !ok {
			return false
		}
	}
	return true
}

var deniedSchemes = map[string]bool{
	"javascript": true, "data": true, "file": true, "vbscript": true, "about": true, "blob": true,
	"ftp": true, "ws": true, "wss": true, "mailto": true, "tel": true, "sms": true, "intent": true,
	"chrome": true, "chrome-extension": true, "moz-extension": true, "view-source": true,
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(h)
	return err == nil && ip.IsLoopback()
}

// RedirectAllowed matches a requested redirect against a client's registered
// ones. It is exact, except that a loopback redirect may use any port,
// because a native client picks a free port when it starts (RFC 8252 7.3).
func RedirectAllowed(requested string, registered []string) bool {
	if !ValidRedirectShape(requested) {
		return false
	}
	req, err := url.Parse(requested)
	if err != nil {
		return false
	}
	for _, r := range registered {
		if r == requested {
			return true
		}
		reg, err := url.Parse(r)
		if err != nil || reg.Scheme != "http" || req.Scheme != "http" || !isLoopbackHost(reg.Hostname()) {
			continue
		}
		if reg.Hostname() == req.Hostname() && reg.Path == req.Path && reg.RawQuery == req.RawQuery {
			return true
		}
	}
	return false
}

type cachedClient struct {
	c   OAuthClient
	exp time.Time
}

var (
	clientCacheMu sync.Mutex
	clientCache   = map[string]cachedClient{}
)

const (
	clientCacheTTL   = 10 * time.Minute
	maxCachedClients = 1000
)

// clientMetadata fetches a Client ID Metadata Document. Fetching a URL a
// stranger typed is a server-side request, so: https on 443 only, no
// redirects, five seconds, 64 KiB, and the address it resolves to must be on
// the public internet. The document must name itself as the client_id.
func (a *App) clientMetadata(ctx context.Context, clientID string) (OAuthClient, error) {
	clientCacheMu.Lock()
	if hit, ok := clientCache[clientID]; ok && time.Now().Before(hit.exp) {
		clientCacheMu.Unlock()
		return hit.c, nil
	}
	clientCacheMu.Unlock()
	u, err := url.Parse(clientID)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || u.Path == "" || u.Path == "/" {
		return OAuthClient{}, fmt.Errorf("%w: client_id is not a usable metadata URL", ErrForbidden)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return OAuthClient{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := publicHTTPClient.Do(req)
	if err != nil {
		return OAuthClient{}, fmt.Errorf("%w: client metadata: %v", ErrForbidden, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return OAuthClient{}, fmt.Errorf("%w: client metadata returned %d", ErrForbidden, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return OAuthClient{}, err
	}
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return OAuthClient{}, fmt.Errorf("%w: client metadata is not JSON", ErrForbidden)
	}
	if doc.ClientID != clientID || len(doc.RedirectURIs) == 0 {
		return OAuthClient{}, fmt.Errorf("%w: client metadata does not describe %s", ErrForbidden, clientID)
	}
	c := OAuthClient{ID: clientID, Name: strings.TrimSpace(doc.ClientName), Host: u.Hostname()}
	if c.Name == "" || len([]rune(c.Name)) > 100 {
		c.Name = u.Hostname()
	}
	for _, r := range doc.RedirectURIs {
		if ValidRedirectShape(r) {
			c.RedirectURIs = append(c.RedirectURIs, r)
		}
	}
	if len(c.RedirectURIs) == 0 {
		return OAuthClient{}, fmt.Errorf("%w: client metadata has no usable redirect_uris", ErrForbidden)
	}
	clientCacheMu.Lock()
	if len(clientCache) >= maxCachedClients {
		clientCache = map[string]cachedClient{}
	}
	clientCache[clientID] = cachedClient{c: c, exp: time.Now().Add(clientCacheTTL)}
	clientCacheMu.Unlock()
	return c, nil
}

var errPrivateAddress = errors.New("refusing a non-public address")

// publicHTTPClient only connects to public unicast addresses. The check runs
// on the address actually dialled, after DNS, so a name that resolves to a
// private address (or is rebound to one) is refused at connect time.
var publicHTTPClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout: 5 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return err
				}
				ip, err := netip.ParseAddr(host)
				if err != nil || !publicAddr(ip.Unmap()) {
					return errPrivateAddress
				}
				return nil
			},
		}).DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  5 * time.Second,
		MaxResponseHeaderBytes: 1 << 14,
	},
}

// Ranges that are global unicast on paper but lead somewhere private or
// translated: carrier NAT, benchmarking, reserved, NAT64, 6to4, Teredo.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"),
}

func publicAddr(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

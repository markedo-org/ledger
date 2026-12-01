package web

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/types"
)

// The ledger settings page is where a person with manage on a board runs it:
// title and retention, series, the agents and keys that reach it, how to
// connect a new one, and reset. Everything here is also an API call and an
// MCP tool, so an agent with manage can do the same.

// manageGate resolves the session and principal for a settings action, or
// writes the refusal and returns false.
func (s *Server) manageGate(c *gin.Context) (types.Token, bool) {
	owner, ledger := c.Param("owner"), c.Param("ledger")
	sess, ok := s.sessionFrom(c)
	if !s.canManage(c, sess, ok, owner, ledger) {
		s.htmlErr(c, app.ErrForbidden)
		return types.Token{}, false
	}
	tok, err := s.sessionToken(c, sess, owner, ledger)
	if err != nil {
		s.htmlErr(c, err)
		return types.Token{}, false
	}
	return tok, true
}

func (s *Server) htmlLedgerSettings(c *gin.Context) {
	msg := ""
	switch {
	case c.Query("saved") == "1":
		msg = "Saved."
	case c.Query("created") == "1":
		msg = "Ledger created. Connect an agent below."
	}
	s.renderLedgerSettings(c, msg, nil)
}

func (s *Server) htmlLedgerSettingsPost(c *gin.Context) {
	if !s.checkCSRF(c) {
		s.renderLedgerSettings(c, "That save could not be completed. Reload the page and try again.", nil)
		return
	}
	tok, ok := s.manageGate(c)
	if !ok {
		return
	}
	owner, ledger := c.Param("owner"), c.Param("ledger")
	title := strings.TrimSpace(c.PostForm("title"))
	archive, err := strconv.Atoi(strings.TrimSpace(c.PostForm("archive_done_after_days")))
	if err != nil {
		s.renderLedgerSettings(c, "Archive days must be a number. Use 0 to never hide DONE.", nil)
		return
	}
	purge, err := strconv.Atoi(strings.TrimSpace(c.PostForm("purge_done_after_days")))
	if err != nil {
		s.renderLedgerSettings(c, "Purge days must be a number. Use 0 to never delete DONE.", nil)
		return
	}
	if _, err := s.App.PatchLedger(c.Request.Context(), tok, owner, ledger, &title, &archive, &purge); err != nil {
		s.renderLedgerSettings(c, userMessage(err), nil)
		return
	}
	c.Redirect(http.StatusSeeOther, "/"+owner+"/"+ledger+"/settings?saved=1")
}

func (s *Server) htmlSeriesPost(c *gin.Context) {
	if !s.checkCSRF(c) {
		s.renderLedgerSettings(c, "That form could not be completed. Reload the page and try again.", nil)
		return
	}
	tok, ok := s.manageGate(c)
	if !ok {
		return
	}
	owner, ledger := c.Param("owner"), c.Param("ledger")
	prefix := c.PostForm("prefix")
	var err error
	msg := ""
	if c.PostForm("action") == "default" {
		_, _, err = s.App.SetDefaultSeries(c.Request.Context(), tok, owner, ledger, prefix)
		msg = "New tasks now land in " + strings.ToUpper(prefix) + "- unless a prefix is given."
	} else {
		makeDefault := c.PostForm("default") != ""
		_, _, err = s.App.CreateSeries(c.Request.Context(), tok, owner, ledger, prefix, makeDefault)
		msg = "Added series " + strings.ToUpper(prefix) + "-."
		if makeDefault {
			msg += " It is the default now."
		}
	}
	if err != nil {
		msg = userMessage(err)
	}
	s.renderLedgerSettings(c, msg, nil)
}

func (s *Server) htmlKeysPost(c *gin.Context) {
	if !s.checkCSRF(c) {
		s.renderLedgerSettings(c, "That form could not be completed. Reload the page and try again.", nil)
		return
	}
	tok, ok := s.manageGate(c)
	if !ok {
		return
	}
	owner, ledger := c.Param("owner"), c.Param("ledger")
	ctx := c.Request.Context()
	if id := c.PostForm("revoke"); id != "" {
		info, err := s.App.RevokeToken(ctx, tok, owner, id)
		msg := "Revoked " + info.Actor + "."
		if err != nil {
			msg = userMessage(err)
		}
		s.renderLedgerSettings(c, msg, nil)
		return
	}
	days, _ := strconv.Atoi(c.PostForm("expires_in_days"))
	issued, err := s.App.CreateToken(ctx, tok, owner, app.CreateTokenInput{
		Actor:         c.PostForm("actor"),
		Ledger:        ledger,
		Role:          c.PostForm("role"),
		ExpiresInDays: days,
	})
	if err != nil {
		s.renderLedgerSettings(c, userMessage(err), nil)
		return
	}
	cfg, _ := json.MarshalIndent(s.App.LedgerMCPConfig(owner, ledger, issued.Plain), "", "  ")
	s.renderLedgerSettings(c, "Key created for "+issued.Token.Actor+". Copy it now: it is shown once.", gin.H{
		"NewKey":       issued.Plain,
		"NewKeyActor":  issued.Token.Actor,
		"NewKeyConfig": string(cfg),
	})
}

func (s *Server) htmlResetPost(c *gin.Context) {
	if !s.checkCSRF(c) {
		s.renderLedgerSettings(c, "That form could not be completed. Reload the page and try again.", nil)
		return
	}
	tok, ok := s.manageGate(c)
	if !ok {
		return
	}
	owner, ledger := c.Param("owner"), c.Param("ledger")
	_, n, err := s.App.ResetLedger(c.Request.Context(), tok, owner, ledger, c.PostForm("confirm"))
	if err != nil {
		s.renderLedgerSettings(c, userMessage(err), nil)
		return
	}
	s.renderLedgerSettings(c, "Reset. "+strconv.Itoa(n)+" tasks deleted; every series starts at 001 again.", nil)
}

// userMessage strips the error class prefix for a person to read.
func userMessage(err error) string {
	msg := err.Error()
	for _, p := range []string{"invalid: ", "forbidden: ", "conflict: ", "policy: ", "not found: "} {
		msg = strings.TrimPrefix(msg, p)
	}
	if errors.Is(err, app.ErrNotFound) && msg == "not found" {
		return "Not found."
	}
	return msg
}

type keyRow struct {
	types.TokenInfo
	Label    string
	LastUsed string
	Expires  string
	Expired  bool
	Self     bool
}

func (s *Server) renderLedgerSettings(c *gin.Context, message string, extra gin.H) {
	owner, ledger := c.Param("owner"), c.Param("ledger")
	tok, ok := s.manageGate(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	l, err := s.App.PublicLedger(ctx, owner, ledger)
	if err != nil {
		s.htmlErr(c, err)
		return
	}
	archive, purge := s.App.EffectiveRetention(l)
	_, series, err := s.App.ListSeries(ctx, tok, owner, ledger)
	if err != nil {
		log.Printf("settings series: %v", err)
	}
	type seriesRow struct {
		Prefix, Next string
		Default      bool
	}
	var srows []seriesRow
	for _, x := range series {
		srows = append(srows, seriesRow{Prefix: x.Prefix, Next: types.FormatHandle(x.Prefix, x.NextN), Default: x.Prefix == l.Prefix()})
	}
	keys, err := s.App.ListLedgerTokens(ctx, tok, owner, ledger)
	if err != nil {
		log.Printf("settings keys: %v", err)
	}
	now := time.Now().UTC()
	var live, dead []keyRow
	for _, k := range keys {
		r := keyRow{TokenInfo: k, Label: "Key", Expired: k.Expired(now), Self: k.ID == tok.ID}
		if k.Kind == "agent" {
			r.Label = "Agent"
			if k.ClientName != "" {
				r.Label = k.ClientName
			}
		}
		r.LastUsed = "never"
		if k.LastUsedAt != nil {
			r.LastUsed = ago(now, *k.LastUsedAt)
		}
		if k.ExpiresAt != nil {
			r.Expires = k.ExpiresAt.UTC().Format("2006-01-02")
		}
		if k.Revoked() || r.Expired {
			dead = append(dead, r)
		} else {
			live = append(live, r)
		}
	}
	url := s.App.LedgerMCPURL(owner, ledger)
	cfg, _ := json.MarshalIndent(s.App.LedgerMCPConfig(owner, ledger, ""), "", "  ")
	data := gin.H{
		"Title":       owner + "/" + ledger + " settings",
		"Owner":       owner,
		"Ledger":      l.Slug,
		"LedgerTitle": l.Title,
		"Archive":     archive,
		"Purge":       purge,
		"Message":     message,
		"CanManage":   true,
		"Series":      srows,
		"SeriesFull":  len(series) >= app.MaxSeriesPerLedger,
		"Keys":        live,
		"OldKeys":     dead,
		"MCPURL":      url,
		"MCPConfig":   string(cfg),
		"OAuth":       s.App.OAuthResource() != "",
	}
	for k, v := range extra {
		data[k] = v
	}
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(c.Writer, "settings", s.page(c, data)); err != nil {
		log.Printf("template: %v", err)
	}
}

func ago(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Hour:
		return "within the hour"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " hours ago"
	default:
		return strconv.Itoa(int(d.Hours()/24)) + " days ago"
	}
}

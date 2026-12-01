package web

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/types"
)

// sessionAccess is what the signed-in browser may do in an owner. It is read
// fresh per request: a member removed or demoted loses access at once.
func (s *Server) sessionAccess(c *gin.Context, sess types.Session, owner string) (app.Access, bool) {
	x, err := s.App.SessionAccess(c.Request.Context(), sess, owner)
	if err != nil {
		return app.Access{}, false
	}
	return x, true
}

// canSee gates every HTML page. The operator sees the pages outside a
// tenancy and nothing inside one.
func (s *Server) canSee(c *gin.Context, sess types.Session, owner, ledger string) bool {
	if sess.IsOperator() {
		return owner == ""
	}
	if owner == "" {
		return true
	}
	x, ok := s.sessionAccess(c, sess, owner)
	return ok && x.CanSee(ledger)
}

func (s *Server) canManage(c *gin.Context, sess types.Session, signedIn bool, owner, ledger string) bool {
	if !signedIn || sess.IsOperator() {
		return false
	}
	x, ok := s.sessionAccess(c, sess, owner)
	if !ok {
		return false
	}
	if ledger == "" {
		return x.OwnerWide()
	}
	return x.CanManage(ledger)
}

// sessionToken is the principal a browser action runs as.
func (s *Server) sessionToken(c *gin.Context, sess types.Session, owner, ledger string) (types.Token, error) {
	x, ok := s.sessionAccess(c, sess, owner)
	if !ok {
		return types.Token{}, app.ErrForbidden
	}
	return x.Token(ledger), nil
}

func (s *Server) htmlOwnerPost(c *gin.Context) {
	owner := c.Param("owner")
	slug := strings.ToLower(strings.TrimSpace(c.PostForm("slug")))
	title := strings.TrimSpace(c.PostForm("title"))
	if !s.checkCSRF(c) {
		s.renderOwnerMsg(c, owner, "That form could not be completed. Reload the page and try again.", slug, title)
		return
	}
	sess, ok := s.sessionFrom(c)
	if !s.canManage(c, sess, ok, owner, "") {
		s.htmlErr(c, app.ErrForbidden)
		return
	}
	tok, err := s.sessionToken(c, sess, owner, "")
	if err != nil {
		s.htmlErr(c, err)
		return
	}
	l, err := s.App.CreateLedger(c.Request.Context(), tok, owner, app.CreateLedgerInput{Slug: slug, Title: title})
	if err != nil {
		s.renderOwnerMsg(c, owner, createLedgerMessage(err), slug, title)
		return
	}
	c.Redirect(http.StatusSeeOther, "/"+owner+"/"+l.Slug+"/settings?created=1")
}

func createLedgerMessage(err error) string {
	switch {
	case errors.Is(err, app.ErrConflict):
		return "That ledger name is taken."
	case errors.Is(err, app.ErrPolicy):
		return "The cap is full."
	case errors.Is(err, app.ErrInvalid):
		return "Ledger must be lowercase letters, digits, or hyphens."
	default:
		return "Could not create the ledger."
	}
}

func (s *Server) renderOwnerMsg(c *gin.Context, owner, message, slug, title string) {
	o, ledgers, err := s.App.PublicOwner(c.Request.Context(), owner)
	if err != nil {
		s.htmlErr(c, err)
		return
	}
	s.renderOwner(c, o, ledgers, message, slug, title)
}

type ledgerRow struct {
	app.LedgerInfo
	CanManage bool
	Role      string
}

func (s *Server) renderOwner(c *gin.Context, o types.Owner, ledgers []app.LedgerInfo, message, formSlug, formTitle string) {
	owner := o.Slug
	used := len(ledgers)
	sess, signedIn := s.sessionFrom(c)
	var x app.Access
	hasAccess := false
	if signedIn && !sess.IsOperator() {
		x, hasAccess = s.sessionAccess(c, sess, owner)
	}
	rows := make([]ledgerRow, 0, len(ledgers))
	for _, l := range ledgers {
		role := ""
		if hasAccess {
			role = x.RoleOn(l.Slug)
			if role == "" {
				continue
			}
		} else if s.Auth.HTMLLocked() {
			continue
		}
		rows = append(rows, ledgerRow{LedgerInfo: l, CanManage: role == types.RoleManage, Role: role})
	}
	unused := 0
	if o.MaxLedgers > 0 && o.MaxLedgers > used {
		unused = o.MaxLedgers - used
	}
	admin := hasAccess && x.OwnerWide()
	var members []types.Member
	if admin {
		var err error
		members, err = s.App.ListMembers(c.Request.Context(), x.Token(""), owner)
		if err != nil {
			log.Printf("list members: %v", err)
		}
	}
	c.Status(http.StatusOK)
	c.Header("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(c.Writer, "owner", s.page(c, gin.H{
		"Title":      owner,
		"Owner":      owner,
		"Ledgers":    rows,
		"MaxLedgers": o.MaxLedgers,
		"Used":       used,
		"Unused":     unused,
		"CanCreate":  admin,
		"Admin":      admin,
		"SignedIn":   signedIn,
		"Members":    members,
		"Me":         x.Email,
		"Message":    message,
		"FormSlug":   formSlug,
		"FormTitle":  formTitle,
	})); err != nil {
		log.Printf("template: %v", err)
	}
}

// htmlMembersPost invites, changes or removes a member. Owner admin only.
func (s *Server) htmlMembersPost(c *gin.Context) {
	owner := c.Param("owner")
	if !s.checkCSRF(c) {
		s.renderOwnerMsg(c, owner, "That form could not be completed. Reload the page and try again.", "", "")
		return
	}
	sess, ok := s.sessionFrom(c)
	if !s.canManage(c, sess, ok, owner, "") {
		s.htmlErr(c, app.ErrForbidden)
		return
	}
	tok, err := s.sessionToken(c, sess, owner, "")
	if err != nil {
		s.htmlErr(c, err)
		return
	}
	ctx := c.Request.Context()
	email := strings.TrimSpace(c.PostForm("email"))
	var msg string
	switch c.PostForm("action") {
	case "remove":
		err = s.App.RemoveMember(ctx, tok, owner, email)
		msg = "Removed " + email + "."
	default:
		in := app.MemberInput{Email: email}
		if access := c.PostForm("access"); access == types.MemberAdmin {
			in.Role = types.MemberAdmin
		} else {
			in.Ledger = c.PostForm("ledger")
			in.Role = c.PostForm("role")
			if in.Ledger == "" {
				in.Role = types.MemberUser
			}
		}
		_, err = s.App.PutMember(ctx, tok, owner, in)
		msg = "Saved " + email + "."
		if s.App.MailEnabled() {
			msg += " New members get a sign-in link by email."
		}
	}
	if err != nil {
		msg = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(err.Error(), "invalid: "), "policy: "), "forbidden: ")
		if errors.Is(err, app.ErrNotFound) {
			msg = "No such member or ledger."
		}
	}
	s.renderOwnerMsg(c, owner, msg, "", "")
}

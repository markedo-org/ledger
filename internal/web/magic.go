package web

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/markedo-org/ledger/internal/app"
)

func (s *Server) loginEmailPost(c *gin.Context) {
	if !s.checkCSRF(c) {
		s.renderLogin(c, "That sign-in could not be completed. Reload the page and try again.")
		return
	}
	err := s.App.RequestMagicLink(c.Request.Context(), c.PostForm("email"))
	if errors.Is(err, app.ErrNotFound) {
		s.renderLogin(c, "Magic-link email is off on this process. Paste a bearer token.")
		return
	}
	if errors.Is(err, app.ErrInvalid) {
		s.renderLogin(c, "That does not look like an email address.")
		return
	}
	if err != nil {
		log.Printf("magic-link: %v", err)
	}
	s.renderLogin(c, "If that address belongs to someone here, we sent a sign-in link. It works for 15 minutes.")
}

func (s *Server) loginEmailGet(c *gin.Context) {
	code := strings.TrimSpace(c.Query("code"))
	if code == "" {
		s.renderLogin(c, "That sign-in link is missing its code.")
		return
	}
	// A member link is confirmed with a button, not spent on GET. Mail
	// scanners and link previews open links; one that a scanner could use up
	// would never reach the person it was sent to.
	if strings.HasPrefix(code, "lgm_") {
		email, err := s.App.PeekMemberLink(c.Request.Context(), code)
		if err != nil {
			s.renderLogin(c, "That sign-in link is invalid or has expired. Ask for a new one.")
			return
		}
		c.Status(http.StatusOK)
		c.Header("Content-Type", "text/html; charset=utf-8")
		_ = s.tmpl.ExecuteTemplate(c.Writer, "confirm", s.page(c, gin.H{
			"Title": "Sign in · task-ledger",
			"Email": email,
			"Code":  code,
			"Gate":  true,
		}))
		return
	}
	_, plain, err := s.App.ConsumeMagicLink(c.Request.Context(), code)
	if err != nil {
		s.renderLogin(c, "That sign-in link is invalid or has expired.")
		return
	}
	s.setCookie(c, sessionCookie, plain, int(app.SessionTTL.Seconds()))
	sess, err := s.App.Session(c.Request.Context(), plain)
	if err != nil {
		c.Redirect(http.StatusFound, "/owners")
		return
	}
	c.Redirect(http.StatusFound, homePath(sess, ""))
}

func (s *Server) loginReviewGet(c *gin.Context) {
	code := strings.TrimSpace(c.Query("code"))
	if code == "" {
		s.renderLogin(c, "That review link is missing its code.")
		return
	}
	_, plain, err := s.App.ConsumeReviewLink(c.Request.Context(), code)
	if err != nil {
		s.renderLogin(c, "That review link is invalid or has expired.")
		return
	}
	s.setCookie(c, sessionCookie, plain, int(app.SessionTTL.Seconds()))
	sess, err := s.App.Session(c.Request.Context(), plain)
	if err != nil {
		c.Redirect(http.StatusFound, "/owners")
		return
	}
	c.Redirect(http.StatusFound, homePath(sess, ""))
}

func (s *Server) reviewPost(c *gin.Context) {
	url, exp, err := s.App.MintReviewURL(c.Request.Context(), tokenFrom(c))
	if err != nil {
		s.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"url":                url,
		"expires_in_seconds": exp,
	})
}

func (s *Server) loginEmailConfirm(c *gin.Context) {
	if !s.checkCSRF(c) {
		s.renderLogin(c, "That sign-in could not be completed. Open the link from your email again.")
		return
	}
	_, plain, err := s.App.ConsumeMemberLink(c.Request.Context(), c.PostForm("code"))
	if err != nil {
		s.renderLogin(c, "That sign-in link is invalid or has expired. Ask for a new one.")
		return
	}
	s.setCookie(c, sessionCookie, plain, int(app.SessionTTL.Seconds()))
	next := ""
	if n, err := c.Cookie(nextCookie); err == nil && n != "" {
		next = n
		s.setCookie(c, nextCookie, "", -1)
	}
	sess, err := s.App.Session(c.Request.Context(), plain)
	if err != nil {
		c.Redirect(http.StatusFound, "/owners")
		return
	}
	c.Redirect(http.StatusFound, homePath(sess, next))
}

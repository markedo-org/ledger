package types

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	// Letter or digit first. Years and numbered projects are valid slugs.
	slugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	actorRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	handleRe = regexp.MustCompile(`^([A-Za-z])-(\d{1,9})$`)
)

func ValidSlug(s string) bool {
	return slugRe.MatchString(s)
}

func ValidActor(s string) bool {
	return actorRe.MatchString(strings.ToLower(s))
}

func ValidPrefix(s string) bool {
	if len(s) != 1 {
		return false
	}
	c := s[0]
	return c >= 'A' && c <= 'Z'
}

func FormatHandle(prefix string, n int) string {
	return fmt.Sprintf("%s-%03d", prefix, n)
}

func ParseHandle(s string) (prefix string, n int, err error) {
	m := handleRe.FindStringSubmatch(s)
	if m == nil {
		return "", 0, fmt.Errorf("invalid handle %q", s)
	}
	n, err = strconv.Atoi(m[2])
	if err != nil || n < 1 {
		return "", 0, fmt.Errorf("invalid handle %q", s)
	}
	return strings.ToUpper(m[1]), n, nil
}

// ActorFrom turns free text (an email local part, a client name) into a valid
// actor: lowercase, letters, digits, hyphen and underscore, starting with a
// letter. It returns fallback when nothing usable is left.
func ActorFrom(raw, fallback string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	for len(out) > 0 && (out[0] < 'a' || out[0] > 'z') {
		out = out[1:]
	}
	if len(out) > 64 {
		out = strings.TrimRight(out[:64], "-")
	}
	if !ValidActor(out) {
		return fallback
	}
	return out
}

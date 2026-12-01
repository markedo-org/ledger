package cli

import (
	"flag"
	"fmt"
	"net/url"
	"os"
)

const memberUsage = `usage:
  ledger member list [--owner slug]
  ledger member add --email addr (--admin | --ledger slug --role read|write|manage) [--owner slug]
  ledger member remove --email addr [--owner slug]`

// Member manages the people in an owner. Owner admin profile.
func Member(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, memberUsage)
		return 2
	}
	verb := args[0]
	fs := flag.NewFlagSet("member "+verb, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	profile := fs.String("profile", "", "config profile (owner admin)")
	owner := fs.String("owner", "", "owner slug (default from profile)")
	email := fs.String("email", "", "the person's email")
	ledger := fs.String("ledger", "", "ledger for a per-ledger role")
	role := fs.String("role", "", "read, write or manage with --ledger")
	admin := fs.Bool("admin", false, "make the person an admin of the owner")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	c, err := newAPI(*profile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *owner == "" {
		*owner = c.owner
	}
	if *owner == "" {
		fmt.Fprintln(os.Stderr, "member: --owner is required")
		return 2
	}
	var out map[string]any
	switch verb {
	case "list":
		out, err = c.do("GET", "/v1/"+*owner+"/members", nil)
	case "add":
		if *email == "" || (!*admin && (*ledger == "" || *role == "")) {
			fmt.Fprintln(os.Stderr, memberUsage)
			return 2
		}
		body := map[string]any{"email": *email}
		if *admin {
			body["role"] = "admin"
		} else {
			body["ledger"] = *ledger
			body["role"] = *role
		}
		out, err = c.do("POST", "/v1/"+*owner+"/members", body)
	case "remove":
		if *email == "" {
			fmt.Fprintln(os.Stderr, memberUsage)
			return 2
		}
		out, err = c.do("DELETE", "/v1/"+*owner+"/members/"+url.PathEscape(*email), nil)
	default:
		fmt.Fprintln(os.Stderr, memberUsage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return printJSON(out)
}

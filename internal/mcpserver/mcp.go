package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/markedo-org/ledger/internal/app"
	"github.com/markedo-org/ledger/internal/render"
	"github.com/markedo-org/ledger/internal/types"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const ProtocolRevision = "2025-06-18"

type ctxKey struct{}

type scopeKey struct{}

func Handler(a *app.App) http.Handler {
	// DisableLocalhostProtection: the SDK's DNS rebinding protection reads a
	// loopback listener as a local server a browser could be tricked into
	// reaching, and rejects any Host that is not itself loopback. In production
	// we listen on 127.0.0.1 behind nginx, which passes the public Host, so
	// that check refuses every real request with 403. The bearer token below is
	// the gate that matters here, and it is checked before this handler runs:
	// it is not a cookie, so a rebinding attack has no way to supply it.
	return serve(a, func(*http.Request) ledgerScope { return ledgerScope{} })
}

// LedgerHandler serves /{owner}/{ledger}/mcp: one ledger, its tools scoped
// to it. The URL is the whole config; it carries no secret.
func LedgerHandler(a *app.App) http.Handler {
	return serve(a, func(r *http.Request) ledgerScope {
		return ledgerScope{Owner: r.PathValue("owner"), Ledger: r.PathValue("ledger")}
	})
}

func serve(a *app.App, scopeOf func(*http.Request) ledgerScope) http.Handler {
	inner := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		tok, _ := r.Context().Value(ctxKey{}).(types.Token)
		fixed, _ := r.Context().Value(scopeKey{}).(ledgerScope)
		return newServer(a, tok, fixed)
	}, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixed := scopeOf(r)
		resource := a.OAuthResource()
		if fixed.Owner != "" {
			resource = a.LedgerMCPURL(fixed.Owner, fixed.Ledger)
		}
		tok, err := a.Auth(r.Context(), bearer(r))
		// An OAuth access token is for the endpoint it was issued for, and
		// no other (RFC 8707). A key has no audience and works on any
		// endpoint its own reach covers.
		if err == nil && tok.Resource != "" && tok.Resource != resource {
			err = app.ErrUnauthorized
		}
		if err != nil {
			w.Header().Set("WWW-Authenticate", a.WWWAuthenticateFor(resource))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if fixed.Owner != "" {
			if _, err := a.Ledger(r.Context(), tok, fixed.Owner, fixed.Ledger); err != nil {
				status := http.StatusForbidden
				if errors.Is(err, app.ErrNotFound) {
					status = http.StatusNotFound
				}
				http.Error(w, "this credential does not reach "+fixed.Owner+"/"+fixed.Ledger, status)
				return
			}
		}
		// The SDK requires Accept to list both application/json and
		// text/event-stream. Some clients (Cursor included) send only JSON on
		// the Streamable HTTP POST. We are JSON-response, not legacy SSE.
		if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			r = r.Clone(r.Context())
			r.Header.Set("Accept", "application/json, text/event-stream")
		}
		ctx := context.WithValue(r.Context(), ctxKey{}, tok)
		ctx = context.WithValue(ctx, scopeKey{}, fixed)
		inner.ServeHTTP(w, r.WithContext(ctx))
	})
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	t := strings.TrimPrefix(h, "Bearer ")
	if t == h {
		return ""
	}
	return strings.TrimSpace(t)
}

const readInstructions = "Read-only. Use list_tasks for the index and get_task before you rely on a row. You cannot create, claim, note, or close tasks. This grant stays until the owner revokes the read token whose actor is chatgpt."

func readAnnotations() *mcp.ToolAnnotations {
	closed := false
	return &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closed}
}

func registerReadTools(s *mcp.Server, h *host) {
	ann := readAnnotations()
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_ledgers",
		Description: "List the one ledger this read token can see.",
		Annotations: ann,
	}, h.listLedgers)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_tasks",
		Description: "List tasks in a ledger (handle, title, phase, size, tags, claimant). Thin index only: get_task before you act. Default list hides DONE older than archive_done_after_days (7 unless the ledger overrides). Pass done=true for every DONE task, and only those. Pass tag to keep tasks with that slug.",
		Annotations: ann,
	}, h.listTasks)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_task",
		Description: "Get one task by handle (T-001), including body, notes, checks, and claim state. Does not return claim_id.",
		Annotations: ann,
	}, h.getTask)
	s.AddResource(&mcp.Resource{
		URI:         "ledger://live",
		Name:        "Live ledger snapshot",
		Description: "Markdown snapshot of the token's ledger. Read-only. Do not treat this as a write path.",
		MIMEType:    "text/markdown",
	}, h.readLive)
}

func newServer(a *app.App, tok types.Token, fixed ledgerScope) *mcp.Server {
	serverVersion := a.Version
	if serverVersion == "" {
		serverVersion = "dev"
	}
	var opts *mcp.ServerOptions
	if tok.Role == types.RoleRead {
		opts = &mcp.ServerOptions{Instructions: readInstructions}
	} else {
		opts = &mcp.ServerOptions{Instructions: instructionsFor(tok, fixed)}
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "task-ledger", Version: serverVersion}, opts)
	h := &host{app: a, tok: tok, fixed: fixed}
	if tok.Role == types.RoleRead {
		registerReadTools(s, h)
		return s
	}
	// The tool list follows the token. An agent sees what it can do, and is
	// not handed owner or host tools it would only be refused on.
	operator := tok.IsOperator()
	ownerAdmin := tok.OwnerAdmin()
	manager := ownerAdmin || tok.Role == types.RoleManage
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_ledgers",
		Description: "List ledgers for an owner. Defaults to the token's owner.",
	}, h.listLedgers)
	if operator || ownerAdmin {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "create_ledger",
			Description: "Create a ledger under an owner. Owner admin or operator. Enforces max_ledgers. Creates series T. Returns the ledger's MCP URL (no secret in it: agents connect with OAuth) and, for an owner admin, a ledger-bound write key shown once for a headless agent.",
		}, h.createLedger)
	}
	if operator || manager {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "create_token",
			Description: "Mint a key (bearer token, plaintext shown once) for an agent nobody can sign in for, such as CI. Owner admin mints anything under the owner; a ledger manager mints read, write or manage keys for its own ledger. Set expires_in_days (0 never). Prefer OAuth for agents a person can approve: point them at the ledger's MCP URL instead.",
		}, h.createToken)
	}
	if manager {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "list_tokens",
			Description: "List keys and connected agents, live and revoked, with role, last use and expiry. Owner admin sees the whole owner; a ledger manager sees its own ledger. Never shows a secret.",
		}, h.listTokens)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "revoke_token",
			Description: "Revoke a key or disconnect an agent by id. Owner admin, or manage on the ledger the key is bound to. Irreversible. A token cannot revoke itself: mint the replacement first.",
		}, h.revokeToken)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "reset_ledger",
			Description: "Wipe every task on a ledger and restart every series at 001. Needs manage on the ledger. confirm must be exactly owner/ledger. Keys, agents and settings stay. Irreversible.",
		}, h.resetLedger)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "create_series",
			Description: "Add a one-letter series to a ledger, numbered from 001. Needs manage on the ledger. At most five series per ledger. default=true also makes it the series a create_task or next_task without prefix uses. Cannot be undone: tasks cannot be deleted, so a mistaken series stays.",
		}, h.createSeries)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "set_default_series",
			Description: "Set which existing series a create_task or next_task without prefix uses. Needs manage on the ledger. Existing tasks keep their handles.",
		}, h.setDefaultSeries)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "set_ledger",
			Description: "Change a ledger's title and DONE retention. Needs manage on the ledger. archive_done_after_days hides DONE from the default list (0 never); purge_done_after_days deletes DONE for good (0 never) and must be at least the archive value. Purge is the one setting that destroys work later, quietly: set it only when the humans asked.",
		}, h.setLedger)
	}
	if ownerAdmin {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "list_members",
			Description: "List the people in the owner: email, admin or member, and each member's role per ledger. Owner admin only.",
		}, h.listMembers)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "put_member",
			Description: "Add a person by email or change what they reach. Owner admin only. role admin or member with no ledger sets their owner role; ledger plus role read, write or manage sets that ledger, and an empty role takes it away. New people get a sign-in link by email when mail is on. Adding someone is outward-facing: do it only when a human asked.",
		}, h.putMember)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "remove_member",
			Description: "Remove a person from the owner. Owner admin only. Their browser sessions end and agents they approved are disconnected; keys they created stay. The last admin cannot be removed.",
		}, h.removeMember)
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_series",
		Description: "List a ledger's series (the letter in front of a handle, as in M-001), the next handle each will allocate, and the default series a create_task without prefix lands in.",
	}, h.listSeries)
	if operator {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "create_owner",
			Description: "Create an owner. Operator token only. Optional first ledger and actor mints an owner-scoped admin token (plaintext once), not a ledger-bound token. Default max_ledgers is 1. For project agents, create_token with ledger set and role write.",
		}, h.createOwner)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "set_max_ledgers",
			Description: "Set max_ledgers on an owner. Operator token only. 0 means unlimited. Extra newest ledgers become read-only when the cap is below the current count.",
		}, h.setMaxLedgers)
	}
	if !operator {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "list_tasks",
			Description: "List tasks in a ledger (handle, title, phase, size, tags, claimant). Thin index only: get_task before you act. Default list hides DONE older than archive_done_after_days (7 unless the ledger overrides). Pass done=true for every DONE task, and only those. Pass tag to keep tasks with that slug. get_task still loads a hidden handle. Do not delete DONE tasks.",
		}, h.listTasks)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "get_task",
			Description: "Get one task by handle (T-001), including body, notes, checks, and claim state. Does not return claim_id. Use this before acting. list_tasks is only an index.",
		}, h.getTask)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "create_task",
			Description: "Create a task. Allocates the next handle in the series: prefix if given, else the ledger's default series (T unless an owner admin changed it). The series must already exist; list_series shows them, and an unknown prefix is refused rather than created. Always send idempotency_key. Optional tags: at most three lowercase slugs. Does not claim the task. A create cannot be undone: there is no delete, so a task made by mistake is closed with evidence saying so. The title can be corrected with set_title.",
		}, h.createTask)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "claim_task",
			Description: "Claim a task with a lease (default 30 minutes). Returns claim_id once. Keep it in this chat and pass it on heartbeat, re-claim, release, close, phase, checks, and tags while the lease is live. steal=true with a reason takes a live claim and issues a new claim_id. Use it on your own actor too when the claim_id is gone, for example after this chat was compacted.",
		}, h.claimTask)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "next_task",
			Description: "Atomically claim the next eligible NOW task in the series: prefix if given, else the ledger's default series. Returns claim_id once. Keep it in this chat. Prefer this over listing then claiming.",
		}, h.nextTask)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "add_note",
			Description: "Append a note to a task. Notes are append-only; two agents can both write without clobbering.",
		}, h.addNote)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "set_check",
			Description: "Pass claim_id whenever the task is claimed; the call is refused without it. Ticks or unticks sub-checkboxes. Identify by n (1-based, from get_task), by ns for several at once, or by exact body text. All checks must be ticked before close_task.",
		}, h.setCheck)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "set_title",
			Description: "Pass claim_id whenever the task is claimed; the call is refused without it. Corrects a task's title. The old title is kept in the event log. Use it to fix a title written by mistake, not to repurpose a task into a different piece of work: create a new one for that, since a create cannot be undone.",
		}, h.setTitle)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "set_tags",
			Description: "Pass claim_id whenever the task is claimed; the call is refused without it. Replaces the tags on a task. Tags are lowercase slugs, at most three, and an empty list clears them. A tag is a filter, not a ledger.",
		}, h.setTags)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "set_phase",
			Description: "Pass claim_id whenever the task is claimed; the call is refused without it. Moves a task between NOW, NEXT, LATER, GATED, PARKED. Moving later requires a reason. A fourth deferral is refused unless you pass force. Closing is close_task, not this.",
		}, h.setPhase)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "close_task",
			Description: "Pass claim_id whenever the task is claimed; the call is refused without it. Closes a task. Evidence is required (commit, query result, or observed behaviour) and all checks must be ticked. Your actor is recorded as the closer.",
		}, h.closeTask)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "verify_task",
			Description: "Mark a task as verified now. Use after reviewing a closed or standing task. Does not close it. Your actor is recorded as the verifier and shown on the board, so verifying your own work is allowed but visible; prefer a different actor from the one that did the work.",
		}, h.verify)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "heartbeat_task",
			Description: "Extend the current actor's lease. Pass claim_id from claim_task or next_task.",
		}, h.heartbeat)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "release_task",
			Description: "Drop this chat's claim so another agent can take the task. Pass claim_id. An owner admin token can release any live lease without it.",
		}, h.release)
		mcp.AddTool(s, &mcp.Tool{
			Name:        "review_url",
			Description: "Mint a one-time URL that signs a browser into the HTML board as this token. Open it for the human. The session carries the same role as the token that minted it, so a link minted from an admin token can change ledger settings: mint from a write token when the reader should only look. Do not paste the bearer token. Do not put the URL in a task note. The link works once and expires in 15 minutes. Write tokens may mint.",
		}, h.reviewURL)
	}
	s.AddResource(&mcp.Resource{
		URI:         "ledger://live",
		Name:        "Live ledger snapshot",
		Description: "Markdown snapshot of the token's ledger. Read-only. Do not treat this as a write path.",
		MIMEType:    "text/markdown",
	}, h.readLive)
	return s
}

type host struct {
	app   *app.App
	tok   types.Token
	fixed ledgerScope
}

// ledgerScope is the ledger a per-ledger endpoint (/owner/ledger/mcp) serves.
// Empty on the owner-wide /mcp.
type ledgerScope struct{ Owner, Ledger string }

func (h *host) scope(ctx context.Context, owner, ledger string) (string, string, error) {
	if h.fixed.Owner != "" {
		if (owner != "" && owner != h.fixed.Owner) || (ledger != "" && ledger != h.fixed.Ledger) {
			return "", "", fmtErr("this MCP endpoint serves " + h.fixed.Owner + "/" + h.fixed.Ledger + " only")
		}
		return h.fixed.Owner, h.fixed.Ledger, nil
	}
	if owner == "" {
		owner = h.tok.OwnerSlug
	}
	if ledger == "" {
		ledger = h.tok.LedgerSlug
	}
	if owner == "" {
		return "", "", fmtErr("owner is required")
	}
	if ledger != "" {
		return owner, ledger, nil
	}
	ledgers, err := h.app.ListLedgers(ctx, h.tok, owner)
	if err != nil {
		return "", "", err
	}
	if len(ledgers) == 1 {
		return owner, ledgers[0].Slug, nil
	}
	if len(ledgers) == 0 {
		return "", "", fmtErr("no ledgers under this owner")
	}
	return "", "", fmtErr("owner-scoped token covers several ledgers; pass ledger or mint a token bound to one project")
}

func (h *host) ownerScope(owner string) (string, error) {
	if owner == "" {
		owner = h.fixed.Owner
	}
	if owner == "" {
		owner = h.tok.OwnerSlug
	}
	if owner == "" {
		return "", fmtErr("owner is required")
	}
	return owner, nil
}

type listLedgersIn struct {
	Owner string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
}

type listLedgersOut struct {
	Owner   string        `json:"owner"`
	Ledgers []ledgerBrief `json:"ledgers"`
}

type ledgerBrief struct {
	Slug          string `json:"slug"`
	Title         string `json:"title"`
	DefaultPrefix string `json:"default_prefix"`
}

func (h *host) listLedgers(ctx context.Context, _ *mcp.CallToolRequest, in listLedgersIn) (*mcp.CallToolResult, listLedgersOut, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, listLedgersOut{}, err
	}
	ledgers, err := h.app.ListLedgers(ctx, h.tok, owner)
	if err != nil {
		return nil, listLedgersOut{}, err
	}
	out := listLedgersOut{Owner: owner, Ledgers: []ledgerBrief{}}
	for _, l := range ledgers {
		out.Ledgers = append(out.Ledgers, ledgerBrief{Slug: l.Slug, Title: l.Title, DefaultPrefix: l.Prefix()})
	}
	return nil, out, nil
}

type createLedgerIn struct {
	Owner string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Slug  string `json:"slug" jsonschema:"Ledger slug, for example iq or dispatch"`
	Title string `json:"title,omitempty" jsonschema:"Display title. Defaults to the slug."`
	Actor string `json:"actor,omitempty" jsonschema:"Actor for the project write token. Owner admin defaults to the creating token. Operator must set this to mint."`
}

func (h *host) createLedger(ctx context.Context, _ *mcp.CallToolRequest, in createLedgerIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, nil, err
	}
	l, err := h.app.CreateLedger(ctx, h.tok, owner, app.CreateLedgerInput{Slug: in.Slug, Title: in.Title})
	if err != nil {
		return nil, nil, err
	}
	issued, err := h.app.MintProjectWrite(ctx, h.tok, owner, l.Slug, app.ProjectActor(h.tok, in.Actor))
	if err != nil {
		return nil, nil, err
	}
	return nil, h.app.LedgerCreatedView(l, issued), nil
}

type createTokenIn struct {
	Owner         string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Actor         string `json:"actor" jsonschema:"Agent name baked into the key, for example ci-meridian"`
	Ledger        string `json:"ledger,omitempty" jsonschema:"Bind to this ledger. A ledger manager can only use its own. Omit for an owner-wide key (owner admin only)."`
	Role          string `json:"role,omitempty" jsonschema:"read, write, manage, or admin. Default write. read and manage must set ledger; admin is owner-wide."`
	Email         string `json:"email,omitempty" jsonschema:"Optional. Also makes this address a member with the same reach, so a person can sign in by email."`
	ExpiresInDays int    `json:"expires_in_days,omitempty" jsonschema:"Days until the key stops working. 0 or omitted: never."`
}

func (h *host) createToken(ctx context.Context, _ *mcp.CallToolRequest, in createTokenIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, nil, err
	}
	if in.Ledger == "" && h.fixed.Ledger != "" {
		in.Ledger = h.fixed.Ledger
	}
	issued, err := h.app.CreateToken(ctx, h.tok, owner, app.CreateTokenInput{Actor: in.Actor, Ledger: in.Ledger, Role: in.Role, Email: in.Email, ExpiresInDays: in.ExpiresInDays})
	if err != nil {
		return nil, nil, err
	}
	out := map[string]any{
		"actor": issued.Token.Actor,
		"role":  issued.Token.Role,
		"token": issued.Plain,
	}
	if issued.Token.LedgerSlug != "" {
		out["ledger"] = issued.Token.LedgerSlug
		out["mcp"] = h.app.LedgerMCPConfig(issued.Token.OwnerSlug, issued.Token.LedgerSlug, issued.Plain)
		out["note"] = "Ledger-bound key, shown once. Store it where the agent reads its config, never in git."
	} else {
		out["note"] = "Owner-wide key, shown once. Keep it for an agent that runs the whole owner."
	}
	if issued.Token.ExpiresAt != nil {
		out["expires_at"] = issued.Token.ExpiresAt.Format(time.RFC3339)
	}
	if issued.Token.Email != "" {
		out["email"] = issued.Token.Email
	}
	out["id"] = issued.Token.ID
	return nil, out, nil
}

type listTokensIn struct {
	Owner string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
}

func (h *host) listTokens(ctx context.Context, _ *mcp.CallToolRequest, in listTokensIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, nil, err
	}
	list, err := h.app.ListTokens(ctx, h.tok, owner)
	if err != nil {
		return nil, nil, err
	}
	out := make([]map[string]any, 0, len(list))
	for _, t := range list {
		row := map[string]any{
			"id":         t.ID,
			"actor":      t.Actor,
			"role":       t.Role,
			"created_at": t.CreatedAt.Format(time.RFC3339),
			"revoked":    t.Revoked(),
		}
		if t.LedgerSlug != "" {
			row["ledger"] = t.LedgerSlug
		}
		if t.Email != "" {
			row["email"] = t.Email
		}
		if t.RevokedAt != nil {
			row["revoked_at"] = t.RevokedAt.Format(time.RFC3339)
		}
		row["kind"] = t.Kind
		if t.ClientName != "" {
			row["client"] = t.ClientName
		}
		if t.CreatedBy != "" {
			row["created_by"] = t.CreatedBy
		}
		if t.LastUsedAt != nil {
			row["last_used_at"] = t.LastUsedAt.Format(time.RFC3339)
		}
		if t.ExpiresAt != nil {
			row["expires_at"] = t.ExpiresAt.Format(time.RFC3339)
		}
		out = append(out, row)
	}
	return nil, map[string]any{"owner": owner, "tokens": out}, nil
}

type revokeTokenIn struct {
	Owner string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	ID    string `json:"id" jsonschema:"Token id from list_tokens. Not the secret."`
}

func (h *host) revokeToken(ctx context.Context, _ *mcp.CallToolRequest, in revokeTokenIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, nil, err
	}
	info, err := h.app.RevokeToken(ctx, h.tok, owner, in.ID)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]any{
		"id":      info.ID,
		"actor":   info.Actor,
		"role":    info.Role,
		"owner":   info.OwnerSlug,
		"revoked": info.Revoked(),
		"note":    "Gone for good. Any session or one-time link on this token is dead too.",
	}
	if info.RevokedAt != nil {
		out["revoked_at"] = info.RevokedAt.Format(time.RFC3339)
	}
	return nil, out, nil
}

type resetLedgerIn struct {
	Owner   string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger  string `json:"ledger,omitempty" jsonschema:"Ledger slug. Required when the token covers several ledgers."`
	Confirm string `json:"confirm" jsonschema:"Must be exactly owner/ledger, for example iq/abusemanager"`
}

type resetLedgerOut struct {
	Owner        string `json:"owner"`
	Ledger       string `json:"ledger"`
	Title        string `json:"title"`
	TasksDeleted int    `json:"tasks_deleted"`
}

func (h *host) resetLedger(ctx context.Context, _ *mcp.CallToolRequest, in resetLedgerIn) (*mcp.CallToolResult, resetLedgerOut, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, resetLedgerOut{}, err
	}
	l, n, err := h.app.ResetLedger(ctx, h.tok, owner, ledger, in.Confirm)
	if err != nil {
		return nil, resetLedgerOut{}, err
	}
	return nil, resetLedgerOut{Owner: l.OwnerSlug, Ledger: l.Slug, Title: l.Title, TasksDeleted: n}, nil
}

type seriesIn struct {
	Owner  string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger string `json:"ledger,omitempty" jsonschema:"Ledger slug. Required when the token covers several ledgers."`
}

type createSeriesIn struct {
	Owner   string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger  string `json:"ledger,omitempty" jsonschema:"Ledger slug. Required when the token covers several ledgers."`
	Prefix  string `json:"prefix" jsonschema:"One letter A-Z, for example M"`
	Default bool   `json:"default,omitempty" jsonschema:"Also make it the ledger's default series"`
}

type setDefaultSeriesIn struct {
	Owner  string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger string `json:"ledger,omitempty" jsonschema:"Ledger slug. Required when the token covers several ledgers."`
	Prefix string `json:"prefix" jsonschema:"An existing series letter"`
}

type seriesBrief struct {
	Prefix string `json:"prefix"`
	Next   string `json:"next"`
}

type seriesOut struct {
	Owner         string        `json:"owner"`
	Ledger        string        `json:"ledger"`
	DefaultPrefix string        `json:"default_prefix"`
	Series        []seriesBrief `json:"series"`
}

func toSeriesOut(l types.Ledger, ser []types.Series) seriesOut {
	out := seriesOut{Owner: l.OwnerSlug, Ledger: l.Slug, DefaultPrefix: l.Prefix(), Series: []seriesBrief{}}
	for _, x := range ser {
		out.Series = append(out.Series, seriesBrief{Prefix: x.Prefix, Next: types.FormatHandle(x.Prefix, x.NextN)})
	}
	return out
}

func (h *host) listSeries(ctx context.Context, _ *mcp.CallToolRequest, in seriesIn) (*mcp.CallToolResult, seriesOut, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, seriesOut{}, err
	}
	l, ser, err := h.app.ListSeries(ctx, h.tok, owner, ledger)
	if err != nil {
		return nil, seriesOut{}, err
	}
	return nil, toSeriesOut(l, ser), nil
}

func (h *host) createSeries(ctx context.Context, _ *mcp.CallToolRequest, in createSeriesIn) (*mcp.CallToolResult, seriesOut, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, seriesOut{}, err
	}
	l, ser, err := h.app.CreateSeries(ctx, h.tok, owner, ledger, in.Prefix, in.Default)
	if err != nil {
		return nil, seriesOut{}, err
	}
	return nil, toSeriesOut(l, ser), nil
}

func (h *host) setDefaultSeries(ctx context.Context, _ *mcp.CallToolRequest, in setDefaultSeriesIn) (*mcp.CallToolResult, seriesOut, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, seriesOut{}, err
	}
	l, ser, err := h.app.SetDefaultSeries(ctx, h.tok, owner, ledger, in.Prefix)
	if err != nil {
		return nil, seriesOut{}, err
	}
	return nil, toSeriesOut(l, ser), nil
}

type createOwnerIn struct {
	Slug       string `json:"slug" jsonschema:"Owner slug, for example acme"`
	MaxLedgers int    `json:"max_ledgers,omitempty" jsonschema:"Cap. 0 or omit means 1 on create."`
	Ledger     string `json:"ledger,omitempty" jsonschema:"Optional first ledger slug"`
	Title      string `json:"title,omitempty" jsonschema:"Optional first ledger title"`
	Actor      string `json:"actor,omitempty" jsonschema:"If set with ledger, mint an admin token for this actor"`
	Email      string `json:"email,omitempty" jsonschema:"Optional email bound to the minted token for magic-link sign-in"`
}

func (h *host) createOwner(ctx context.Context, _ *mcp.CallToolRequest, in createOwnerIn) (*mcp.CallToolResult, map[string]any, error) {
	created, err := h.app.CreateOwner(ctx, h.tok, app.CreateOwnerInput{
		Slug: in.Slug, MaxLedgers: in.MaxLedgers, Ledger: in.Ledger, Title: in.Title, Actor: in.Actor, Email: in.Email,
	})
	if err != nil {
		return nil, nil, err
	}
	out := map[string]any{"slug": created.Owner.Slug, "max_ledgers": created.Owner.MaxLedgers}
	if created.Ledger != nil {
		out["ledger"] = created.Ledger.Slug
	}
	if created.Token != nil {
		out["actor"] = created.Token.Token.Actor
		out["role"] = created.Token.Token.Role
		out["token"] = created.Token.Plain
		out["mcp"] = h.app.AgentMCPConfig("task-ledger-admin", created.Token.Plain)
		out["note"] = "Owner admin, not bound to the first ledger. Name its MCP server task-ledger-admin. The write_token is for the first ledger only."
	}
	if created.WriteToken != nil && created.Ledger != nil {
		out["write_token"] = created.WriteToken.Plain
		out["write_role"] = created.WriteToken.Token.Role
		out["write_ledger"] = created.Ledger.Slug
		out["write_mcp"] = h.app.AgentMCPConfig("task-ledger-"+created.Ledger.Slug, created.WriteToken.Plain)
	}
	return nil, out, nil
}

type setMaxIn struct {
	Owner      string `json:"owner" jsonschema:"Owner slug"`
	MaxLedgers int    `json:"max_ledgers" jsonschema:"New cap. 0 means unlimited."`
}

func (h *host) setMaxLedgers(ctx context.Context, _ *mcp.CallToolRequest, in setMaxIn) (*mcp.CallToolResult, map[string]any, error) {
	o, err := h.app.SetMaxLedgers(ctx, h.tok, in.Owner, in.MaxLedgers)
	if err != nil {
		return nil, nil, err
	}
	return nil, map[string]any{"slug": o.Slug, "max_ledgers": o.MaxLedgers}, nil
}

func fmtErr(msg string) error { return &toolError{msg} }

type toolError struct{ msg string }

func (e *toolError) Error() string { return e.msg }

type listIn struct {
	Owner  string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger, or the owner's only ledger."`
	Done   bool   `json:"done,omitempty" jsonschema:"If true, list every DONE task and only DONE tasks. Default list hides DONE older than archive_done_after_days."`
	Tag    string `json:"tag,omitempty" jsonschema:"Keep tasks that have this tag slug. One tag only."`
}

type listOut struct {
	Owner  string      `json:"owner"`
	Ledger string      `json:"ledger"`
	Tasks  []taskBrief `json:"tasks"`
	// Set when the board is longer than one response carries, so nobody plans
	// work off a list that quietly stopped short.
	Truncated bool `json:"truncated,omitempty"`
}

type taskBrief struct {
	Handle    string   `json:"handle"`
	Title     string   `json:"title"`
	Phase     string   `json:"phase"`
	Size      string   `json:"size,omitempty"`
	ClaimedBy string   `json:"claimed_by,omitempty"`
	Pushed    int      `json:"pushed,omitempty"`
	Tags      []string `json:"tags,omitempty"`
}

func brief(t types.Task) taskBrief {
	b := taskBrief{Handle: t.Handle, Title: t.Title, Phase: string(t.Phase), Size: string(t.Size), Pushed: t.Pushed, Tags: t.Tags}
	if t.ClaimedBy != "" && t.ClaimedUntil != nil && t.ClaimedUntil.After(time.Now().UTC()) {
		b.ClaimedBy = t.ClaimedBy
	}
	return b
}

func (h *host) listTasks(ctx context.Context, _ *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, listOut, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, listOut{}, err
	}
	l, tasks, truncated, err := h.app.List(ctx, h.tok, owner, ledger, app.ListQuery{DoneOnly: in.Done, Tag: strings.ToLower(strings.TrimSpace(in.Tag))})
	if err != nil {
		return nil, listOut{}, err
	}
	out := listOut{Owner: l.OwnerSlug, Ledger: l.Slug, Tasks: []taskBrief{}, Truncated: truncated}
	for _, t := range tasks {
		out.Tasks = append(out.Tasks, brief(t))
	}
	return nil, out, nil
}

type getIn struct {
	Owner  string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger, or the owner's only ledger."`
	Handle string `json:"handle" jsonschema:"Task handle, for example T-001"`
}

func (h *host) getTask(ctx context.Context, _ *mcp.CallToolRequest, in getIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.Get(ctx, h.tok, owner, ledger, in.Handle)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type createIn struct {
	Owner          string   `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger         string   `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger."`
	Title          string   `json:"title" jsonschema:"Short task title"`
	Body           string   `json:"body,omitempty" jsonschema:"Standing description"`
	Phase          string   `json:"phase,omitempty" jsonschema:"NOW, NEXT, LATER, GATED, or PARKED. Default NOW."`
	Size           string   `json:"size,omitempty" jsonschema:"S, M, L, or empty"`
	Prefix         string   `json:"prefix,omitempty" jsonschema:"One-letter series that already exists on the ledger. Default: the ledger's default series."`
	Ref            string   `json:"ref,omitempty" jsonschema:"Pointer to a detail doc"`
	IdempotencyKey string   `json:"idempotency_key" jsonschema:"Required. Agents retry; this prevents duplicate IDs."`
	Checks         []string `json:"checks,omitempty" jsonschema:"Optional sub-checkboxes, not separate tasks"`
	Tags           []string `json:"tags,omitempty" jsonschema:"Optional filter slugs, at most three. Same charset as owner slugs."`
}

func (h *host) createTask(ctx context.Context, _ *mcp.CallToolRequest, in createIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, _, err := h.app.Create(ctx, h.tok, owner, ledger, app.CreateInput{
		Prefix: in.Prefix, Title: in.Title, Body: in.Body, Phase: in.Phase, Size: in.Size,
		Ref: in.Ref, IdempotencyKey: in.IdempotencyKey, Checks: in.Checks, Tags: in.Tags,
	})
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type claimIn struct {
	Owner      string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger     string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger."`
	Handle     string `json:"handle" jsonschema:"Task handle, for example T-001"`
	TTLSeconds int    `json:"ttl_seconds,omitempty" jsonschema:"Lease length in seconds. Default 1800, max 86400."`
	Steal      bool   `json:"steal,omitempty" jsonschema:"Take a live claim from another actor. Requires reason."`
	Reason     string `json:"reason,omitempty" jsonschema:"Required when steal is true"`
	ClaimID    string `json:"claim_id,omitempty" jsonschema:"Required to refresh your own live lease from this chat. From claim_task or next_task."`
}

func (h *host) claimTask(ctx context.Context, _ *mcp.CallToolRequest, in claimIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	var ttl time.Duration
	if in.TTLSeconds > 0 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
	}
	t, err := h.app.Claim(ctx, h.tok, owner, ledger, in.Handle, app.ClaimInput{TTL: ttl, Steal: in.Steal, Reason: in.Reason, ClaimID: in.ClaimID})
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type nextIn struct {
	Owner      string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger     string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger."`
	Prefix     string `json:"prefix,omitempty" jsonschema:"Series prefix filter. Default: the ledger's default series."`
	TTLSeconds int    `json:"ttl_seconds,omitempty" jsonschema:"Lease length in seconds. Default 1800."`
}

func (h *host) nextTask(ctx context.Context, _ *mcp.CallToolRequest, in nextIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	var ttl time.Duration
	if in.TTLSeconds > 0 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
	}
	prefix, err := h.app.ResolvePrefix(ctx, h.tok, owner, ledger, in.Prefix)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.Next(ctx, h.tok, owner, ledger, prefix, ttl)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type noteIn struct {
	Owner  string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger, or the owner's only ledger."`
	Handle string `json:"handle" jsonschema:"Task handle, for example T-001"`
	Body   string `json:"body" jsonschema:"Note text to append"`
}

func (h *host) addNote(ctx context.Context, _ *mcp.CallToolRequest, in noteIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	n, err := h.app.AddNote(ctx, h.tok, owner, ledger, in.Handle, in.Body)
	if err != nil {
		return nil, nil, err
	}
	return nil, map[string]any{"actor": n.Actor, "body": n.Body, "at": n.CreatedAt.UTC().Format(time.RFC3339)}, nil
}

type checkIn struct {
	Owner   string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger  string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger, or the owner's only ledger."`
	Handle  string `json:"handle" jsonschema:"Task handle, for example T-001"`
	N       int    `json:"n,omitempty" jsonschema:"1-based check index from get_task. Prefer this when body text is not unique."`
	Ns      []int  `json:"ns,omitempty" jsonschema:"Several 1-based check indexes to set in one call, for example [1,2,3]. Use instead of n when you are finishing more than one box."`
	Body    string `json:"body,omitempty" jsonschema:"Exact check text. Used when n and ns are omitted."`
	Done    bool   `json:"done" jsonschema:"true to tick, false to untick. Applies to every index given."`
	ClaimID string `json:"claim_id,omitempty" jsonschema:"Required while a lease is live. Use the claim_id from claim_task or next_task."`
}

func (h *host) setCheck(ctx context.Context, _ *mcp.CallToolRequest, in checkIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	ns := in.Ns
	if len(ns) == 0 && in.N > 0 {
		ns = []int{in.N}
	}
	t, err := h.app.SetChecks(ctx, h.tok, owner, ledger, in.Handle, ns, in.Body, in.Done, in.ClaimID)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type titleIn struct {
	Owner   string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger  string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger, or the owner's only ledger."`
	Handle  string `json:"handle" jsonschema:"Task handle, for example T-001"`
	Title   string `json:"title" jsonschema:"The corrected title. One line, no handle and no imported ID in it."`
	ClaimID string `json:"claim_id,omitempty" jsonschema:"Required while a lease is live. Use the claim_id from claim_task or next_task."`
}

func (h *host) setTitle(ctx context.Context, _ *mcp.CallToolRequest, in titleIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.SetTitle(ctx, h.tok, owner, ledger, in.Handle, in.Title, in.ClaimID)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type tagsIn struct {
	Owner   string   `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger  string   `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger, or the owner's only ledger."`
	Handle  string   `json:"handle" jsonschema:"Task handle, for example T-001"`
	Tags    []string `json:"tags" jsonschema:"Replacement tag slugs, at most three. Empty clears."`
	ClaimID string   `json:"claim_id,omitempty" jsonschema:"Required while a lease is live. Use the claim_id from claim_task or next_task."`
}

func (h *host) setTags(ctx context.Context, _ *mcp.CallToolRequest, in tagsIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.SetTags(ctx, h.tok, owner, ledger, in.Handle, in.Tags, in.ClaimID)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type phaseIn struct {
	Owner   string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger  string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger, or the owner's only ledger."`
	Handle  string `json:"handle" jsonschema:"Task handle, for example T-001"`
	Phase   string `json:"phase" jsonschema:"NOW, NEXT, LATER, GATED, or PARKED"`
	Reason  string `json:"reason,omitempty" jsonschema:"Required when moving to a later phase"`
	Force   bool   `json:"force,omitempty" jsonschema:"Override the fourth-deferral policy block."`
	ClaimID string `json:"claim_id,omitempty" jsonschema:"Required while a lease is live. From claim_task or next_task."`
}

func (h *host) setPhase(ctx context.Context, _ *mcp.CallToolRequest, in phaseIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.SetPhase(ctx, h.tok, owner, ledger, in.Handle, app.PhaseInput{Phase: in.Phase, Reason: in.Reason, Force: in.Force, ClaimID: in.ClaimID})
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type closeIn struct {
	Owner    string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger   string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger."`
	Handle   string `json:"handle" jsonschema:"Task handle, for example T-001"`
	Evidence string `json:"evidence" jsonschema:"Commit, query result, or observed behaviour. Required."`
	ClaimID  string `json:"claim_id,omitempty" jsonschema:"Required while a lease is live. From claim_task or next_task."`
}

func (h *host) closeTask(ctx context.Context, _ *mcp.CallToolRequest, in closeIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.Close(ctx, h.tok, owner, ledger, in.Handle, in.Evidence, in.ClaimID)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

func (h *host) verify(ctx context.Context, _ *mcp.CallToolRequest, in handleIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.Verify(ctx, h.tok, owner, ledger, in.Handle)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type handleIn struct {
	Owner      string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger     string `json:"ledger,omitempty" jsonschema:"Ledger slug. Defaults to the token's ledger."`
	Handle     string `json:"handle" jsonschema:"Task handle, for example T-001"`
	TTLSeconds int    `json:"ttl_seconds,omitempty" jsonschema:"New lease length in seconds for heartbeat"`
	ClaimID    string `json:"claim_id,omitempty" jsonschema:"From claim_task or next_task. Required for this chat's live lease."`
}

func (h *host) heartbeat(ctx context.Context, _ *mcp.CallToolRequest, in handleIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	var ttl time.Duration
	if in.TTLSeconds > 0 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
	}
	t, err := h.app.Heartbeat(ctx, h.tok, owner, ledger, in.Handle, ttl, in.ClaimID)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

func (h *host) release(ctx context.Context, _ *mcp.CallToolRequest, in handleIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	t, err := h.app.Release(ctx, h.tok, owner, ledger, in.Handle, in.ClaimID)
	if err != nil {
		return nil, nil, err
	}
	return nil, taskMap(t), nil
}

type reviewURLIn struct{}

func (h *host) reviewURL(ctx context.Context, _ *mcp.CallToolRequest, _ reviewURLIn) (*mcp.CallToolResult, map[string]any, error) {
	u, exp, err := h.app.MintReviewURL(ctx, h.tok)
	if err != nil {
		return nil, nil, err
	}
	return nil, map[string]any{
		"url":                u,
		"expires_in_seconds": exp,
		"note":               "Open this URL in a browser for the human. It works once. Do not paste the bearer token. Do not put the URL in a task note.",
	}, nil
}

func (h *host) readLive(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	owner, ledger, err := h.scope(ctx, "", "")
	if err != nil {
		return nil, err
	}
	l, tasks, _, err := h.app.List(ctx, h.tok, owner, ledger, app.ListQuery{})
	if err != nil {
		return nil, err
	}
	base := h.app.PublicURL
	if base == "" {
		base = "localhost"
	}
	body := render.Markdown(l, tasks, base)
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
		URI:      req.Params.URI,
		MIMEType: "text/markdown",
		Text:     body,
	}}}, nil
}

func taskMap(t types.Task) map[string]any {
	checks := make([]map[string]any, 0, len(t.Checks))
	for i, c := range t.Checks {
		checks = append(checks, map[string]any{"n": i + 1, "body": c.Body, "done": c.Done})
	}
	notes := make([]map[string]any, 0, len(t.Notes))
	for _, n := range t.Notes {
		notes = append(notes, map[string]any{
			"actor": n.Actor,
			"body":  n.Body,
			"at":    n.CreatedAt.UTC().Format(time.RFC3339),
		})
	}
	m := map[string]any{
		"handle":     t.Handle,
		"title":      t.Title,
		"body":       t.Body,
		"phase":      t.Phase,
		"size":       t.Size,
		"pushed":     t.Pushed,
		"claimed_by": t.ClaimedBy,
		"evidence":   t.Evidence,
		"ref":        t.Ref,
		"checks":     checks,
		"tags":       append([]string{}, t.Tags...),
		"notes":      notes,
	}
	if t.VerifiedAt != nil {
		m["verified_at"] = t.VerifiedAt.UTC().Format(time.RFC3339)
	}
	if t.VerifiedBy != "" {
		m["verified_by"] = t.VerifiedBy
	}
	if t.ClosedBy != "" {
		m["closed_by"] = t.ClosedBy
	}
	if len(t.DependsOn) > 0 {
		// The HTTP API has always returned these. Leaving them out of the MCP
		// shape meant an agent working through MCP could not see that a task
		// was blocked at all.
		m["depends_on"] = append([]string{}, t.DependsOn...)
	}
	if t.ClosedAt != nil {
		m["closed_at"] = t.ClosedAt.UTC().Format(time.RFC3339)
	}
	if t.ClaimID != "" {
		m["claim_id"] = t.ClaimID
	}
	return m
}

type setLedgerIn struct {
	Owner                string  `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Ledger               string  `json:"ledger,omitempty" jsonschema:"Ledger slug. Required when the token covers several ledgers."`
	Title                *string `json:"title,omitempty" jsonschema:"Display title. Empty string shows only the slug."`
	ArchiveDoneAfterDays *int    `json:"archive_done_after_days,omitempty" jsonschema:"Days before DONE leaves the default list. 0 never."`
	PurgeDoneAfterDays   *int    `json:"purge_done_after_days,omitempty" jsonschema:"Days before DONE is deleted for good. 0 never."`
}

func (h *host) setLedger(ctx context.Context, _ *mcp.CallToolRequest, in setLedgerIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, ledger, err := h.scope(ctx, in.Owner, in.Ledger)
	if err != nil {
		return nil, nil, err
	}
	l, err := h.app.PatchLedger(ctx, h.tok, owner, ledger, in.Title, in.ArchiveDoneAfterDays, in.PurgeDoneAfterDays)
	if err != nil {
		return nil, nil, err
	}
	archive, purge := h.app.EffectiveRetention(l)
	return nil, map[string]any{
		"owner": l.OwnerSlug, "ledger": l.Slug, "title": l.Title,
		"archive_done_after_days": archive, "purge_done_after_days": purge,
		"default_prefix": l.Prefix(),
	}, nil
}

// instructionsFor tells a connected agent what it is and what it may do.
func instructionsFor(tok types.Token, fixed ledgerScope) string {
	where := "this owner's ledgers"
	if fixed.Owner != "" {
		where = fixed.Owner + "/" + fixed.Ledger
	} else if tok.LedgerSlug != "" {
		where = tok.OwnerSlug + "/" + tok.LedgerSlug
	}
	role := tok.Role
	if tok.OwnerAdmin() {
		role = "owner admin"
	}
	return "task-ledger: a shared task board for agents. You are " + tok.Actor + " with role " + role + " on " + where +
		". Prefer next_task over list-then-claim, keep the claim_id it returns, pass idempotency_key on create_task, and close with evidence. list_tasks is an index: get_task before you act."
}

type listMembersIn struct {
	Owner string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
}

func (h *host) listMembers(ctx context.Context, _ *mcp.CallToolRequest, in listMembersIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, nil, err
	}
	list, err := h.app.ListMembers(ctx, h.tok, owner)
	if err != nil {
		return nil, nil, err
	}
	return nil, map[string]any{"owner": owner, "members": list}, nil
}

type putMemberIn struct {
	Owner  string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Email  string `json:"email" jsonschema:"The person's email address"`
	Ledger string `json:"ledger,omitempty" jsonschema:"Ledger slug for a per-ledger role. Omit to set the owner role."`
	Role   string `json:"role,omitempty" jsonschema:"With ledger: read, write, manage, or empty to remove. Without: admin or member."`
}

func (h *host) putMember(ctx context.Context, _ *mcp.CallToolRequest, in putMemberIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, nil, err
	}
	m, err := h.app.PutMember(ctx, h.tok, owner, app.MemberInput{Email: in.Email, Ledger: in.Ledger, Role: in.Role})
	if err != nil {
		return nil, nil, err
	}
	return nil, map[string]any{"member": m}, nil
}

type removeMemberIn struct {
	Owner string `json:"owner,omitempty" jsonschema:"Owner slug. Defaults to the token's owner."`
	Email string `json:"email" jsonschema:"The person's email address"`
}

func (h *host) removeMember(ctx context.Context, _ *mcp.CallToolRequest, in removeMemberIn) (*mcp.CallToolResult, map[string]any, error) {
	owner, err := h.ownerScope(in.Owner)
	if err != nil {
		return nil, nil, err
	}
	if err := h.app.RemoveMember(ctx, h.tok, owner, in.Email); err != nil {
		return nil, nil, err
	}
	return nil, map[string]any{"removed": in.Email}, nil
}

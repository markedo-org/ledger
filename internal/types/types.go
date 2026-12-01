package types

import "time"

type Phase string

const (
	PhaseNOW    Phase = "NOW"
	PhaseNEXT   Phase = "NEXT"
	PhaseLATER  Phase = "LATER"
	PhaseGATED  Phase = "GATED"
	PhasePARKED Phase = "PARKED"
	PhaseDONE   Phase = "DONE"
)

func (p Phase) Rank() int {
	switch p {
	case PhaseNOW:
		return 0
	case PhaseNEXT:
		return 1
	case PhaseLATER:
		return 2
	case PhaseGATED:
		return 3
	case PhasePARKED:
		return 4
	case PhaseDONE:
		return 5
	default:
		return -1
	}
}

func ParsePhase(s string) (Phase, bool) {
	p := Phase(s)
	return p, p.Rank() >= 0
}

type Size string

const (
	SizeNone Size = ""
	SizeS    Size = "S"
	SizeM    Size = "M"
	SizeL    Size = "L"
)

func ParseSize(s string) (Size, bool) {
	switch s {
	case "", "S", "M", "L":
		return Size(s), true
	case "-":
		return SizeNone, true
	default:
		return "", false
	}
}

type Owner struct {
	ID         string
	Slug       string
	MaxLedgers int
	CreatedAt  time.Time
}

type Ledger struct {
	ID                   string
	OwnerID              string
	OwnerSlug            string
	Slug                 string
	Title                string
	CreatedAt            time.Time
	ArchiveDoneAfterDays *int // nil means use the process default
	PurgeDoneAfterDays   *int // nil means use the process default
	DefaultPrefix        string
}

// Prefix is the series a create or next without a prefix lands in. Ledgers
// read before the default_prefix column existed come back empty and mean T.
func (l Ledger) Prefix() string {
	if l.DefaultPrefix == "" {
		return "T"
	}
	return l.DefaultPrefix
}

type Series struct {
	ID       string
	LedgerID string
	Prefix   string
	NextN    int
}

const (
	RoleWrite = "write"
	// RoleManage is full control of one ledger: its tasks, series, settings,
	// reset, and the keys and agents bound to it. It is always ledger-bound.
	// It exists so an agent that has been given a board can run that board
	// without holding authority over the owner's other boards.
	RoleManage = "manage"
	// RoleAdmin is owner-wide: every ledger, creating ledgers, and members.
	// Older admin tokens can also carry a ledger binding (the bootstrap token
	// does). They are owner admins: the binding only makes their home ledger
	// the default for direct task calls. New ledger-scoped admin requests
	// become manage.
	RoleAdmin    = "admin"
	RoleOperator = "operator"
	// RoleRead is a ledger-bound bearer that can list and get tasks and nothing
	// else. It exists so a web client such as ChatGPT can be connected without
	// handing it a write token. Owner-wide read is refused: one grant must not
	// be able to see a sibling ledger.
	RoleRead = "read"
)

type Token struct {
	ID         string
	Actor      string
	OwnerID    string
	OwnerSlug  string
	LedgerID   string // empty means all ledgers for the owner
	LedgerSlug string
	Role       string
	Email      string
	CreatedAt  time.Time
	// MemberID is the person behind this principal: the member who signed in,
	// or who approved the agent, or who created the key. Empty for legacy
	// tokens minted before members existed.
	MemberID string
	// Resource is the OAuth audience of an access token, empty for a key.
	Resource   string
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
}

func (t Token) IsOperator() bool { return t.Role == RoleOperator }

// OwnerAdmin is true for an admin principal. See RoleAdmin for the legacy
// ledger-bound case.
func (t Token) OwnerAdmin() bool { return t.Role == RoleAdmin }

// RoleRank orders the ledger roles. Unknown roles rank zero.
func RoleRank(role string) int {
	switch role {
	case RoleRead:
		return 1
	case RoleWrite:
		return 2
	case RoleManage:
		return 3
	case RoleAdmin:
		return 4
	}
	return 0
}

// TokenInfo describes a minted token without any part of the secret. The
// plaintext is shown once at mint and the hash never leaves the store, so a
// listing can only ever identify a token by its id and what it is bound to.
type TokenInfo struct {
	ID         string     `json:"id"`
	Actor      string     `json:"actor"`
	OwnerSlug  string     `json:"owner"`
	LedgerSlug string     `json:"ledger,omitempty"`
	Role       string     `json:"role"`
	Email      string     `json:"email,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	// Kind is "agent" for an OAuth connection and "key" for a bearer.
	Kind       string     `json:"kind"`
	ClientName string     `json:"client,omitempty"`
	CreatedBy  string     `json:"created_by,omitempty"` // member email
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

func (t TokenInfo) Expired(now time.Time) bool { return t.ExpiresAt != nil && !t.ExpiresAt.After(now) }

const (
	MemberAdmin = "admin"
	MemberUser  = "member"
)

// Member is a person in an owner: an email address and a role, nothing else.
// There are no passwords. A member signs in with a one-time email link, and
// an owner may have several admins so the account never hangs on one secret.
type Member struct {
	ID        string            `json:"id"`
	OwnerID   string            `json:"-"`
	OwnerSlug string            `json:"owner"`
	Email     string            `json:"email"`
	Actor     string            `json:"actor"`
	Role      string            `json:"role"`              // admin or member
	Ledgers   map[string]string `json:"ledgers,omitempty"` // slug -> read|write|manage, for role member
	CreatedAt time.Time         `json:"created_at"`
	CreatedBy string            `json:"created_by,omitempty"`
}

func (t TokenInfo) Revoked() bool { return t.RevokedAt != nil }

type Task struct {
	ID         string
	LedgerID   string
	SeriesID   string
	N          int
	Handle     string
	Title      string
	Body       string
	Phase      Phase
	Size       Size
	Rank       int
	Version    int
	Pushed     int
	VerifiedAt *time.Time
	// VerifiedBy is the actor that called verify, and ClosedBy the actor that
	// closed the task. Both are recorded so a reader can see whether the work
	// was checked by someone other than whoever did it. Self-verification is
	// allowed, because a ledger with one agent on it would otherwise never
	// reach verified, but it is no longer invisible.
	VerifiedBy      string
	ClosedBy        string
	Since           time.Time
	Ref             string
	GateSignoff     bool
	GateThird       bool
	GateDecision    bool
	GateTime        bool
	ClaimedBy       string
	ClaimedUntil    *time.Time
	ClaimSecretHash string // stored hash; never shown
	ClaimID         string // plaintext, only on claim/heartbeat responses
	Evidence        string
	ClosedAt        *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Notes           []Note
	Checks          []Check
	Tags            []string
	DependsOn       []string
}

type Note struct {
	ID        string
	TaskID    string
	Actor     string
	Body      string
	CreatedAt time.Time
}

type Check struct {
	ID     string
	TaskID string
	Body   string
	Done   bool
	Rank   int
}

type Event struct {
	ID        int64
	LedgerID  string
	TaskID    string
	Actor     string
	Kind      string
	Payload   string
	CreatedAt time.Time
}

type Session struct {
	ID          string
	Actor       string
	GitHubID    string
	GitHubLogin string
	OwnerSlug   string
	LedgerSlug  string
	Role        string
	TokenID     string // the token this session was signed in with, if any
	Email       string // the member email this session was signed in with, if any
	ExpiresAt   time.Time
	CreatedAt   time.Time
}

func (s Session) IsOperator() bool {
	if s.Email != "" {
		return false
	}
	if s.Role == RoleOperator {
		return true
	}
	// GitHub allowlist sessions are host-wide and have no owner binding.
	return s.GitHubLogin != "" && s.OwnerSlug == ""
}

// Covers reports whether this HTML session may see owner/ledger.
// A ledger binding is ignored when ledger is empty (owner index).
//
// An operator session, which is what a GitHub allowlist sign-in creates, is
// not a member of any owner. It covers the pages outside a tenancy, the owner
// list and /admin, and nothing inside one. The board reads through ListPublic
// and so is gated here and nowhere else: leaving this open would have handed
// the host every customer's tasks in the browser while the API refused them.
func (s Session) Covers(owner, ledger string) bool {
	// A member session belongs to a person who may sit in several owners
	// with different rights in each. That cannot be read off the session row;
	// the web layer asks the app for the member's access instead.
	if s.Email != "" {
		return false
	}
	if s.IsOperator() {
		return owner == ""
	}
	if s.OwnerSlug == "" {
		return true
	}
	if owner != "" && s.OwnerSlug != owner {
		return false
	}
	if s.LedgerSlug != "" && ledger != "" && s.LedgerSlug != ledger {
		return false
	}
	return true
}

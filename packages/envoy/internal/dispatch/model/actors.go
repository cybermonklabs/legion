package model

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/fold"
)

// The OAuth scopes a credential can hold. ScopePerson is "this credential acts as its person",
// which every route a person reaches through the dashboard requires; ScopeApprove is the right to
// settle what a person settles — an approval, an ask's answer — which no credential holds without
// ScopePerson, since a credential that does not act as its person has nobody to approve for.
const (
	ScopePerson  = "person"
	ScopeApprove = "approve"
	// ScopeP0 is the right to make work P0. Setting an issue's own priority to 0 needs it unless
	// that priority is already 0. A move under another parent or a clear of the issue's own
	// priority needs it if the issue, or a descendant that inherits its priority, goes to P0
	// (api's DecidePatchP0). A detach never makes an issue P0.
	// A new issue with no priority of its own under a parent that reads P0 needs the scope too,
	// unless the writer's session is that parent's architect (api's RefuseNewChildP0WithoutScope).
	// A broker credential that proves the controller session of the written issue's project can
	// make these P0 writes without the scope, subject to the credential's project restriction.
	// A person's own sign-in holds it. A personal token holds it only where its maker
	// gave it, and a Dispatch sign-in's broker token only where its person ticked it.
	ScopeP0 = "p0"
	// ScopeSettings permits writing Dispatch settings. A personal token holds it only where its
	// maker named it, as ScopeP0. Readers retain it on a Dispatch sign-in's token before the
	// sign-in can grant it.
	ScopeSettings = cipheroauth.ScopeSettings
	// ScopeIssueCreate permits issue creation where DISPATCH_ISSUE_CREATE_SCOPE is on.
	// ScopePerson also permits it; neither scope bypasses access, P0 or parent rules. A
	// credential that holds it and not ScopePerson and names one project creates in that project
	// alone (api's refuseIssueCreateWithoutScope). A Dispatch sign-in holds it where its person
	// approved it, and the personal token APIs mint or edit a token to hold it only where the
	// request names it. Of the secrets broker's other tokens, it grants it only to the token of the
	// pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names for its account, such as a project's controller
	// pod, and Dispatch reads it from the broker's answer (brokerTokenActor).
	ScopeIssueCreate = cipheroauth.ScopeIssueCreate
)

// ScopeLegionStatus is the OAuth scope of a Legion daemon's own broker token. It proves that token
// for the records a daemon writes of an issue, its step records, its plans, its attestation
// records, its role holders and the step_session of its own project's handoffs (api's
// isIssueDaemon): a broker token that proves a daemon's session writes them only while it holds
// this scope. A broker token that holds it, and no other scope, and names one project also sees that
// project in every read and every write while the project is private, whether or not the token's
// person does (access.DaemonProject). The secrets broker grants it to the daemon's token alone, and
// Dispatch reads it from the broker's answer (brokerTokenActor), where an answer that names it
// beside ScopeIssueCreate gives the token neither.
//
// It is not in Scopes, and it must stay out. The browser's credential and the words a personal
// token's scopes may hold both read Scopes, and neither may hold this scope: it is the daemon's
// broker token's alone. A broker token that names a person under the project scope person holds
// ScopePerson alone (brokerPersonScopes), except a confirmed box sign-in and the approve-only
// token, which hold ScopePerson and ScopeApprove (brokerSignInApproveScopes and
// brokerApproveOnlyScopes), and a Dispatch sign-in's token, which holds the ones of ScopePerson,
// ScopeP0, ScopeSettings and ScopeIssueCreate its person approved. The token of a machine nobody
// has signed in on names a service and no person under that project scope and holds no scope.
// None of them holds this scope. DISPATCH_SCOPES in @legion/contracts and the check on
// agent_tokens.scopes do not name it either, so no personal token can hold it. The word is the
// broker's own (oauthwire), so the scope the broker grants and the one Dispatch reads are one
// string.
const ScopeLegionStatus = cipheroauth.ScopeLegionStatus

// ScopeRead is the word that marks a read-only credential. GET /api/v1/whoami and GET /api/v2/me
// list it among such a credential's scopes, and a read-only personal token's set holds it: POST
// /api/v1/me/agent-tokens and POST /api/v2/me/agent-tokens take it as a mint word and keep it in
// agent_read_tokens.scopes, the token lists name it, and PATCH /api/v1/me/agent-tokens/{id} and
// PATCH /api/v2/me/agent-tokens/{id} refuse it. No credential holds it as a scope:
// Credential.ReadOnly marks the credential, Credential.Scopes never carries the word, and no route
// requires it, so no recorded act names it either.
const ScopeRead = "read"

// ActorAct names the credential or session that acted: a person's agent, an owned session's
// own broker credential, or the daemon acting for a delegated session. TokenID and TokenName
// name a personal token. Scopes snapshots the credential's scopes that an approval reader
// needs; a delegation carries none.
//
// Scopes is a snapshot of the credential as it stood at the act, and is never read back from the
// token: a person who narrows a token afterwards narrows what it may do next, and must not
// retroactively un-approve what it approved while it held approve (docs.carryVerdict reads these
// scopes to decide whether an answer can carry an approval).
//
// SessionProven distinguishes a session the credential proved, including a delegation's daemon,
// from one the request named. Older records carry no mark.
//
// Agent and Run identify a command-bar run that acted with the person's credential.
type ActorAct struct {
	Session       string   `json:"session,omitempty"`
	SessionProven bool     `json:"session_proven,omitempty"`
	TokenID       string   `json:"token_id,omitempty"`
	TokenName     string   `json:"token_name,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	Run           string   `json:"run,omitempty"`
}

// ActAgentCommandBar identifies an act made by the command bar on a person's behalf.
const ActAgentCommandBar = "command-bar"

// Holds reports whether the act was made under one scope, as Credential.Holds reports it of the
// live credential. A nil act is the person themselves acting, who holds every scope, so it holds
// each one: a reader asking "was this act allowed to approve" must read a browser's answer as
// allowed.
func (a *ActorAct) Holds(scope string) bool {
	return a == nil || slices.Contains(a.Scopes, scope)
}

// Credential is the request's credential as optionalActor resolved it: the scopes it holds, the
// agent it names, what a broker-issued token's project scope lets it write, and whether it may
// only read. LostProjects are the projects that a broker token listed beside Projects and may not
// reach any more. A pointer, so Actor stays comparable with ==, which this package's callers and
// its tests rely on.
type Credential struct {
	Scopes               []string
	Session              string
	TokenID              string
	TokenName            string
	TokenExpiresAt       time.Time
	ReadOnly             bool
	ApproveOnly          bool
	Delegated            bool
	ActingSession        string
	SignInApprove        bool
	Cut                  time.Time
	ProjectScope         string
	Principal            string
	PersonPod            bool
	BoxMachine           string `json:"-"`
	KeyThumbprint        string `json:"-"`
	Projects             []string
	LostProjects         []string
	ResultsOnly          bool
	CI                   *cipheroauth.Run
	DeploysOnly          bool
	ServiceAccount       bool
	ServiceAccountIssuer string
}

// Holds reports whether the credential holds one scope. A nil Credential holds none, so a
// caller that resolved to no credential at all is refused by the same test.
func (c *Credential) Holds(scope string) bool {
	return c != nil && slices.Contains(c.Scopes, scope)
}

// LostEveryProject reports whether the credential listed projects and may reach none of them any
// more. One that never listed any did not.
func (c *Credential) LostEveryProject() bool {
	return c != nil && len(c.Projects) == 0 && len(c.LostProjects) > 0
}

// IsPerson reports whether the credential is the person themselves: it holds the person scope
// (ScopePerson) and is no person's pod's token (PersonPod), whose agent holds that scope but acts
// for its person and is not that person, as asks/routes refuses it a person's own
// decision. A browser's cookie, a personal token holding person and a person-scoped broker token
// are; a pod's token, an agent's and a nil Credential are not. Every rule that asks whether a
// write is a person's own, rather than one made for them, reads this.
func (c *Credential) IsPerson() bool {
	return c.Holds(ScopePerson) && !c.PersonPod
}

// ProjectPrincipalPrefix opens the principal of a project's workload session
// (internal/workloadsession), which acts for no person and no service.
const ProjectPrincipalPrefix = "project:"

// ProjectPrincipal answers the principal of a project's workload session, project:<KEY>, and ""
// for every other credential, a nil Credential included. Such a session has no person and no
// service to be named by, so it is named by this principal wherever a caller is named by its person
// or its service: every workload session of the project shares the name, as every agent of a person
// shares the person's.
func (c *Credential) ProjectPrincipal() string {
	if c == nil || !strings.HasPrefix(c.Principal, ProjectPrincipalPrefix) {
		return ""
	}
	return c.Principal
}

// Actor identifies the user or agent session that caused a change. Service is
// the verified Kubernetes subject of the projected service-account token a
// session authenticated with ("system:serviceaccount:<namespace>:<name>"), set
// by the server from the token and never from a request body. Project is the
// one project key a broker-issued access token names, set by the server from
// that token and never from a request body. It is nil for every other
// credential and for a token whose scope names no single project. A token that
// names a project writes every project's objects that a credential naming none
// may write, except a private project that it does not name or that the person
// it acts for does not see. A target that resolves to no project or to nothing
// is refused it (api/usecases/project_scope.go).
type Actor struct {
	Kind       string       `json:"kind"`
	ID         string       `json:"id"`
	Origin     *ActorOrigin `json:"origin,omitempty"`
	Owner      *string      `json:"owner,omitempty"`
	Service    *string      `json:"service,omitempty"`
	Project    *string      `json:"project,omitempty"`
	Act        *ActorAct    `json:"act,omitempty"`
	Proven     bool         `json:"proven,omitempty"`
	Credential *Credential  `json:"-"`
	Viewer     *Viewer      `json:"-"`
	CausedBy   string       `json:"-"`
}

// Recorded is the actor as a write records it: the request's credential and viewer dropped. A
// stored actor is decoded from JSON, which carries neither, so neither ever reaches a row.
// Dispatch decides "the same writer" by kind and id (SameAs) and "the same credential" by those
// and the names a credential carries (SameCredential); the one == left that decides anything is
// the document rooms' lost-write notice (docs/lostedit.go), so an actor handed to the document
// service must carry none. The store's writer compares recorded actors with == only to reuse one
// encoding of a writer across the rows a write binds (graphstore.writerEncoder), and two equal
// recorded actors encode alike. The api package's recordedActor drops it here, bearerSessionActor
// builds a session actor without it, and actingPerson answers the person with its Act alone. The
// handlers that record the caller gate's own actor for a browser caller (messages.go,
// message_delivery.go, comment_delivery.go, issue_claim.go) keep the cookie's credential in memory
// and hand that actor to no document write. A layer that needs the request's own credential reads
// it from the caller the route's caller gate admitted (callerHoldsScope). Proven is a fact of the
// record and stays.
func (a Actor) Recorded() Actor {
	a.Credential = nil
	a.Viewer = nil
	return a
}

// Reader is the actor as a read binds it: the request's credential dropped, as Recorded drops
// it, and its viewer kept, because what a read may answer is the viewer's to decide.
func (a Actor) Reader() Actor {
	a.Credential = nil
	return a
}

type socketReaderKey struct{}

// WithSocketReader binds an authenticated reader to a socket read without
// changing the query's role or the rows it returns.
func WithSocketReader(ctx context.Context, reader Actor) context.Context {
	return context.WithValue(ctx, socketReaderKey{}, reader)
}

// SocketReader returns the caller carried to a socket read, when one was bound.
func SocketReader(ctx context.Context) (Actor, bool) {
	reader, ok := ctx.Value(socketReaderKey{}).(Actor)
	return reader, ok
}

// DeliveryRankCutoverActor is the system actor of the stored project.updated events that mark when
// Dispatch began to rank the issues of every project by one board order.
var DeliveryRankCutoverActor = Actor{Kind: "system", ID: "delivery-rank-cutover"}

// Viewer is what one caller may see, resolved once a request (access.Resolve). Sees is every
// project it sees, sorted. Open is a viewer that is not a restricted member: it reads every row
// that belongs to no project, as every caller did before projects could be private, whatever its
// credential lists, since a list decides only which private projects a full member's credential
// sees. All is ServerViewer alone. AnyPrivate is whether the deployment holds a private project at
// all. Lists is the credential's own list of projects (Credential.Projects) as its caller is told
// it - every credential's but a broker token's, whose list is answered only while some project is
// private or its person is a restricted member, as before projects could be private - and nil
// otherwise: which projects it would see were its person to see them, which tells a read whether
// the credential read a project before a change took it away. A later slice's whoami answers it.
// Issued is every project that a broker token was issued for, where it may not reach each of them any
// more, and nil otherwise: Lists leaves out what the token lost.
// AtOwnSignIn is a person at their own sign-in (access.AtOwnSignIn): what is shown to the person who
// made it is shown to this viewer alone, and not to an agent or a personal token of that person. It
// is false for the viewer of a stored row's author (access.RecordedViewer), whom no request proves.
// LoginProjects is the list of projects of an agent's or a personal token's credential, also where Lists answers nil: empty
// where it names none, and nil for every other viewer.
type Viewer struct {
	Person, Session string
	AtOwnSignIn     bool
	Restricted      bool
	Open            bool
	All             bool
	Sees            []string
	AnyPrivate      bool
	Lists           []string
	Issued          []string
	LoginProjects   []string
}

// Reads says that the viewer reads the project with the key.
func (v Viewer) Reads(project string) bool { return v.All || slices.Contains(v.Sees, project) }

// ServerViewer is the server's own read of content that belongs to one owner, which each of its
// uses gates per viewer where it leaves the server: it sees every project and every party.
var ServerViewer = &Viewer{Open: true, All: true}

// ServerReader is the server's own reader: an actor that proves no author and carries
// ServerViewer, for a read the server makes for itself rather than for a caller.
var ServerReader = Actor{Viewer: ServerViewer}

// SameAs reports whether two actors are the same writer: one session id, or one human login.
// Dispatch compares actors in this way wherever it has to decide "is this the same session" — a
// claim's holder against a caller, and an event's actor against the claimant it names. Where
// the credential itself must be told apart rather than the writer, SameCredential compares the
// names too.
//
// A person's id is compared in its canonical form (sameLogin), on both sides: a stored login may
// keep the case an earlier build wrote it in, and no backfill rewrites it, so a comment stored
// under "Alice" is alice's still. Every other kind's id - a session's, a system writer's - is no
// login, and is compared byte for byte.
func (a Actor) SameAs(other Actor) bool {
	if a.Kind != other.Kind {
		return false
	}
	if a.Kind == "user" {
		return sameLogin(a.ID, other.ID)
	}
	return a.ID == other.ID
}

// SameCredential reports whether two actors are the one credential: the kind and the id SameAs
// compares, and the person and the workload a credential names besides them. It is what a
// caller compares by when SameAs cannot tell two credentials apart, because three of the
// credentials Dispatch admits carry no id at all - a personal token is {Kind: "session", ID:
// "", Owner: &owner} (api/agent_tokens.go), the deployment's shared token is {}, and a pod's
// service-account token is {Service: &subject}. Under SameAs any two personal tokens are one
// writer, whoever owns them, and the shared token is every pod's token.
//
// Owner is a person's login, and is compared in its canonical form (sameLogin) on both sides,
// as SameAs compares a person's id: a stored owner may keep the case an earlier build wrote it
// in, so a going run asked under "Dana@Example.COM" is the run of the token whose owner now reads
// dana@example.com. Service is a workload's subject, no login, and is compared byte for byte.
//
// Origin, Project, Act and Proven are not compared: they say where a write came from, who it acted
// for and whether its credential proved its id, which two requests of one credential differ in,
// so comparing them would call one credential two.
func (a Actor) SameCredential(other Actor) bool {
	return a.SameAs(other) && sameActorName(a.Owner, other.Owner, sameLogin) && sameActorName(a.Service, other.Service, sameName)
}

func sameActorName(left, right *string, same func(left, right string) bool) bool {
	if left == nil || right == nil {
		return left == right
	}
	return same(*left, *right)
}

func sameLogin(left, right string) bool {
	return CanonicalLogin(left) == CanonicalLogin(right)
}

func sameName(left, right string) bool {
	return left == right
}

// CanonicalLogin is the stored form of a person's email: trimmed, with its ASCII letters lowered
// and nothing else folded (fold.Login, the one spelling of that rule, which the broker's
// record.CanonicalLogin reads too), the form the identity implementations name a person by and
// the people table holds.
func CanonicalLogin(login string) string {
	return fold.Login(login)
}

// ActorOrigin describes the client environment of a session actor.
type ActorOrigin struct {
	Host         string `json:"host,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Tmux         string `json:"tmux,omitempty"`
	Pane         string `json:"pane,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

// Package model defines Dispatch's persisted and wire entities.
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	// (api's decidePatchP0). A detach never makes an issue P0.
	// A new issue with no priority of its own under a parent that reads P0 needs the scope too,
	// unless the writer's session is that parent's architect (api's refuseNewChildP0WithoutScope).
	// A broker credential that proves the controller session of the written issue's project can
	// make these P0 writes without the scope, subject to the credential's project restriction.
	// A person's own sign-in holds it. A personal token holds it only where its maker
	// gave it, and a Dispatch sign-in's broker token only where its person ticked it.
	ScopeP0 = "p0"
	// ScopeSettings permits writing Dispatch settings. A personal token holds it only where its
	// maker named it, as ScopeP0. Readers retain it on a Dispatch sign-in's token before the
	// sign-in can grant it.
	ScopeSettings = oauthwire.ScopeSettings
	// ScopeIssueCreate permits issue creation where DISPATCH_ISSUE_CREATE_SCOPE is on.
	// ScopePerson also permits it; neither scope bypasses access, P0 or parent rules. A
	// credential that holds it and not ScopePerson and names one project creates in that project
	// alone (api's refuseIssueCreateWithoutScope). A Dispatch sign-in holds it where its person
	// approved it, and the personal token APIs mint or edit a token to hold it only where the
	// request names it. Of the secrets broker's other tokens, it grants it only to the token of the
	// pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names for its account, such as a project's controller
	// pod, and Dispatch reads it from the broker's answer (brokerTokenActor).
	ScopeIssueCreate = oauthwire.ScopeIssueCreate
)

// ScopeLegionStatus is the OAuth scope of a Legion daemon's own broker token. It proves that token
// for the records a daemon writes of an issue, its step records, its plans, its role holders and
// the step_session of its own project's handoffs (api's
// isIssueDaemon): a broker token that proves a daemon's session writes them only while it holds
// this scope. The secrets broker grants it to the daemon's token alone, and Dispatch reads it from
// the broker's answer (brokerTokenActor).
//
// It is not in Scopes, and it must stay out. The browser's credential and the words a personal
// token's scopes may hold both read Scopes, and neither may hold this scope: it is the daemon's
// broker token's alone. A person-scoped broker token holds ScopePerson alone
// (brokerPersonScopes), except a confirmed box sign-in and the approve-only token, which hold
// ScopePerson and ScopeApprove (brokerSignInApproveScopes and brokerApproveOnlyScopes). A Dispatch
// sign-in's token holds the ones of ScopePerson, ScopeP0, ScopeSettings and ScopeIssueCreate
// its person approved, never this scope either. DISPATCH_SCOPES in @legion/contracts and the
// check on agent_tokens.scopes do not name it either, so no personal token can hold it. The word
// is the broker's own (oauthwire), so the scope the broker grants and the one Dispatch reads are
// one string.
const ScopeLegionStatus = oauthwire.ScopeLegionStatus

//carry:part identity_model.go

// ScopeRead is the word that marks a read-only credential. GET /api/v1/whoami and GET /api/v2/me
// list it among such a credential's scopes, and a read-only personal token's set holds it: POST
// /api/v1/me/agent-tokens and POST /api/v2/me/agent-tokens take it as a mint word and keep it in
// agent_read_tokens.scopes, the token lists name it, and PATCH /api/v1/me/agent-tokens/{id} and
// PATCH /api/v2/me/agent-tokens/{id} refuse it. No credential holds it as a scope:
// Credential.ReadOnly marks the credential, Credential.Scopes never carries the word, and no route
// requires it, so no recorded act names it either.
const ScopeRead = "read"

// ReadTokenScopes are the words a read-only personal token may hold.
var ReadTokenScopes = []string{ScopeRead, ScopePerson}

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
// only read. A pointer, so Actor stays comparable with ==, which this package's callers and its
// tests rely on.
type Credential struct {
	// Scopes are the OAuth scopes the credential holds, any of Scopes: a browser holds them all,
	// and a personal token the set its row names, which may be none.
	// A broker-issued token acting for its person holds ScopePerson alone
	// (brokerPersonScopes), except a confirmed box sign-in or an approve-only token, which hold
	// ScopePerson and ScopeApprove, and a Dispatch sign-in's token, which holds the ones of
	// ScopePerson, ScopeP0, ScopeSettings and ScopeIssueCreate its person approved, possibly none
	// (ciphertoken.Caller.Consented);
	// no other broker-issued token holds ScopeP0. A named broker token (one the secrets broker
	// scoped to a project) holds ScopeLegionStatus alone where the broker granted it, which the
	// broker does for a Legion daemon's own token only (brokerTokenActor). No credential holds
	// ScopeLegionStatus beside ScopePerson.
	Scopes []string
	// Session is the session a broker-issued token proved, and is empty for every other
	// credential, none of which proves one.
	Session string
	// TokenID and TokenName name a personal token, and are empty for every other credential.
	TokenID   string
	TokenName string
	// TokenExpiresAt is a personal token's expires_at, in UTC, and the zero time for every other
	// credential. Each answer to a request the token makes names it (api's tokenExpiresHeader),
	// so its holder reads when it stops working from any answer.
	TokenExpiresAt time.Time
	// ReadOnly is a credential that may only read. Two credentials set it: a broker-issued token
	// its verifier decided is read-only (ciphertoken.Caller.ReadOnly), which the secrets broker
	// minted from a read entry or narrowed to reading because its trade asked for read; and a
	// read-only personal token, a row of agent_read_tokens, which a person made holding read
	// alone or beside person (personalTokenActor in internal/dispatch/api). Dispatch answers it
	// 403 READ_ONLY_TOKEN outside the read class and caller-introspection routes
	// (refuseLimitedToken), before anything else the route does. The scope itself is not among
	// Scopes: those are what a route can require of a credential, and read meets no route's
	// requirement; it narrows what this credential may call. Whoami lists it as ScopeRead after
	// Scopes. False for every other credential: a cookie, the deployment's shared token, a
	// service-account token, and a broker-issued or personal token that may write.
	ReadOnly bool
	// ApproveOnly is a broker-issued token that holds only the scope approve
	// (ciphertoken.ScopeApprove) beside the project scope person: the token the secrets broker
	// mints for a person's approve grant, binds to its own pod's key and spends through its proxy,
	// never released. It acts as its person with ScopePerson and ScopeApprove, never ScopeP0
	// (brokerApproveOnlyScopes), and Dispatch serves it on the routes whose declaration states
	// ApproveOnly (api's routeDecl.ApproveOnly), their /api/v2 successors and caller-introspection
	// routes, answering it 403 APPROVE_ONLY_TOKEN on every other route (refuseLimitedToken),
	// before anything else the route does. False for every other credential.
	ApproveOnly bool
	// Delegated narrows a registered subject's credential to reads and its project's text
	// answer writes. ActingSession is the daemon the broker proved beside that subject.
	Delegated     bool
	ActingSession string
	// SignInApprove marks a box sign-in's broker token that holds approve, not the broker's
	// approve-only proxy token. It cannot create or approve credentials.
	SignInApprove bool
	// Cut is the past time a read-only credential reads at (ciphertoken.Caller.Cut), in UTC, and
	// the zero time for a credential that names no cut. Only a read-only credential carries one.
	Cut time.Time
	// ProjectScope is a broker-issued token's `project_scope` as the broker answered it, read as
	// its base word (ciphertoken.Caller.ProjectScope): `named`, a token an operator's entry
	// mapped to its one project, or to none for an account entry that names a person and no
	// project or neither; `person`, a token held to no one project, a person's own or a
	// machine's nobody signed in on; `none`, the read entry's token's; `public`, a job's token
	// that names no one project, which writes wherever a token naming no project may, since no
	// write check reads its list (Projects) at this release; or `results`, a results token's,
	// which carries ResultsOnly and CI. A token narrowed to reading carries the word it narrows,
	// with ReadOnly beside it. Empty for every other credential. A broker-issued token that names
	// a service and no person writes only under `named` or `public` — a job's two shapes, and
	// under `named` an account entry's naming no person, whose writes are recorded under its
	// account — and is refused every write under any other (writeNeedsASignedInPerson).
	ProjectScope string
	// Principal is who a broker-issued token acts for, in the form that names its kind and scope
	// (ciphertoken.Caller.Principal): the one the Envoy listener records a registration on that
	// token as, which a successor's reply is held to (api's callerPrincipal and
	// actsForSuccessorPrincipal). Empty for every other credential.
	Principal string
	// PersonPod is a broker-issued token the secrets broker minted for a person's pod
	// (ciphertoken.Caller.PersonPod): an agent in that person's pod, acting for them. It writes
	// what any of the person's agents writes, and is refused where a route records a person's own
	// decision rather than a write made for them: the answer, the approval, the decline and the
	// hand-on of that person's ask, and the close of another session's approval request
	// (recordAnswer, recordDecline, handAskOn, recordResolution). False for every other credential.
	PersonPod     bool
	BoxMachine    string `json:"-"`
	KeyThumbprint string `json:"-"`
	// Projects is the credential's list, sorted: a broker token's ciphertoken.Caller.Projects, a
	// personal token's agent_tokens.projects, and nil for every other credential. Empty is a
	// credential that names none. What a list decides is access.CredentialCovers': for a full
	// member's credential, and one that names no person, only which private projects it reaches;
	// for a restricted member's, every project it reaches.
	Projects []string
	// ResultsOnly is a broker-issued token that writes only the results of its project's spec
	// checks (ciphertoken.ScopeResults): one the secrets broker minted from a result entry for one
	// CI run, naming a person, one project and the run. The person stays inside the server: a
	// result, an answer and the access log name the run (SpecCheckRecorder). Dispatch serves it on
	// the routes whose declaration states ResultsScope (api's routeDecl.ResultsScope) and on
	// caller-introspection routes. Every other route answers it 403 RESULTS_ONLY_TOKEN
	// (refuseLimitedToken) before anything else the route does. False for every other credential.
	ResultsOnly bool
	// CI is the run a ResultsOnly credential was minted for, read whole by the verifier
	// (ciphertoken.Caller.CI, oauthwire.ParseCIRun): what that credential writes is held to the
	// run's commit, repository and check run, and its stored columns come from this one reading.
	// Nil for every other credential.
	CI *oauthwire.Run
	// ServiceAccount is a Kubernetes projected service-account token verified by
	// serviceTokenActor (internal/dispatch/api). True for such a token alone; false for every
	// other credential, the deployment's shared agent token included.
	ServiceAccount bool
	// ServiceAccountIssuer is the name DISPATCH_OIDC_ISSUER gives the issuer that signed a
	// ServiceAccount credential's token, and empty for its one bare issuer URL and for every other
	// credential. A subject (Actor.Service) is one service account only beside its issuer: two
	// trusted clusters can each run a service account of one name.
	ServiceAccountIssuer string
}

// Holds reports whether the credential holds one scope. A nil Credential holds none, so a
// caller that resolved to no credential at all is refused by the same test.
func (c *Credential) Holds(scope string) bool {
	return c != nil && slices.Contains(c.Scopes, scope)
}

// IsPerson reports whether the credential is the person themselves: it holds the person scope
// (ScopePerson) and is no person's pod's token (PersonPod), whose agent holds that scope but acts
// for its person and is not that person, as the api's personPodRequest refuses it a person's own
// decision. A browser's cookie, a personal token holding person and a person-scoped broker token
// are; a pod's token, an agent's and a nil Credential are not. Every rule that asks whether a
// write is a person's own, rather than one made for them, reads this.
func (c *Credential) IsPerson() bool {
	return c.Holds(ScopePerson) && !c.PersonPod
}

//carry:part documents_model.go

// Actor identifies the user or agent session that caused a change. Service is
// the verified Kubernetes subject of the projected service-account token a
// session authenticated with ("system:serviceaccount:<namespace>:<name>"), set
// by the server from the token and never from a request body. Project is the
// one project key a broker-issued access token names, set by the server from
// that token and never from a request body. It is nil for every other
// credential and for a token whose scope names no single project. A token that
// names a project writes every project's objects that a credential naming none
// may write, a private project it does not name excepted. A target that
// resolves to no project or to nothing is refused it (api/project_scope.go).
type Actor struct {
	Kind    string       `json:"kind"`
	ID      string       `json:"id"`
	Origin  *ActorOrigin `json:"origin,omitempty"`
	Owner   *string      `json:"owner,omitempty"`
	Service *string      `json:"service,omitempty"`
	Project *string      `json:"project,omitempty"`
	// Act names the credential or session that acted beside the recorded author: a person's
	// agent, an owned session's own broker credential, or a delegated write's checked daemon.
	Act *ActorAct `json:"act,omitempty"`
	// Proven says a credential itself proved Kind and ID: a browser's cookie its person, a
	// broker-issued token its session, and actingPerson's person. It is set by the server and
	// never read from a request body. An actor whose ID the body named - under the shared agent
	// token, a personal token or a service-account token, none of which proves a session -
	// carries none, and neither does any row recorded before the mark existed, so a reader that
	// counts only proven writers counts no claimed one. A row Dispatch derives from an earlier
	// write carries that write's actor, and so its mark, whatever credential the request that
	// derives it presented: an approval a new version carries (docs.writeCarriedReview) and the
	// answer it gives the open approval request name the person whose review it carries, proven
	// when that review's credential proved them, even when the request that wrote the version
	// proved nobody. The author rule reads it (graphstore's provedAuthor and AuthorIsSQL): a
	// session that names no person is its own author only where its actor is Proven.
	Proven bool `json:"proven,omitempty"`
	// Credential is what authenticated the request: the OAuth scopes it holds and how it names
	// the agent behind it. It is a fact of the request and never of the record, so it is not
	// serialised; the scope gate and actingPerson read it, actingPerson copies what it needs
	// onto Act, and Recorded drops it from the actor a handler writes and compares.
	Credential *Credential `json:"-"`
	// Viewer is what the caller may see, as access.Resolve answered it for this request: a
	// fact of the request, like Credential, so it is never serialised. Recorded drops it and
	// Reader keeps it.
	Viewer *Viewer `json:"-"`
}

// Recorded is the actor as a write records it: the request's credential and viewer dropped. A
// stored actor is decoded from JSON, which carries neither, so neither ever reaches a row.
// Dispatch decides "the same writer" by kind and id (SameAs) and "the same credential" by those
// and the names a credential carries (SameCredential); the one == left that decides anything is
// the document rooms' lost-write notice (docs/lostedit.go), so an actor handed to the document
// service must carry none. The store's writer compares recorded actors with == only to reuse one
// encoding of a writer across the rows a write binds (graphstore.writerEncoder), and two equal
// recorded actors encode alike. actorFrom drops it here, bearerSessionActor builds a session
// actor without it, and actingPerson answers the person with its Act alone. The handlers that
// record optionalActor's own actor for a browser caller (messages.go, message_delivery.go,
// comment_delivery.go, issue_claim.go) keep the cookie's credential in memory and hand that actor
// to no document write. A layer that needs the request's own credential reads it from
// optionalActor (callerHoldsScope). Proven is a fact of the record and stays.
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

// DeliveryRankCutoverActor is Dispatch's own system actor of the project.updated events the
// delivery-rank cutover appends (api.DeliveryRankCutover): the moment from which Dispatch ranks by
// the one rule and a process of the release before, which ranked each project by its own setting,
// answers no decision.
var DeliveryRankCutoverActor = Actor{Kind: "system", ID: "delivery-rank-cutover"}

//carry:part projects_model.go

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
type Viewer struct {
	Person, Session string
	Restricted      bool
	Open            bool
	All             bool
	Sees            []string
	AnyPrivate      bool
	Lists           []string
}

//carry:part graph_model.go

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

// sameActorName compares one optional name of two actors: both unset, or both set and the same
// name as same compares them.
func sameActorName(left, right *string, same func(left, right string) bool) bool {
	if left == nil || right == nil {
		return left == right
	}
	return same(*left, *right)
}

// sameLogin reports whether two logins name one person: each is read in its canonical form
// (CanonicalLogin), so two spellings that differ only in the case of their ASCII letters or in
// the white space around them are one login.
func sameLogin(left, right string) bool {
	return CanonicalLogin(left) == CanonicalLogin(right)
}

// sameName reports whether two names are the one name, byte for byte.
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

//carry:part identity_model.go

// Anchor identifies a document mark at a particular named version.
type Anchor struct {
	ArtifactID string  `json:"artifact_id"`
	BlockID    *string `json:"block_id"`
	MarkID     string  `json:"mark_id"`
	Version    int     `json:"version"`
	Quote      string  `json:"quote"`
	Orphaned   bool    `json:"orphaned"`
}

// DecodeAnchor decodes a stored anchor row, reading artifact_id only where the stored value is a
// JSON string. No release writes a non-string artifact_id - the server writes a document's id,
// which is text - but a row an earlier release wrote could hold one, and a read of such a row
// must answer the ask or comment it belongs to rather than 500 for the whole route, which
// decoding a number into ArtifactID's string field would. Any other JSON value - a number, null,
// an object, a bool - leaves ArtifactID empty, which names no document, the same answer the SQL
// read gives for a value that casts to no uuid. Every other field decodes as its struct tag says,
// errors included, and encoding is unchanged.
//
// This is a function and not an UnmarshalJSON method on Anchor: a method makes encoding/json scan
// every anchor an extra time before calling it, which costs every well-formed anchor a read
// decodes. Here the plain decode runs first, so a well-formed anchor costs exactly a plain
// json.Unmarshal. Only the type error artifact_id itself raises takes the second decode, which
// reads that one field as raw JSON; any other error is the decode's answer.
func DecodeAnchor(data []byte, anchor *Anchor) error {
	err := json.Unmarshal(data, anchor)
	if err == nil {
		return nil
	}
	var wrongType *json.UnmarshalTypeError
	if !errors.As(err, &wrongType) || wrongType.Field != "artifact_id" {
		return err
	}
	// The embedded anchorFields decodes every field but artifact_id as before; the field beside
	// it shadows artifact_id and reads it as raw JSON.
	type anchorFields Anchor
	decoded := struct {
		*anchorFields
		ArtifactID json.RawMessage `json:"artifact_id"`
	}{anchorFields: (*anchorFields)(anchor)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var artifactID string
	if err := json.Unmarshal(decoded.ArtifactID, &artifactID); err != nil {
		anchor.ArtifactID = ""
		return nil
	}
	anchor.ArtifactID = artifactID
	return nil
}

// DeletedPostMark reads a post's deleted_at and deleted_by columns into the mark every read of
// a deleted comment or message carries - the comment and message rows themselves, the event
// log's payloads, the Inbox's reply rows, a session's answers, the body history, the reference
// graph's comment and message nodes and their blocks' nodes (refs/graph.go,
// refs/item_block_nodes.go), the block a reply quotes (refs.ReplyBlocks), an id prefix's
// candidates (refs/prefix.go) and a search hit (api.stampSearchPostMarks) - so that one decode
// stands behind all of them and no read of a deleted post can answer a mark of another shape. A
// deleted document's mark, the same two columns of its artifacts row, is read through it too: the
// row itself (docs.ScanArtifact), the document an ask's write would write
// (api.askDocument.deletedError), a reference's document (api.loadArtifactsByRefKey), an issue
// summary's document (api/issue_summary.go), a question map's document (refs.QuestionMap) and
// the reference graph's document nodes (refs/graph.go). Both are nil for a post that stands, the
// time is answered in UTC as every other time a read answers is, and an author that deleted the
// post is read as the actor it was stored as. A mark with no actor stored (deleted_by null, which
// no delete of this build writes) is the time alone.
func DeletedPostMark(at *time.Time, by []byte) (*time.Time, *Actor, error) {
	if at == nil {
		return nil, nil, nil
	}
	deleted := at.UTC()
	if len(by) == 0 {
		return &deleted, nil, nil
	}
	var actor Actor
	if err := json.Unmarshal(by, &actor); err != nil {
		return nil, nil, fmt.Errorf("decode the actor that deleted a post: %w", err)
	}
	return &deleted, &actor, nil
}

// AnchorInput selects document text by quote or identifies a browser-owned mark.
type AnchorInput struct {
	// Artifact is required: an anchor naming no document is refused (400 INVALID_ANCHOR,
	// api.resolveAnchor). The tag is read by the OpenAPI emitter, which requires a field of a
	// request body only where the handler refuses a body without it (api/openapi.go).
	Artifact   string  `json:"artifact" required:"true"`
	Quote      *string `json:"quote,omitempty"`
	Occurrence *int    `json:"occurrence,omitempty"`
	MarkID     *string `json:"mark_id,omitempty"`
}

//carry:part projects_model.go

// AccessGroupEventPayload is `access_group.changed`: one group was made, had its members or owner
// written, or was deleted. A group belongs to no project, so it names no owner: the outbox
// publishes it nowhere and it never notifies (events.Quiet), as a priority's write.
type AccessGroupEventPayload struct {
	Name string `json:"name"`
	// Change is AccessGroupCreated, AccessGroupUpdated or AccessGroupDeleted.
	Change string `json:"change"`
}

//carry:part projects_model.go

// GitHubRepositoryInvalidatedEvent is the type of the event that Dispatch's delivery intake
// appends when a verified GitHub event ends the authority of one or more repositories
// (delivery's applyGitHubAuthority). Its payload is GitHubRepositoryInvalidatedEventPayload.
const GitHubRepositoryInvalidatedEvent = "github_repository.invalidated"

// GitHubRepositoryInvalidatedEventPayload is `github_repository.invalidated`: a verified GitHub
// event moved the invalidation generation of the repositories it names. RepositoryIDs are their
// numeric GitHub ids as decimal strings, the ids that the snippet route sends in
// X-Dispatch-Snippet-Repository-ID. EveryRepository is true where the event named every
// repository, and then RepositoryIDs is empty. A browser deletes each snippet answer it keeps of a
// named repository, and each kept answer without lines, which names no repository; it withdraws
// those repositories' drawn snippets, discards a read of them still in flight and asks for none of
// them again on a body already open. The event grants nothing, and it changes no document. A
// repository belongs to no project, so the event names no owner: the outbox publishes it
// nowhere, and it never notifies (events.Quiet).
type GitHubRepositoryInvalidatedEventPayload struct {
	RepositoryIDs   []string `json:"repository_ids"`
	EveryRepository bool     `json:"every_repository"`
}

// GatedStepCriteria and GatedStepSpec are the two design-gate steps Project.GatedSteps names,
// each one a document of the root issue: its Verification document and its primary document.
// GatedStepsKnown is the set in the order the gate runs them, which the route checks a published
// list against. The `decisions` step is gone: no write of this build
// stores it, and a stored list that holds it reads without it (api's gatedStepsWithout).
const (
	GatedStepCriteria = "criteria"
	GatedStepSpec     = "spec"
)

var GatedStepsKnown = []string{GatedStepCriteria, GatedStepSpec}

//carry:part priorities_model.go

//carry:part architecture_model.go

//carry:part issues_model.go

// IssueComponents is an issue's effective component attachment, resolved on
// read: the nearest ancestor of the issue's own project with its own
// attachment (either mode) decides, and InheritedFrom names it when that
// ancestor is not the issue itself. Mode "inherit" with no InheritedFrom means
// no issue of its project on the parent chain chose — the issue is unassigned.
// IDs is the effective set of live component ids; Unknown the effective member
// ids a re-import has since retired (kept, never dropped). Reason is set for
// mode "none".
type IssueComponents struct {
	Mode          string   `json:"mode"`
	IDs           []string `json:"ids"`
	Unknown       []string `json:"unknown"`
	Reason        *string  `json:"reason"`
	InheritedFrom *string  `json:"inherited_from"`
}

// IssueClaim is the session or human currently working an issue: the actor that claimed it
// and when. At most one issue claim exists at a time. It is not the issue's Route (where
// messages on the issue are delivered, which may be a role) and not its Assignee (the human
// who answers its asks).
type IssueClaim struct {
	Actor Actor     `json:"actor"`
	At    time.Time `json:"at"`
}

//carry:part issues_model.go

// Issue is the complete native issue record.
type Issue struct {
	Key      string `json:"key"`
	Project  string `json:"project"`
	Number   int    `json:"number"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Priority *int   `json:"priority"`
	// ResolvedPriority is the priority the issue works at, resolved on read: its own Priority,
	// else the priority of the nearest issue above it on its parent chain that has one, in any
	// project, within 32 links (refs.IssueDepthCap), else nil. PriorityFrom is the key of the
	// issue it comes from, nil where it is the issue's own or there is none. Both are always
	// written, null included, and never left out: the Legion daemon reads an absent
	// resolved_priority as a Dispatch that resolves none.
	ResolvedPriority *int     `json:"resolved_priority"`
	PriorityFrom     *string  `json:"priority_from"`
	Rank             string   `json:"rank"`
	Labels           []string `json:"labels"`
	Parent           *string  `json:"parent"`
	BlockedBy        []string `json:"blocked_by"`
	Needs            []string `json:"needs"`
	// Advances is the priorities this issue advances, its own relations and the ones it
	// inherits, and AdvancesRevision the seq of the newest tuple the store holds for its own
	// `advances` relations, 0 when it holds none. A whole-set write carries the revision the
	// read it is answering returned.
	Advances         []IssueAdvance  `json:"advances"`
	AdvancesRevision int64           `json:"advances_revision"`
	Assignee         *string         `json:"assignee"`
	Claim            *IssueClaim     `json:"claim"`
	Components       IssueComponents `json:"components"`
	ExternalLinks    []ExternalLink  `json:"external_links"`
	Route            *string         `json:"route"`
	// Repo is the issue's own repository, owner/name: any repository GitHub could hold, whether
	// or not it is any project's default; nil when it inherits.
	Repo *string `json:"repo"`
	// ResolvedRepo is the repository the issue targets, resolved on read: its own Repo, else its
	// nearest ancestor's in its own project, else its project's default repository
	// (Project.DefaultRepo), else nil.
	ResolvedRepo *string `json:"resolved_repo"`
	// DueDate is the optional calendar day the issue is due, formatted as YYYY-MM-DD, or nil when
	// no day is set. It is always written, null included, so a client can tell a Dispatch server
	// that predates due dates by the member's absence.
	DueDate           *string    `json:"due_date"`
	CreatedBy         *Actor     `json:"created_by"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	ClosedAt          *time.Time `json:"closed_at"`
	PrimaryArtifactID string     `json:"primary_artifact_id"`
	// VerificationArtifactID and PlanArtifactID are the issue's documents by role
	// (Artifact.Role): the one created as verification.md and the one created as plan.md, each ""
	// when the issue holds none. They are resolved on read, as PrimaryArtifactID is.
	VerificationArtifactID string `json:"verification_artifact_id"`
	PlanArtifactID         string `json:"plan_artifact_id"`
	// DecisionsArtifactID is the id of the issue's decisions document while it stands
	// (decisions_documents()), "" where none stands. A retired document needs a newer version or,
	// on a present read, stored changes above its retirement mark. A page of the release before reads it.
	// kept for one release: compat-objects
	DecisionsArtifactID string `json:"decisions_artifact_id"`
	LastSeq             int    `json:"last_seq"`
	// RankRevision advances only when a delivery-rank input of this issue changes. A read that
	// does not load it leaves it out, so a reader compares sequences instead.
	RankRevision *int64 `json:"rank_revision,omitempty"`
}

//carry:part issues_model.go

// Route status reasons: why a route reads RouteUnknown.
const (
	// RouteReasonRefilling is a listener that answered its refilling 503: its copy of the agent
	// list cannot be served yet, so a missing row there says nothing about the route.
	RouteReasonRefilling = "refilling"
	// RouteReasonUnreachable is a listener that is not configured, did not answer in time, or
	// failed in any other way.
	RouteReasonUnreachable = "unreachable"
)

// IssueRouteReach is whether an issue's route reaches anyone: resolved on read from the one stored
// copy of the listener's session list every server process judges by, at most 5 s old, never
// stored on the issue and never part of an event payload, which is why it sits beside Issue in a
// read response rather than in it. Every field is null for an issue with no route; RouteHolder
// names the session when RouteStatus is RouteLive or RouteHolderUnresponsive - the route reaches
// that session either way - and RouteStatusReason says why only when RouteStatus is RouteUnknown.
type IssueRouteReach struct {
	RouteStatus       *string `json:"route_status"`
	RouteHolder       *string `json:"route_holder"`
	RouteStatusReason *string `json:"route_status_reason"`
}

//carry:part issues_model.go

//carry:part search_model.go

//carry:part platform_model.go

// DuplicateCandidate is a potential duplicate issue proposed before creation.
type DuplicateCandidate struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	Snippet     string `json:"snippet"`
	SharedTerms int    `json:"shared_terms"`
	Href        string `json:"href"`
}

//carry:part search_model.go

//carry:part issues_model.go

// ArchitectureTree is GET /api/v1/projects/{key}/architecture and GET
// /api/v2/projects/{key}/architecture (api.getArchitectureTree): the project's
// component model — every source's components together — with the work
// attached to it. Counting rule: a component
// counts every distinct issue whose effective set names it or any component it
// contains (transitively over parent), parents and icebox included, each once;
// Own* restricts that to issues whose effective set names this component
// itself. Unassigned lists issues no ancestor chain attached; NotArchitectural
// those resolving to a `none` row; RetiredLinks those whose effective set names
// a component a re-import retired.
type ArchitectureTree struct {
	Sources          []ArchitectureTreeSource    `json:"sources"`
	Totals           ArchitectureTreeTotals      `json:"totals"`
	Components       []ArchitectureTreeComponent `json:"components"`
	Unassigned       []ArchitectureTreeIssueRef  `json:"unassigned"`
	NotArchitectural []ArchitectureTreeNone      `json:"not_architectural"`
	RetiredLinks     []ArchitectureTreeRetired   `json:"retired_links"`
}

//carry:part architecture_model.go

// ArchitectureTreeComponent is one component with its counts and the issues
// counted, each saying how it qualified. Source is the repository of the
// source whose files define it.
type ArchitectureTreeComponent struct {
	ID        string                  `json:"id"`
	Source    string                  `json:"source"`
	Title     string                  `json:"title"`
	Parent    *string                 `json:"parent"`
	DependsOn []string                `json:"depends_on"`
	Paths     []string                `json:"paths"`
	External  bool                    `json:"external"`
	Prose     string                  `json:"prose"`
	Done      int                     `json:"done"`
	Total     int                     `json:"total"`
	OwnDone   int                     `json:"own_done"`
	OwnTotal  int                     `json:"own_total"`
	Issues    []ArchitectureTreeIssue `json:"issues"`
}

//carry:part architecture_model.go

// ArchitectureTreeRetired is an issue whose effective set names retired
// components; IDs are those ids.
type ArchitectureTreeRetired struct {
	Key    string   `json:"key"`
	Title  string   `json:"title"`
	Status string   `json:"status"`
	IDs    []string `json:"ids"`
}

// Artifact is an issue-attached document or binary blob, an unlinked project document, or a
// file an agent's conversation owns (SessionID set; IssueKey nil and Project empty, its RefKey
// `agent/<session id>/<slug>`).
type Artifact struct {
	ID        string  `json:"id"`
	IssueKey  *string `json:"issue_key"`
	Project   string  `json:"project"`
	SessionID *string `json:"session_id"`
	RefKey    string  `json:"ref_key"`
	Slug      string  `json:"slug"`
	Name      string  `json:"name"`
	Kind      string  `json:"kind"`
	Primary   bool    `json:"primary"`
	// Role is the part an issue's document plays beside its spec: ArtifactRoleVerification for
	// the document created as verification.md, ArtifactRolePlan for the one created as plan.md,
	// "" for every other document. It is set from the document's slug when the row is created, as
	// Primary is, and no request field sets it; the one write that clears it is the document's
	// retirement. A decisions document an earlier release stored answers its stored role,
	// `decisions`, until the decisions step retires it.
	Role      string    `json:"role,omitempty"`
	CreatedBy Actor     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// DeletedAt and DeletedBy are the mark of a document a build of the marked delete deleted
	// (artifact_deletions): when, and the actor that deleted it. Both are set together and were
	// cleared together by that build's restore (artifact_deletions_deleted_together); no route of
	// this build writes either. A live document carries neither, so its JSON is what it was before
	// documents were deleted.
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	DeletedBy *Actor     `json:"deleted_by,omitempty"`
	// Retired is whether the document was retired (artifact_retirements, docs.RetireDocument): it
	// is in no list of its issue's or its project's documents, plays no role, and its approval no
	// longer stands, while its row, its versions and its address stay readable. No JSON body
	// carries it, since a client of a release before reads an artifact strictly: a read of the one
	// document answers it in the Dispatch-Document-Retired header
	// (contracts.DispatchDocumentRetiredHeader).
	Retired  bool      `json:"-"`
	Versions []Version `json:"versions"`
	// Approval is the document's approval as of its latest version, derived from
	// version-pinned reviews and any open approval ask; nil for non-documents.
	Approval *ArtifactApproval `json:"approval,omitempty"`
}

//carry:part documents_model.go

// ArtifactSlug is the slug Dispatch gives an artifact named name, the word its reference key and
// every `dispatch://.../artifact/<slug>` reference to it name: the name lower-cased, each run of
// other characters one dash, no dash at either end, and "artifact" for a name that leaves nothing.
// An upload's slug (api's nextArtifactSlug) and a priority's id taken from its title
// (priorityIDFromTitle) are spelled by it.
func ArtifactSlug(name string) string {
	var slug strings.Builder
	previousDash := false
	for _, r := range strings.ToLower(name) {
		// ASCII only: every grammar that reads a slug back - text.artifactSlugPattern, the
		// dashboard's own artifactSlugPattern, 0009's cleanup of malformed references - spells it
		// [a-z0-9]+(-[a-z0-9]+)*, so a slug holding another letter would be stored and then name
		// nothing, and the picture a `![name](dispatch://.../artifact/<slug>@vN)` line shows would
		// never load (LEGION-541).
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			slug.WriteRune(r)
			previousDash = false
			continue
		}
		if slug.Len() > 0 && !previousDash {
			slug.WriteByte('-')
			previousDash = true
		}
	}
	result := strings.Trim(slug.String(), "-")
	if result == "" {
		return "artifact"
	}
	return result
}

//carry:part documents_model.go

// ArtifactReview is one human review of a document, pinned to the version it was
// given on: an approval, or a request for changes with a reason. EventSeq is the
// sequence of the artifact.* event the review appended on its document's owner, nil
// for a review recorded before Dispatch kept it; the approval read returns it as
// ArtifactApproval.Seq, and the review list does not carry it.
type ArtifactReview struct {
	ID         string `json:"id"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	State      string `json:"state"`
	// Kind is who gave the review: "person" for one a person gave, "plan_review" for a plan
	// review's approval of a plan version. A review Dispatch carried forward to a later version
	// keeps the kind of the review it carried.
	Kind string `json:"kind"`
	// CarriesVersion is the version of the person's approval that Dispatch carried to this one:
	// the version the person approved, however many carries stand between, so a carry of a
	// carried approval records the version first approved. Its carry alone sets it
	// (docs.writeCarriedReview), and that carry's reason names the same version
	// (docs.approvalOrigin); a carry stored before the column can name a later version of its
	// chain. It is nil on every other review, whatever its Reason says.
	// The key is on every review, null included, so a reader tells a Dispatch that records the
	// carry from one released before it.
	CarriesVersion      *int      `json:"carries_version"`
	Actor               Actor     `json:"actor"`
	Reason              *string   `json:"reason"`
	AskID               *string   `json:"ask_id"`
	CreatedAt           time.Time `json:"created_at"`
	ContentSHA256       *string   `json:"content_sha256"`
	ContentSHA256Source *string   `json:"content_sha256_source"`
	EventSeq            *int64    `json:"-"`
}

//carry:part documents_model.go

// ReferencesPublishedEventPayload records a late index's publication position separately from
// the event that recorded its document version. It has no event owner and never notifies.
type ReferencesPublishedEventPayload struct {
	ArtifactID     string `json:"artifact_id"`
	Version        int    `json:"version"`
	VersionEventID *int64 `json:"version_event_id"`
}

//carry:part asks_model.go

// DocumentRetiredEventType is the event docs.RetireDocument appends once per retirement, for the
// document it retires, on the document's owner.
const DocumentRetiredEventType = "document.retired"

//carry:part documents_model.go

//carry:part checks_model.go

// SpecCheckTest is the test part of a check: the runner and the selector that pick one test, and
// the job whose reports alone count for the check.
type SpecCheckTest struct {
	Runner   string `json:"runner"`
	Selector string `json:"selector"`
	Job      string `json:"job"`
}

//carry:part checks_model.go

//carry:part documents_model.go

// CheckBranchSet is the parsed branch entries a results comparison matches heads against.
type CheckBranchSet map[CheckBranch]struct{}

// Matches reports whether a branch-only or repository-qualified entry matches the head.
func (branches CheckBranchSet) Matches(repo, ref string) bool {
	if len(branches) == 0 {
		return false
	}
	if _, ok := branches[CheckBranch{Ref: ref}]; ok {
		return true
	}
	_, ok := branches[CheckBranch{Repo: strings.ToLower(repo), Ref: ref}]
	return ok
}

// CIStatePass, CIStateFail, CIStateNoResult and CIStateUnread are what the read of a check CI
// proves answered (CheckCI.State): the named run passed, it failed, nothing the read found proves
// the check either way, or a read that decides it did not answer: GitHub's, or Dispatch's own read
// of when each merged pull request of an issue with none open merged, where it cannot tell which
// of them is the newest (the case read_failed). Only a pass and a fail carry a result.
const (
	CIStatePass     = "pass"
	CIStateFail     = "fail"
	CIStateNoResult = "no_result"
	CIStateUnread   = "unread"
)

//carry:part checks_model.go

// CheckStateChangedEventType is the event Dispatch appends on a check's issue each time the state
// of one of its `before_merge` checks at an open head, or at a head an open pull request has left,
// changes.
const CheckStateChangedEventType = "check.state_changed"

//carry:part checks_model.go

// CheckStateChangedEventPayload is the payload of check.state_changed, appended on the check's
// issue: the state of one before_merge check at one head, as passStandsOf computed it. The head is
// open, or one an open pull request has left (a former head): PullRequests names the open pull
// requests at the head, or that were at it.
// Check, CheckVersion and State are nil in the set form: the event that tells a head's set of
// checks when no check's own event tells it (a head with no check, a check removed).
// CheckArtifactID is nil where the issue has no Verification document.
type CheckStateChangedEventPayload struct {
	Issue           string   `json:"issue"`
	CheckArtifactID *string  `json:"check_artifact_id"`
	Repo            string   `json:"repo"`
	Head            string   `json:"head"`
	PullRequests    []int    `json:"pull_requests"`
	Checks          []string `json:"checks"`
	Check           *string  `json:"check"`
	CheckVersion    *int     `json:"check_version"`
	State           *string  `json:"state" enum:"yes,no,unknown"`
	Reason          string   `json:"reason" enum:",fail,no_result,pass_and_fail,read_failed"`
	Roles           []string `json:"roles"`
	Results         []string `json:"results"`
	// CICase is the `ci.case` of a check CI proves at this head ("not_completed" while its run
	// goes on), "" for every other check: a case where the job ended
	// (contracts.CheckCICaseJobRecorded, or a conclusion cievidence.Conclusion.Ended takes) or one
	// of contracts.CheckCICasesNotEnded, the list @legion/contracts' schema closes `ci_case` to. A
	// struct tag cannot name a constant, so the tag spells the list out, and
	// TestTheCICaseTagIsContractsList holds it to CHECK_CI_CASES_ENDED of packages/contracts and
	// contracts.CheckCICasesNotEnded, in their order.
	CICase string `json:"ci_case" enum:",success,failure,timed_out,action_required,startup_failure,stale,neutral,skipped,cancelled,job_recorded,not_completed,absent,no_head,github_unreadable,read_failed,not_started"`
	// Serial counts the issue's check.state_changed events: 1, 2, 3 and on, one counter for the
	// issue across all its heads.
	Serial int64 `json:"serial"`
	// Quiet marks an event that tells a follower of no change it can act on: a state a release
	// that withheld check.state_changed stored before this process's settler started, unchanged
	// since, the backlog the first start of a release that appends the event publishes (api's
	// checkStatesBacklog); a state of no result before any CI run of its check ended, where the
	// check held no state at the head, such as each check of a push's new head or a check a version
	// of the Verification document adds, or after a state of no result there (api's noResultYet);
	// the yes of a check new at a head that already holds states, as a check a version adds is,
	// since a check added alone makes no head ready; or the set form of a head whose set lost
	// checks, unless the loss made the head ready, every state it still holds yes and a check it
	// lost not yes there (api's readyByRemoval); at a head a removal made ready no event is quiet,
	// an added check's yes included. events.Quiet reads it, so the event wakes nobody and no
	// follower of the issue is shown it as a card; the stream, the event log and the Legion daemon
	// read it as every other. Any other change never sets it.
	Quiet bool `json:"quiet,omitempty"`
}

// MarshalJSON writes each list a writer left nil as [], never null: every reader of the event
// reads its lists as arrays, and @legion/contracts' schema refuses null for any of them.
func (payload CheckStateChangedEventPayload) MarshalJSON() ([]byte, error) {
	type encoded CheckStateChangedEventPayload
	shape := encoded(payload)
	if shape.PullRequests == nil {
		shape.PullRequests = []int{}
	}
	for _, list := range []*[]string{&shape.Checks, &shape.Roles, &shape.Results} {
		if *list == nil {
			*list = []string{}
		}
	}
	return json.Marshal(shape)
}

//carry:part platform_model.go

// SystemMessage is a message Dispatch itself writes on an issue, as one of its own system actors
// (api.Background.PostSystemMessage): ID is the id it is stored under, which its writer chooses so
// that a post made again writes no second message, IssueKey the issue it is posted on, and Body
// its markdown. Dispatch's outbox posts the message that names the events a role did not take
// with it.
type SystemMessage struct {
	ID       string
	IssueKey string
	Body     string
}

//carry:part platform_model.go

//carry:part documents_model.go

// ArtifactBlock is an addressable document block and its byte range in canonical markdown. Table
// lists a table block's rows and cells; nil for every other block. Attributes is a typed block's
// attributes in the order its type declares them, which is the order its opening line writes
// them; a block of no declared type carries none. Embedding is where meaning search stands on
// the block (BlockEmbedded, BlockEmbeddingPending, BlockNotEmbedded), which the blocks route
// sets and nothing that only indexes blocks does.
type ArtifactBlock struct {
	ID            string                `json:"id"`
	BlockID       string                `json:"block_id,omitempty"`
	Type          string                `json:"type"`
	From          int                   `json:"from"`
	To            int                   `json:"to"`
	Token         string                `json:"token"`
	References    BlockReferences       `json:"references"`
	Attributes    []BlockAttributeValue `json:"attributes,omitempty"`
	Table         *BlockTable           `json:"table,omitempty"`
	Embedding     string                `json:"embedding,omitempty"`
	DescendantIDs []string              `json:"-"`
}

// TextAsk is one entry of the asks member the text routes answer (GET
// /api/v1/artifacts/{id}/text and its issue and project slug variants): an ask block of the
// markdown they serve, in document order, with its answer as the ask's node holds it - its
// answer_state, answered_by, answered_at, selected and answer tuples, read as the Decisions read's
// entries read them - and the asks row saying only which ask indexes the block. A person's answer
// is held once, on the ask's node, so that markdown holds none of it; each field carries the name
// and the value the server-owned attribute of the block carried in the release before. State is
// the block's ask's state, open where its node holds none; for a copy of an ask of another
// document of the same owner, the source's, with CopiedFrom the source's id and
// CopiedFromDocument its document's dispatch:// address; for a block of a closed issue's document
// that no settlement has indexed, resolved; and absent for any other block no ask indexes yet, a
// question nobody has opened, which the text routes showed with no state before they took the
// attributes off. AnsweredBy (the answerer's login as the node's person holds it), AnsweredAt (RFC
// 3339), Selected (empty where no option was chosen) and Answer (absent where the answer has no
// words) are present on an answered ask alone.
type TextAsk struct {
	BlockID            string    `json:"block_id"`
	State              string    `json:"state,omitempty" enum:"open,answered,resolved"`
	AnsweredBy         string    `json:"answered_by,omitempty"`
	AnsweredAt         string    `json:"answered_at,omitempty"`
	Selected           *[]string `json:"selected,omitempty"`
	Answer             *string   `json:"answer,omitempty"`
	CopiedFrom         string    `json:"copied_from,omitempty"`
	CopiedFromDocument string    `json:"copied_from_document,omitempty"`
}

// BlockAttributeValue is one attribute a typed block carries: the name its type declares it
// under, the value the block holds, as its opening line writes it with no escape and no quotes
// (pmdoc.TypedBlockAttributes), and the kind the block schema declares that attribute
// (pmdoc.BlockAttributeSchema.Kind). A reader follows a block[] attribute's value as the block
// references it holds, reads a minutes attribute's value as the whole number of minutes its JSON
// number holds (MarshalJSON), and reads every other kind as text, rather than taking a value for a
// pointer because it reads like one: a check's run may quote a dispatch:// URL.
type BlockAttributeValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Kind  string `json:"kind"`
	// Minutes is a minutes attribute's whole number of minutes as plain base-10 digits, the count
	// pmdoc read from the value (pmdoc.TypedBlockAttributes, pmdoc.VersionSource), which MarshalJSON
	// writes as the JSON number in Value's place. It is "" for every other kind, and for a value
	// UnmarshalJSON read, which holds the number as Value's text.
	Minutes string `json:"-"`
}

// blockAttributeWire is the JSON of a BlockAttributeValue, its value held raw: a JSON number for a
// minutes attribute and a JSON string for every other kind.
type blockAttributeWire struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
	Kind  string          `json:"kind"`
}

// MarshalJSON writes the count a minutes attribute's producer read (Minutes) as the JSON number of
// its value, so each route that lists a block's attributes gives the estimate as a number, and
// every other value as the JSON string Value holds, as the fields say.
func (v BlockAttributeValue) MarshalJSON() ([]byte, error) {
	if v.Minutes == "" {
		type fields BlockAttributeValue
		return json.Marshal(fields(v))
	}
	return json.Marshal(blockAttributeWire{Name: v.Name, Value: json.RawMessage(v.Minutes), Kind: v.Kind})
}

// UnmarshalJSON reads what MarshalJSON writes: a value that is a JSON number is held as the text
// of that number, so a Go reader of a route that lists a block's attributes holds a minutes value
// as the decimal text of the number the route served. An absent value or a null is held as "".
func (v *BlockAttributeValue) UnmarshalJSON(data []byte) error {
	var wire blockAttributeWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	var text string
	if len(wire.Value) > 0 {
		if err := json.Unmarshal(wire.Value, &text); err != nil {
			var number json.Number
			if json.Unmarshal(wire.Value, &number) != nil {
				return fmt.Errorf("attribute %q holds %s, which is neither a JSON string nor a JSON number", wire.Name, wire.Value)
			}
			text = number.String()
		}
	}
	*v = BlockAttributeValue{Name: wire.Name, Value: text, Kind: wire.Kind}
	return nil
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for this type, which jsonschema-go asks
// a type that describes itself for (its RawExposer): MarshalJSON, not the fields, decides the JSON
// type of the value. The bytes are built per call, since the emitter writes on the schema it takes.
func (BlockAttributeValue) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string"},
			"value": map[string]any{
				"type": []any{"string", "integer"},
				"description": "the value as the block's opening line writes it, unescaped and unquoted, " +
					"as a JSON string; a minutes attribute's value is the whole number of minutes it holds, " +
					"as a JSON number",
			},
			"kind": map[string]any{"type": "string"},
		},
		"required":             []any{"name", "value", "kind"},
		"additionalProperties": false,
	})
}

//carry:part documents_model.go

// Version is an immutable artifact version.
type Version struct {
	Number    int       `json:"number"`
	Named     bool      `json:"named"`
	Summary   *string   `json:"summary"`
	Authors   []Actor   `json:"authors"`
	CreatedAt time.Time `json:"created_at"`
	// Size is how many bytes the version stores: a file's or an image's bytes, or a document's
	// markdown, the rendering the version recorded.
	Size *int    `json:"size,omitempty"`
	MIME *string `json:"mime,omitempty"`
	// SHA256 is the sha256 (hex) of the bytes of a version stored as bytes: a file's or an
	// image's version, or a document's version that an upload of a file made, which the insert
	// of such a version writes (queueFileVersion) and artifact_versions.sha256 holds. A document
	// version, stored as its markdown, never carries it in an artifact's list of versions. `dispatch
	// doc-read --version` (packages/envoy-client/src/dispatch-commands/documents.ts,
	// docReadCommand) reads a document's version that carries it as bytes, as a file is read, so a
	// change that hashes a document's markdown into this field must change that reader too. The
	// JSON answer of one document version (serveArtifactVersion) sets it to the sha256 of
	// the markdown it answers.
	SHA256 *string `json:"sha256,omitempty"`
	// Token is a file's or an image's version token (FileVersionToken): what an upload replacing
	// that version names as its precondition's document token, and what `dispatch doc-read`
	// prints for it. Every read of a version row states it (StateFileTokens). A document's version
	// carries none here, since a document's token is its live tree's (GET
	// /api/v1/artifacts/{id}/text, GET /api/v2/artifacts/{id}?include=text).
	Token *string `json:"token,omitempty"`
}

//carry:part documents_model.go

// StateFileTokens sets each version's Token from its SHA256 where kind, the artifact's, is a
// file or an image, for versions read from their rows. A document's versions get none whatever
// their rows hold: a document's token is its live tree's, and a hash its row held would be no
// token an upload of it takes. A file's version stored with no hash gets none either, so an
// upload naming a token for it is refused.
func StateFileTokens(kind string, versions []Version) {
	if kind != "file" && kind != "image" {
		return
	}
	for index := range versions {
		if sha := versions[index].SHA256; sha != nil {
			token := FileVersionToken(*sha)
			versions[index].Token = &token
		}
	}
}

//carry:part documents_model.go

// Ask is a question with either a human answer or a recorded closure reason.
type Ask struct {
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	// BlockID is the typed block this indexed ask represents; nil is a row-only ask.
	BlockID *string `json:"block_id"`
	// BlockArtifactID identifies the document holding BlockID. It is internal to
	// Dispatch's answer write-back; row ownership remains issue or unlinked document.
	BlockArtifactID *string            `json:"-"`
	AnchorArtifact  *AskAnchorArtifact `json:"anchor_artifact,omitempty"`
	BlockArtifact   *AskBlockArtifact  `json:"block_artifact,omitempty"`
	Author          Actor              `json:"author"`
	// Kind is "question" for ordinary asks, whose asker chooses the options, and
	// "approval" for server-created document reviews.
	Kind     string      `json:"kind"`
	Question string      `json:"question"`
	Options  []AskOption `json:"options"`
	Multiple bool        `json:"multiple"`
	Urgency  string      `json:"urgency"`
	Anchor   *Anchor     `json:"anchor"`
	AnchorPosition
	State         string         `json:"state"`
	Answer        *AskAnswer     `json:"answer"`
	Resolution    *AskResolution `json:"resolution,omitempty"`
	OpenedEventID *int64         `json:"opened_event_id,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	// ReferencedByCount is batched with ask-list reads so a card can suppress an empty backlink
	// disclosure without issuing one graph request per ask. It is absent from /api/v1's ask write
	// answers and present in /api/v2's, whose write and no-op alike count the backlinks as the
	// caller (api.writtenAskV2's readBack).
	ReferencedByCount *int `json:"referenced_by_count,omitempty"`
	// Revision is the current revision of the ask's parts, the number a reference to one of them
	// pins (`dispatch://<key>/ask/<id>#b-<part>@v<N>`). Batched with the part ids of the options
	// and the answer (api.applyAskPartIDs), so it is absent from /api/v1's ask write answers,
	// present in /api/v2's (api.writtenAskV2's readBack), and zero while the ask's parts are not
	// indexed yet, where no revision can be pinned.
	Revision int     `json:"revision,omitempty"`
	EditedAt *string `json:"edited_at"`
	// Approval names the document an approval ask is about; nil for questions.
	Approval *AskApproval `json:"approval,omitempty"`
	// ApprovalArtifact is the document Approval.ArtifactID names, hydrated the same way
	// AnchorArtifact and BlockArtifact are: live, by its current slug and primary flag, not a
	// snapshot from when the request opened. nil for questions, and for an approval ask whose
	// document has since been deleted.
	ApprovalArtifact *AskAnchorArtifact `json:"approval_artifact,omitempty"`
	// AskedOf is the signed-in person explicitly chosen at creation or by a later hand-on.
	// When empty, the ask follows its issue's assignee or its project's default assignee.
	AskedOf *string `json:"asked_of"`
	// AskedOfBy is the person who last handed the ask on and AskedOfAt when they did; both are
	// empty until somebody first hands the ask on. A hand-on to the assignee of the ask's own
	// issue empties AskedOf and still writes both, so the ask card can say who gave it back.
	AskedOfBy *string    `json:"asked_of_by"`
	AskedOfAt *time.Time `json:"asked_of_at"`
	// WaitingOn is whose reply an open ask needs next: a moved approval request stays with its
	// agent while RequestedVersion is below Version, and a hand-back returns it to the human until
	// a reply newer than the one it answered decides it. Set on ask reads only (inbox rows, ask lists,
	// the ask detail), never on the ask.* event payloads; empty for answered and resolved asks.
	WaitingOn string `json:"waiting_on,omitempty"`
	// WaitingOnPerson is the person an ask waits on, in three steps: AskedOf when set,
	// then its issue's assignee, then its project's default assignee
	// (api.askedOfPersonExpression), which every project names, so every ask names a
	// person. Set on ask reads only (inbox rows, ask lists, the ask detail), never on the ask.*
	// event payloads.
	WaitingOnPerson string `json:"waiting_on_person,omitempty"`
	// Rewrite is the ask's rewrite where one runs, was written or failed (TextRewrite). Set on
	// ask reads only (api.loadAskReadDetails, api.loadAskEditsAndRewrite), never on the ask.* event
	// payloads.
	Rewrite *TextRewrite `json:"rewrite,omitempty"`
}

// AskAnchorArtifact is the document containing an ask's quoted anchor.
type AskAnchorArtifact struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	Primary bool   `json:"primary"`
}

// AskBlockArtifact is the document containing a typed ask block.
type AskBlockArtifact struct {
	ID      string `json:"id"`
	Slug    string `json:"slug"`
	Primary bool   `json:"primary"`
}

// AskApproval is what an approval ask names: Documents, one entry per document the request
// covers, each at the version it names. A request opened on a spec with its issue's Verification
// document names two; every other request names one. Each document's Version follows that
// document's latest settled version while the ask remains open, and its RequestedVersion is the
// version of it the agent most recently handed to a human, so a lower value means the agent is
// revising the moved request. Approved names the first document's newest approval as the request
// was opened, so a request to approve again says which approval it follows; a request on a
// document nobody has approved carries none. A version move re-encodes the whole approval, so it
// survives it unchanged.
//
// ArtifactID, Name, Version and RequestedVersion repeat Documents[0], the document the request
// was opened on: the stored JSON stays the one-document shape the release before this one reads,
// and asks.approval's check constraint, its indexes and every join that resolves an approval
// ask's document go on finding that first document. MarshalJSON writes them from Documents[0]
// on every encode, so no writer can store a lead that disagrees with the list; nothing else
// writes them.
type AskApproval struct {
	ArtifactID       string                `json:"artifact_id"`
	Name             string                `json:"name"`
	Version          int                   `json:"version"`
	RequestedVersion int                   `json:"requested_version"`
	Approved         *AskApprovalApproved  `json:"approved,omitempty"`
	Documents        []AskApprovalDocument `json:"documents"`
}

// AskApprovalDocument is one document an approval request names.
type AskApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

// MarshalJSON writes the approval with its four lead fields taken from Documents[0], whatever
// the struct in hand carries: every writer changes Documents alone, and the stored row's lead
// follows it. An approval naming no document is written as it stands, which
// asks_approval_kind_check refuses — a request names at least one document.
func (approval AskApproval) MarshalJSON() ([]byte, error) {
	type encoded AskApproval
	shape := encoded(approval)
	if len(approval.Documents) > 0 {
		lead := approval.Documents[0]
		shape.ArtifactID = lead.ArtifactID
		shape.Name = lead.Name
		shape.Version = lead.Version
		shape.RequestedVersion = lead.RequestedVersion
	}
	return json.Marshal(shape)
}

// Document is the entry naming artifactID, or nil when the request does not name that document.
func (approval *AskApproval) Document(artifactID string) *AskApprovalDocument {
	for index := range approval.Documents {
		if approval.Documents[index].ArtifactID == artifactID {
			return &approval.Documents[index]
		}
	}
	return nil
}

//carry:part documents_model.go

// AskEditPrevious is the mutable content of an ask before an edit.
type AskEditPrevious struct {
	Question string      `json:"question"`
	Options  []AskOption `json:"options"`
	Multiple bool        `json:"multiple"`
	Urgency  string      `json:"urgency"`
}

// NewAskEditPrevious is the mutable content ask asks as it stands: what an edit records as the
// ask's previous content, and what a copied ask block is compared with.
func NewAskEditPrevious(ask Ask) AskEditPrevious {
	return AskEditPrevious{Question: ask.Question, Options: ask.Options, Multiple: ask.Multiple, Urgency: ask.Urgency}
}

// AskEdit is one recorded rewording of an ask, read back from its ask.edited
// events: the question as it stood before the edit, who edited it, and when.
type AskEdit struct {
	Previous AskEditPrevious `json:"previous"`
	EditedBy Actor           `json:"edited_by"`
	At       string          `json:"at"`
}

// AskFollower is a session that receives an ask's answer, edits, resolution, and
// replies on its own topic: the asker, every session that replied, and any session
// a human added. A session may leave; a human may add or remove any session.
type AskFollower struct {
	SessionID string    `json:"session_id"`
	Since     time.Time `json:"since"`
}

// AskFollowerEventPayload is the payload of ask.follower_added and
// ask.follower_removed: which session joined or left which ask, and who did it, and the ask's
// question map document (AskEventPayload.ScopeArtifactID).
type AskFollowerEventPayload struct {
	AskID     string `json:"ask_id"`
	SessionID string `json:"session_id"`
	By        Actor  `json:"by"`
	// ScopeArtifactID is the ask's scope at the write, as AskEventPayload.ScopeArtifactID.
	ScopeArtifactID string `json:"scope_artifact_id,omitempty"`
}

//carry:part posts_model.go

// AskLastReply is the newest comment in an ask's thread, carried on inbox rows and on the issue
// detail's open asks so a human can see who spoke last. Its Turn decides an ordinary ask's
// WaitingOn; a moved approval request and one handed back after this reply override it.
type AskLastReply struct {
	Author    Actor  `json:"author"`
	CreatedAt string `json:"created_at"`
}

// AskEventPayload is the wire payload of every `ask.*` event that carries the ask row: the ask
// itself, flat, plus what the write moved in the reference graph. NewAskEventPayload is the only
// way to build one, and it takes the changes, so a producer whose question text can cite
// something cannot append an event that stays silent about it. Restored marks the `ask.opened` or
// `ask.answered` settlement appends when a person's edit restores an ask block it retracted:
// the ask returns to the state it had, and the event records no new answer (an `ask.answered`
// restore carries the answer given before the retraction, credited to the editor who restored it).
type AskEventPayload struct {
	Ask
	ReferenceChangesPayload
	Restored bool `json:"restored,omitempty"`
	// Quiet marks an `ask.resolved` that records a change of an already closed ask's resolution
	// that no one is told of: on a closed issue, an earlier build's delete of a document rewrote
	// each ask the close withdrew to document_deleted, and its restore rewrote each such ask back
	// to withdrawn; no route of this build writes one. The ask was closed before the event and
	// stays closed after it; the event is appended so that the read at a past time (asof's ask
	// shadow) reads the resolution the live read does. Such an event wakes no route, claimant or
	// author (events.Quiet, events.Broker.Notify), reaches no follower (the outbox's follower
	// routes), and the Legion daemon reads no close from it, while the event log and the event
	// feed carry it as they carry every event. No other event sets it.
	Quiet bool `json:"quiet,omitempty"`
	// ThreadLogins is carried by ask.opened, ask.answered and ask.resolved: every login with a
	// Replies row (user_threads) on the ask's thread once the write is in, read in its own
	// transaction (events.ThreadLogins), so a viewer knows whether their Inbox can have moved;
	// [] when nobody has a row. ask.asked_of carries the two people the hand-on moved the ask
	// between instead (api/ask_asked_of.go, movedLogins). Absent on every other ask event.
	ThreadLogins []string `json:"thread_logins,omitzero"`
	// ScopeArtifactID is the document whose question map the event changes: the ask's scope at
	// the write, as the index reads it for no reader (refs.AskScopeColumn, refs.AskScopeOf) - the
	// document its block is on, else the one its anchor names, else the one that owns it, else its
	// issue's spec. It is one id, the ask's own document, not every map that holds a copy of the
	// ask. Absent for an ask on no document (an issue's ask whose issue holds no spec, which only
	// raw SQL makes) and on every event written before the field. It is never on Ask itself,
	// which is /api/v1's ask answer, whose bytes do not change.
	ScopeArtifactID string `json:"scope_artifact_id,omitempty"`
}

// NewReferenceChangesPayload states what a write moved on a typed event payload.
func NewReferenceChangesPayload(changes ReferenceChanges) ReferenceChangesPayload {
	return ReferenceChangesPayload{
		ReferencesChanged:               changes.Targets,
		ReferencesChangedTruncated:      changes.Truncated(),
		ReferencesChangedTruncatedKinds: changes.TruncatedKinds,
	}
}

// NewAskEventPayload builds the payload of an `ask.*` event. A transition that writes no text
// (answered, resolved, an anchor refresh) passes an empty ReferenceChanges. scopeArtifactID is the
// ask's scope at the write (AskEventPayload.ScopeArtifactID), "" for an ask on no document.
func NewAskEventPayload(ask Ask, changes ReferenceChanges, scopeArtifactID string) AskEventPayload {
	return AskEventPayload{
		Ask:                     ask,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
		ScopeArtifactID:         scopeArtifactID,
	}
}

// AskAnsweredEventPayload is an ask.answered payload. PreviousAnswer is set only when a human
// replaces their earlier answer; the asker and every follower receive it through the same event
// path as the first answer.
//
// NamedTargets is the route of each agent (`session:<id>`) and each role (`role:<token>`) the
// answer's text names, each once and in the order the text names them, read by the rules of a
// comment's body (api.answerPartiesOf): a reference inside code names nobody, a person is not
// told, and a reference no route reads names nobody. The outbox sends the event to each of them
// as it sends it to a follower (outbox.addAnswerParties), and every copy carries the list, the
// outbox's stand-in for an event the bus refused among them (it keeps this list whole, whatever
// its size: outbox's standInWholeFields). Only a person's answer records them
// (api.recordAnswer, behind POST /api/v1/asks/{id}/answer and PUT /api/v2/asks/{id}/state), and
// not one an approve-only token makes, so the review route's answer of an approval request, a
// settlement's restored answer and a carried approval tell no party their text names. Absent when
// the answer names nobody.
type AskAnsweredEventPayload struct {
	AskEventPayload
	PreviousAnswer *AskAnswer `json:"previous_answer,omitempty"`
	NamedTargets   []string   `json:"named_targets,omitempty"`
}

// IssueEventPayload is the wire payload of every `issue.*` event: the issue's own fields, flat,
// plus what the write moved in the reference graph. A new issue's spec text is indexed in the
// creating transaction, so `issue.created` names the nodes that body cited.
//
// issue.created, issue.updated and issue.closed also say what the write changed, read in its own
// transaction: Changed names each field whose value the write moved, as api's issueChangedFields
// names them (for issue.created every field the new issue holds a value in), Ancestors the
// issue's parent chain, parent first up to the root ([] for a root), and ThreadLogins, only when
// the status or the assignee moved, whose Inbox rows the write can move (api/issue_patch.go): for
// a close or a reopen every login with a Replies row on one of the issue's open asks, read by the
// event's own insert, after the ask writes the transaction queued before it
// (events.IssueLoginsOf), for an assignee move the assignee the issue was taken from and the
// one it was given to, for the two together the sorted union of both, and for any other status
// move []. Each is absent from an event written before them.
//
// An issue.updated whose Changed names only resolved_priority, priority_from or both is the quiet
// event of J3 (dispatch://INFRA-5793): a write of an issue's own priority or of its parent that
// moves what the issue passes down appends one on each issue under it that takes its priority
// from it (api's queueInheritedPriorityEvents). events.Quiet answers true for it, and no other
// issue.updated names only those two fields.
//
// Forced is on an `issue.created` alone, and only when the create went in with `force` and the
// near-copy refusal would have stopped it: Past names the issues that refusal named, and is the
// empty list when the check did not answer. A forced create the refusal would not have stopped
// carries no Forced at all, so the three states are told apart (dispatch://INFRA-1160/spec#b-r3).
type IssueEventPayload struct {
	Issue
	ReferenceChangesPayload
	Changed      []string      `json:"changed,omitzero"`
	Ancestors    []string      `json:"ancestors,omitzero"`
	ThreadLogins []string      `json:"thread_logins,omitzero"`
	Forced       *ForcedCreate `json:"forced,omitempty"`
	// P0Role is present only on the main event of a write that needed the controller's authority.
	P0Role string `json:"p0_role,omitempty"`
	// StatusRights marks a protected status move Dispatch authorized: a Legion child's, or a Legion root's move to backlog.
	StatusRights bool `json:"status_rights,omitempty"`
	// StatusRole marks a transition by the project's proven status controller, not its P0 holder.
	StatusRole string `json:"status_role,omitempty"`
	// WriteID is present only on the issue event of a marked status write (POST
	// /api/v2/issues/{key}/status-writes): the UUID its caller sent, which names the one write
	// that made the event. No other event of that write carries it, and no event of any other
	// write does.
	WriteID string `json:"write_id,omitempty"`
	// AcceptancePreviousStatus is set only on the close a project's proven Legion daemon makes
	// with the acceptance guard. Its own fenced undo can restore that status, and no other.
	AcceptancePreviousStatus string `json:"acceptance_previous_status,omitempty"`
	// ClosedByPerson is set only on a close whose writer's credential holds the person scope and is
	// no person's pod's token, whose agent acts for its person and is not that person (PersonPod). A
	// bearer records its actor as a session even when a person writes with it, so the actor's kind
	// alone cannot tell the proven daemon's acceptance undo that a person closed this issue.
	ClosedByPerson bool `json:"closed_by_person,omitempty"`
	// Cause is present only on an issue.updated that another issue's write appended on this one: a
	// board move between equal neighbours rewrites the rank of each issue of their run, in any
	// project, and appends one issue.updated on each, whose Changed is ["rank"], whose actor is the
	// move's writer and whose Cause is {kind: "rank", issue: the moved issue}. The rewrite keeps the
	// issue's place, so such an event asks nobody anything (events.Quiet).
	Cause *IssueEventCause `json:"cause,omitempty"`
}

// IssueEventCauseRank is the kind of the cause of an issue.updated that a board move between
// equal neighbours appended on an issue of their run.
const IssueEventCauseRank = "rank"

//carry:part issues_model.go

// NormalizeIssueDependencies derives both response spellings from the stored blocked_by list.
// An issue with no stored dependencies answers two empty arrays, never null.
func NormalizeIssueDependencies(blockedBy, needs *[]string) {
	if *blockedBy == nil {
		*blockedBy = []string{}
	}
	*needs = *blockedBy
}

//carry:part issues_model.go

// WithOwnerLastSeq is the payload carrying seq as the issue's last_seq. An issue event's payload
// holds the issue row as the event leaves it, and the event's own sequence is what that row's
// last_seq becomes when it is appended, so the append derives both from one expression
// (events.Broker.QueueAppend) and no writer counts the events queued before its own.
func (p IssueEventPayload) WithOwnerLastSeq(seq int) any {
	p.LastSeq = seq
	return p
}

// WithRankRevision records the rank revision from the issue row at event insertion, as the
// issue's own rank_revision (Issue.RankRevision): the payload names it once.
func (p IssueEventPayload) WithRankRevision(revision *int64) any {
	p.Issue.RankRevision = revision
	return p
}

// WithOwnerClosedAt is the payload carrying closedAt as the issue's closed_at. A close stamps the
// row's closed_at again after it read the row back (api/issue_patch.go), so the append of its
// issue.closed takes closed_at from the row, as it takes last_seq (events.Broker.QueueAppend), and
// the payload records the stamp that the row keeps.
func (p IssueEventPayload) WithOwnerClosedAt(closedAt *time.Time) any {
	p.ClosedAt = closedAt
	return p
}

// AskEditEventPayload is the full edited ask plus its prior mutable content, the actor who made
// the edit, and what the new question text moved in the reference graph.
type AskEditEventPayload struct {
	Ask
	ReferenceChangesPayload
	Previous AskEditPrevious `json:"previous"`
	EditedBy Actor           `json:"edited_by"`
	// Quiet marks either of two version moves of an approval request: a move of a request
	// that an earlier version already moved since it was opened or last handed back
	// (requested_version below the version it named), which changes only the version the request
	// names, and a settlement's move that keeps the request waiting on the human because the new
	// version, which a settlement wrote, holds the text of the version the request names - byte
	// for byte, or, for a version another renderer version stored or none stamped, as this build
	// renders it - or differs from it only in the server-owned attributes of its ask blocks, each
	// block agreeing with its ask, as the version a person's answer, resolve or decline writes when
	// it is that version's whole change (docs.MoveApprovalAsk), which changes no text the person
	// was asked about; a version a route writes moves the request to its agent whatever text it
	// holds. Like a human's unnamed artifact.version, such a move wakes nobody
	// (events.Broker.Notify) and reaches no follower (the outbox's follower routes), while the
	// event log and the event feed carry it as they carry every event. The first move after an
	// opening or a hand-back is not quiet, even when a thread reply left the request waiting on its
	// agent, unless it keeps the request waiting on the human. Every rewrite's edit (Rewrite set)
	// is quiet too, so a rewrite starts no turn of any agent.
	Quiet bool `json:"quiet,omitempty"`
	// Rewrite is set on the ask.edited of a rewrite: whose rewrite it
	// is, who asked for it and why, and whether it read the asking session's answer. Previous
	// holds the original wording. Its actor and EditedBy are Dispatch itself.
	// The key `rewrite` shadows the read-only Ask.Rewrite, which no payload carries.
	Rewrite *AskRewriteEdit `json:"rewrite,omitempty"`
	// ScopeArtifactID is the ask's scope at the write, as AskEventPayload.ScopeArtifactID.
	ScopeArtifactID string `json:"scope_artifact_id,omitempty"`
}

//carry:part asks_model.go

// TextWording is a text's wording in its kind's fields: an issue's title and spec (Body), an
// ask's question (Body), options and choice, and any other kind's body.
type TextWording struct {
	Title    string      `json:"title,omitempty"`
	Body     string      `json:"body"`
	Options  []AskOption `json:"options,omitempty"`
	Multiple bool        `json:"multiple,omitempty"`
}

//carry:part asks_model.go

// BlockInvalidEventPayload records a block that browser editing left breaking a rule: an ask block
// settlement cannot read, which it marks `invalid`, or, with BlockType "check", a check block whose
// ci_check breaks one of the four rules, which it deletes. Reason is the ask's reason or the rule.
// BlockType is absent for an ask.
type BlockInvalidEventPayload struct {
	BlockID     string `json:"block_id"`
	Version     int    `json:"version"`
	Reason      string `json:"reason"`
	DisturbedBy Actor  `json:"disturbed_by"`
	BlockType   string `json:"block_type,omitempty"`
}

// AskOption is an answer choice. ID is the id of the block this option is stored as - the part
// `dispatch://<key>/ask/<ask id>#b-<id>` names (refs.PlanAskParts) - which every read that shows
// an ask's options carries (api.applyAskPartIDs) and no write accepts: a caller that sends an
// option back as it read it has its id emptied (api.validateAskOptions). Absent on a write's own
// response and while the ask's parts are not indexed yet.
type AskOption struct {
	ID          string `json:"id,omitempty"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskAnswer is a human response to an ask. ID is the id of the block the ask's current answer is
// stored as, read as an option's is and never written by a caller; a superseded answer, which no
// part of the ask holds, carries none. Act names the agent that made this answer for the person
// User names, and is absent when the person answered themselves at a browser; the answer is the
// person's either way, which every reader that matches User against the answering actor relies
// on. The asks row's answer is jsonb, so an answer stored before this field existed simply
// carries no act.
type AskAnswer struct {
	ID       string    `json:"id,omitempty"`
	User     string    `json:"user"`
	Selected []string  `json:"selected"`
	Text     *string   `json:"text"`
	At       time.Time `json:"at"`
	Act      *ActorAct `json:"act,omitempty"`
}

// UnmarshalJSON decodes an answer and reads a null or absent selected as an empty list: an answer
// that chose no option sends `"selected":[]`, never null, though rows and ask.answered events
// written before answers stored an empty list hold null there.
func (a *AskAnswer) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	type plain AskAnswer
	var value plain
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value.Selected == nil {
		value.Selected = []string{}
	}
	*a = AskAnswer(value)
	return nil
}

// Line is the answer as one line of text, the one rendering of an answer Dispatch's server
// shows: the labels it selected, ", " between them, then " - " and the text it was given, with
// either half alone where the other is empty, and nothing where both are. An ask's answer part
// (refs.AskParts), whose text and identity hash its index stores, the summary of an ask.answered
// event (outbox's askAnswerText) and the Inbox's reply row of an answer (api's answerReplyRows)
// are each this line. The TypeScript client renders its own copy (askAnswerText in
// packages/envoy-client/src/ask-answer.ts); the shared cases of
// testdata/cases/ask-answer-lines.json hold both to the same line.
func (a AskAnswer) Line() string {
	selected := strings.Join(a.Selected, ", ")
	written := ""
	if a.Text != nil {
		written = *a.Text
	}
	switch {
	case written == "":
		return selected
	case selected == "":
		return written
	default:
		return selected + " - " + written
	}
}

//carry:part agents_model.go

// OpenAskIssue is the issue shape an ask-owned list row needs.
type OpenAskIssue struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// OpenAskDocument is the project document shape an ask-owned list row needs.
type OpenAskDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

//carry:part asks_model.go

//carry:part posts_model.go

//carry:part agents_model.go

//carry:part posts_model.go

//carry:part agents_model.go

//carry:part posts_model.go

//carry:part agents_model.go

// SessionAnswer is one thing a person wrote to a session, delivered or stopped as a command, on
// GET /api/v1/agents/{session_id}/answers and GET /api/v2/agents/{session_id}/answers alike: an
// ask's current answer, a comment at its current body, a message, or a person's decline of an ask,
// each (Kind, ID) once. Author is always a user. Text is the person's own words in full ("" for an
// answer that chose options only, and for a decline the person wrote no note with). DispatchWords
// is set only on a decline of an ask the session wrote or follows: the words Dispatch wrote for the
// asking agent (DeclineDispatchWords), kept apart from the person's note so no reader has to cut
// one out of the other. Selected and Replaced are an answer's, each omitted when empty or false;
// EditedAt is an edited comment's or message's, and DeletedAt with DeletedBy mark a post its author
// deleted, whose Text is then empty; Ask is set on an answer, on a decline and on a reply in an
// ask's thread. Owner and Ref are nil for a direct message, which is on no issue and has no
// dispatch:// address; Href is then /agents/<session>/live.
type SessionAnswer struct {
	Kind     string     `json:"kind"`
	Relation string     `json:"relation"`
	ID       string     `json:"id"`
	At       time.Time  `json:"at"`
	EditedAt *time.Time `json:"edited_at,omitempty"`
	// DeletedAt and DeletedBy are the mark of a deleted comment or message: Text is then empty,
	// and a reader meets the post as deleted rather than as an empty line.
	DeletedAt     *time.Time        `json:"deleted_at,omitempty"`
	DeletedBy     *Actor            `json:"deleted_by,omitempty"`
	Author        Actor             `json:"author"`
	Text          string            `json:"text"`
	DispatchWords string            `json:"dispatch_words,omitempty"`
	Selected      []string          `json:"selected,omitempty"`
	Replaced      bool              `json:"replaced,omitempty"`
	Ask           *SessionAnswerAsk `json:"ask,omitempty"`
	Owner         *OpenAskOwner     `json:"owner"`
	Ref           *string           `json:"ref"`
	Href          string            `json:"href"`
	// CommandOutcome marks a person's direct / or ! Send or Aside as command history.
	CommandOutcome SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent,not_known"`
	// Targeted marks a message the session's own delivery reached: a message that has a target
	// (its row's target is set), whatever that target names. The outbox gives such a message no
	// route, claim or author copy (outbox.eventDestinations), so it reaches a session only through
	// a delivery attempt to it: a person's direct message, a message on an issue sent to the
	// session or to a role the session holds (role:<name>), a person's reply that continues such a
	// thread, which takes its root's target, and a broadcast copy, whose target is its recipient.
	// A host can so keep it out of what it shows the model until it has taken that delivery. It is
	// omitted on every other item: a message with no target, which reached the session only
	// through its issue's route, its claim or its author route, and every answer, comment and
	// decline.
	Targeted bool `json:"targeted,omitempty" description:"True on a message the session's own delivery reached, whatever its target names: a direct message, a message on an issue sent to the session or to a role it holds, a reply continuing such a thread, or a broadcast copy, each delivered to the session by an attempt of its own. Omitted on every other item, a message that reached the session only through its issue's route, its claim or its author route among them."`
}

//carry:part agents_model.go

// AskResolution records why a question no longer needs a human answer. Reason holds the
// person's own note alone and DispatchWords the words Dispatch writes beside it, so no reader
// has to cut one out of the other.
type AskResolution struct {
	Kind          string    `json:"kind"`
	Reason        string    `json:"reason"`
	DispatchWords string    `json:"dispatch_words,omitempty"`
	Actor         Actor     `json:"actor"`
	At            time.Time `json:"at"`
}

// AskResolutionDeclined is the AskResolution kind a person's decline of an ask records, and the
// one kind that carries DeclineDispatchWords, which docs.WriteAskResolution writes under it. It
// is a constant of this package because the four places that write or read it sit in three
// packages - the write of every resolution (docs), the decline route and the reminder of an
// issue's declined asks (api), and the list of what people wrote to a session
// (sessionanswers) - and api imports the other two, so neither can import api.
const AskResolutionDeclined = "declined"

//carry:part asks_model.go

// Comment is a collaboration comment, optionally with an edit suggestion. A comment
// replies to at most one of another comment (ReplyTo) or an ask (AskID). Comment
// threads store their root ID in ReplyTo, and ask threads store their ask ID in
// AskID, so both thread forms remain flat.
// Mention is one canonical session or role target resolved when its comment is created.
type Mention struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
}

// CommentMentionIdempotencyKey is the idempotency key every send of a comment's mention of target
// goes under, <comment>:<target>:<mention mode>. mentionMode is the mode the comment recorded on
// that mention (comment_mentions.delivery), never the mode of the attempt being sent: the
// mention's first attempt is opened in it (writeComment in internal/dispatch/api), so this is
// one key per mention, the same for its automatic send, for the delivery sweep's resend and for a
// dashboard Retry in any mode. Whichever copy reaches the recipient second therefore repeats the
// key of the one that landed and is recognised as the repeat it is (DELIVERY_DUPLICATE_WINDOW_MS
// in packages/contracts). An attempt a Retry overtook is sent after that Retry whenever the Retry
// failed (MentionAttemptStandsSQL), and a Retry recorded failed may still have reached the session
// - a receipt timeout says so itself - so one key per mention is what makes that send safe: the
// session keeps one copy whichever of the two arrives first. The consequence is that a Retry in
// any mode of a mention whose earlier attempt reached the session is recorded duplicate and
// delivers nothing. The API sends the mention under it, and the outbox keys the copy it publishes
// to a session whose mention failed by the same send's dedupe key (contracts.AgentSendDedupeKey).
func CommentMentionIdempotencyKey(commentID, target, mentionMode string) string {
	return commentID + ":" + target + ":" + mentionMode
}

// MessageIdempotencyKey is the idempotency key every send of a targeted message's attempt goes
// under, <message>:<mode>. It is scoped to the message and the mode and stable across every
// attempt of that pair, so a retry of a send that already landed repeats the key of the one that
// landed and is recognised as the repeat it is (DELIVERY_DUPLICATE_WINDOW_MS in
// packages/contracts); the listener scopes it further by recipient, which is what lets a role's
// new holder still be reached. A direct message's writer, a broadcast copy's, a Retry's and the
// outbox's adoption of an attempt an older build left all spell it through this one function, as
// D2 asks of them (dispatch://INFRA-7343, plan v9).
func MessageIdempotencyKey(messageID, mode string) string {
	return messageID + ":" + mode
}

// DeliveryClaimLapse is the lease on a pending delivery attempt (a comment_deliveries or
// message_deliveries row): a sender's claim older than this was left by a sender that never came
// back, since a send is bounded by the listener client's own window and the short transaction that
// records its outcome. The API's writers and claim transactions, its relay, and the outbox's
// mention rule read it through the delivery predicates below, so they agree on it: each predicate
// reads it as DeliveryClaimLapseInterval. Go-side reads of the lease - the outbox's renewal of the
// claims of pending intents (intentClaimRenewEvery, a sixth of it) and its unnamedForwardBound -
// read this constant itself.
const DeliveryClaimLapse = time.Minute

//carry:part posts_model.go

// The four states a delivery attempt row and its receipt carry (migration 20261114081434),
// which CommentDelivery.State and MessageDelivery.State document. `pending` is the row a claim
// transaction commits before its send; `sent` and `queued` are both "the listener took it", and
// `failed` is everything else. They differ in one thing: a sent message is with a running
// session now, and a queued one waits in that session's own consumer until it runs again,
// within the 72 hours the stream keeps it. Every reader that asks whether the listener took a
// message counts the two alike - the outbox publishes no second copy of a comment
// (outbox.mentionDeliveryQuery), a later attempt that took the comment supersedes an earlier one
// (MentionAttemptDeliveredLaterSQL), the delivery sweep resumes neither and settles neither
// failed, the session's answers list holds both (sessionanswers.query), and the session may
// accept either as its own turn (api.acceptDelivery).
const (
	DeliveryStatePending = "pending"
	DeliveryStateSent    = "sent"
	DeliveryStateQueued  = "queued"
	DeliveryStateFailed  = "failed"
)

// DeliveryStates are the states a comment or message delivery attempt may hold.
var DeliveryStates = []string{DeliveryStatePending, DeliveryStateSent, DeliveryStateQueued, DeliveryStateFailed}

// DeliveryTakenStatesSQL is the two states that mean the listener took the message, as the SQL
// list an `in` test over a comment_deliveries or message_deliveries state column takes, so every
// query that asks it reads one definition rather than each spelling the pair.
const DeliveryTakenStatesSQL = "('" + DeliveryStateSent + "', '" + DeliveryStateQueued + "')"

// DeliveryTaken reports whether state is one of the two that mean the listener took the message,
// the Go reading of DeliveryTakenStatesSQL.
func DeliveryTaken(state string) bool {
	return state == DeliveryStateSent || state == DeliveryStateQueued
}

// PersonWordsEventTypesSQL is the five event types that carry a person's words to a session, as
// the SQL list an `in` test over an event's type takes: an answer (ask.answered), a comment
// (comment.created), a new message (message.created), a reply to a message (message.answered),
// and an ask's resolution (ask.resolved). Each query that asks it reads this one definition: the
// agents' answers read (sessionanswers.query, its reached_by_destination), which lists only the
// declines among the resolutions (declinedResolution), and the rule for the window it is measured
// over and its sessions (answerswindow.DeliveredPersonEvent and answerswindow.SessionsQuery),
// whose predicates test the type alone and so hold for every ask.resolved. The predicates of the
// partial indexes that read is served by hold the same list in the same order, written out in
// their migrations, which Go cannot reach (events_person_words_with_declines, 20261111002444, and
// events_person_words_destinations, 20261125131000): a change of this list is a new index too.
const PersonWordsEventTypesSQL = "('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')"

//carry:part platform_model.go

// MentionSweepWindowInterval is MentionSweepWindow as a Postgres interval literal in whole
// seconds.
var MentionSweepWindowInterval = fmt.Sprintf("interval '%d seconds'", int64(MentionSweepWindow/time.Second))

//carry:part posts_model.go

// MentionAttemptIsTheMentionsSQL is true of a pending attempt the delivery sweep owes, or will owe
// once its first minute passes: one no later attempt stands in the place of
// (MentionAttemptStandsSQL), created within MentionSweepWindow. Its send is the mention's, live or
// resumed, so the outbox holds the mentioned session's copy back from the comment's own event and
// keeps it as a comment_fallback_copies row instead.
func MentionAttemptIsTheMentionsSQL(row string) string {
	return `(` + MentionAttemptStandsSQL(row) + ` and ` + row + `.created_at > now() - ` + MentionSweepWindowInterval + `)`
}

// DeliveryClaimFreeRowSQL is DeliveryClaimFreeSQL over the row named row, for a predicate that
// reads the attempts of the same target beside it and so must qualify its columns.
func DeliveryClaimFreeRowSQL(row string) string {
	return `(` + row + `.claimed_at is null or ` + row + `.claimed_at < now() - ` + DeliveryClaimLapseInterval + `)`
}

// OwedMessageAttemptSQL is true of an owed attempt of a targeted message, read as the row named
// row, with windowSeconds the statement's parameter holding contracts.DeliveryDuplicateWindow in
// seconds: its message's latest attempt, pending, held by no sender, opened more than
// DeliveryClaimLapse ago and less than that duplicate window ago. The delivery sweep's reads, the
// outbox's adoption of an attempt a build before the delivery intents left, and the test that
// reads what an older build's sweep would take all spell it here, so none of them can come to a
// different answer about which attempt is owed (dispatch://INFRA-7343).
func OwedMessageAttemptSQL(row, windowSeconds string) string {
	return `(` + row + `.state = 'pending' and ` + DeliveryClaimFreeRowSQL(row) + `
			  and ` + row + `.created_at < now() - ` + DeliveryClaimLapseInterval + `
			  and ` + row + `.created_at > now() - make_interval(secs => ` + windowSeconds + `)
			  and ` + row + `.attempt = (select max(attempt) from message_deliveries l where l.message_id = ` + row + `.message_id))`
}

//carry:part posts_model.go

//carry:part platform_model.go

//carry:part posts_model.go

// MentionCopyHolder is the earlier event a copy of a mention waits behind (MentionCopyRuleSQL):
// its id, and why its last publish attempt failed, nil while none has.
type MentionCopyHolder struct {
	EventID      int64
	PublishError *string
}

// MentionCopyHeldWarnAfter is how long a copy of a mention waits behind an earlier event before
// the road that holds it logs one WARN naming the owner, that event and its last publish error.
// It is a claim lease (DeliveryClaimLapse), the longest the outbox waits on a live mention before
// it holds that mention's copy as a fallback row: a copy normally waits the milliseconds the
// outbox takes to publish an event, and one waiting a lease waits on an earlier event whose
// publish has failed, by then about six times on the outbox's back-off (retry.Delay).
const MentionCopyHeldWarnAfter = DeliveryClaimLapse

//carry:part posts_model.go

//carry:part platform_model.go

// CommentDelivery records one attempt to deliver a mention to its resolved session.
type CommentDelivery struct {
	CommentID  string  `json:"comment_id"`
	Target     string  `json:"target"`
	Attempt    int     `json:"attempt"`
	Delivery   string  `json:"delivery"`
	SessionID  *string `json:"session_id"`
	EnvelopeID *string `json:"envelope_id"`
	// Duplicate reports that the stream already held this message when the attempt was sent: an
	// earlier attempt landed, so this one is a repeat the recipient is not handed again
	// (DELIVERY_DUPLICATE_WINDOW_MS in packages/contracts). EnvelopeID is then nil.
	Duplicate bool `json:"duplicate"`
	// State is "pending" before the send, then "sent" for a mention the listener handed to a
	// running session or to a stopped Legion agent's daemon, "queued" for one it stored for a
	// session it knows that is not running and hands over when that session runs again, or kept
	// for a role's first holder - a role no live session holds whose project answers, with no
	// stopped agent the listener hands it to (api/comment_delivery.go publishForRole) - or
	// "failed". A queued attempt kept for a role names no session; its reply is taken from the
	// session the listener names as the role's holder when the reply comes, which the reply pins
	// as SessionID (keptRoleReplier). A reader that asks whether the listener took the message
	// counts "sent" and "queued" alike (api/envoy_resolve.go, deliveryOutcome).
	State        string    `json:"state"`
	Error        *string   `json:"error"`
	ResolveError *string   `json:"resolve_error"`
	ReplyID      *string   `json:"reply_id"`
	CreatedAt    time.Time `json:"created_at"`
}

// CommentDeliveryEventPayload is the durable outcome of one mention delivery attempt.
type CommentDeliveryEventPayload struct {
	CommentID string `json:"comment_id"`
	// AskID is the ask whose thread holds the comment, so a consumer keyed on the ask
	// (the Inbox row, the ask card) sees a receipt that changes the thread it renders.
	// Nil when the comment belongs to no ask.
	AskID     *string `json:"ask_id"`
	Target    string  `json:"target"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	// State is how the attempt settled, which the dashboard renders verbatim: "sent", "queued"
	// or "failed" (CommentDelivery.State). A receipt carries no "pending": the sender that
	// appends it settles the row in the statement that appends it (contracts'
	// SettledDeliveryState, and deliveryOutcome, which never answers pending).
	State string `json:"state"`
	// Duplicate reports that the stream already held this message: an earlier attempt landed, so
	// this one is a repeat the mentioned session is not handed again.
	Duplicate bool    `json:"duplicate,omitempty"`
	Error     string  `json:"error,omitempty"`
	ReplyID   *string `json:"reply_id"`
}

type Comment struct {
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	Author     Actor   `json:"author"`
	Body       string  `json:"body"`
	Anchor     *Anchor `json:"anchor"`
	AnchorPosition
	ReplyTo *string `json:"reply_to"`
	// Answers is the comment this reply answers, the one its request named, where ReplyTo is the
	// head of the thread the write climbed to (comments.answers, api.threadHeadOf). The two are
	// the same on a reply to a thread's root; a reply that names an ask alone carries neither,
	// as no comment that is not a reply does. A conversation nests a reply under it.
	Answers *string `json:"answers"`
	AskID   *string `json:"ask_id"`
	// Turn is set on a reply to an open ask (AskID non-nil) and names whose turn the reply hands
	// over: "human" when the human needs to act, "agent" when the comment is a progress note and
	// the asking agent still owes the next move. A human's reply always hands the turn to the
	// agent. The ask's WaitingOn follows its newest reply's Turn except where an approval request
	// overrides it (moved, or handed back after this reply). Nil on replies under a closed ask
	// (nothing is waiting) and on every other comment.
	Turn       *string `json:"turn"`
	Resolved   bool    `json:"resolved"`
	ResolvedBy *Actor  `json:"resolved_by"`
	ResolvedAt *string `json:"resolved_at"`
	EditedAt   *string `json:"edited_at"`
	// DeletedAt and DeletedBy mark a comment its author deleted: the body is cleared, the body
	// it held is kept in post_body_history, and every read of the comment gives the mark and no
	// body. Nil on every comment that stands.
	DeletedAt  *time.Time        `json:"deleted_at"`
	DeletedBy  *Actor            `json:"deleted_by"`
	Suggestion *Suggestion       `json:"suggestion"`
	CreatedAt  time.Time         `json:"created_at"`
	Mentions   []Mention         `json:"mentions"`
	Deliveries []CommentDelivery `json:"deliveries"`
	// ReplyBlock is the block of the comment this reply answers, when it names one
	// (reply_to_block); null on every other comment.
	ReplyBlock *ReplyBlock `json:"reply_block"`
	// RepliesToBlock is the node id comments.replies_to_block stores, null for a comment that
	// names no block; ReplyBlock is read from it, and only for a comment that names one.
	RepliesToBlock *string `json:"-"`
}

// ReplyBlock is the block a reply answers: its node id ('<item kind>/<item id>#<block id>') and
// reference (none for a block of a direct message, which has no address), its id, its stored
// excerpt (its text as refs.BlockExcerpt cuts it, the last text it held once removed), and
// whether its item's current revision no longer holds it.
//
// EditedAt, DeletedAt and DeletedBy are the marks of the quoted post, read from its own row, so a
// read that prints the reply without its parent (GET /api/v1/comments/{id} or GET
// /api/v1/issues/{key}/messages/{id} of the reply, and GET /api/v2/comments/{id} or GET
// /api/v2/messages/{id}) still says the post was edited or deleted.
// EditedAt is the time its author last edited it, absent on a post nobody edited, as the delete
// mark is absent while the post stands: contracts' ReplyBlockSchema is held to this shape's
// document (dispatch-api-owned.ts) and must read a frame written before a mark as it did
// (dispatch-inbound-parity.test.ts), which together leave a mark optional, never null. DeletedAt
// and DeletedBy mark a comment or a message its author deleted: the delete clears every excerpt
// its blocks stored (refs.TombstoneItem), so the block reads removed with no text, and the mark
// is what says the post itself is gone rather than the one block. All three are absent on a part
// of an ask, which no correction marks. An event's reply_block keeps the marks the write that
// appended it read. A reply's delete event (comment.deleted, message.deleted) carries the block
// with every field but its text, quote and occurrence: its text is empty and the other two are
// absent, because a delete event carries no text of another post.
//
// Quote and Occurrence are the words of the block the reply quotes and which of their matches in
// the block's plain text they are, counted from 0, as the reply stored them
// (comments.replies_to_quote and replies_to_occurrence, and the same two of messages): both or
// neither, absent on a reply that quotes nothing, as the marks are absent where the post holds
// none. A read leaves both out once the quoted post is deleted (refs.ReplyBlocks), as they are
// words of that post.
type ReplyBlock struct {
	Node       string     `json:"node"`
	Ref        string     `json:"ref,omitempty"`
	BlockID    string     `json:"block_id"`
	Text       string     `json:"text"`
	Removed    bool       `json:"removed"`
	EditedAt   *time.Time `json:"edited_at,omitempty"`
	DeletedAt  *time.Time `json:"deleted_at,omitempty"`
	DeletedBy  *Actor     `json:"deleted_by,omitempty"`
	Quote      *string    `json:"quote,omitempty"`
	Occurrence *int       `json:"occurrence,omitempty"`
}

// Where meaning search stands on one block (displaymodel.ItemBlock.Embedding,
// ArtifactBlock.Embedding): every window of blocks covering it is embedded at the text it holds
// now, one of them is still waiting for its vector, or no window covers the block at all - a
// block the indexer leaves out of every window, and every block of an item whose windows are not
// written yet.
const (
	BlockEmbedded         = "embedded"
	BlockEmbeddingPending = "pending"
	BlockNotEmbedded      = "none"
)

// Suggestion carries a proposed document replacement and its resolution.
type Suggestion struct {
	ReplaceWith string `json:"replace_with"`
	Accepted    *bool  `json:"accepted"`
}

// ReferenceChanges is what one write moved in the reference graph, in the shape every event
// that reports it carries: the counted targets it touched, and TruncatedKinds, the kinds (issue,
// ask, artifact, block) of which it touched more than an event names, for which the reader
// refreshes every read wholesale while it still refreshes the named targets of the other kinds.
type ReferenceChanges struct {
	Targets        []ChangedReference
	TruncatedKinds []string
}

// Truncated is whether the write touched more targets of some kind than the event names.
func (c ReferenceChanges) Truncated() bool {
	return len(c.TruncatedKinds) > 0
}

// The three wire keys every event that reports reference changes carries. A typed payload spells
// them in its struct tags through ReferenceChangesPayload and a map payload through
// NameReferenceChanges, and model_test.go pins the two spellings together.
// ReferencesChangedTruncatedKey stays beside the kinds for a reader written before them, which
// falls back for every kind.
const (
	ReferencesChangedKey               = "references_changed"
	ReferencesChangedTruncatedKey      = "references_changed_truncated"
	ReferencesChangedTruncatedKindsKey = "references_changed_truncated_kinds"
)

// ReferencedByCountKey is the wire key carrying how many graph_edges rows point at an ask. Ask
// struct tag, the issue detail's ask rows and the map-shaped event payloads all spell it here,
// and model/reference_changes_test.go pins the spelling against the struct.
const ReferencedByCountKey = "referenced_by_count"

// ReferenceChangesPayload is the fields a typed event payload carries, embedded so every payload
// spells them once.
type ReferenceChangesPayload struct {
	ReferencesChanged               []ChangedReference `json:"references_changed,omitempty"`
	ReferencesChangedTruncated      bool               `json:"references_changed_truncated,omitempty"`
	ReferencesChangedTruncatedKinds []string           `json:"references_changed_truncated_kinds,omitempty"`
}

// NameReferenceChanges records what a write moved on a map-shaped event payload, in the same
// keys the typed payloads carry.
func NameReferenceChanges(payload map[string]any, changes ReferenceChanges) {
	if len(changes.Targets) > 0 {
		payload[ReferencesChangedKey] = changes.Targets
	}
	if changes.Truncated() {
		payload[ReferencesChangedTruncatedKey] = true
		payload[ReferencesChangedTruncatedKindsKey] = changes.TruncatedKinds
	}
}

// ChangedReference is a node whose inbound reference edges one write moved, addressed the way
// the lists that carry its backlink count are keyed: an issue by key, an ask by id together
// with the issue or document whose ask list holds its row. A document or file (kind "artifact")
// is named by its uuid, the id its Referenced by panel's read reports for the node, and by Ref,
// its dispatch:// address as refs.ArtifactRef spells it (the reference that panel is opened on);
// Ref is empty for an artifact whose owner names no address. An artifact entry carries neither
// IssueKey nor ArtifactID, which address an ask's row list. A block of a document (kind "block")
// is named by its node id (`<document ref_key>#<block id>`, the id its graph read reports), by Ref,
// its reference as refs.BlockRef spells it, and by ArtifactID, its document's uuid, whose panel
// lists the edges at its blocks; a write names one whose inbound edges, or whose text, it moved.
type ChangedReference struct {
	Kind       string  `json:"kind"`
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key,omitempty"`
	ArtifactID *string `json:"artifact_id,omitempty"`
	Ref        string  `json:"ref,omitempty"`
}

// EventBody is the body an event carries and whether that is only its first part. A body is
// bounded block by block now (itemblocks.Check, contracts.DispatchBlockUnits on each block and
// contracts.DispatchItemBlocks on how many blocks it holds), so one body can be far longer than
// any single NATS payload: an event carries the first contracts.DispatchEventBodyMax UTF-16
// units of it and says so, and every reader gets the rest from the server by reading the item
// itself (GET /api/v1/comments/{id} or GET /api/v2/comments/{id}, GET /api/v1/messages/{id} or GET
// /api/v2/messages/{id}).
//
// A body of at most that many units rides whole and answers false. A longer one is cut at the
// last blank line inside the bound, else at the last line break inside it, else at the last
// character boundary, and answers true; a cut that would leave nothing falls through to the rule
// after it. The head is text.HeadUnits16's, of whole characters, so a character whose UTF-16 form
// is a surrogate pair is carried whole or not at all, and a byte that is not valid UTF-8 reads as
// U+FFFD and counts as the one unit the JSON encoder writes for it.
func EventBody(body string) (string, bool) {
	head, cut := text.HeadUnits16(body, contracts.DispatchEventBodyMax)
	if !cut {
		return body, false
	}
	if cut := strings.LastIndex(head, "\n\n"); cut > 0 {
		return head[:cut], true
	}
	if cut := strings.LastIndexByte(head, '\n'); cut > 0 {
		return head[:cut], true
	}
	return head, true
}

// CommentEventPayload is the wire payload of comment.* and suggestion.* events:
// the comment's own fields plus the anchored artifact's name. Comment is
// embedded so the JSON stays flat, which is the shape every consumer reads.
type CommentEventPayload struct {
	Comment
	// BodyTruncated is that Body is the first part of the comment's body and not all of it
	// (EventBody). A reader that needs the rest reads GET /api/v1/comments/{id} or GET
	// /api/v2/comments/{id}.
	BodyTruncated bool   `json:"body_truncated,omitempty"`
	ArtifactName  string `json:"artifact_name"`
	// ProjectKey and ArtifactSlug identify the document owning an artifact comment,
	// including direct author routes whose topic no longer carries document details.
	ProjectKey   string `json:"project_key,omitempty"`
	ArtifactSlug string `json:"artifact_slug,omitempty"`
	// AskQuestion is the question text of the ask this comment replies to
	// (Comment.AskID), carried alongside the id-shaped in_reply_to so a
	// notification renderer can show "re: <question>" instead of a bare UUID.
	// Empty when the comment does not reply to an ask.
	AskQuestion string `json:"ask_question,omitempty"`
	// AskState is that ask's state when the comment was posted. A human reply
	// while the ask is still "open" is a request for clarification: the asker
	// answers in the thread or rewords the question. Empty when the comment does
	// not reply to an ask.
	AskState string `json:"ask_state,omitempty"`
	// AskWaitingOn is the open ask's Ask.WaitingOn once this comment is its newest
	// reply, so a stream consumer can move the ask between "waiting on you" and
	// "waiting on the agent" without re-reading it. Empty when the comment does not
	// reply to an open ask.
	AskWaitingOn string `json:"ask_waiting_on,omitempty"`
	// AskSessions is carried by comment.created alone, on a comment in an ask's thread: the
	// sessions that own the ask as the comment's write leaves them, read in the comment's own
	// transaction (api's askSessions). They are the ask's author when a session wrote it, then
	// each other session that follows it (ask_followers), ordered by its follow time (since) and
	// then session id, then the comment's own author when a session wrote the comment and neither
	// of those names it, each once. Every copy of the event carries the same list, the outbox's
	// stand-in for an event the bus refused among them (it keeps this list whole, whatever its
	// size: outbox's standInWholeFields), so a reader that knows its own session tells from this
	// list whether the reply is on that session's own ask, as the comment's write left the owners.
	// [] when no session owns the ask (a person wrote it and no session follows it). Absent on
	// every other comment event, on a comment outside an ask's thread, and on an event a server
	// older than the field wrote.
	AskSessions []string `json:"ask_sessions,omitzero"`
	// ThreadRootID is the id of the head of the thread the comment joined, which is also
	// what Comment.ReplyTo stores for it. Carried by comment.created, by the
	// comment.answered a delivery callback appends, and by comment.edited and comment.deleted;
	// empty when the comment replies to an ask or is a root comment.
	ThreadRootID string `json:"thread_root_id,omitempty"`
	// SuppressRoute is resolved before the comment event commits, so the outbox can deduplicate
	// without consulting the live session registry. It names a candidate only: a session the
	// comment's mentions deliver it to as far as its creation knows - the session the mention's
	// lookup pinned, or the <id> of a session:<id> mention whose lookup went unanswered within its
	// bound (that mention itself stays unpinned; MentionSession). The outbox's other session routes
	// (an author, the thread's sessions, the primary document's, the claimant, a follower) read the
	// comment's own mentions as their candidates the same way. The mention's send runs after the
	// commit and can fail, so the outbox decides each candidate's copy when it publishes by what
	// that mention's attempts came to - the copy skipped once it was sent, held back while it is
	// live, published, under the failed send's dedupe key, once it failed or was abandoned, and
	// held for the fallback pass while the delivery sweep resends it - as publishFallbackCopies in
	// internal/dispatch/outbox describes; this payload is never touched again.
	// SuppressRoute marks the issue route's copy as left to a mention: either the route names a
	// candidate, because its lookup pinned it or because its own lookup went unanswered and it is
	// session:<id> (SuppressedRoute is the route string, SuppressedRouteSessionID that candidate),
	// or the route string equals a mention's target whose lookup went unanswered (SuppressedRoute
	// alone, no session known), and the outbox then applies the rule to the mention of that
	// target, while the route is still that string.
	// The route copy still duplicates the mention for an unanswered role:X mention whose holder
	// the route names under another string, and for a role:X route whose own lookup went
	// unanswered while a mention of another string reaches its holder; that session then receives
	// two copies. Every other session route duplicates an unanswered role:X mention whose holder it
	// reaches the same way: only the listener knows that holder.
	SuppressRoute            bool    `json:"suppress_route"`
	SuppressedRoute          string  `json:"suppressed_route,omitempty"`
	SuppressedRouteSessionID *string `json:"suppressed_route_session_id,omitempty"`
	// MentionsDecideRoutes records that the comment reaches sessions beyond its mentions - the
	// issue had a route or a session claimant, the comment replies to a thread or joins an ask's
	// thread that has followers, it is on a document, or it is on an issue whose primary document
	// credits a session - so its mentions were resolved, through a listener take-over, before it
	// committed, and the route above and the outbox's session routes were decided on those
	// resolutions. Each mention's first attempt keeps its resolution for whichever sender finishes
	// it: a mention resolved again after the commit could reach a session one of those routes
	// reaches too. Omitted when false.
	MentionsDecideRoutes bool `json:"mentions_decide_routes,omitempty"`
	// ReferenceChangesPayload names the nodes whose inbound reference edges this write moved,
	// so a reader carrying their batched backlink counts refreshes exactly those rows.
	ReferenceChangesPayload
	// ThreadLogins is carried by comment.created, comment.answered, comment.edited and
	// comment.deleted: every login with a Replies row on the comment's thread (its ask, else its
	// root), read in the write's own transaction (events.ThreadLogins). Absent on every other
	// comment event.
	ThreadLogins []string `json:"thread_logins,omitzero"`
	// RenamedVersion is carried by comment.deleted alone, of a comment whose accepted suggestion
	// named a document version after the comment's body: that version as the delete renamed it
	// (api's renameAcceptedVersion), so a reader holding the document's versions gives it the name
	// every read of them now gives. Its name quotes the suggestion's quote and replacement, the
	// document's own text since the accept, and none of the comment's body. Absent on every other
	// comment event, on a delete that renamed no version, and on an event a server older than the
	// field wrote.
	RenamedVersion *RenamedVersion `json:"renamed_version,omitempty"`
}

//carry:part posts_model.go

// Message is a short update, optionally linked to an issue and threaded under another message.
type Message struct {
	ID        string  `json:"id"`
	IssueKey  *string `json:"issue_key"`
	Author    Actor   `json:"author"`
	Body      string  `json:"body"`
	Target    *string `json:"target"`
	InReplyTo *string `json:"in_reply_to"`
	// BroadcastID names the broadcast this message is one recipient's copy of, and is null for
	// every other message.
	BroadcastID *string   `json:"broadcast_id"`
	CreatedAt   time.Time `json:"created_at"`
	// EditedAt is when the author last replaced the body, nil on a message nobody edited. Only
	// an issue message can be edited; a message with no issue is refused (NOT_AN_ISSUE_MESSAGE).
	EditedAt *time.Time `json:"edited_at"`
	// DeletedAt and DeletedBy mark a message its author deleted: the body is cleared, the body
	// it held is kept in post_body_history, and every read of the message gives the mark and no
	// body. Nil on every message that stands.
	DeletedAt  *time.Time        `json:"deleted_at"`
	DeletedBy  *Actor            `json:"deleted_by"`
	Deliveries []MessageDelivery `json:"deliveries"`
	// ReplyBlock is the block of the message this reply answers, when it names one
	// (in_reply_to_block); null on every other message.
	ReplyBlock *ReplyBlock `json:"reply_block"`
	// RepliesToBlock is the node id messages.replies_to_block stores, null for a message that
	// names no block; ReplyBlock is read from it, and only for a message that names one.
	RepliesToBlock *string `json:"-"`
}

//carry:part posts_model.go

// MessageEventPayload wraps a Message with the reply target's body preview (first 160
// characters, ReplyBody), or the preview of the block it names (ReplyBlock), so a reply can
// render "re: <preview>" without a second lookup. A reply's message.deleted carries neither
// preview: no ReplyBody, and the ReplyBlock with its routing fields and no text, since a delete
// event carries no text of another post.
type MessageEventPayload struct {
	Message
	// BodyTruncated is that Body is the first part of the message's body and not all of it
	// (EventBody). A reader that needs the rest reads GET /api/v1/messages/{id} or GET
	// /api/v2/messages/{id}.
	BodyTruncated bool   `json:"body_truncated,omitempty"`
	ReplyBody     string `json:"reply_body,omitempty"`
	// ThreadTarget is the target of the reply's thread root: the conversation the reply
	// lands in, for a consumer that groups a thread under its root. A session replying to a
	// message aimed at that session inherits no target of its own (the target would be
	// itself), so its own Target names no conversation. Empty on a root message, whose
	// Target already names one, and on a reply under an untargeted thread. It is the root's
	// target column verbatim, so it is whatever a target may be - "session:<id>" or the
	// "role:<role>" route the thread was aimed at - and never resolved to a session.
	ThreadTarget string `json:"thread_target,omitempty"`
	// ReferenceChangesPayload carries the same signal comment events do.
	ReferenceChangesPayload
	// ThreadLogins is every login whose Inbox the message can have moved, read in its own
	// transaction. On an issue message it is every login with a Replies row on the message's
	// thread (its root, up in_reply_to, events.ThreadLogins); on a direct (issue-less)
	// conversation's, which keeps no Replies row, it is the thread root author's login, the one
	// Inbox an Agent row of that thread sits in, and [] when no person opened the thread. Carried
	// by message.created, message.answered, message.edited and message.deleted; absent on a
	// delivery frame.
	ThreadLogins []string `json:"thread_logins,omitzero"`
}

//carry:part platform_model.go

// PriorityEventPayload is `priority.updated`: one write of one priority committed, through POST
// /api/v1/priorities or PATCH or DELETE /api/v1/priorities/{id}, or the same writes under
// /api/v2 (api/priorities.go). It names the priority and which of the three writes it was, and
// carries nothing else: a reader refetches its priorities reads on every write, and on a delete
// also the work under that priority, the work under none and every issue read or listing whose rows
// advance it (packages/dispatch/web/src/api/event-refresh.ts). It names no owner, since a priority
// belongs to no project, so the outbox publishes it nowhere and it never notifies (events.Quiet).
type PriorityEventPayload struct {
	ID string `json:"id"`
	// Change is PriorityCreated, PriorityChanged or PriorityDeleted.
	Change string `json:"change"`
}

//carry:part priorities_model.go

// UserThreadStateEventPayload is `user_thread_state.updated`: one viewer's read of the Inbox's
// threads moved. It names the viewer so their other open tabs and devices drop the row, and the
// thread when one thread's read mark moved (PUT /api/v1/me/threads/{id}/read, or a thread mark's
// read_through under /api/v2). A mark-all (POST /api/v1/me/inbox/read, or PATCH /api/v2/me/marks
// by filter), and a dismissal or a restore (POST /api/v1/me/inbox/dismiss, or a thread mark's
// dismissed under /api/v2), name no thread, since one event stands for every thread it changed in
// that project. It is owned by the thread's project, like `user_state.updated`, and never
// notifies.
type UserThreadStateEventPayload struct {
	Login    string `json:"login"`
	ThreadID string `json:"thread_id,omitempty"`
}

// MessageDeliveryEventPayload is the user-visible result of one target delivery attempt.
type MessageDeliveryEventPayload struct {
	MessageID string `json:"message_id"`
	Attempt   int    `json:"attempt"`
	Delivery  string `json:"delivery"`
	SessionID string `json:"session_id"`
	Target    string `json:"target"`
	Title     string `json:"title"`
	// State is how the attempt settled, which the dashboard renders verbatim: "sent", "queued"
	// or "failed" (MessageDelivery.State). A receipt carries no "pending": the sender that
	// appends it settles the row in the statement that appends it (contracts'
	// SettledDeliveryState, and deliveryOutcome, which never answers pending).
	State string `json:"state"`
	// Duplicate reports that the stream already held this message, so the recipient gained
	// nothing from this attempt. Absent means false.
	Duplicate bool   `json:"duplicate,omitempty"`
	Error     string `json:"error,omitempty"`
}

// MessageAcceptedEventPayload is `message.accepted`: the session an attempt went to took the
// message as AcceptedAs. It is never a second `message.delivery` receipt; the attempt's send
// still appends its own. Target is the message's own, `session:<recipient>` for a direct
// message, which is where an issue-less event takes its owner from.
type MessageAcceptedEventPayload struct {
	MessageID  string `json:"message_id"`
	Attempt    int    `json:"attempt"`
	SessionID  string `json:"session_id"`
	AcceptedAs string `json:"accepted_as"`
	Target     string `json:"target"`
}

// MessageWithdrawnEventPayload is message.withdrawn on the latest attempt to SessionID.
// Target is the original message target, including the session owning an issue-less event.
type MessageWithdrawnEventPayload struct {
	MessageID string `json:"message_id"`
	Attempt   int    `json:"attempt"`
	SessionID string `json:"session_id"`
	Target    string `json:"target"`
	TurnID    string `json:"turn_id"`
}

//carry:part issues_model.go

//carry:part documents_model.go

//carry:part issues_model.go

// StepRecord is one run of one step of an issue's workflow, as the Legion daemon wrote it at the
// run's start and at its end (PUT /api/v1/issues/{key}/steps/{id}, and PUT
// /api/v2/issues/{key}/steps/{id}) and as the read of the issue lists it. Task is the plan's task,
// `default` for an issue whose owner gave no plan; Step is the step's place in the task from 1, and
// 0 for a retro and a merge, which Kind tells apart. Type is "" for those two kinds, Agent the
// claim token of the role that ran it ("" for a merge GitHub made), Session the claim's session
// and Model `<provider>/<model>`, or the model alone where the agent named no provider, each ""
// where the daemon knew none. Model is the model that answered the agent last. SetModel is the
// model the role set its agent to, "" where the record names none. Answers is each model that
// answered the agent's calls during the run, with its count of calls. It is null where the record
// does not know them, and [] for a run whose agent made no call. Profile is the role profile the
// launch of the run's agent ran (Legion's `legacy` or `rebuilt`), which the run's end names, null
// where the record names none: a run of a Legion daemon before the profile, or one still running,
// reads as none and never as a guess. Generation is the issue's run,
// and Attempt, which no write stores, the place of this run among the issue's runs of the same
// task, step and kind, from 1. Result is passed, failed or stopped, "" while the run still runs;
// ReturnedTo is the place a failed or stopped run returned its task to, 0 being the retro's and
// the merge's place, and Report the handoff its ending role named, each null where the run has
// none. Rating and RatingReason are a retro's alone: the rating, 1 to 5, that the agent that did
// the retro gave the plan the issue ran, and its reason, each null where the record holds none
// (PUT /api/v1/issues/{key}/steps/{id}/rating, and PUT /api/v2/issues/{key}/steps/{id}/rating,
// write them). Experiment and Variant are the experiment a draw put the issue in and the variant it
// drew there, each null where the record holds none (PUT
// /api/v1/issues/{key}/steps/{id}/experiment, and PUT /api/v2/issues/{key}/steps/{id}/experiment,
// write them). StartCommit and EndCommit are the commits the task's head was at when the run
// started and when it ended, and FixCheck, a step's alone, the block id of the CI check a fix run
// fixes, each null where the record holds none (PUT /issues/{key}/steps/{id}/commit-set, one row
// /api/v1 and /api/v2 both serve, writes them). Repo and PullRequest are the pull request the run
// worked on, its repository as owner/name and its number, both null where the record holds none:
// a run of a Legion daemon before the field, or one that named no pull request (PUT
// /api/v1/issues/{key}/steps/{id}, and PUT /api/v2/issues/{key}/steps/{id}, write them).
// On a steps read PlanDocument is the document and version of the run's plan in force at its
// start; null when its generation has no plan version made at or before its start, or that
// version has no document. A run with no start takes the newest plan of its generation. A write
// answers null because it does not read the plan.
type StepRecord struct {
	PlanDocument *StepPlanDocument `json:"plan_document"`
	ID           string            `json:"id"`
	Issue        string            `json:"issue"`
	Task         string            `json:"task"`
	Step         int               `json:"step"`
	Kind         string            `json:"kind" enum:"step,retro,merge"`
	Role         string            `json:"role"`
	Type         string            `json:"type"`
	Agent        string            `json:"agent"`
	Session      string            `json:"session"`
	Model        string            `json:"model"`
	SetModel     string            `json:"set_model"`
	Answers      []StepAnswer      `json:"answers"`
	Profile      *string           `json:"profile"`
	Generation   int64             `json:"generation"`
	Attempt      int               `json:"attempt"`
	StartedAt    *time.Time        `json:"started_at"`
	EndedAt      *time.Time        `json:"ended_at"`
	Result       string            `json:"result" enum:",passed,failed,stopped"`
	ReturnedTo   *int              `json:"returned_to"`
	Report       *string           `json:"report"`
	Rating       *int              `json:"rating"`
	RatingReason *string           `json:"rating_reason"`
	Experiment   *string           `json:"experiment"`
	Variant      *string           `json:"variant"`
	StartCommit  *string           `json:"start_commit"`
	EndCommit    *string           `json:"end_commit"`
	FixCheck     *string           `json:"fix_check"`
	Repo         *string           `json:"repo"`
	PullRequest  *int              `json:"pull_request"`
}

// StepRecordedEventType and PlanRecordedEventType are the events the steps and plans routes
// append for each write of a step record or a run's plan that sets a field (api/steps.go,
// commitRecordWrite). RecordEventTypes lists both, the list a server.started announcement carries
// as emits and stores in its row (internal/dispatch/startup, Deps.Lists.Emits), so a reader learns
// which builds publish them.
const (
	StepRecordedEventType = "step.recorded"
	PlanRecordedEventType = "plan.recorded"
)

// RecordEventTypes is the event kinds this build publishes for the Legion daemon's step and plan
// writes: rows of events that no issue owns, published on their own subject family
// (contracts.DispatchRecordSubject), so they never move an issue's last_seq. Every place that
// recognises a record reads this list, so a kind is published exactly when it is announced.
var RecordEventTypes = []string{StepRecordedEventType, PlanRecordedEventType}

// RecordEventFields is the fields this build adds to events that existed before it, each
// `<event type>:<field>`, which a server.started announcement carries as emits_fields and stores
// in its row: `handoff.recorded`'s `waits_for` (HandoffRecordedEventPayload). A build that adds
// none says so with an empty list rather than none, so a reader tells it from a build of an
// earlier release.
var RecordEventFields = []string{"handoff.recorded:waits_for"}

// StepRecordedEventPayload is `step.recorded`: one write of one run of one step of an issue's
// workflow. It carries the record as the read of the issue's steps answers it (StepRecord), but for
// PlanDocument, which is null as in the write's own answer, since a write does not read the plan;
// so a reader of the record's subject learns the run's result, the step it returned its task to and
// its attempt without reading Dispatch, and Changed, each field of the record that write set,
// named as the record names it and in the order the store states them; the first write of a run
// names `issue` among them. A write that sets no field of the record appends no event, so a
// run's start and its end are two events and a write sent again is none. Its attempt is the
// run's place among the issue's runs of its task, step and kind as this write left them (the
// read computes it, no write stores it), so a later write of another run of the same step can
// move it with no event of this run's own.
type StepRecordedEventPayload struct {
	StepRecord
	Changed []string `json:"changed"`
}

//carry:part graph_model.go

// StepPlanDocument identifies the document and version a workflow plan was made from.
type StepPlanDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

// AttestationRecord is one attestation of an issue as the routes give it: the verdict one testing
// or review step of the Legion daemon gave on the work of one task (PUT
// /issues/{key}/attestations/{generation}/{task}/{attester}/{place}, which /api/v1 and /api/v2
// both serve, writes it). The key names the issue and the plan's generation, the attested
// and attesting task slugs, and the place of the attesting step in its task. The optional
// TaskBlockID and AttesterBlockID distinguish tasks that reuse those slugs. Step is the
// attesting run's step record id, Entry and Attempt that run's entry and join attempt, SourceHead
// the attested task's head the step read, ReadHead the head it read it at, Verdict its verdict
// (read is a reviewer's completed read, no approval), and Report the handoff its completion named,
// null for none. Writer and WrittenAt are the actor and the moment of the write that last set it.
type AttestationRecord struct {
	Issue           string    `json:"issue"`
	Generation      int64     `json:"generation"`
	Task            string    `json:"task"`
	Attester        string    `json:"attester"`
	TaskBlockID     string    `json:"task_block_id,omitempty"`
	AttesterBlockID string    `json:"attester_block_id,omitempty"`
	Place           int       `json:"place"`
	Step            string    `json:"step"`
	Entry           int64     `json:"entry"`
	Attempt         int64     `json:"attempt"`
	SourceHead      string    `json:"source_head"`
	ReadHead        string    `json:"read_head"`
	Verdict         string    `json:"verdict" enum:"pass,fail,read"`
	Report          *string   `json:"report"`
	Writer          Actor     `json:"writer"`
	WrittenAt       time.Time `json:"written_at"`
}

//carry:part legion_model.go

// PlanAttester is one step of a plan that attests a task's work: the attesting task, by its id,
// and the place of the step in it, from 1. It is the one type of the pair in the route's body, the
// store and the answer (workflowstore.PlanAttester), so a task converts between them whole.
type PlanAttester struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
}

//carry:part legion_model.go

//carry:part graph_model.go

// ReferenceVia identifies the item or artifact through which a reference was reached.
type ReferenceVia struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// ReferenceMember is one member of an issue's references read, always at depth 1: Artifact is a
// document its own content links to, through Via, and Kind and Address are the member's own kind
// and dispatch:// address - `artifact` and that document's address, or `lens` and the lens's
// address where the link names the address of a document that moved to a lens, as the pre-mortem
// conversion moves the address of the document it retires to the lens it writes in its place.
// Artifact is then that retired document, whose versions stay readable. It stays for the clients
// that read members, beside Links. A server of the release before answers neither Kind nor
// Address during a roll, so the OpenAPI document marks them optional (`omitempty`, which drops
// neither from a member of this build, every member holding both) and a reader takes a member that
// carries neither as the document Artifact names.
type ReferenceMember struct {
	Artifact Artifact     `json:"artifact"`
	Kind     string       `json:"kind,omitempty" enum:"artifact,lens"`
	Address  string       `json:"address,omitempty"`
	Depth    int          `json:"depth"`
	Via      ReferenceVia `json:"via"`
}

// IssueReferences is an issue's references read, one hop in each direction: Links and LinkedFrom,
// with Members, the documents of Links, and Truncated, always false, kept for the clients that
// read them.
type IssueReferences struct {
	Members   []ReferenceMember `json:"members"`
	Truncated bool              `json:"truncated"`
	// Links is every node the issue's own content links to, one hop out. This build writes []
	// when there is none, never null.
	Links []ReferenceLink `json:"links"`
	// LinkedFrom is every node that links to the issue or to its own content, one hop in. This
	// build writes [] when there is none, never null.
	LinkedFrom []ReferenceLink `json:"linked_from"`
}

// ReferenceLink is one node at the other end of a link of an issue's references read: the node as
// the graph read names it; its name, the words the graph read shows for it (a document's name, an
// issue's title, the head of an item's text); the distinct kinds of its links, in order; and its
// via, the lowest of the issue's nodes at the near end of those links.
type ReferenceLink struct {
	Node  GraphNode    `json:"node"`
	Name  string       `json:"name"`
	Kinds []string     `json:"kinds"`
	Via   ReferenceVia `json:"via"`
}

//carry:part graph_model.go

// GraphNode is one end of a reference-graph edge. IssueKey and Project locate it; an artifact an
// agent's conversation owns has neither and is located by Ref alone
// (`dispatch://agent/<session id>/artifact/<slug>`). Ref is its dispatch:// address and is empty
// for a person, a role, a session and a page, none of which has one (graphstore.KindPerson and
// the kinds beside it, which that doc names the id of). The edges into and out of a node are the
// reads `?to=` and `?from=` of its Ref.
//
// Kind is one of the node kinds a read of the graph answers - the kinds the read registry holds a
// loader for (refs.ResolvableKinds) - and the OpenAPI document closes it over them: a kind a later
// build resolves is a member that build adds, and api's TestTheGraphNodeKindEnumIsTheRegistrysKinds
// holds the tag to the registry. A kind the registry holds a predicate for and no loader, a
// supertag or an attribute of the block schema, is the kind of no node an answer carries, so the
// enum leaves it out. A reader that meets a kind it does not know skips that node rather than
// failing on it.
//
// Every node carries eight facts, whatever its kind: MadeBy and MadeAt, who made it and when;
// ChangedBy and ChangedAt, who last changed its own text or fields and when (its maker while
// nothing has changed it since); Parent, the node it belongs to; ParentVersion, the version of
// the parent it belongs to; and State and Visibility, the node state and the visibility the node
// and tuple store holds for it (graphstore.NodeStates; graphstore.VisibilityProject or
// VisibilityAuthor), which are live and project for a node the store holds no row of. A node
// reserved for its author reaches that author alone, so only its author reads Visibility author.
// Every answer of this build carries both, but a server of the release before answers the same
// reads without them during a roll, so the OpenAPI document marks them optional (`omitempty`,
// which drops neither from a node of this build, every node holding both) and a reader takes a
// node that carries neither as live and project.
// A fact Dispatch never recorded is empty: MadeBy and ChangedBy are then `[]`, never null, and
// MadeAt, ChangedAt, Parent and ParentVersion null; State and Visibility always hold a value.
//
// A block node (kind `block`, id `<document ref_key>#<block id>`) also carries BlockID, its
// document's reference as Document, and ChangedVersion, the document version in which its text
// last changed (ChangedAt is that version's time). A finding of a lens (kind `lens_block`, id
// `lens/<uuid>#<block id>`) carries BlockID and no Document, and its parent is its lens. A run of
// the command bar (kind `interaction`, id the run's uuid) stands under no issue, so it carries no
// IssueKey and no Parent, and reaches the credential that asked it alone; the read of its own
// address carries Frames, every frame of its stream in sequence, which no other read and no other
// kind carries, so the member is absent from every other node and from a run at an edge's far
// end. Text and Pin are set only on the node a reference read names: Text is a block's
// whole current text, or a run's whole words, which an edge at the run shows only the head of as
// its excerpt, and Pin answers a reference pinned to a version.
//
// DeletedAt and DeletedBy mark a comment or a message its author deleted, as the reads of the
// post itself carry them (Comment, Message): the body is cleared, so the node carries no text and
// the edge naming it no excerpt at all, and the mark is what tells a reader why. They mark an
// artifact node too, a document its delete marked (Artifact's DeletedAt and DeletedBy): the node
// keeps its name and its references, no block of it resolves until its restore, and the mark is
// what tells a reader why. Nil on a post that stands, on a live document and on every node of
// another kind, none of which a delete marks. EditedAt is the time the author of a comment or a
// message last edited it, nil on a post never edited and on every node of another kind. A block of
// a comment or a message carries its post's EditedAt and mark too, so a block quoted from a
// corrected post says so.
//
// A read that shows a node's text answers the tree of that text beside it on a read shape of its
// own (api's graphNodeRead), never here: this row is the one the whole deployment shares, and an
// event payload carries it.
type GraphNode struct {
	Kind           string      `json:"kind" enum:"artifact,ask,ask_block,block,comment,comment_block,component,constraint,interaction,issue,lens,lens_block,lens_kind,message,message_block,page,person,result,risk,role,session"`
	ID             string      `json:"id"`
	BlockID        string      `json:"block_id,omitempty"`
	IssueKey       *string     `json:"issue_key,omitempty"`
	Project        string      `json:"project,omitempty"`
	Ref            string      `json:"ref,omitempty"`
	Document       string      `json:"document,omitempty"`
	ChangedVersion int         `json:"changed_version,omitempty"`
	MadeBy         []Actor     `json:"made_by"`
	MadeAt         *time.Time  `json:"made_at"`
	ChangedBy      []Actor     `json:"changed_by"`
	ChangedAt      *time.Time  `json:"changed_at"`
	EditedAt       *time.Time  `json:"edited_at,omitempty"`
	DeletedAt      *time.Time  `json:"deleted_at,omitempty"`
	DeletedBy      *Actor      `json:"deleted_by,omitempty"`
	Parent         *NodeParent `json:"parent"`
	ParentVersion  *int        `json:"parent_version"`
	State          string      `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	Visibility     string      `json:"visibility,omitempty" enum:"project,author"`
	Text           string      `json:"text,omitempty"`
	Pin            *BlockPin   `json:"pin,omitempty"`
	// Frames is an interaction's frames, each one `frame` value of its node, in sequence, on the
	// read of the run's own address (refs.Node), and absent for a run that holds none, for a run
	// at an edge's far end and for every other kind. A run whose answer is withdrawn - a comment
	// or an issue message it gave its model has since been deleted - answers the one frame its
	// stream then writes, the withdrawal at the sequence of its ending, and none of its own (api's
	// goingWithdrawal). A server of the release before never sends it, and `omitempty` keeps every
	// other node's answer byte for byte as it was.
	Frames []GraphFrame `json:"frames,omitempty"`
}

//carry:part graph_model.go

// BlockPin is a block reference pinned to a version of its document (`#b-<id>@v<N>`): the
// pinned reference, the block's whole text at that version, and how the block stands now. State
// is "unchanged" when its current text equals Text, "changed" when it differs, and "removed"
// when no current version holds the block; RemovedVersion is then the version that deleted it.
// The tree of Text stands on the read shape that shows it (api's blockPinRead), as GraphNode's
// does.
type BlockPin struct {
	Version        int    `json:"version"`
	Ref            string `json:"ref"`
	Text           string `json:"text"`
	State          string `json:"state"`
	RemovedVersion int    `json:"removed_version,omitempty"`
}

// GraphExcerpt is the text shown for an edge: the block containing a document mention (with its
// block id), or the head of the other node's own text.
type GraphExcerpt struct {
	BlockID string `json:"block_id,omitempty"`
	Text    string `json:"text"`
}

// GraphEdgeKinds is every structural edge kind graph_edges emits: the kinds its arms over the
// projections write, and the six the node and tuple store states with no projection row behind
// them (graphstore.TupleChangedByRun and the four beside it, and graphstore.TupleAuthoredBy of an
// interaction, a lens, a finding, a risk and a constraint), which the view answers from the tuples
// alone. A typed block's `block[]` attribute makes edges of a kind named by the attribute
// (pmdoc.LinkKinds), which is never one of these: a schema name equal to one would merge silently
// with it in every reader.
var GraphEdgeKinds = []string{"mentions", "child_of", "blocked_by", "attached_to", "anchored_to", "owned_by", "replies_to", "answers", "followed_by", "part_of", "depends_on", "affects",
	"changed_by_run", "has_kind", "triggered_by", "constrained_by", "prevented_by", "authored_by"}

//carry:part graph_model.go

// GraphReferences is the read of one node's edges, newest first. UnknownKinds lists the edge kinds
// the read named that this build does not emit (a newer build's, during a release); it has no
// edges of them.
type GraphReferences struct {
	Node         GraphNode   `json:"node"`
	Edges        []GraphEdge `json:"edges"`
	UnknownKinds []string    `json:"unknown_kinds,omitempty"`
}

//carry:part graph_model.go

// DecisionKeep is one person's agreement with a decision: the decision's heading block, the sum
// of its whole text when they pressed Keep, the version it then stood at, and who did when. The
// sum, not the version, is what tells a kept decision from one waiting for review again: a
// decision's ChangedVersion is the greatest of the blocks it holds now, so it does not move when
// a block is removed from the decision or moved into or out of it, where the text changes and
// every remaining block keeps its version.
type DecisionKeep struct {
	ArtifactID     string    `json:"artifact_id"`
	BlockID        string    `json:"block_id"`
	ChangedVersion int       `json:"changed_version"`
	KeptBy         string    `json:"kept_by"`
	KeptAt         time.Time `json:"kept_at"`
	// TextSHA256 is the sum the view compares; a reader is served the decision's Text and
	// WaitingReview, so it is no part of the wire shape.
	TextSHA256 string `json:"-"`
}

//carry:part graph_model.go

// DocumentRead is one person's last read version of a document: null when they have read none.
type DocumentRead struct {
	ArtifactID string     `json:"artifact_id"`
	Version    *int       `json:"version"`
	ReadAt     *time.Time `json:"read_at"`
}

// Event is the immutable event-log record for a Dispatch mutation.
type Event struct {
	ID         int64     `json:"id"`
	IssueKey   *string   `json:"issue_key"`
	ArtifactID *string   `json:"artifact_id"`
	ProjectKey *string   `json:"-"`
	Project    string    `json:"project"`
	Seq        int       `json:"seq"`
	Type       string    `json:"type"`
	Actor      Actor     `json:"actor"`
	Notify     bool      `json:"notify"`
	CreatedAt  time.Time `json:"created_at"`
	Payload    any       `json:"payload"`
	// Trees is the ProseMirror tree of every stored text the payload carries, keyed by that
	// text's path in the envelope ("payload.body", "payload.options.0.label"). It rides beside
	// the payload rather than in it so each payload keeps the type its readers know, and it is
	// filled only for a caller that sent `Dispatch-Trees: 1` and on every /ws/live event frame,
	// where a browser can set no header.
	Trees map[string]json.RawMessage `json:"trees,omitempty"`
}

//carry:part documents_model.go

// Route is a validated issue delivery route.
type Route struct {
	Kind string
	ID   string
}

// IssueStatusTriage is the status every issue is created in: nobody has decided yet whether the
// work is wanted. It is named because a write's advice reads it (api.computeWriteAdvice resolves
// who owns the status only there), and one spelling is better than two.
const IssueStatusTriage = "triage"

// IssueStatuses is the canonical Legion issue lifecycle.
var IssueStatuses = []string{
	IssueStatusTriage,
	"icebox",
	"backlog",
	"todo",
	"in_progress",
	"testing",
	"needs_review",
	"retro",
	"done",
}

//carry:part priorities_model.go

var issueStatusSet = func() map[string]struct{} {
	statuses := make(map[string]struct{}, len(IssueStatuses))
	for _, status := range IssueStatuses {
		statuses[status] = struct{}{}
	}
	return statuses
}()

// IsIssueStatus reports whether status belongs to the Legion lifecycle.
func IsIssueStatus(status string) bool {
	_, ok := issueStatusSet[status]
	return ok
}

var (
	roleRoutePattern    = regexp.MustCompile(`^role:([a-z0-9-]+)$`)
	sessionRoutePattern = regexp.MustCompile(`^session:([A-Za-z0-9_-]+)$`)
)

// ParseRoute validates and decomposes one supported issue delivery route.
func ParseRoute(s string) (Route, error) {
	if match := roleRoutePattern.FindStringSubmatch(s); match != nil {
		return Route{Kind: "role", ID: match[1]}, nil
	}
	if match := sessionRoutePattern.FindStringSubmatch(s); match != nil {
		return Route{Kind: "session", ID: match[1]}, nil
	}
	return Route{}, fmt.Errorf("invalid route %q", s)
}

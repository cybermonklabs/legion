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

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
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
// this scope. The secrets broker grants it to the daemon's token alone, and Dispatch reads it from
// the broker's answer (brokerTokenActor).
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

//carry:part identity_model.go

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

//carry:part identity_model.go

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
// Issued is every project that a broker token was issued for, where it may not reach each of them any
// more, and nil otherwise: Lists leaves out what the token lost.
// AtOwnSignIn is a person at their own sign-in (access.AtOwnSignIn): what is shown to the person who
// made it is shown to this viewer alone, and not to an agent or a personal token of that person. It
// is false for the viewer of a stored row's author (access.RecordedViewer), whom no request proves.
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

//carry:part identity_model.go

// Anchor identifies a document mark at a particular named version.
// TornParts is the JSON of the blocks that held the marked words once they were torn apart, with the words of each, or ""
// where Quote holds all of them. pmdoc writes and reads it (pmdoc.TornPart). It is stored as torn_parts, which DecodeAnchor
// reads, and no answer and no event carries it.
type Anchor struct {
	ArtifactID string  `json:"artifact_id"`
	BlockID    *string `json:"block_id"`
	MarkID     string  `json:"mark_id"`
	Version    int     `json:"version"`
	Quote      string  `json:"quote"`
	Orphaned   bool    `json:"orphaned"`

	TornParts string `json:"-"`
}

// NamesNoBlock says that the anchor is one of no block. A nil anchor is not.
func (a *Anchor) NamesNoBlock() bool {
	return a != nil && (a.BlockID == nil || *a.BlockID == "")
}

// AnchorRefresh is a refresh of an anchor: the anchor that it left, the block id that it cleared, or
// "", and whether the anchor was orphaned before it.
type AnchorRefresh struct {
	Anchor         Anchor
	ClearedBlockID string
	OrphanedBefore bool
}

// AnchorRefreshOf is the refresh that took an anchor from before to after, and whether it changed
// the anchor's quote, orphaned flag or block id. It records the block id the refresh cleared, where
// before named a block and after names none, and whether before was orphaned.
func AnchorRefreshOf(before, after Anchor) (AnchorRefresh, bool) {
	refresh := AnchorRefresh{Anchor: after, OrphanedBefore: before.Orphaned}
	if held := before.BlockID; held != nil && *held != "" && after.BlockID == nil {
		refresh.ClearedBlockID = *held
	}
	sameBlock := (before.BlockID == nil) == (after.BlockID == nil) && (before.BlockID == nil || *before.BlockID == *after.BlockID)
	return refresh, before.Quote != after.Quote || before.Orphaned != after.Orphaned || !sameBlock
}

// DecodeAnchor decodes a stored anchor row, reading artifact_id only where the stored value is a
// JSON string. No release writes a non-string artifact_id - the server writes a document's id,
// which is text - but a row an earlier release wrote could hold one, and a read of such a row
// must answer the ask or comment it belongs to rather than 500 for the whole route, which
// decoding a number into ArtifactID's string field would. Any other JSON value - a number, null,
// an object, a bool - leaves ArtifactID empty, which names no document, the same answer the SQL
// read gives for a value that casts to no uuid. TornParts takes the JSON of torn_parts as it is stored,
// which no struct tag says, so that no encoding of an Anchor holds it. Every other field decodes as its
// struct tag says, errors included, and encoding is unchanged.
//
// This is a function and not an UnmarshalJSON method on Anchor: a method makes encoding/json scan
// every anchor an extra time before calling it, which costs every well-formed anchor a read
// decodes. Here the plain decode runs first, so a well-formed anchor costs one decode. Only the type
// error artifact_id itself raises takes the second decode, which reads that one field as raw JSON;
// any other error is the decode's answer.
func DecodeAnchor(data []byte, anchor *Anchor) error {
	type anchorFields Anchor
	stored := struct {
		*anchorFields
		TornParts json.RawMessage `json:"torn_parts"`
	}{anchorFields: (*anchorFields)(anchor)}
	err := json.Unmarshal(data, &stored)
	if anchor.TornParts = string(stored.TornParts); anchor.TornParts == "null" {
		anchor.TornParts = ""
	}
	if err == nil {
		return nil
	}
	var wrongType *json.UnmarshalTypeError
	if !errors.As(err, &wrongType) || !strings.HasSuffix(wrongType.Field, "artifact_id") {
		return err
	}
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
// (api.askServer.RefuseDeleted), a reference's document (api.loadArtifactsByRefKey), an issue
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
type AnchorInput = posts.AnchorInput

type AnchorBlockRange = posts.AnchorBlockRange

//carry:part projects_model.go

// AccessGroupEventPayload is `access_group.changed`: one group was made, had its members or owner
// written, or was deleted. A group belongs to no project, so it names no owner: the outbox
// publishes it nowhere and it never notifies (events.Quiet), as a priority's write.
type AccessGroupEventPayload struct {
	Name   string `json:"name"`
	Change string `json:"change"`
}

//carry:part projects_model.go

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

// ExternalLink connects a native issue to an external tracker item.
type ExternalLink struct {
	URL  string `json:"url"`
	Kind string `json:"kind,omitempty"`
}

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

//carry:part issues_model.go

// IssueEligibility records whether any blocked_by target still holds the issue.
// A response that did not read eligibility omits both fields.
type IssueEligibility struct {
	Eligible      *bool    `json:"eligible,omitempty"`
	UnmetBlockers []string `json:"unmet_blockers,omitzero"`
}

func NewIssueEligibility(unmet []string) IssueEligibility {
	if unmet == nil {
		unmet = []string{}
	}
	eligible := len(unmet) == 0
	return IssueEligibility{Eligible: &eligible, UnmetBlockers: unmet}
}

// Issue is the complete native issue record.
type Issue struct {
	Key              string   `json:"key"`
	Project          string   `json:"project"`
	Number           int      `json:"number"`
	Title            string   `json:"title"`
	Status           string   `json:"status" closedset:"issue_status"`
	Priority         *int     `json:"priority"`
	ResolvedPriority *int     `json:"resolved_priority"`
	PriorityFrom     *string  `json:"priority_from"`
	Rank             string   `json:"rank"`
	Labels           []string `json:"labels"`
	Parent           *string  `json:"parent"`
	BlockedBy        []string `json:"blocked_by"`
	Needs            []string `json:"needs"`
	IssueEligibility
	Advances               []IssueAdvance  `json:"advances"`
	AdvancesRevision       int64           `json:"advances_revision"`
	Assignee               *string         `json:"assignee"`
	Claim                  *IssueClaim     `json:"claim"`
	Components             IssueComponents `json:"components"`
	ExternalLinks          []ExternalLink  `json:"external_links"`
	Route                  *string         `json:"route"`
	Repo                   *string         `json:"repo"`
	ResolvedRepo           *string         `json:"resolved_repo"`
	DueDate                *string         `json:"due_date"`
	CreatedBy              *Actor          `json:"created_by"`
	CreatedAt              time.Time       `json:"created_at"`
	UpdatedAt              time.Time       `json:"updated_at"`
	ClosedAt               *time.Time      `json:"closed_at"`
	CancelledCloseSeq      int64           `json:"cancelled_close_seq,omitempty"`
	PrimaryArtifactID      string          `json:"primary_artifact_id"`
	VerificationArtifactID string          `json:"verification_artifact_id"`
	PlanArtifactID         string          `json:"plan_artifact_id"`
	// kept for one release: compat-objects
	DecisionsArtifactID string `json:"decisions_artifact_id"`
	LastSeq             int    `json:"last_seq"`
	RankRevision        *int64 `json:"rank_revision,omitempty"`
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
// To a reader who may not see that session, RouteStatus is RouteNoHolder.
type IssueRouteReach struct {
	RouteStatus       *string `json:"route_status"`
	RouteHolder       *string `json:"route_holder"`
	RouteStatusReason *string `json:"route_status_reason"`
}

//carry:part issues_model.go

//carry:part search_model.go

//carry:part platform_model.go

//carry:part issues_model.go

//carry:part asks_model.go

//carry:part issues_model.go

//carry:part architecture_model.go

// Artifact is an issue-attached document or binary blob, an unlinked project document, or a
// file an agent's conversation owns (SessionID set; IssueKey nil and Project empty, its RefKey
// `agent/<session id>/<slug>`).
type Artifact struct {
	ID        string            `json:"id"`
	IssueKey  *string           `json:"issue_key"`
	Project   string            `json:"project"`
	SessionID *string           `json:"session_id"`
	RefKey    string            `json:"ref_key"`
	Slug      string            `json:"slug"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Primary   bool              `json:"primary"`
	Role      string            `json:"role,omitempty"`
	CreatedBy Actor             `json:"created_by"`
	CreatedAt time.Time         `json:"created_at"`
	DeletedAt *time.Time        `json:"deleted_at,omitempty"`
	DeletedBy *Actor            `json:"deleted_by,omitempty"`
	Retired   bool              `json:"-"`
	Versions  []Version         `json:"versions"`
	Approval  *ArtifactApproval `json:"approval,omitempty"`
}

//carry:part documents_model.go

// ArtifactSlug is the slug Dispatch gives an artifact named name, the word its reference key and
// every `dispatch://.../artifact/<slug>` reference to it name: the name lower-cased, each run of
// other characters one dash, no dash at either end, and "artifact" for a name that leaves nothing.
// An upload's slug (api's NextArtifactSlug) and a priority's id taken from its title
// (priorityIDFromTitle) are spelled by it.
func ArtifactSlug(name string) string {
	var slug strings.Builder
	previousDash := false
	for _, r := range strings.ToLower(name) {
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

// RoleDocumentSlugs pairs each role a document plays (Artifact.Role) with the slug that names it:
// the one place the two spellings are written. Everything that asks what part a document plays is
// built from it — api's documentRole, which writes the role on a new row, the SQL predicates that
// hold a row to a role (documentRolePredicate), documentPlays, which asks the same of a row already
// read, and DocumentRoleOf, which names the part one row plays. Read it, never write it.
var RoleDocumentSlugs = map[string]string{
	ArtifactRoleVerification: "verification-md",
	ArtifactRolePlan:         "plan-md",
}

//carry:part documents_model.go

// ArtifactReview approves or requests changes to one version of a document. EventSeq is the
// sequence of the artifact.* event the review appended on its document's owner, nil
// for a review recorded before Dispatch kept it; the approval read returns it as
// ArtifactApproval.Seq, and the review list does not carry it.
type ArtifactReview struct {
	ID                  string    `json:"id"`
	ArtifactID          string    `json:"artifact_id"`
	Version             int       `json:"version"`
	State               string    `json:"state"`
	Kind                string    `json:"kind"`
	CarriesVersion      *int      `json:"carries_version"`
	Actor               Actor     `json:"actor"`
	ParentIssueKey      *string   `json:"parent_issue_key,omitempty"`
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
// The pass that completes an index that a write left appends one even where it publishes no link.
type ReferencesPublishedEventPayload struct {
	ArtifactID     string `json:"artifact_id"`
	Version        int    `json:"version"`
	VersionEventID *int64 `json:"version_event_id"`
}

//carry:part documents_model.go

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
	Issue           string                                `json:"issue"`
	CheckArtifactID *string                               `json:"check_artifact_id"`
	Repo            string                                `json:"repo"`
	Head            string                                `json:"head"`
	PullRequests    []int                                 `json:"pull_requests"`
	Checks          []string                              `json:"checks"`
	Check           *string                               `json:"check"`
	CheckVersion    *int                                  `json:"check_version"`
	State           *string                               `json:"state" enum:"yes,no,unknown"`
	Reason          string                                `json:"reason" enum:",fail,no_result,pass_and_fail,read_failed"`
	Roles           []string                              `json:"roles"`
	Results         []string                              `json:"results"`
	ResultSources   []contracts.DispatchCheckResultSource `json:"result_sources,omitempty"`
	CICase          string                                `json:"ci_case" enum:",success,failure,timed_out,action_required,startup_failure,stale,neutral,skipped,cancelled,job_recorded,not_completed,absent,no_head,github_unreadable,read_failed,not_started,ambiguous"`
	FailedCIRunIDs  []int64                               `json:"failed_ci_run_ids,omitempty"`
	Serial          int64                                 `json:"serial"`
	Quiet           bool                                  `json:"quiet,omitempty"`
}

// MarshalJSON writes each required list a writer left nil as [], never null: every reader of the event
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

//carry:part posts_model.go

//carry:part documents_model.go

// ArtifactBlock is an addressable document block and its byte range in canonical markdown. Table
// lists a table block's rows and cells; nil for every other block. Attributes is a typed block's
// attributes in the order its type declares them, which is the order its opening line writes
// them; a block of no declared type carries none. Embedding is where meaning search stands on
// the block (BlockEmbedded, BlockEmbeddingPending, BlockNotEmbedded), which the blocks route
// sets and nothing that only indexes blocks does.
type ArtifactBlock struct {
	ID            string                          `json:"id"`
	BlockID       string                          `json:"block_id,omitempty"`
	Type          string                          `json:"type"`
	From          int                             `json:"from"`
	To            int                             `json:"to"`
	Token         string                          `json:"token"`
	References    BlockReferences                 `json:"references"`
	Attributes    []blockwire.BlockAttributeValue `json:"attributes,omitempty"`
	Table         *BlockTable                     `json:"table,omitempty"`
	Embedding     string                          `json:"embedding,omitempty"`
	DescendantIDs []string                        `json:"-"`
}

//carry:part documents_model.go

// Version is an immutable artifact version.
type Version struct {
	Number    int       `json:"number"`
	Named     bool      `json:"named"`
	Summary   *string   `json:"summary"`
	Authors   []Actor   `json:"authors"`
	CreatedAt time.Time `json:"created_at"`
	Size      *int      `json:"size,omitempty"`
	MIME      *string   `json:"mime,omitempty"`
	SHA256    *string   `json:"sha256,omitempty"`
	Token     *string   `json:"token,omitempty"`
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
	ID              string             `json:"id"`
	IssueKey        *string            `json:"issue_key"`
	ArtifactID      *string            `json:"artifact_id"`
	BlockID         *string            `json:"block_id"`
	BlockArtifactID *string            `json:"-"`
	AnchorArtifact  *AskAnchorArtifact `json:"anchor_artifact,omitempty"`
	BlockArtifact   *AskBlockArtifact  `json:"block_artifact,omitempty"`
	Author          Actor              `json:"author"`
	Kind            string             `json:"kind"`
	Question        string             `json:"question"`
	Options         []AskOption        `json:"options"`
	Multiple        bool               `json:"multiple"`
	Urgency         string             `json:"urgency" closedset:"urgency"`
	Anchor          *Anchor            `json:"anchor"`
	AnchorPosition
	State             string             `json:"state" closedset:"ask_state"`
	Answer            *AskAnswer         `json:"answer"`
	Resolution        *AskResolution     `json:"resolution,omitempty"`
	OpenedEventID     *int64             `json:"opened_event_id,omitempty"`
	CreatedAt         time.Time          `json:"created_at"`
	ReferencedByCount *int               `json:"referenced_by_count,omitempty"`
	Revision          int                `json:"revision,omitempty"`
	EditedAt          *string            `json:"edited_at"`
	Approval          *AskApproval       `json:"approval,omitempty"`
	ApprovalArtifact  *AskAnchorArtifact `json:"approval_artifact,omitempty"`
	AskedOf           *string            `json:"asked_of"`
	AskedOfBy         *string            `json:"asked_of_by"`
	AskedOfAt         *time.Time         `json:"asked_of_at"`
	WaitingOn         string             `json:"waiting_on,omitempty"`
	WaitingOnPerson   string             `json:"waiting_on_person,omitempty"`
	Scope             TextScope          `json:"-"`
	Rewrite           *TextRewrite       `json:"rewrite,omitempty"`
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
	Urgency  string      `json:"urgency" closedset:"urgency"`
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
	AskID           string `json:"ask_id"`
	SessionID       string `json:"session_id"`
	By              Actor  `json:"by"`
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
// NoQuestion marks a payload read from a stored one whose question is absent or null.
// Under is the canonical dispatch:// address of the node of its issue's conversation tree an
// `ask.opened` names as the place its ask was written under, and empty on every other event.
type AskEventPayload struct {
	Ask
	NoQuestion bool `json:"-"`
	ReferenceChangesPayload
	Restored        bool     `json:"restored,omitempty"`
	Quiet           bool     `json:"quiet,omitempty"`
	ThreadLogins    []string `json:"thread_logins,omitzero"`
	ScopeArtifactID string   `json:"scope_artifact_id,omitempty"`
	ClearedBlockID  string   `json:"cleared_block_id,omitempty"`
	OrphanedBefore  *bool    `json:"orphaned_before,omitempty"`
	Under           string   `json:"under,omitempty"`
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
// comment's body (asking.Answer.Named): a reference inside code names nobody, a person is not
// told, and a reference no route reads names nobody. The outbox sends the event to each of them
// as it sends it to a follower, and every copy carries the list, the
// stand-in for an event the bus refused among them (it keeps this list whole, whatever
// its size: StandInFrame). Only a person's answer records them
// (asking.Asks.Answer, behind POST /api/v1/asks/{id}/answer and PUT /api/v2/asks/{id}/state), and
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
//
// NoTitle marks a payload read from a stored one whose title is absent or null, and
// NoResolvedPriority one that names no resolved_priority at all: null is an issue with none.
type IssueEventPayload struct {
	Issue
	NoTitle            bool `json:"-"`
	NoResolvedPriority bool `json:"-"`
	ReferenceChangesPayload
	Changed                  []string                `json:"changed,omitzero"`
	Reason                   *string                 `json:"reason,omitempty"`
	Ancestors                []string                `json:"ancestors,omitzero"`
	ThreadLogins             []string                `json:"thread_logins,omitzero"`
	Forced                   *ForcedCreate           `json:"forced,omitempty"`
	P0Role                   string                  `json:"p0_role,omitempty"`
	StatusRights             *bool                   `json:"status_rights,omitempty"`
	StatusRole               string                  `json:"status_role,omitempty"`
	LegionLabelChange        string                  `json:"legion_label_change,omitempty" enum:"added,removed"`
	WriteID                  string                  `json:"write_id,omitempty"`
	AcceptancePreviousStatus string                  `json:"acceptance_previous_status,omitempty"`
	ClosedByPerson           bool                    `json:"closed_by_person,omitempty"`
	Cause                    *IssueEventCause        `json:"cause,omitempty"`
	OpeningGitHubReference   *OpeningGitHubReference `json:"opening_github_reference,omitempty"`
	Close                    *IssueCloseMark         `json:"close,omitempty"`
	FinalClosedAt            bool                    `json:"-"`
}

// OpeningGitHubReference records the native import's original repository, number and verified kind.
type OpeningGitHubReference = report.OpeningGitHubReference

const (
	IssueCloseVerified = "verified"
	IssueCloseOrdinary = "ordinary"
	// IssueCloseCancelled identifies a reasoned close without verified delivery.
	IssueCloseCancelled = "cancelled"
)

type IssueCloseMark struct {
	Disposition string  `json:"disposition"`
	RequestID   *string `json:"request_id"`
	Actor       Actor   `json:"actor"`
	FoldedInto  string  `json:"folded_into,omitempty"`
	Reason      string  `json:"reason,omitempty"`
	ExpectedSeq int64   `json:"expected_sequence,omitempty"`
}

// IssueEventCauseRank is the kind of the cause of an issue.updated that a board move between
// equal neighbours appended on an issue of their run.
const IssueEventCauseRank = "rank"

// IssueEventCauseStatus is the kind of the cause of an event of an issue that a state write of
// another issue moved. The event's Reason was given on that other issue, so a reader who may not
// see it gets neither.
const IssueEventCauseStatus = "status"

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

// TakesOwnerClosedAt marks a supplemental closed snapshot that must use the row's final stamp.
func (p IssueEventPayload) TakesOwnerClosedAt() bool { return p.FinalClosedAt }

func (p IssueEventPayload) WithEligibility(unmet []string) any {
	p.IssueEligibility = NewIssueEligibility(unmet)
	return p
}

const IssueEligibilityChangedEventType = "issue.eligibility_changed"

type IssueEligibilityChangedEventPayload struct {
	Key string `json:"key"`
	IssueEligibility
}

func (p IssueEligibilityChangedEventPayload) WithEligibility(unmet []string) any {
	p.IssueEligibility = NewIssueEligibility(unmet)
	return p
}

// AskEditEventPayload is the full edited ask plus its prior mutable content, the actor who made
// the edit, and what the new question text moved in the reference graph. NoQuestion marks a payload
// read from a stored one whose question is absent or null.
type AskEditEventPayload struct {
	Ask
	NoQuestion bool `json:"-"`
	ReferenceChangesPayload
	Previous        AskEditPrevious `json:"previous"`
	EditedBy        Actor           `json:"edited_by"`
	Quiet           bool            `json:"quiet,omitempty"`
	Rewrite         *AskRewriteEdit `json:"rewrite,omitempty"`
	ScopeArtifactID string          `json:"scope_artifact_id,omitempty"`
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

// NewAskEditEventPayload builds the payload of an `ask.edited` event; scopeArtifactID is the ask's
// scope at the write (AskEventPayload.ScopeArtifactID).
func NewAskEditEventPayload(
	ask Ask,
	previous AskEditPrevious,
	editedBy Actor,
	changes ReferenceChanges,
	scopeArtifactID string,
) AskEditEventPayload {
	return AskEditEventPayload{
		Ask:                     ask,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
		Previous:                previous,
		EditedBy:                editedBy,
		ScopeArtifactID:         scopeArtifactID,
	}
}

//carry:part documents_model.go

// AskOption is an answer choice. ID is the id of the block this option is stored as - the part
// `dispatch://<key>/ask/<ask id>#b-<id>` names (refs.PlanAskParts) - which every read that shows
// an ask's options carries (asks.Reads) and no write accepts: a caller that sends an
// option back as it read it has its id emptied (asks/routes). Absent on a write's own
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
// event (outbox's payloadSummary) and the Inbox's reply row of an answer (api's answerReplyRows)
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

//carry:part documents_model.go

//carry:part posts_model.go

//carry:part agents_model.go

//carry:part posts_model.go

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
// one kind that carries DeclineDispatchWords, which asks.Resolution writes under it. It
// is a constant of this package because the four places that write or read it sit in three
// packages - the write of every resolution (asks), the decline route and the reminder of an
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
	// AddedAt is the time of the edit that added the mention, or on an agent's answer of the Retry
	// that did, nil on one the comment was written with. A comment's read gives it; an event and a
	// frame do not, since a listener withholds a direct post's frame that holds a member it does not
	// know.
	AddedAt *time.Time `json:"-"`
}

// AddressedTo is the one session or role the comment was sent to as a message is, "" where it was
// sent so to none or to several.
func (c Comment) AddressedTo() string {
	target := ""
	for index := range c.Deliveries {
		attempt := &c.Deliveries[index]
		if !attempt.QueuesUnknownSession || attempt.Target == target {
			continue
		}
		if target != "" {
			return ""
		}
		target = attempt.Target
	}
	return target
}

// WrittenTo is the party the comment was written to: the one mention it was written with, nil where
// it was written with none or with several. A thread's recipient is its first post's, whichever
// mentions an edit adds, as an edit never gave a message a target.
func (c Comment) WrittenTo() *string {
	var target *string
	for index := range c.Mentions {
		if c.Mentions[index].AddedAt != nil {
			continue
		}
		if target != nil {
			return nil
		}
		target = &c.Mentions[index].Target
	}
	return target
}

//carry:part posts_model.go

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
// rule for the window that the agents' answers read is measured over and its sessions
// (answerswindow.DeliveredPersonEvent and answerswindow.SessionsQuery), whose predicates test the
// type alone and so hold for every ask.resolved, and the predicate of the indexes below with its
// actor test (PersonWordsSQL). PersonWordsEvent is its Go reading. The
// predicates of the partial indexes on events that hold these events hold the same list in the
// same order, written out in their migrations, which Go cannot reach
// (events_person_words_with_declines, 20261111002444, events_person_words_destinations,
// 20261125131000, and events_person_words_published, 20261223090103): a change of this list is a
// new index too.
const PersonWordsEventTypesSQL = "('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')"

// PersonWordsSQL is the actor-and-type condition that the partial indexes PersonWordsEventTypesSQL's
// doc names share, over the events row named alias: a person's event of one of its types
// (events_person_words_published also requires published_at is not null). It answers false,
// never null, for an actor with no kind, since event_recipients.person_words is not null. A writer
// of that column takes the condition from here, so the rows of every writer agree, except store's
// catch-up pass (store.Store.CatchUpRecipients), which spells it in its own read and says why there.
func PersonWordsSQL(alias string) string {
	return "(" + alias + ".actor->>'kind' = 'user' and " + alias + ".type in " + PersonWordsEventTypesSQL + ") is true"
}

// PersonWordsEvent reports whether an event of eventType that an actor of actorKind wrote holds
// PersonWordsSQL's condition: a person's (actorKind "user") event of one of its types.
func PersonWordsEvent(actorKind, eventType string) bool {
	switch eventType {
	case "ask.answered", "comment.created", "message.created", "message.answered", "ask.resolved":
		return actorKind == "user"
	}
	return false
}

//carry:part posts_model.go

// CommentDelivery records one attempt to deliver a mention to its resolved session.
type CommentDelivery struct {
	CommentID    string    `json:"comment_id"`
	Target       string    `json:"target"`
	Attempt      int       `json:"attempt"`
	Delivery     string    `json:"delivery"`
	SessionID    *string   `json:"session_id"`
	EnvelopeID   *string   `json:"envelope_id"`
	Duplicate    bool      `json:"duplicate"`
	State        string    `json:"state"`
	Error        *string   `json:"error"`
	ResolveError *string   `json:"resolve_error"`
	ReplyID      *string   `json:"reply_id"`
	CreatedAt    time.Time `json:"created_at"`
	// RequestedBy is the actor whose write opened the attempt: the person who wrote a direct post
	// or retried a mention, or the session a bearer's Retry named. Absent on an attempt that records
	// nobody, which no take reads as a person's.
	RequestedBy *Actor `json:"requested_by,omitempty"`
	// AcceptedAt and AcceptedAs record that the attempt's session took a direct post as
	// AcceptedAs, "user_turn" (PUT /comments/{id}/deliveries/{attempt}/state). At most one attempt
	// of a comment is ever accepted.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedAs *string    `json:"accepted_as,omitempty"`
	// WithdrawnAt records that a Stop removed the post from the attempt's session queue.
	WithdrawnAt *time.Time `json:"withdrawn_at,omitempty"`
	// Urgency and ConnectedOnly are what the attempt's sends carry: the urgency a person set on a
	// direct post, and its ask that only a running session take it.
	Urgency       *string `json:"urgency,omitempty" closedset:"urgency"`
	ConnectedOnly bool    `json:"connected_only,omitempty"`
	// CommandOutcome is what the attempt's session reported of the command line the post held:
	// ran, refused or not_sent (SessionAnswerCommandOutcome).
	CommandOutcome       *SessionAnswerCommandOutcome `json:"command_outcome,omitempty"`
	QueuesUnknownSession bool                         `json:"-"`

	FirstTriedAt *time.Time `json:"first_tried_at,omitempty" description:"When Dispatch first tried to send this failed attempt; a try includes looking up the session. Left out where Dispatch never tried it, and wherever stopped_at is."`
	StoppedAt    *time.Time `json:"stopped_at,omitempty" description:"When Dispatch gave up sending this failed attempt. Left out where the attempt has not failed, where Dispatch had recorded it as sent or kept before it failed, and where Dispatch did not keep the time."`
}

// CommentAcceptedEventPayload is `comment.accepted`: the session an attempt of a direct post went
// to took the post as AcceptedAs. It is never a second `comment.delivery` receipt; the attempt's
// send still appends its own. DirectSessionID is the conversation's session, which owns the event.
type CommentAcceptedEventPayload struct {
	CommentID       string `json:"comment_id"`
	Attempt         int    `json:"attempt"`
	SessionID       string `json:"session_id"`
	AcceptedAs      string `json:"accepted_as"`
	Target          string `json:"target"`
	DirectSessionID string `json:"direct_session_id,omitempty"`
}

// CommentWithdrawnEventPayload is `comment.withdrawn`: a Stop removed the post from SessionID's
// queue, on the latest attempt to it. DirectSessionID is the session of the direct conversation
// the post is of, which owns the event where no issue and no document does; absent on an issue's
// or a document's comment.
type CommentWithdrawnEventPayload struct {
	CommentID       string `json:"comment_id"`
	Attempt         int    `json:"attempt"`
	SessionID       string `json:"session_id"`
	Target          string `json:"target"`
	TurnID          string `json:"turn_id"`
	DirectSessionID string `json:"direct_session_id,omitempty"`
}

//carry:part posts_model.go

// TextScope is the document one read named for the `#id`s of one comment's, ask's or message's
// text, for the reader of that read: the scope refs.ScopeColumn answered beside the text's row,
// by refs.ScopeOf's rules and that reader's visibility. It is metadata of one answer to one
// reader, so no stored row, event payload or frame of the bus carries it (`json:"-"` wherever it
// stands); a read shape writes it as its question_document member (NamedDocument).
//
// Written as a member it takes the three states a client reads: absent where no read named it
// (IsZero, read by `omitzero`), JSON null where the read named none, and the document's id as a
// string otherwise. It is a comparable value, so a read shape that embeds it compares as it did.
type TextScope struct {
	Named    bool
	Document string
}

// ScopeNamed is the scope a read answered for one text: document, the value of a scope column,
// nil where the column answered none.
func ScopeNamed(document *string) TextScope {
	if document == nil {
		return TextScope{Named: true}
	}
	return TextScope{Named: true, Document: *document}
}

// IsZero reports that no read named the scope, which `omitzero` leaves out of the object.
func (s TextScope) IsZero() bool {
	return !s.Named
}

// MarshalJSON writes a named scope: the document's id, or null where the read named none.
func (s TextScope) MarshalJSON() ([]byte, error) {
	if s.Document == "" {
		return []byte("null"), nil
	}
	return json.Marshal(s.Document)
}

// UnmarshalJSON reads a member a read wrote as named: null is none, a string the document's id.
// An absent member is never read, so it stays the zero value, not named.
func (s *TextScope) UnmarshalJSON(data []byte) error {
	var document *string
	if err := json.Unmarshal(data, &document); err != nil {
		return err
	}
	*s = ScopeNamed(document)
	return nil
}

// JSONSchemaBytes is the schema of the member (the OpenAPI reflector's RawExposer): the
// document's id or null. Absence is the member's json tag's to say.
func (TextScope) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type":["string","null"]}`), nil
}

// NamedDocument is the question_document member of a read shape that carries the text of a
// comment, an ask or a message: the id of the document a `#id` in that text resolves against for
// the reader of the read (TextScope), JSON null where it resolves against none for that reader.
// It is absent where no read named it - a write's answer, and an answer of a build before this
// member - so its three states are the three a client reads: a document, none, or not named. A
// read shape embeds it last, so the members before it keep their order.
type NamedDocument struct {
	QuestionDocument TextScope `json:"question_document,omitzero"`
}

// NamedDocumentOf is scope as a read shape writes it: absent where no read named it, null where
// the read named none, and the document's id otherwise.
func NamedDocumentOf(scope TextScope) NamedDocument {
	return NamedDocument{QuestionDocument: scope}
}

type Comment struct {
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	// DirectSessionID is the session whose direct conversation holds the comment: set on each of
	// its posts (its root, a reply in it, a broadcast's copy, a side question), the session's own
	// replies among them, and null on a comment of an issue or of a document. A comment has
	// exactly one of IssueKey, ArtifactID and DirectSessionID.
	DirectSessionID *string `json:"direct_session_id"`
	BroadcastID     *string `json:"broadcast_id"`
	Moved           bool    `json:"-"`
	Author          Actor   `json:"author"`
	Body            string  `json:"body"`
	Anchor          *Anchor `json:"anchor"`
	AnchorPosition
	ReplyTo        *string           `json:"reply_to"`
	Answers        *string           `json:"answers"`
	AskID          *string           `json:"ask_id"`
	Turn           *string           `json:"turn"`
	Resolved       bool              `json:"resolved"`
	ResolvedBy     *Actor            `json:"resolved_by"`
	ResolvedAt     *string           `json:"resolved_at"`
	EditedAt       *string           `json:"edited_at"`
	DeletedAt      *time.Time        `json:"deleted_at"`
	DeletedBy      *Actor            `json:"deleted_by"`
	Suggestion     *Suggestion       `json:"suggestion"`
	CreatedAt      time.Time         `json:"created_at"`
	Mentions       []Mention         `json:"mentions"`
	Deliveries     []CommentDelivery `json:"deliveries"`
	ReplyBlock     *ReplyBlock       `json:"reply_block"`
	RepliesToBlock *string           `json:"-"`
	// BroadcastPosition is a broadcast copy's place in the order its sender listed the sessions
	// (comments.broadcast_position), which a broadcast's read orders its copies by; nil on every
	// other comment. No answer carries it.
	BroadcastPosition *int `json:"-"`
	// AnswerTarget is the target of the attempt that the comment, a session's answer or its
	// follow-up, answers, which a message's answer was written to; nil on every other comment. Only a
	// message route reads it.
	AnswerTarget *string   `json:"-"`
	Scope        TextScope `json:"-"`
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
// words of that post, and QuoteWithheld then says that the reply stored a quote. Only the reads
// give it (api's replyBlockRead): an event's reply_block keeps to the fields of contracts' strict
// WrittenReplyBlockSchema.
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
	Scope      TextScope  `json:"-"`

	QuoteWithheld bool `json:"-"`
}

//carry:part graph_model.go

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

// ReferencedByCountKey is the wire key carrying how many graph_edges rows point at an ask. Ask
// struct tag, the issue detail's ask rows and the event payloads all spell it here,
// and model/reference_changes_test.go pins the spelling against the struct.
const ReferencedByCountKey = "referenced_by_count"

// ReferenceChangesPayload is the fields an event payload that reports reference changes carries,
// embedded so every payload spells them once. ReferencesChangedTruncated stays beside the kinds for a
// reader written before them, which falls back for every kind.
type ReferenceChangesPayload struct {
	ReferencesChanged               []ChangedReference `json:"references_changed,omitempty"`
	ReferencesChangedTruncated      bool               `json:"references_changed_truncated,omitempty"`
	ReferencesChangedTruncatedKinds []string           `json:"references_changed_truncated_kinds,omitempty"`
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
	return EventBodyWithin(body, contracts.DispatchEventBodyMax)
}

// EventBodyWithin is EventBody under a bound of its caller's, in UTF-16 units: the cut of an event
// that carries several texts under one share of contracts.DispatchEventBodyMax each
// (NodeChangedEventPayload).
func EventBodyWithin(body string, bound int) (string, bool) {
	head, cut := text.HeadUnits16(body, bound)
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
// NoBody marks a payload read from a stored one whose body is absent or null.
// Under is the canonical dispatch:// address of the node of its issue's conversation tree a
// `comment.created` names as the place its comment was written under, and empty on every
// other event and on a reply, which its reply fields place.
type CommentEventPayload struct {
	Comment
	NoBody             bool      `json:"-"`
	ReplyBlockProjects *[]string `json:"reply_block_projects,omitempty"`

	BodyTruncated            bool     `json:"body_truncated,omitempty"`
	ArtifactName             string   `json:"artifact_name"`
	ProjectKey               string   `json:"project_key,omitempty"`
	ArtifactSlug             string   `json:"artifact_slug,omitempty"`
	AskQuestion              string   `json:"ask_question,omitempty"`
	AskState                 string   `json:"ask_state,omitempty"`
	AskWaitingOn             string   `json:"ask_waiting_on,omitempty"`
	AskSessions              []string `json:"ask_sessions,omitzero"`
	ThreadRootID             string   `json:"thread_root_id,omitempty"`
	SuppressRoute            bool     `json:"suppress_route"`
	SuppressedRoute          string   `json:"suppressed_route,omitempty"`
	SuppressedRouteSessionID *string  `json:"suppressed_route_session_id,omitempty"`
	MentionsDecideRoutes     bool     `json:"mentions_decide_routes,omitempty"`
	ReferenceChangesPayload
	ThreadLogins   []string        `json:"thread_logins,omitzero"`
	RenamedVersion *RenamedVersion `json:"renamed_version,omitempty"`
	ClearedBlockID string          `json:"cleared_block_id,omitempty"`
	OrphanedBefore *bool           `json:"orphaned_before,omitempty"`
	Under          string          `json:"under,omitempty"`
}

//carry:part posts_model.go

// Message is a short update, optionally linked to an issue and threaded under another message.
type Message struct {
	ID             string            `json:"id"`
	IssueKey       *string           `json:"issue_key"`
	Author         Actor             `json:"author"`
	Body           string            `json:"body"`
	Target         *string           `json:"target"`
	InReplyTo      *string           `json:"in_reply_to"`
	BroadcastID    *string           `json:"broadcast_id"`
	CreatedAt      time.Time         `json:"created_at"`
	EditedAt       *time.Time        `json:"edited_at"`
	DeletedAt      *time.Time        `json:"deleted_at"`
	DeletedBy      *Actor            `json:"deleted_by"`
	Deliveries     []MessageDelivery `json:"deliveries"`
	ReplyBlock     *ReplyBlock       `json:"reply_block"`
	RepliesToBlock *string           `json:"-"`
	Scope          TextScope         `json:"-"`
}

//carry:part posts_model.go

// MessageEventPayload wraps a Message with the reply target's body preview (first 160
// characters, ReplyBody), or the preview of the block it names (ReplyBlock), so a reply can
// render "re: <preview>" without a second lookup. A reply's message.deleted carries neither
// preview: no ReplyBody, and the ReplyBlock with its routing fields and no text, since a delete
// event carries no text of another post. NoBody marks a payload read from a stored one whose body
// is absent or null.
type MessageEventPayload struct {
	Message
	NoBody        bool   `json:"-"`
	BodyTruncated bool   `json:"body_truncated,omitempty"`
	ReplyBody     string `json:"reply_body,omitempty"`
	ThreadTarget  string `json:"thread_target,omitempty"`
	ReferenceChangesPayload
	ThreadLogins []string `json:"thread_logins,omitzero"`
}

// UserAgentStateEventPayload is `user_agent_state.updated`: one viewer's Clear or read mark on
// one session's conversation changed. It names the viewer so their other open tabs and devices
// refresh their unread badge; like the other issue-less conversation events it is owned by the
// session, so it is ordered with that session's messages.
type UserAgentStateEventPayload struct {
	Login     string `json:"login"`
	SessionID string `json:"session_id"`
}

//carry:part priorities_model.go

const ControllerFeedEventType = "controller.feed"

//carry:part posts_model.go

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
	State     string `json:"state"`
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

//carry:part legion_model.go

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
// in its row: `handoff.recorded`'s `waits_for` (HandoffRecordedEventPayload) and
// `result.recorded`'s `request_id`, `attempt_id` and `ran` (CheckResultEventPayload). A build that
// adds none says so with an empty list rather than none, so a reader tells it from a build of an
// earlier release.
var RecordEventFields = []string{"handoff.recorded:waits_for", "result.recorded:request_id", "result.recorded:attempt_id", "result.recorded:ran"}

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
// move it with no event of this run's own. While a project is private, a reader who does not see
// every project gets in its place the run's place at the read among the runs the reader sees, and
// a listener, which cannot count them, leaves it out.
type StepRecordedEventPayload struct {
	StepRecord
	Changed []string `json:"changed"`
}

//carry:part legion_model.go

// PlanRecordedEventPayload is `plan.recorded`: one write of the plan of one run of an issue. It
// carries the recorded plan fields (PlanRecord), and Changed, each field of the
// plan that write set, named as the plan names it and in the order the store states them; the
// first write of a plan names `issue` among them. A write that sets no field of the plan appends
// no event, so a write sent again, or one of a version at or below the one the plan holds, is none.
type PlanRecordedEventPayload struct {
	PlanRecord
	Changed []string `json:"changed"`
}

//carry:part legion_model.go

//carry:part graph_model.go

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
// loader for (refs.ResolvesNodeKind) - and the OpenAPI document closes it over them: a kind a later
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
// and tuple store holds for it (graphstore.StateLive and its siblings; graphstore.VisibilityProject or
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
	NamedDocument
	Frames []GraphFrame `json:"frames,omitempty"`
}

//carry:part graph_model.go

// GraphExcerpt is the text shown for an edge: the block containing a document mention (with its
// block id), or the head of the other node's own text.
type GraphExcerpt struct {
	BlockID string `json:"block_id,omitempty"`
	Text    string `json:"text"`
}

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

// DocumentRead is one person's last read version of a document: null when they have read none.
type DocumentRead struct {
	ArtifactID string     `json:"artifact_id"`
	Version    *int       `json:"version"`
	ReadAt     *time.Time `json:"read_at"`
}

// Event is the immutable event-log record for a Dispatch mutation.
type Event struct {
	ID             int64                      `json:"id"`
	IssueKey       *string                    `json:"issue_key"`
	ArtifactID     *string                    `json:"artifact_id"`
	ProjectKey     *string                    `json:"-"`
	Project        string                     `json:"project"`
	Seq            int                        `json:"seq"`
	Type           string                     `json:"type"`
	Actor          Actor                      `json:"actor"`
	Notify         bool                       `json:"notify"`
	CreatedAt      time.Time                  `json:"created_at"`
	Payload        any                        `json:"payload"`
	Trees          map[string]json.RawMessage `json:"trees,omitempty"`
	Scope          TextScope                  `json:"-"`
	QuotedAskScope TextScope                  `json:"-"`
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
const IssueStatusTriage = contracts.IssueStatusTriage

// IssueStatuses is the canonical Legion issue lifecycle.
var IssueStatuses = contracts.IssueStatuses()

//carry:part priorities_model.go

// IsIssueStatus reports whether status belongs to the Legion lifecycle.
func IsIssueStatus(status string) bool {
	return contracts.IsIssueStatus(status)
}

// RoleRoutePattern and SessionRoutePattern are the two forms of an issue's delivery route, each
// with its name or id as the one group: the one text of the rule that ParseRoute compiles and that
// SQL reads with `substring(route from <pattern>)`.
const (
	RoleRoutePattern    = `^role:([a-z0-9-]+)$`
	SessionRoutePattern = `^session:([A-Za-z0-9_-]+)$`
)

var (
	roleRoutePattern    = regexp.MustCompile(RoleRoutePattern)
	sessionRoutePattern = regexp.MustCompile(SessionRoutePattern)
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

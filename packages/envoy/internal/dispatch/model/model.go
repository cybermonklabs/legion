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
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/fold"
)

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

const ScopeLegionStatus = oauthwire.ScopeLegionStatus

var Scopes = []string{ScopePerson, ScopeApprove, ScopeP0, ScopeSettings, ScopeIssueCreate}

const ScopeRead = "read"

var ReadTokenScopes = []string{ScopeRead, ScopePerson}

type ActorAct struct {
	Session       string   `json:"session,omitempty"`
	SessionProven bool     `json:"session_proven,omitempty"`
	TokenID       string   `json:"token_id,omitempty"`
	TokenName     string   `json:"token_name,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	Run           string   `json:"run,omitempty"`
}

const ActAgentCommandBar = "command-bar"

func (a *ActorAct) Holds(scope string) bool {
	return a == nil || slices.Contains(a.Scopes, scope)
}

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
	ResultsOnly          bool
	CI                   *oauthwire.Run
	ServiceAccount       bool
	ServiceAccountIssuer string
}

func (c *Credential) Holds(scope string) bool {
	return c != nil && slices.Contains(c.Scopes, scope)
}

func (c *Credential) IsPerson() bool {
	return c.Holds(ScopePerson) && !c.PersonPod
}

var browserCredential = &Credential{Scopes: Scopes}

func BrowserActor(login string) Actor {
	return Actor{Kind: "user", ID: login, Credential: browserCredential}
}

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

func (a Actor) Recorded() Actor {
	a.Credential = nil
	a.Viewer = nil
	return a
}

func (a Actor) Reader() Actor {
	a.Credential = nil
	return a
}

type socketReaderKey struct{}

func WithSocketReader(ctx context.Context, reader Actor) context.Context {
	return context.WithValue(ctx, socketReaderKey{}, reader)
}

func SocketReader(ctx context.Context) (Actor, bool) {
	reader, ok := ctx.Value(socketReaderKey{}).(Actor)
	return reader, ok
}

var DeliveryRankCutoverActor = Actor{Kind: "system", ID: "delivery-rank-cutover"}

type MemberKind string

const (
	MemberNone       MemberKind = ""
	MemberFull       MemberKind = "full"
	MemberRestricted MemberKind = "restricted"
)

var MemberKinds = []MemberKind{MemberFull, MemberRestricted}

type Member struct {
	Email      string `json:"email"`
	MemberKind string `json:"member_kind" enum:"full,restricted"`
}

type Viewer struct {
	Person, Session string
	Restricted      bool
	Open            bool
	All             bool
	Sees            []string
	AnyPrivate      bool
	Lists           []string
}

var ServerViewer = &Viewer{Open: true, All: true}

var ServerReader = Actor{Viewer: ServerViewer}

func (a Actor) SameAs(other Actor) bool {
	if a.Kind != other.Kind {
		return false
	}
	if a.Kind == "user" {
		return sameLogin(a.ID, other.ID)
	}
	return a.ID == other.ID
}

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

func CanonicalLogin(login string) string {
	return fold.Login(login)
}

type ActorOrigin struct {
	Host         string `json:"host,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Tmux         string `json:"tmux,omitempty"`
	Pane         string `json:"pane,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

type AgentToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Scopes     []string   `json:"scopes"`
	Projects   []string   `json:"projects"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
}

type Anchor struct {
	ArtifactID string  `json:"artifact_id"`
	BlockID    *string `json:"block_id"`
	MarkID     string  `json:"mark_id"`
	Version    int     `json:"version"`
	Quote      string  `json:"quote"`
	Orphaned   bool    `json:"orphaned"`
}

func DecodeAnchor(data []byte, anchor *Anchor) error {
	err := json.Unmarshal(data, anchor)
	if err == nil {
		return nil
	}
	var wrongType *json.UnmarshalTypeError
	if !errors.As(err, &wrongType) || wrongType.Field != "artifact_id" {
		return err
	}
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

type AnchorInput struct {
	Artifact   string  `json:"artifact" required:"true"`
	Quote      *string `json:"quote,omitempty"`
	Occurrence *int    `json:"occurrence,omitempty"`
	MarkID     *string `json:"mark_id,omitempty"`
}

type Project struct {
	Key            string    `json:"key"`
	Name           string    `json:"name"`
	OpenAsks       int       `json:"open_asks"`
	GatedSteps     []string  `json:"gated_steps"`
	DefaultRepo    *string   `json:"default_repo,omitempty"`
	ProvenSessions bool      `json:"proven_sessions"`
	RankRevision   *int64    `json:"rank_revision,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

func (p Project) WithRankRevision(revision *int64) any {
	p.RankRevision = revision
	return p
}

type ProjectCreatedPayload struct {
	Project
	Visibility string `json:"visibility" enum:"public,private"`
}

func (p ProjectCreatedPayload) WithRankRevision(revision *int64) any {
	p.RankRevision = revision
	return p
}

const (
	ProjectPublic  = "public"
	ProjectPrivate = "private"
)

var ProjectVisibilities = []string{ProjectPublic, ProjectPrivate}

type ProjectAccess struct {
	Project                string     `json:"project"`
	Owner                  string     `json:"owner"`
	Visibility             string     `json:"visibility" enum:"public,private"`
	People                 []string   `json:"people"`
	Groups                 []string   `json:"groups"`
	SlackChannels          []string   `json:"slack_channels"`
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
	NotSignedIn            []string   `json:"not_signed_in"`
}

// AccessGroup is a named list of full members that an access list can name: its one owner, the
// full member who made it or was given it, and its members, sorted and never null.
type AccessGroup struct {
	Name        string   `json:"name"`
	Owner       string   `json:"owner"`
	Members     []string `json:"members"`
	NotSignedIn []string `json:"not_signed_in"`
}

// MaxGroupsPerOwner is how many groups one owner holds at most: a write that would make, or give
// them, one more is refused (access.PutGroup).
const MaxGroupsPerOwner = 100

type AccessGroupPage struct {
	Groups []AccessGroup `json:"groups"`
	Next   string        `json:"next,omitempty"`
}

type AccessAnswer struct {
	Project                string     `json:"project"`
	Visibility             string     `json:"visibility" enum:"public,private"`
	Owner                  string     `json:"owner"`
	Person                 string     `json:"person"`
	MemberKind             string     `json:"member_kind" enum:"full,restricted,none"`
	Visible                bool       `json:"visible"`
	SlackChannels          []string   `json:"slack_channels"`
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
	Holder                 *bool      `json:"holder,omitempty"`
}

type PrivateProjectChannels struct {
	Project                string     `json:"project"`
	SlackChannels          []string   `json:"slack_channels" nullable:"false"`
	SlackChannelsChangedAt *time.Time `json:"slack_channels_changed_at"`
}

type PersonAnswer struct {
	Person       string     `json:"person"`
	MemberKind   string     `json:"member_kind" enum:"full,restricted,none"`
	Holder       *bool      `json:"holder,omitempty"`
	Held         *bool      `json:"held,omitempty"`
	AsOf         time.Time  `json:"as_of"`
	NotHeldUntil *time.Time `json:"not_held_until,omitempty"`
}

const (
	MemberAnswerFull       = string(MemberFull)
	MemberAnswerRestricted = string(MemberRestricted)
	MemberAnswerNone       = "none"
)

type ProjectAccessEventPayload struct {
	Project      string `json:"project"`
	Change       string `json:"change"`
	Visibility   string `json:"visibility" enum:"public,private"`
	RankRevision *int64 `json:"rank_revision,omitempty"`
}

func (p ProjectAccessEventPayload) WithRankRevision(revision *int64) any {
	p.RankRevision = revision
	return p
}

const (
	AccessOwnerChanged      = "owner"
	AccessVisibilityChanged = "visibility"
	AccessPersonAdded       = "person_added"
	AccessPersonRemoved     = "person_removed"
	AccessGroupAdded        = "group_added"
	AccessGroupRemoved      = "group_removed"
	// AccessSlackChannelsChanged is a write of the project's Slack channels.
	AccessSlackChannelsChanged = "slack_channels"
)

type AccessGroupEventPayload struct {
	Name   string `json:"name"`
	Change string `json:"change"`
}

const (
	AccessGroupCreated = "created"
	AccessGroupUpdated = "updated"
	AccessGroupDeleted = "deleted"
)

const GitHubRepositoryInvalidatedEvent = "github_repository.invalidated"

type GitHubRepositoryInvalidatedEventPayload struct {
	RepositoryIDs   []string `json:"repository_ids"`
	EveryRepository bool     `json:"every_repository"`
}

const (
	GatedStepCriteria = "criteria"
	GatedStepSpec     = "spec"
)

var GatedStepsKnown = []string{GatedStepCriteria, GatedStepSpec}

type PriorityWork struct {
	ByStatus        map[string]int `json:"by_status"`
	Claimed         int            `json:"claimed"`
	OpenAsks        int            `json:"open_asks"`
	ClosedLast7Days int            `json:"closed_last_7_days"`
	NewestEventAt   *time.Time     `json:"newest_event_at"`
}

type WorkUnderNoPriority struct {
	Count     int             `json:"count"`
	ByProject map[string]int  `json:"by_project"`
	Issues    []PriorityIssue `json:"issues"`
}

type PriorityWorkParked struct {
	Count      int             `json:"count"`
	ByPriority map[string]int  `json:"by_priority"`
	Issues     []PriorityIssue `json:"issues"`
}

type PriorityIssue struct {
	Key       string         `json:"key"`
	Title     string         `json:"title"`
	Project   string         `json:"project"`
	Status    string         `json:"status"`
	Assignee  *string        `json:"assignee"`
	Claim     *IssueClaim    `json:"claim"`
	ChangedAt time.Time      `json:"changed_at"`
	Advances  []IssueAdvance `json:"advances"`
	MovedAt   *time.Time     `json:"moved_at"`
	MovedBy   *Actor         `json:"moved_by"`
}

type ArchitectureSource struct {
	Project        string     `json:"project"`
	ID             int64      `json:"-"`
	Repo           string     `json:"repo"`
	Branch         string     `json:"branch"`
	Enabled        bool       `json:"enabled"`
	InstallationID int64      `json:"-"`
	CreatedBy      Actor      `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	LastSyncAt     *time.Time `json:"last_sync_at"`
	LastCommit     *string    `json:"last_commit"`
	LastError      *string    `json:"last_error"`
	LastTreeSha    *string    `json:"-"`
	Components     int        `json:"components"`
}

type ExternalLink struct {
	URL  string `json:"url"`
	Kind string `json:"kind,omitempty"`
}

type IssueComponents struct {
	Mode          string   `json:"mode"`
	IDs           []string `json:"ids"`
	Unknown       []string `json:"unknown"`
	Reason        *string  `json:"reason"`
	InheritedFrom *string  `json:"inherited_from"`
}

type IssueClaim struct {
	Actor Actor     `json:"actor"`
	At    time.Time `json:"at"`
}

type IssueClaimEventPayload struct {
	Key          string      `json:"key"`
	Status       string      `json:"status"`
	Repo         *string     `json:"repo"`
	ResolvedRepo *string     `json:"resolved_repo"`
	Claim        *IssueClaim `json:"claim"`
	Previous     *IssueClaim `json:"previous_claim,omitempty"`
	Reason       string      `json:"reason"`
	Ancestors    []string    `json:"ancestors,omitzero"`
}

type ProgressCount struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

type IssueProgress struct {
	Tasks    *ProgressCount `json:"tasks"`
	Children *ProgressCount `json:"children"`
}

type IssueAdvance struct {
	ID        string `json:"id"`
	Inherited bool   `json:"inherited"`
}

type Issue struct {
	Key                    string          `json:"key"`
	Project                string          `json:"project"`
	Number                 int             `json:"number"`
	Title                  string          `json:"title"`
	Status                 string          `json:"status"`
	Priority               *int            `json:"priority"`
	ResolvedPriority       *int            `json:"resolved_priority"`
	PriorityFrom           *string         `json:"priority_from"`
	Rank                   string          `json:"rank"`
	Labels                 []string        `json:"labels"`
	Parent                 *string         `json:"parent"`
	BlockedBy              []string        `json:"blocked_by"`
	Needs                  []string        `json:"needs"`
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
	PrimaryArtifactID      string          `json:"primary_artifact_id"`
	VerificationArtifactID string          `json:"verification_artifact_id"`
	PlanArtifactID         string          `json:"plan_artifact_id"`
	// kept for one release: compat-objects
	DecisionsArtifactID string `json:"decisions_artifact_id"`
	LastSeq             int    `json:"last_seq"`
	RankRevision        *int64 `json:"rank_revision,omitempty"`
}

const (
	// RouteLive is a role whose holder is live, or a routed session that is live.
	RouteLive = "live"
	// RouteHolderUnresponsive is a role whose holder, or a routed session that, is past the
	// listener's live window and inside its gone horizon: it has missed heartbeats, it has not
	// ended, and it still holds its role and its claims. The route reaches it - a message is
	// stored for it and waits - so it is told apart from RouteLive, never folded into
	// RouteNoHolder (dispatch://INFRA-392).
	RouteHolderUnresponsive = "holder_unresponsive"
	// RouteNoHolder is a role nobody holds (unclaimed, or its holder gone), or a session the
	// registry holds no live or unresponsive record of.
	RouteNoHolder = "no_holder"
	// RouteUnknown is a route read while the listener gave no list to judge it by; it is never
	// read as live, nor as no_holder.
	RouteUnknown = "unknown"
)

const (
	// RouteReasonRefilling is a listener that answered its refilling 503: its copy of the agent
	// list cannot be served yet, so a missing row there says nothing about the route.
	RouteReasonRefilling = "refilling"
	// RouteReasonUnreachable is a listener that is not configured, did not answer in time, or
	// failed in any other way.
	RouteReasonUnreachable = "unreachable"
)

type IssueRouteReach struct {
	RouteStatus       *string `json:"route_status"`
	RouteHolder       *string `json:"route_holder"`
	RouteStatusReason *string `json:"route_status_reason"`
}

const ClaimHolderUnknown = "unknown"

type IssueClaimLiveness struct {
	HolderState *string    `json:"holder_state"`
	LastSeen    *time.Time `json:"last_seen"`
	TakeableAt  *time.Time `json:"takeable_at"`
}

type SearchOwner struct {
	Kind       string `json:"kind" enum:"issue,document"`
	Key        string `json:"key,omitempty"`
	Title      string `json:"title,omitempty"`
	Status     string `json:"status,omitempty"`
	Project    string `json:"project,omitempty"`
	Slug       string `json:"slug,omitempty"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Name       string `json:"name,omitempty"`
}

type SearchArtifact struct {
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type SearchIssue struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type SearchQueryReading struct {
	Operators []string `json:"operators"`
	Broadened bool     `json:"broadened"`
}

type SearchFilters struct {
	Project      string `json:"project,omitempty"`
	Status       string `json:"status,omitempty"`
	Author       string `json:"author,omitempty"`
	UpdatedSince string `json:"updated_since,omitempty"`
}

type SearchCoverage struct {
	Identity   *string                    `json:"identity"`
	Place      *string                    `json:"place"`
	Model      *string                    `json:"model"`
	Total      SearchCoverageCounts       `json:"total"`
	Kinds      SearchCoverageKinds        `json:"kinds"`
	NotIndexed []SearchCoverageNotIndexed `json:"not_indexed"`
}

type SearchCoverageKinds struct {
	Issue         SearchCoverageCounts `json:"issue"`
	DocumentBlock SearchCoverageCounts `json:"document_block"`
	CommentBlock  SearchCoverageCounts `json:"comment_block"`
	MessageBlock  SearchCoverageCounts `json:"message_block"`
	AskPart       SearchCoverageCounts `json:"ask_part"`
}

type SearchCoverageNotIndexed struct {
	Kind  string `json:"kind"`
	Items int64  `json:"items"`
}

type SearchCoverageCounts struct {
	Items                int64  `json:"items"`
	Current              int64  `json:"current"`
	Lacking              int64  `json:"lacking"`
	Failed               int64  `json:"failed"`
	OldestLackingSeconds *int64 `json:"oldest_lacking_seconds"`
}

type DispatchLimits struct {
	BlockUnits           int   `json:"block_units"`
	ItemBlocks           int   `json:"item_blocks"`
	AskOptions           int   `json:"ask_options"`
	AskUnits             int   `json:"ask_units"`
	AskQuestionUnits     int   `json:"ask_question_units" description:"Maximum length in UTF-16 code units of a question submitted to an ask creation endpoint."`
	ApprovalSummaryUnits int   `json:"approval_summary_units" description:"Maximum length in UTF-16 code units of a summary submitted to an approval request endpoint."`
	EventBodyUnits       int   `json:"event_body_units"`
	RequestBytes         int64 `json:"request_bytes"`
	DocumentBytes        int   `json:"document_bytes"`
	HandoffBytes         int   `json:"handoff_bytes"`
}

type DuplicateCandidate struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	Snippet     string `json:"snippet"`
	SharedTerms int    `json:"shared_terms"`
	Href        string `json:"href"`
}

type RelatedAsk struct {
	State string `json:"state" enum:"open,answered,resolved"`
}

type RelatedChecksReport struct {
	Project            *string            `json:"project"`
	SourceKind         *string            `json:"source_kind"`
	From               *time.Time         `json:"from"`
	To                 *time.Time         `json:"to"`
	Total              int                `json:"total"`
	BySourceKind       map[string]int     `json:"by_source_kind"`
	ByOutcome          map[string]int     `json:"by_outcome"`
	BySearch           map[string]int     `json:"by_search"`
	ByReason           map[string]int     `json:"by_reason"`
	Completed          int                `json:"completed"`
	SkippedForTime     int                `json:"skipped_for_time"`
	OtherProjectOffers int                `json:"other_project_offers"`
	KeywordMS          RelatedCheckTiming `json:"keyword_ms"`
	TotalMS            RelatedCheckTiming `json:"total_ms"`
}

type RelatedCheckTiming struct {
	Count     int  `json:"count"`
	P50       *int `json:"p50"`
	P95       *int `json:"p95"`
	Max       *int `json:"max"`
	Over300MS int  `json:"over_300ms"`
}

type NearCopyCheck struct {
	ID          string                   `json:"id"`
	CreatedAt   time.Time                `json:"created_at"`
	Project     string                   `json:"project"`
	ActorKind   string                   `json:"actor_kind"`
	ActorID     string                   `json:"actor_id"`
	Outcome     string                   `json:"outcome" enum:"refused,forced,nudged,passed,not_made"`
	Reason      *string                  `json:"reason" enum:"bound,failed,unrecorded"`
	Force       bool                     `json:"force"`
	Title       string                   `json:"title"`
	Spec        *string                  `json:"spec,omitempty"`
	SpecSHA256  string                   `json:"spec_sha256"`
	Parent      *string                  `json:"parent"`
	Issue       *string                  `json:"issue"`
	Candidates  []NearCopyCheckCandidate `json:"candidates"`
	RefuseScore float64                  `json:"refuse_score"`
	NudgeScore  float64                  `json:"nudge_score"`
	BuildCommit *string                  `json:"build_commit"`
	ReadMS      *int                     `json:"read_ms"`
	ReadStage   *string                  `json:"read_stage" enum:"connect,terms,keys,score"`
}

type NearCopyCheckCandidate struct {
	Key   string  `json:"key"`
	Title string  `json:"title"`
	Score float64 `json:"score"`
}

type NearCopyChecksPage struct {
	Project   string          `json:"project"`
	From      *time.Time      `json:"from"`
	To        *time.Time      `json:"to"`
	Checks    []NearCopyCheck `json:"checks"`
	NextAfter *string         `json:"next_after"`
}

type IssueChild struct {
	Key           string         `json:"key"`
	Title         string         `json:"title"`
	Status        string         `json:"status"`
	SubtreeDone   int            `json:"subtree_done"`
	SubtreeTotal  int            `json:"subtree_total"`
	ActiveAt      time.Time      `json:"active_at"`
	ExternalLinks []ExternalLink `json:"external_links"`
	Needs         []string       `json:"needs,omitempty"`
	Blockers      []IssueBlocker `json:"blockers" nullable:"false"`
	Claim         *IssueClaim    `json:"claim,omitempty"`
}

type IssueBlocker struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type ArchitectureTree struct {
	Sources          []ArchitectureTreeSource    `json:"sources"`
	Totals           ArchitectureTreeTotals      `json:"totals"`
	Components       []ArchitectureTreeComponent `json:"components"`
	Unassigned       []ArchitectureTreeIssueRef  `json:"unassigned"`
	NotArchitectural []ArchitectureTreeNone      `json:"not_architectural"`
	RetiredLinks     []ArchitectureTreeRetired   `json:"retired_links"`
}

type ArchitectureTreeSource struct {
	Repo       string     `json:"repo"`
	Branch     string     `json:"branch"`
	LastCommit *string    `json:"last_commit"`
	LastSyncAt *time.Time `json:"last_sync_at"`
	LastError  *string    `json:"last_error"`
}

type ArchitectureTreeTotals struct {
	IssuesDone            int `json:"issues_done"`
	IssuesTotal           int `json:"issues_total"`
	Unassigned            int `json:"unassigned"`
	NotArchitectural      int `json:"not_architectural"`
	ComponentsWithoutWork int `json:"components_without_work"`
	RetiredLinks          int `json:"retired_links"`
}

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

type ArchitectureTreeIssue struct {
	Key              string         `json:"key"`
	Title            string         `json:"title"`
	Status           string         `json:"status"`
	Priority         *int           `json:"priority"`
	ResolvedPriority *int           `json:"resolved_priority"`
	PriorityFrom     *string        `json:"priority_from"`
	Parent           *string        `json:"parent"`
	ExternalLinks    []ExternalLink `json:"external_links"`
	UpdatedAt        time.Time      `json:"updated_at"`
	Attached         string         `json:"attached"`
	Via              *string        `json:"via,omitempty"`
}

type ArchitectureTreeIssueRef struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

type ArchitectureTreeNone struct {
	Key           string  `json:"key"`
	Title         string  `json:"title"`
	Status        string  `json:"status"`
	Reason        string  `json:"reason"`
	InheritedFrom *string `json:"inherited_from"`
}

type ArchitectureTreeRetired struct {
	Key    string   `json:"key"`
	Title  string   `json:"title"`
	Status string   `json:"status"`
	IDs    []string `json:"ids"`
}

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

const (
	ArtifactRoleVerification = "verification"
	ArtifactRolePlan         = "plan"
)

var ArtifactRoles = []string{ArtifactRoleVerification, ArtifactRolePlan}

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

var RoleDocumentSlugs = map[string]string{
	ArtifactRoleVerification: "verification-md",
	ArtifactRolePlan:         "plan-md",
}

func RoleOfDocumentSlug(slug string) string {
	for role, named := range RoleDocumentSlugs {
		if named == slug {
			return role
		}
	}
	return ""
}

type ArtifactReview struct {
	ID                  string    `json:"id"`
	ArtifactID          string    `json:"artifact_id"`
	Version             int       `json:"version"`
	State               string    `json:"state"`
	Kind                string    `json:"kind"`
	CarriesVersion      *int      `json:"carries_version"`
	Actor               Actor     `json:"actor"`
	Reason              *string   `json:"reason"`
	AskID               *string   `json:"ask_id"`
	CreatedAt           time.Time `json:"created_at"`
	ContentSHA256       *string   `json:"content_sha256"`
	ContentSHA256Source *string   `json:"content_sha256_source"`
	EventSeq            *int64    `json:"-"`
}

type ArtifactApproval struct {
	State               string                `json:"state"`
	LatestVersion       int                   `json:"latest_version"`
	Version             *int                  `json:"version,omitempty"`
	By                  *Actor                `json:"by,omitempty"`
	At                  *string               `json:"at,omitempty"`
	Seq                 *int64                `json:"seq,omitempty"`
	Reason              *string               `json:"reason,omitempty"`
	AskID               *string               `json:"ask_id,omitempty"`
	ContentSHA256       *string               `json:"content_sha256,omitempty"`
	ContentSHA256Source *string               `json:"content_sha256_source,omitempty"`
	RequestedBy         *Actor                `json:"requested_by,omitempty"`
	WaitingOn           string                `json:"waiting_on,omitempty"`
	Kind                string                `json:"kind,omitempty"`
	CarriesVersion      *int                  `json:"carries_version"`
	Documents           []AskApprovalDocument `json:"documents,omitempty"`
	DocumentsUnknown    bool                  `json:"-"`
}

type ReferencesPublishedEventPayload struct {
	ArtifactID     string `json:"artifact_id"`
	Version        int    `json:"version"`
	VersionEventID *int64 `json:"version_event_id"`
}

type ArtifactReviewEventPayload struct {
	ArtifactID          string  `json:"artifact_id"`
	Name                string  `json:"name"`
	Version             int     `json:"version"`
	Kind                string  `json:"kind"`
	CarriesVersion      *int    `json:"carries_version"`
	Actor               Actor   `json:"actor"`
	Reason              *string `json:"reason"`
	AskID               *string `json:"ask_id"`
	ContentSHA256       *string `json:"content_sha256,omitempty"`
	ContentSHA256Source *string `json:"content_sha256_source,omitempty"`
}

const DocumentRetiredEventType = "document.retired"

type DocumentRetiredEventPayload struct {
	ArtifactID         string              `json:"artifact_id"`
	RefKey             string              `json:"ref_key"`
	Name               string              `json:"name"`
	Role               string              `json:"role,omitempty"`
	Reason             string              `json:"reason"`
	SupersededApproval *SupersededApproval `json:"superseded_approval"`
	VersionsThrough    int64               `json:"versions_through"`
}

type SupersededApproval struct {
	ReviewID        string `json:"review_id"`
	ApprovedVersion int    `json:"approved_version"`
	CarriesVersion  *int   `json:"carries_version"`
	ApprovedBy      Actor  `json:"approved_by"`
	Kind            string `json:"kind"`
}

const (
	CheckBasisNamed       = "named"
	CheckBasisPullRequest = "pull_request"
	CheckBasisBranch      = "branch"
)

const (
	BasisLearnedReadAt    = "read_at"
	BasisLearnedUpdatedAt = "updated_at"
)

// ReasonNoPullRequestOrBranch, ReasonRepositoryUnreadable, ReasonReadFailed and ReasonNotMerged
// are why a check names nothing to compare its results with (displaymodel.CheckBlock.ComparedNothing), and the
// middle two why a result's commit cannot be placed (ResultCommitStands.Reason). They are kept
// apart because each is a different thing for a reader to do: there is no pull request and no
// branch to compare with, the App cannot read the repository, a read Dispatch makes did not
// answer, or no merge of the issue's work into a repository's default branch is known.
const (
	ReasonNoPullRequestOrBranch = "no_pull_request_or_branch"
	ReasonRepositoryUnreadable  = "repository_unreadable"
	ReasonReadFailed            = "read_failed"
	ReasonNotMerged             = "not_merged"
	// ReasonNoPullRequestOnBranches means no open or merged pull request is on a branch the check applies to.
	ReasonNoPullRequestOnBranches = "no_pull_request_on_branches"
)

const (
	CommitAtBasis     = "at_basis"
	CommitOtherCommit = "other_commit"
	CommitUnknown     = "unknown"
)

const (
	CurrencyCurrent = "current"
	CurrencyOlder   = "older"
)

const (
	PassStandsYes     = "yes"
	PassStandsNo      = "no"
	PassStandsUnknown = "unknown"
)

// CheckBasis is one commit or branch a check's results are compared with. Commit is set for a
// `named` and a `pull_request` basis, Branch for a `branch` one, and PullRequest is the number
// of the pull request whose head the commit is. Merged is set on a `pull_request` basis whose
// pull request merged, whose commit is its final head: a reader tells it from an open pull
// request's head, and counts it apart. Repo is the `owner/repo` of a basis in a linked
// repository, one the check's issue links a pull request in and does not resolve to: the head
// of a pull request the issue links there, and a branch of it where the issue has a merged
// linked pull request. It is empty for every other basis, which is of the repository the
// check's issue resolves to or is the commit a reader named, so a reader can tell pull request
// #7 or branch main of the linked repository from those of the issue's own. A `pull_request` basis
// of a pull request of a fork's parent names the parent in Repo, and its head's commit is the
// fork's (HeadRepo).
//
// MergeCommit names the merge that brought the issue's work to the default branch, whether
// directly or by landing another branch. A result stands only at a branch commit that contains
// the required merge. A branch basis names none where no merge
// is asked of its commits (the default branch of a `default_branch` check of an issue with no
// merged pull request anywhere), where no commit of it can count (a branch of the issue's own
// repository where its only merges are linked), and where Dispatch cannot learn or order the
// merge now.
type CheckBasis struct {
	Kind        string          `json:"kind" enum:"named,pull_request,branch"`
	Repo        string          `json:"repo,omitempty"`
	Commit      string          `json:"commit,omitempty"`
	Branch      string          `json:"branch,omitempty"`
	MergeCommit string          `json:"merge_commit,omitempty"`
	PullRequest *int            `json:"pull_request,omitempty"`
	Merged      bool            `json:"merged,omitempty"`
	LearnedAt   *BasisLearnedAt `json:"learned_at,omitempty"`
	HeadRepo    string          `json:"-"`
}

type BasisLearnedAt struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind" enum:"read_at,updated_at"`
}

type PassStandsSubject struct {
	Basis   CheckBasis `json:"basis"`
	Answer  string     `json:"answer" enum:"yes,no,unknown"`
	Reason  string     `json:"reason,omitempty" enum:"fail,no_result,pass_and_fail,read_failed"`
	Roles   []string   `json:"roles,omitempty"`
	NoRole  bool       `json:"no_role,omitempty"`
	Results []string   `json:"results,omitempty"`
	CI      *CheckCI   `json:"ci,omitempty"`
}

const (
	PassStandsReasonPassAndFail = "pass_and_fail"
	PassStandsReasonReadFailed  = "read_failed"
	PassStandsReasonFail        = "fail"
	PassStandsReasonNoResult    = "no_result"
	PassStandsReasonNotPlaced   = "not_placed"
	PassSubjectReasonFail       = "fail"
	PassSubjectReasonNoResult   = "no_result"
	PassSubjectReasonReadFailed = "read_failed"
)

type ResultCommitStands struct {
	Answer string      `json:"answer" enum:"at_basis,other_commit,unknown"`
	Basis  *CheckBasis `json:"basis,omitempty"`
	Reason string      `json:"reason,omitempty" enum:"repository_unreadable,read_failed"`
	Repo   string      `json:"repo,omitempty"`
}

type CheckResultRetracted struct {
	Reason    string    `json:"reason"`
	Actor     Actor     `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

const SpecCheckResultKindRun = "run"

type SpecCheckResult struct {
	ID          string               `json:"id"`
	Seq         int64                `json:"seq"`
	Kind        string               `json:"kind"`
	Attestation SpecCheckAttestation `json:"attestation"`
}

type SpecCheckAttestation struct {
	Type          string               `json:"_type"`
	Subject       []AttestationSubject `json:"subject"`
	PredicateType string               `json:"predicateType"`
	Predicate     SpecCheckPredicate   `json:"predicate"`
}

type AttestationSubject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

type SpecCheckPredicate struct {
	Project         string            `json:"project"`
	Check           string            `json:"check"`
	ProcedureDigest string            `json:"procedure_digest"`
	Test            SpecCheckTest     `json:"test"`
	Verdict         string            `json:"verdict"`
	Observed        string            `json:"observed"`
	Job             string            `json:"job"`
	Leg             string            `json:"leg"`
	Run             SpecCheckRun      `json:"run"`
	Recorder        SpecCheckRecorder `json:"recorder"`
	RecordedAt      time.Time         `json:"recorded_at"`
}

type SpecCheckTest struct {
	Runner   string `json:"runner"`
	Selector string `json:"selector"`
	Job      string `json:"job"`
}

type SpecCheckRun struct {
	Repository        string `json:"repository"`
	WorkflowRef       string `json:"workflow_ref"`
	Ref               string `json:"ref"`
	EventName         string `json:"event_name"`
	RunID             string `json:"run_id"`
	Attempt           int    `json:"attempt"`
	CheckRunID        string `json:"check_run_id"`
	RunnerEnvironment string `json:"runner_environment"`
}

type SpecCheckRecorder struct {
	Session   string        `json:"session"`
	Principal string        `json:"principal"`
	Read      SpecCheckRead `json:"read,omitzero"`
}

type SpecCheckRead struct {
	Repository string `json:"repository"`
	RunID      string `json:"run_id"`
	Attempt    int    `json:"attempt"`
}

type SpecCheckRunRead struct {
	SpecCheckRead
	WorkflowPath string    `json:"workflow_path"`
	Event        string    `json:"event"`
	Outcome      string    `json:"outcome" enum:"recorded,refused"`
	ReasonCode   string    `json:"reason_code"`
	Reason       string    `json:"reason"`
	Results      int       `json:"results"`
	ReadAt       time.Time `json:"read_at"`
}

type CheckResultRetraction struct {
	ResultID  string    `json:"result_id"`
	Reason    string    `json:"reason"`
	Session   string    `json:"session"`
	Actor     Actor     `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
	EventSeq  *int64    `json:"event_seq,omitempty"`
}

type CheckBranch struct {
	Repo string
	Ref  string
}

type CheckBranchSet map[CheckBranch]struct{}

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

const (
	CIStatePass     = "pass"
	CIStateFail     = "fail"
	CIStateNoResult = "no_result"
	CIStateUnread   = "unread"
)

type CheckCI struct {
	Run    string `json:"run"`
	State  string `json:"state" enum:"pass,fail,no_result,unread"`
	Case   string `json:"case"`
	Detail string `json:"detail"`
	Line   string `json:"line"`
	Commit string `json:"commit,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Result string `json:"result,omitempty"`
	URL    string `json:"url,omitempty"`
}

type CheckResultEventPayload struct {
	ResultID        string `json:"result_id"`
	Issue           string `json:"issue"`
	CheckIssue      string `json:"check_issue"`
	CheckArtifactID string `json:"check_artifact_id"`
	CheckBlockID    string `json:"check_block_id"`
	CheckVersion    int    `json:"check_version"`
	When            string `json:"when"`
	Verdict         string `json:"verdict"`
	Role            string `json:"role"`
	CommitSHA       string `json:"commit_sha"`
}

type CheckResultRetractedEventPayload struct {
	ResultID     string `json:"result_id"`
	Issue        string `json:"issue"`
	CheckIssue   string `json:"check_issue"`
	CheckBlockID string `json:"check_block_id"`
	CommitSHA    string `json:"commit_sha"`
	Reason       string `json:"reason"`
}

const CheckStateChangedEventType = "check.state_changed"

var CheckStatesActor = Actor{Kind: "system", ID: "dispatch-check-states"}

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
	CICase          string   `json:"ci_case" enum:",success,failure,timed_out,action_required,startup_failure,stale,neutral,skipped,cancelled,job_recorded,not_completed,absent,no_head,github_unreadable,read_failed,not_started,ambiguous"`
	Serial          int64    `json:"serial"`
	Quiet           bool     `json:"quiet,omitempty"`
}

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

const RoleUndeliveredEventType = "role.undelivered"

type SystemMessage struct {
	ID       string
	IssueKey string
	Body     string
}

const (
	// RoleUndeliveredExpired: each of the copy's keeps ended its hour with no session taking it.
	RoleUndeliveredExpired = "expired"
	// RoleUndeliveredCopyGone: the stream no longer held the copy that expired - its retention
	// passed it, or a stream created again since holds another message at its sequence - so the
	// outbox had nothing to keep again.
	RoleUndeliveredCopyGone = "copy_gone"
)

var RoleUndeliveredReasons = []string{RoleUndeliveredExpired, RoleUndeliveredCopyGone}

type RoleUndeliveredEventPayload struct {
	EventID   int64     `json:"event_id"`
	EventType string    `json:"event_type"`
	Role      string    `json:"role"`
	Keeps     int       `json:"keeps"`
	KeptAt    time.Time `json:"kept_at"`
	DroppedAt time.Time `json:"dropped_at"`
	Reason    string    `json:"reason"`
}

type ArtifactHumanEditedEventPayload struct {
	ArtifactID    string   `json:"artifact_id"`
	Name          string   `json:"name"`
	FromVersion   int      `json:"from_version"`
	ToVersion     int      `json:"to_version"`
	Editors       []string `json:"editors"`
	Diff          string   `json:"diff"`
	DiffTruncated bool     `json:"diff_truncated"`
}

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

type BlockTable struct {
	Rows []BlockTableRow `json:"rows"`
}

type BlockTableRow struct {
	ID    string           `json:"id"`
	Index int              `json:"index"`
	Cells []BlockTableCell `json:"cells"`
}

type BlockTableCell struct {
	ID     string `json:"id"`
	Row    int    `json:"row"`
	Column int    `json:"column"`
	Header string `json:"header"`
	Text   string `json:"text"`
}

type BlockReferences struct {
	Comments int `json:"comments"`
	Asks     int `json:"asks"`
}

type BlockPath struct {
	ID    string           `json:"id"`
	Type  string           `json:"type"`
	Path  []BlockPathEntry `json:"path"`
	Table *TablePosition   `json:"table,omitempty"`
}

type BlockPathEntry struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Index int    `json:"index"`
}

type TablePosition struct {
	ID     string   `json:"id"`
	Row    *int     `json:"row"`
	Column *int     `json:"column"`
	Header *string  `json:"header"`
	Cells  []string `json:"cells"`
}

type AnchorPosition struct {
	AnchorBlock      *BlockPath `json:"anchor_block,omitempty"`
	AnchorBlockError string     `json:"anchor_block_error,omitempty"`
}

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

func FileVersionToken(sha string) string {
	return "sha256:" + sha
}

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

const KeptVersionCount = `coalesce((select kept.version_count from artifact_version_counts kept where kept.artifact_id = artifacts.id), (select count(*) from artifact_versions counted where counted.artifact_id = artifacts.id))`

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
	Urgency         string             `json:"urgency"`
	Anchor          *Anchor            `json:"anchor"`
	AnchorPosition
	State             string             `json:"state"`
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
	Rewrite           *TextRewrite       `json:"rewrite,omitempty"`
}

type AskAnchorArtifact struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
	Primary bool   `json:"primary"`
}

type AskBlockArtifact struct {
	ID      string `json:"id"`
	Slug    string `json:"slug"`
	Primary bool   `json:"primary"`
}

type AskApproval struct {
	ArtifactID       string                `json:"artifact_id"`
	Name             string                `json:"name"`
	Version          int                   `json:"version"`
	RequestedVersion int                   `json:"requested_version"`
	Approved         *AskApprovalApproved  `json:"approved,omitempty"`
	Documents        []AskApprovalDocument `json:"documents"`
}

type AskApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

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

func (approval *AskApproval) Document(artifactID string) *AskApprovalDocument {
	for index := range approval.Documents {
		if approval.Documents[index].ArtifactID == artifactID {
			return &approval.Documents[index]
		}
	}
	return nil
}

type AskApprovalApproved struct {
	Version        int    `json:"version"`
	CarriesVersion *int   `json:"carries_version"`
	At             string `json:"at"`
	By             Actor  `json:"by"`
}

type AskEditPrevious struct {
	Question string      `json:"question"`
	Options  []AskOption `json:"options"`
	Multiple bool        `json:"multiple"`
	Urgency  string      `json:"urgency"`
}

func NewAskEditPrevious(ask Ask) AskEditPrevious {
	return AskEditPrevious{Question: ask.Question, Options: ask.Options, Multiple: ask.Multiple, Urgency: ask.Urgency}
}

type AskEdit struct {
	Previous AskEditPrevious `json:"previous"`
	EditedBy Actor           `json:"edited_by"`
	At       string          `json:"at"`
}

type AskFollower struct {
	SessionID string    `json:"session_id"`
	Since     time.Time `json:"since"`
}

type AskFollowerEventPayload struct {
	AskID           string `json:"ask_id"`
	SessionID       string `json:"session_id"`
	By              Actor  `json:"by"`
	ScopeArtifactID string `json:"scope_artifact_id,omitempty"`
}

type ThreadFollowerEventPayload struct {
	CommentID string `json:"comment_id"`
	SessionID string `json:"session_id"`
	By        Actor  `json:"by"`
}

type AskLastReply struct {
	Author    Actor  `json:"author"`
	CreatedAt string `json:"created_at"`
}

type AskEventPayload struct {
	Ask
	ReferenceChangesPayload
	Restored        bool     `json:"restored,omitempty"`
	Quiet           bool     `json:"quiet,omitempty"`
	ThreadLogins    []string `json:"thread_logins,omitzero"`
	ScopeArtifactID string   `json:"scope_artifact_id,omitempty"`
}

func NewReferenceChangesPayload(changes ReferenceChanges) ReferenceChangesPayload {
	return ReferenceChangesPayload{
		ReferencesChanged:               changes.Targets,
		ReferencesChangedTruncated:      changes.Truncated(),
		ReferencesChangedTruncatedKinds: changes.TruncatedKinds,
	}
}

func NewAskEventPayload(ask Ask, changes ReferenceChanges, scopeArtifactID string) AskEventPayload {
	return AskEventPayload{
		Ask:                     ask,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
		ScopeArtifactID:         scopeArtifactID,
	}
}

type AskAnsweredEventPayload struct {
	AskEventPayload
	PreviousAnswer *AskAnswer `json:"previous_answer,omitempty"`
	NamedTargets   []string   `json:"named_targets,omitempty"`
}

type IssueEventPayload struct {
	Issue
	ReferenceChangesPayload
	Changed                  []string         `json:"changed,omitzero"`
	Ancestors                []string         `json:"ancestors,omitzero"`
	ThreadLogins             []string         `json:"thread_logins,omitzero"`
	Forced                   *ForcedCreate    `json:"forced,omitempty"`
	P0Role                   string           `json:"p0_role,omitempty"`
	StatusRights             bool             `json:"status_rights,omitempty"`
	StatusRole               string           `json:"status_role,omitempty"`
	WriteID                  string           `json:"write_id,omitempty"`
	AcceptancePreviousStatus string           `json:"acceptance_previous_status,omitempty"`
	ClosedByPerson           bool             `json:"closed_by_person,omitempty"`
	Cause                    *IssueEventCause `json:"cause,omitempty"`
}

const IssueEventCauseRank = "rank"

type IssueEventCause struct {
	Kind  string `json:"kind"`
	Issue string `json:"issue"`
}

type ForcedCreate struct {
	Past []string `json:"past"`
}

func NormalizeIssueDependencies(blockedBy, needs *[]string) {
	if *blockedBy == nil {
		*blockedBy = []string{}
	}
	*needs = *blockedBy
}

func NewIssueEventPayload(issue Issue, changes ReferenceChanges) IssueEventPayload {
	NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	return IssueEventPayload{
		Issue:                   issue,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
	}
}

func (p IssueEventPayload) WithOwnerLastSeq(seq int) any {
	p.LastSeq = seq
	return p
}

func (p IssueEventPayload) WithRankRevision(revision *int64) any {
	p.Issue.RankRevision = revision
	return p
}

func (p IssueEventPayload) WithOwnerClosedAt(closedAt *time.Time) any {
	p.ClosedAt = closedAt
	return p
}

type AskEditEventPayload struct {
	Ask
	ReferenceChangesPayload
	Previous        AskEditPrevious `json:"previous"`
	EditedBy        Actor           `json:"edited_by"`
	Quiet           bool            `json:"quiet,omitempty"`
	Rewrite         *AskRewriteEdit `json:"rewrite,omitempty"`
	ScopeArtifactID string          `json:"scope_artifact_id,omitempty"`
}

const RewriteByPerson = "person"

// AskRewriteEdit is the record of a rewrite an ask.edited carries: By is RewriteByPerson,
// AskedBy who asked for it, and Reason why: the instructions the person gave the Rewrite, which
// its first rewrite and its refine both followed, "" where they gave none. Kept names the rules of
// what a rewrite keeps (reviewer.Keep) that the instructions asked this rewrite to change and it
// kept, absent for none. AgentAnswer is whether the rewrite read the asking session's answer to
// Dispatch's side question, and QuestionMessage the message that keeps that question and its
// answer, on the asking session's own conversation, absent where no side question was sent.
// Original is set on a refine alone, the edit that writes a rewrite that read the answer over the
// run's first rewrite: the wording before that first rewrite, the agent's own, since the refine's
// previous wording is the first rewrite.
type AskRewriteEdit struct {
	By              string       `json:"by"`
	AskedBy         Actor        `json:"asked_by"`
	Reason          string       `json:"reason"`
	Kept            []string     `json:"kept,omitempty"`
	AgentAnswer     bool         `json:"agent_answer"`
	QuestionMessage string       `json:"question_message,omitempty"`
	Original        *TextWording `json:"original,omitempty"`
}

const (
	RewriteRewriting = "rewriting"
	RewriteRewritten = "rewritten"
	// RewriteFailed is a person's Rewrite that failed or was not applied; the text is as it was.
	RewriteFailed = "failed"
)

var RewriteStates = []string{RewriteRewriting, RewriteRewritten, RewriteFailed}

// TextRewrite is what the read of an ask carries as `rewrite` where a rewrite of it runs, was
// written or failed: its state (RewriteRewriting, RewriteRewritten,
// RewriteFailed), whose rewrite it is (By: RewriteByPerson), when it started, was written or
// failed, the wording before it (Original, in the kind's fields), and the instructions the person
// gave the run, "" for none. Reason is why a failed one failed, and, on a written one, the
// sentence of each rule of what a rewrite keeps that the instructions asked it to change and it
// kept (AskRewriteEdit.Kept), "" for none. A rewritten ask's comes from its ask.edited, whose
// reason holds the instructions, and a run that goes on or failed from its ask_rewrites row. Set
// on reads, and on the payloads of ask.rewriting and ask.rewrite_failed, never on an ask.edited;
// absent where no rewrite touched the text.
type TextRewrite struct {
	State        string      `json:"state"`
	By           string      `json:"by"`
	At           time.Time   `json:"at"`
	Original     TextWording `json:"original"`
	Reason       string      `json:"reason,omitempty"`
	Instructions string      `json:"instructions,omitempty"`
}

type TextWording struct {
	Title    string      `json:"title,omitempty"`
	Body     string      `json:"body"`
	Options  []AskOption `json:"options,omitempty"`
	Multiple bool        `json:"multiple,omitempty"`
}

type AskRewriteEventPayload struct {
	ID              string      `json:"id"`
	IssueKey        *string     `json:"issue_key"`
	ArtifactID      *string     `json:"artifact_id"`
	Rewrite         TextRewrite `json:"rewrite"`
	ScopeArtifactID string      `json:"scope_artifact_id,omitempty"`
}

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

type BlockRepairedEventPayload struct {
	BlockID     string `json:"block_id"`
	Version     int    `json:"version"`
	DisturbedBy Actor  `json:"disturbed_by"`
}

type BlockInvalidEventPayload struct {
	BlockID     string `json:"block_id"`
	Version     int    `json:"version"`
	Reason      string `json:"reason"`
	DisturbedBy Actor  `json:"disturbed_by"`
	BlockType   string `json:"block_type,omitempty"`
}

type AskOption struct {
	ID          string `json:"id,omitempty"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type AskAnswer struct {
	ID       string    `json:"id,omitempty"`
	User     string    `json:"user"`
	Selected []string  `json:"selected"`
	Text     *string   `json:"text"`
	At       time.Time `json:"at"`
	Act      *ActorAct `json:"act,omitempty"`
}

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

type OpenAskOwner struct {
	Issue    *OpenAskIssue    `json:"issue,omitempty"`
	Document *OpenAskDocument `json:"document,omitempty"`
}

type OpenAskIssue struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

type OpenAskDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

type MyAnswerToken struct {
	Session   string   `json:"session,omitempty"`
	TokenName string   `json:"token_name,omitempty"`
	Scopes    []string `json:"scopes"`
}

type MyAgreementRow struct {
	AskID         string             `json:"ask_id"`
	AnswerEventID int64              `json:"answer_event_id"`
	AnswerAt      time.Time          `json:"answer_at"`
	AgreedAt      time.Time          `json:"agreed_at"`
	Current       bool               `json:"current"`
	Change        *MyAgreementChange `json:"change,omitempty"`
	ThroughToken  *MyAgreementToken  `json:"through_token,omitempty"`
}

type MyAgreementToken struct {
	Session   string `json:"session,omitempty"`
	TokenName string `json:"token_name,omitempty"`
}

type MyAgreementChange struct {
	AnswerEventID int64     `json:"answer_event_id"`
	At            time.Time `json:"at"`
	By            Actor     `json:"by"`
}

type MyAgreementsResponse struct {
	Rows   []MyAgreementRow `json:"rows"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

type MyReviewDocument struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

type MyReplySession struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const (
	SessionAnswerKindAnswer   = "answer"
	SessionAnswerKindComment  = "comment"
	SessionAnswerKindMessage  = "message"
	SessionAnswerKindDeclined = "declined"
)

const (
	SessionAnswerRelationAnsweredYourAsk        = "answered_your_ask"
	SessionAnswerRelationAnsweredAnAsk          = "answered_an_ask"
	SessionAnswerRelationDeclinedYourAsk        = "declined_your_ask"
	SessionAnswerRelationDeclinedAnAsk          = "declined_an_ask"
	SessionAnswerRelationRepliedOnYourAsk       = "replied_on_your_ask"
	SessionAnswerRelationRepliedInCommentThread = "replied_in_a_comment_thread"
	SessionAnswerRelationCommentedOnDocument    = "commented_on_a_document"
	SessionAnswerRelationCommentedOnIssue       = "commented_on_an_issue"
	SessionAnswerRelationMentionedYou           = "mentioned_you"
	SessionAnswerRelationSentYouMessage         = "sent_you_a_message"
	SessionAnswerRelationRepliedToYourMessage   = "replied_to_your_message"
)

type SessionAnswerAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

type SessionAnswerCommandOutcome string

const (
	SessionAnswerCommandRan      SessionAnswerCommandOutcome = "ran"
	SessionAnswerCommandRefused  SessionAnswerCommandOutcome = "refused"
	SessionAnswerCommandNotSent  SessionAnswerCommandOutcome = "not_sent"
	SessionAnswerCommandNotKnown SessionAnswerCommandOutcome = "not_known"
)

func (o SessionAnswerCommandOutcome) Terminal() bool {
	return o == SessionAnswerCommandRan || o == SessionAnswerCommandRefused || o == SessionAnswerCommandNotSent
}

func IsCommandLine(body string) bool {
	return len(body) != 0 && (body[0] == '/' || body[0] == '!')
}

const JavaScriptWhitespaceSQL = `\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF`

func CommandHeadSQL(body string) string {
	return `case when left(` + body + `, 1) in ('/', '!')
		then substring(` + body + ` from U&'^(/[^` + JavaScriptWhitespaceSQL + `]*|!)') end`
}

type SessionAnswer struct {
	Kind           string                      `json:"kind"`
	Relation       string                      `json:"relation"`
	ID             string                      `json:"id"`
	At             time.Time                   `json:"at"`
	EditedAt       *time.Time                  `json:"edited_at,omitempty"`
	DeletedAt      *time.Time                  `json:"deleted_at,omitempty"`
	DeletedBy      *Actor                      `json:"deleted_by,omitempty"`
	Author         Actor                       `json:"author"`
	Text           string                      `json:"text"`
	DispatchWords  string                      `json:"dispatch_words,omitempty"`
	Selected       []string                    `json:"selected,omitempty"`
	Replaced       bool                        `json:"replaced,omitempty"`
	Ask            *SessionAnswerAsk           `json:"ask,omitempty"`
	Owner          *OpenAskOwner               `json:"owner"`
	Ref            *string                     `json:"ref"`
	Href           string                      `json:"href"`
	CommandOutcome SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent,not_known"`
	Targeted       bool                        `json:"targeted,omitempty" description:"True on a message the session's own delivery reached, whatever its target names: a direct message, a message on an issue sent to the session or to a role it holds, a reply continuing such a thread, or a broadcast copy, each delivered to the session by an attempt of its own. Omitted on every other item, a message that reached the session only through its issue's route, its claim or its author route among them."`
}

type SessionAnswerRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type AskResolution struct {
	Kind          string    `json:"kind"`
	Reason        string    `json:"reason"`
	DispatchWords string    `json:"dispatch_words,omitempty"`
	Actor         Actor     `json:"actor"`
	At            time.Time `json:"at"`
}

const AskResolutionDeclined = "declined"

const AskResolutionWithdrawn = "withdrawn"

const AskResolutionDocumentDeleted = "document_deleted"

const DeclineDispatchWords = "The person chose not to answer this question. " +
	"Decide the next step without an answer. " +
	"Do not ask this question again unless the facts change. " +
	"Write in your work what you assumed."

type Mention struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
}

func CommentMentionIdempotencyKey(commentID, target, mentionMode string) string {
	return commentID + ":" + target + ":" + mentionMode
}

func MessageIdempotencyKey(messageID, mode string) string {
	return messageID + ":" + mode
}

const DeliveryClaimLapse = time.Minute

const DeliveryClaimLapseSetting = "dispatch.delivery_claim_lapse"

var DeliveryClaimLapseInterval = fmt.Sprintf(
	"(coalesce(nullif(current_setting('%s', true), '')::interval, interval '%d seconds'))",
	DeliveryClaimLapseSetting, int64(DeliveryClaimLapse/time.Second))

const (
	DeliveryStatePending = "pending"
	DeliveryStateSent    = "sent"
	DeliveryStateQueued  = "queued"
	DeliveryStateFailed  = "failed"
)

var DeliveryStates = []string{DeliveryStatePending, DeliveryStateSent, DeliveryStateQueued, DeliveryStateFailed}

const DeliveryTakenStatesSQL = "('" + DeliveryStateSent + "', '" + DeliveryStateQueued + "')"

func DeliveryTaken(state string) bool {
	return state == DeliveryStateSent || state == DeliveryStateQueued
}

const PersonWordsEventTypesSQL = "('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')"

const MentionSweepWindow = contracts.DeliveryDuplicateWindow

var MentionSweepWindowInterval = fmt.Sprintf("interval '%d seconds'", int64(MentionSweepWindow/time.Second))

// DeliveryClaimFreeSQL is true of a delivery attempt no sender holds: never claimed, or claimed
// more than DeliveryClaimLapse ago. The API's claim transactions take a pending attempt that reads
// so, a comment mention's and a targeted message's alike.
var DeliveryClaimFreeSQL = `(claimed_at is null or claimed_at < now() - ` + DeliveryClaimLapseInterval + `)`

func DeliveryClaimSinceSQL(param string) string {
	return `(claimed_at >= ` + param + ` and claimed_at < ` + param + ` + ` + DeliveryClaimLapseInterval + `)`
}

func mentionLaterAttemptSQL(row, condition string) string {
	return `(exists (select 1 from comment_deliveries later
		where later.comment_id = ` + row + `.comment_id and later.target = ` + row + `.target
		  and later.attempt > ` + row + `.attempt and ` + condition + `))`
}

func MentionAttemptStandsSQL(row string) string {
	return `(not ` + mentionLaterAttemptSQL(row, `later.state <> 'failed'`) + `)`
}

func MentionAttemptDeliveredLaterSQL(row string) string {
	return mentionLaterAttemptSQL(row, `later.state in `+DeliveryTakenStatesSQL)
}

func MentionAttemptIsTheMentionsSQL(row string) string {
	return `(` + MentionAttemptStandsSQL(row) + ` and ` + row + `.created_at > now() - ` + MentionSweepWindowInterval + `)`
}

func DeliveryClaimFreeRowSQL(row string) string {
	return `(` + row + `.claimed_at is null or ` + row + `.claimed_at < now() - ` + DeliveryClaimLapseInterval + `)`
}

func OwedMessageAttemptSQL(row, windowSeconds string) string {
	return `(` + row + `.state = 'pending' and ` + DeliveryClaimFreeRowSQL(row) + `
			  and ` + row + `.created_at < now() - ` + DeliveryClaimLapseInterval + `
			  and ` + row + `.created_at > now() - make_interval(secs => ` + windowSeconds + `)
			  and ` + row + `.attempt = (select max(attempt) from message_deliveries l where l.message_id = ` + row + `.message_id))`
}

func mentionAttemptPastClaimLapseSQL(row string) string {
	return `(` + MentionAttemptIsTheMentionsSQL(row) +
		` and ` + row + `.created_at < now() - ` + DeliveryClaimLapseInterval + `)`
}

func OwedMentionAttemptSQL(row string) string {
	return `(` + mentionAttemptPastClaimLapseSQL(row) + ` and ` + DeliveryClaimFreeRowSQL(row) + `)`
}

func MentionResumedSQL(row string) string {
	return `(` + row + `.created_at < now() - ` + DeliveryClaimLapseInterval +
		` and not ` + MentionAbandonedSQL(row) + `)`
}

func MentionAbandonedSQL(row string) string {
	return `(not ` + MentionAttemptIsTheMentionsSQL(row) + ` and ` + DeliveryClaimFreeRowSQL(row) + `)`
}

func MentionLiveSQL(row string) string {
	return `(not ` + MentionResumedSQL(row) + ` and not ` + MentionAbandonedSQL(row) + `)`
}

const (
	OwedTopicFamily = "topic-family"
	OwedAnySession  = "any-session"
)

const MentionCopyHolderSQL = `select k.id, k.publish_error
		from events c
		cross join lateral (
			select coalesce(
				(select n.seq from events n where n.issue_key = c.issue_key
				   and (n.payload ->> 'pending') is distinct from 'true' order by n.seq desc limit 1),
				(select n.seq from events n where n.artifact_id = c.artifact_id
				   and (n.payload ->> 'pending') is distinct from 'true' order by n.seq desc limit 1),
				(select n.seq from events n where n.project_key = c.project_key
				   and (n.payload ->> 'pending') is distinct from 'true' order by n.seq desc limit 1)
			) as last_seq offset 0
		) o
		join events k on coalesce(k.issue_key, k.artifact_id::text, k.project_key) = coalesce(c.issue_key, c.artifact_id::text, c.project_key)
		where c.id = $1::bigint
		  and k.id < c.id
		  and k.published_at is null
		  and (k.payload ->> 'pending') is distinct from 'true'
		  and (k.owed_keys is null
		       or k.owed_seq is null
		       or k.owed_seq < o.last_seq
		       or k.owed_keys && array['` + OwedTopicFamily + `', '` + OwedAnySession + `', $2::text]::text[])
		order by k.id
		limit 1`

const MentionCopyRolesSQL = `select distinct on (owed.owed_key) owed.owed_key, k.id, k.publish_error
		from events c
		join events k on coalesce(k.issue_key, k.artifact_id::text, k.project_key) = coalesce(c.issue_key, c.artifact_id::text, c.project_key)
		cross join lateral unnest(k.owed_keys) as owed(owed_key)
		where c.id = $1::bigint
		  and k.id < c.id
		  and k.published_at is null
		  and (k.payload ->> 'pending') is distinct from 'true'
		  and starts_with(owed.owed_key, '` + contracts.RoleTopicPrefix + `')
		order by owed.owed_key, k.id`

const MentionCopyRuleSQL = `with holder as materialized (` + MentionCopyHolderSQL + `)
	select ''::text as role_topic, id, publish_error from holder
	union all
	select owed_key, id, publish_error from (` + MentionCopyRolesSQL + `) roles
	where not exists (select 1 from holder)
	order by role_topic`

type MentionCopyHolder struct {
	EventID      int64
	PublishError *string
}

const MentionCopyHeldWarnAfter = DeliveryClaimLapse

func MentionSession(sessionID, target string) (string, bool) {
	if sessionID != "" {
		return sessionID, true
	}
	if id, ok := strings.CutPrefix(target, "session:"); ok && id != "" {
		return id, true
	}
	return "", false
}

func MentionSessionSQL(row string) string {
	return `coalesce(` + row + `.session_id, case when ` + row + `.target like 'session:%' then substr(` + row + `.target, 9) end)`
}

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
}

type CommentDeliveryEventPayload struct {
	CommentID string  `json:"comment_id"`
	AskID     *string `json:"ask_id"`
	Target    string  `json:"target"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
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
}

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

const (
	BlockEmbedded         = "embedded"
	BlockEmbeddingPending = "pending"
	BlockNotEmbedded      = "none"
)

type Suggestion struct {
	ReplaceWith string `json:"replace_with"`
	Accepted    *bool  `json:"accepted"`
}

type ReferenceChanges struct {
	Targets        []ChangedReference
	TruncatedKinds []string
}

func (c ReferenceChanges) Truncated() bool {
	return len(c.TruncatedKinds) > 0
}

const (
	ReferencesChangedKey               = "references_changed"
	ReferencesChangedTruncatedKey      = "references_changed_truncated"
	ReferencesChangedTruncatedKindsKey = "references_changed_truncated_kinds"
)

const ReferencedByCountKey = "referenced_by_count"

type ReferenceChangesPayload struct {
	ReferencesChanged               []ChangedReference `json:"references_changed,omitempty"`
	ReferencesChangedTruncated      bool               `json:"references_changed_truncated,omitempty"`
	ReferencesChangedTruncatedKinds []string           `json:"references_changed_truncated_kinds,omitempty"`
}

func NameReferenceChanges(payload map[string]any, changes ReferenceChanges) {
	if len(changes.Targets) > 0 {
		payload[ReferencesChangedKey] = changes.Targets
	}
	if changes.Truncated() {
		payload[ReferencesChangedTruncatedKey] = true
		payload[ReferencesChangedTruncatedKindsKey] = changes.TruncatedKinds
	}
}

type ChangedReference struct {
	Kind       string  `json:"kind"`
	ID         string  `json:"id"`
	IssueKey   *string `json:"issue_key,omitempty"`
	ArtifactID *string `json:"artifact_id,omitempty"`
	Ref        string  `json:"ref,omitempty"`
}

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

type CommentEventPayload struct {
	Comment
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
}

type RenamedVersion struct {
	ArtifactID string `json:"artifact_id"`
	Number     int    `json:"number"`
	Summary    string `json:"summary"`
}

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
}

type MessageDelivery struct {
	MessageID   string     `json:"message_id"`
	Attempt     int        `json:"attempt"`
	Delivery    string     `json:"delivery"`
	SessionID   string     `json:"session_id"`
	EnvelopeID  *string    `json:"envelope_id"`
	Duplicate   bool       `json:"duplicate"`
	State       string     `json:"state"`
	Error       *string    `json:"error"`
	ReplyID     *string    `json:"reply_id"`
	CreatedAt   time.Time  `json:"created_at"`
	RequestedBy *Actor     `json:"requested_by"`
	AcceptedAt  *time.Time `json:"accepted_at"`
	AcceptedAs  *string    `json:"accepted_as"`
	WithdrawnAt *time.Time `json:"withdrawn_at,omitempty"`
}

const connectedOnlyMark = "connected_only"

var ConnectedOnlyMarks = []string{connectedOnlyMark}

const ConnectedOnlySQL = "(connected_only is not null)"

func ConnectedOnlyColumn(connectedOnly bool) *string {
	if !connectedOnly {
		return nil
	}
	return new(connectedOnlyMark)
}

type MessageEventPayload struct {
	Message
	BodyTruncated bool   `json:"body_truncated,omitempty"`
	ReplyBody     string `json:"reply_body,omitempty"`
	ThreadTarget  string `json:"thread_target,omitempty"`
	ReferenceChangesPayload
	ThreadLogins []string `json:"thread_logins,omitzero"`
}

type UserAgentStateEventPayload struct {
	Login     string `json:"login"`
	SessionID string `json:"session_id"`
}

type PriorityEventPayload struct {
	ID     string `json:"id"`
	Change string `json:"change"`
}

const (
	PriorityCreated = "created"
	PriorityChanged = "updated"
	PriorityDeleted = "deleted"
)

type UserThreadStateEventPayload struct {
	Login    string `json:"login"`
	ThreadID string `json:"thread_id,omitempty"`
}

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

type MessageAcceptedEventPayload struct {
	MessageID  string `json:"message_id"`
	Attempt    int    `json:"attempt"`
	SessionID  string `json:"session_id"`
	AcceptedAs string `json:"accepted_as"`
	Target     string `json:"target"`
}

type MessageWithdrawnEventPayload struct {
	MessageID string `json:"message_id"`
	Attempt   int    `json:"attempt"`
	SessionID string `json:"session_id"`
	Target    string `json:"target"`
	TurnID    string `json:"turn_id"`
}

type HandoffSummary struct {
	ID                string    `json:"id"`
	IssueKey          string    `json:"issue_key"`
	Phase             string    `json:"phase"`
	Version           int       `json:"version"`
	Author            Actor     `json:"author"`
	CreatedAt         time.Time `json:"created_at"`
	CheckStatesSerial *int64    `json:"check_states_serial,omitempty"`
	StepSession       *string   `json:"step_session,omitempty"`
}

type Handoff struct {
	HandoffSummary
	Body string `json:"body"`
}

type HandoffRecordedEventPayload struct {
	HandoffID string   `json:"handoff_id"`
	Phase     string   `json:"phase"`
	Version   int      `json:"version"`
	WaitsFor  []string `json:"waits_for,omitempty"`
}

func HandoffWaitsFor(body string) []string {
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &object) != nil {
		return nil
	}
	var members []any
	if json.Unmarshal(object["waits_for"], &members) != nil || len(members) == 0 {
		return nil
	}
	waits := make([]string, 0, len(members))
	for _, member := range members {
		wait, ok := member.(string)
		if !ok {
			return nil
		}
		waits = append(waits, text.StorableReplacement(wait))
	}
	return waits
}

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

const (
	StepRecordedEventType = "step.recorded"
	PlanRecordedEventType = "plan.recorded"
)

var RecordEventTypes = []string{StepRecordedEventType, PlanRecordedEventType}

var RecordEventFields = []string{"handoff.recorded:waits_for"}

type StepRecordedEventPayload struct {
	StepRecord
	Changed []string `json:"changed"`
}

type StepAnswer struct {
	Model string `json:"model"`
	Calls int64  `json:"calls"`
}

type StepPlanDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

// AttestationRecord keeps the task block identities and source pull request, even when another
// source supplies the verdict, heads and run provenance. Repo and PullRequest are both null for
// an unnamed record. Report is null when the run named no handoff.
type AttestationRecord struct {
	Issue           string    `json:"issue"`
	Generation      int64     `json:"generation"`
	Task            string    `json:"task"`
	Attester        string    `json:"attester"`
	TaskBlockID     string    `json:"task_block_id,omitempty"`
	AttesterBlockID string    `json:"attester_block_id,omitempty"`
	Place           int       `json:"place"`
	Repo            *string   `json:"repo"`
	PullRequest     *int      `json:"pull_request"`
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

// IssueAttestations orders visible verdicts by generation, attested task, attesting task,
// place, repository and pull request number, unnamed first. The latest plan of each generation
// selects which task block identities are visible.
type IssueAttestations struct {
	Issue        string              `json:"issue"`
	Attestations []AttestationRecord `json:"attestations"`
}

type StepTask struct {
	Document *StepPlanDocument `json:"document"`
	Task     string            `json:"task"`
	Needs    *[]string         `json:"needs"`
	Planned  []PlannedStep     `json:"planned,omitempty"`
	Steps    []StepRecord      `json:"steps"`
}

type PlannedStep struct {
	Step  int    `json:"step"`
	Name  string `json:"name"`
	State string `json:"state" enum:"not started,running,passed,failed,stopped"`
}

type IssueSteps struct {
	Issue string     `json:"issue"`
	Tasks []StepTask `json:"tasks"`
}

type PlanTask struct {
	ID        string          `json:"id"`
	BlockID   string          `json:"block_id,omitempty"`
	Steps     []string        `json:"steps"`
	Needs     *[]string       `json:"needs"`
	Attesters *[]PlanAttester `json:"attesters"`
}

type PlanAttester struct {
	Task  string `json:"task"`
	Place int    `json:"place"`
}

type PlanRecord struct {
	ID         string     `json:"id"`
	Issue      string     `json:"issue"`
	Generation int64      `json:"generation"`
	Source     string     `json:"source" enum:"default,owner"`
	ArtifactID *string    `json:"artifact_id"`
	Version    *int       `json:"version"`
	Tasks      []PlanTask `json:"tasks"`
}

type PlanRecordedEventPayload struct {
	PlanRecord
	Changed []string `json:"changed"`
}

type PlanRating struct {
	Rating  int        `json:"rating"`
	Reason  string     `json:"reason"`
	StepID  string     `json:"step_id"`
	EndedAt *time.Time `json:"ended_at"`
}

type FinishedIssue struct {
	Issue           string        `json:"issue"`
	Title           string        `json:"title"`
	ClosedAt        time.Time     `json:"closed_at"`
	Plan            *PlanRecord   `json:"plan"`
	Ratings         []PlanRating  `json:"ratings"`
	StartedAt       *time.Time    `json:"started_at"`
	EndedAt         *time.Time    `json:"ended_at"`
	DurationSeconds *int64        `json:"duration_seconds"`
	FailedSteps     int           `json:"failed_steps"`
	Experiment      *string       `json:"experiment"`
	Variant         *string       `json:"variant"`
	SetModelSteps   SetModelSteps `json:"set_model_steps"`
	Fixes           int           `json:"fixes"`
}

type SetModelSteps struct {
	On      int `json:"on"`
	Off     int `json:"off"`
	Unknown int `json:"unknown"`
}

type ProjectPlans struct {
	Project       string          `json:"project"`
	Issues        []FinishedIssue `json:"issues"`
	Total         *int            `json:"total,omitempty"`
	FinishedTotal *int            `json:"finished_total,omitempty"`
}

type ReferencedBy struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	IssueKey *string `json:"issue_key"`
	Project  string  `json:"project"`
	Excerpt  string  `json:"excerpt"`
	RefKey   string  `json:"ref_key,omitempty"`
}

type ReferenceVia struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type ReferenceMember struct {
	Artifact Artifact     `json:"artifact"`
	Kind     string       `json:"kind,omitempty" enum:"artifact,lens"`
	Address  string       `json:"address,omitempty"`
	Depth    int          `json:"depth"`
	Via      ReferenceVia `json:"via"`
}

type IssueReferences struct {
	Members    []ReferenceMember `json:"members"`
	Truncated  bool              `json:"truncated"`
	Links      []ReferenceLink   `json:"links"`
	LinkedFrom []ReferenceLink   `json:"linked_from"`
}

type ReferenceLink struct {
	Node  GraphNode    `json:"node"`
	Name  string       `json:"name"`
	Kinds []string     `json:"kinds"`
	Via   ReferenceVia `json:"via"`
}

type OutgoingReference struct {
	Kind     string    `json:"kind"`
	ToID     string    `json:"to_id"`
	Artifact *Artifact `json:"artifact,omitempty"`
}

type ArtifactReferences struct {
	Outgoing     []OutgoingReference `json:"outgoing"`
	ReferencedBy []ReferencedBy      `json:"referenced_by"`
}

type GraphNode struct {
	Kind           string       `json:"kind" enum:"artifact,ask,ask_block,block,comment,comment_block,component,constraint,interaction,issue,lens,lens_block,lens_kind,message,message_block,page,person,result,risk,role,session"`
	ID             string       `json:"id"`
	BlockID        string       `json:"block_id,omitempty"`
	IssueKey       *string      `json:"issue_key,omitempty"`
	Project        string       `json:"project,omitempty"`
	Ref            string       `json:"ref,omitempty"`
	Document       string       `json:"document,omitempty"`
	ChangedVersion int          `json:"changed_version,omitempty"`
	MadeBy         []Actor      `json:"made_by"`
	MadeAt         *time.Time   `json:"made_at"`
	ChangedBy      []Actor      `json:"changed_by"`
	ChangedAt      *time.Time   `json:"changed_at"`
	EditedAt       *time.Time   `json:"edited_at,omitempty"`
	DeletedAt      *time.Time   `json:"deleted_at,omitempty"`
	DeletedBy      *Actor       `json:"deleted_by,omitempty"`
	Parent         *NodeParent  `json:"parent"`
	ParentVersion  *int         `json:"parent_version"`
	State          string       `json:"state,omitempty" enum:"live,gone,proposed,settled,overtaken"`
	Visibility     string       `json:"visibility,omitempty" enum:"project,author"`
	Text           string       `json:"text,omitempty"`
	Pin            *BlockPin    `json:"pin,omitempty"`
	Frames         []GraphFrame `json:"frames,omitempty"`
}

type GraphFrame struct {
	Sequence int            `json:"sequence"`
	Name     string         `json:"name"`
	Data     map[string]any `json:"data"`
}

type NodeParent struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Ref  string `json:"ref,omitempty"`
}

type BlockPin struct {
	Version        int    `json:"version"`
	Ref            string `json:"ref"`
	Text           string `json:"text"`
	State          string `json:"state"`
	RemovedVersion int    `json:"removed_version,omitempty"`
}

type GraphExcerpt struct {
	BlockID string `json:"block_id,omitempty"`
	Text    string `json:"text"`
}

type GraphEdge struct {
	Kind      string        `json:"kind"`
	Direction string        `json:"direction"`
	Node      GraphNode     `json:"node"`
	Block     *GraphNode    `json:"block,omitempty"`
	Excerpt   *GraphExcerpt `json:"excerpt,omitempty"`
	CreatedAt time.Time     `json:"created_at"`
	SourceSeq *int64        `json:"source_seq"`
}

type GraphReferences struct {
	Node         GraphNode   `json:"node"`
	Edges        []GraphEdge `json:"edges"`
	UnknownKinds []string    `json:"unknown_kinds,omitempty"`
}

type BlockLink struct {
	Kind           string    `json:"kind"`
	From           GraphNode `json:"from"`
	To             GraphNode `json:"to"`
	CreatedAt      time.Time `json:"created_at"`
	CreatedVersion int       `json:"created_version"`
}

type BlockLinks struct {
	From  GraphNode   `json:"from"`
	To    GraphNode   `json:"to"`
	Links []BlockLink `json:"links"`
}

type DecisionKeep struct {
	ArtifactID     string    `json:"artifact_id"`
	BlockID        string    `json:"block_id"`
	ChangedVersion int       `json:"changed_version"`
	KeptBy         string    `json:"kept_by"`
	KeptAt         time.Time `json:"kept_at"`
	TextSHA256     string    `json:"-"`
}

type DecisionLink struct {
	FromBlock        string     `json:"from_block"`
	To               GraphNode  `json:"to"`
	CreatedVersion   int        `json:"created_version"`
	CreatedAt        time.Time  `json:"created_at"`
	Stale            bool       `json:"stale"`
	ChangedSinceTie  bool       `json:"changed_since_tie"`
	Event            *int64     `json:"event,omitempty"`
	TextChangedEvent *int64     `json:"text_changed_event,omitempty"`
	TextChangedAt    *time.Time `json:"text_changed_at,omitempty"`
}

type DocumentRead struct {
	ArtifactID string     `json:"artifact_id"`
	Version    *int       `json:"version"`
	ReadAt     *time.Time `json:"read_at"`
}

type Event struct {
	ID         int64                      `json:"id"`
	IssueKey   *string                    `json:"issue_key"`
	ArtifactID *string                    `json:"artifact_id"`
	ProjectKey *string                    `json:"-"`
	Project    string                     `json:"project"`
	Seq        int                        `json:"seq"`
	Type       string                     `json:"type"`
	Actor      Actor                      `json:"actor"`
	Notify     bool                       `json:"notify"`
	CreatedAt  time.Time                  `json:"created_at"`
	Payload    any                        `json:"payload"`
	Trees      map[string]json.RawMessage `json:"trees,omitempty"`
}

// EditPrecondition asks Dispatch to apply document operations only against the
// document or blocks the caller read, and only at the count of deletes it read them at.
type EditPrecondition struct {
	Document    string                  `json:"document,omitempty"`
	Blocks      []EditBlockPrecondition `json:"blocks,omitempty"`
	DeleteCount *int64                  `json:"-"`
}

// ChecksContent reports whether p holds a write to the content its caller read: a document token
// or block tokens. A precondition that names only DeleteCount does not, nor does nil. One that
// names nothing at all does, so the write refuses it for naming neither token.
func (p *EditPrecondition) ChecksContent() bool {
	return p != nil && (p.Document != "" || len(p.Blocks) > 0 || p.DeleteCount == nil)
}

type EditBlockPrecondition struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

type EditPreconditionMismatch struct {
	Scope    string  `json:"scope"`
	BlockID  string  `json:"block_id,omitempty"`
	Expected string  `json:"expected"`
	Current  *string `json:"current"`
}

type EditOp struct {
	Op         string          `json:"op" required:"true"`
	Find       string          `json:"find,omitempty"`
	With       string          `json:"with,omitempty"`
	Occurrence *int            `json:"occurrence,omitempty"`
	Markdown   string          `json:"markdown,omitempty"`
	After      string          `json:"after,omitempty"`
	Before     string          `json:"before,omitempty"`
	Block      string          `json:"block,omitempty"`
	Index      json.RawMessage `json:"index,omitempty"`
	Type       string          `json:"type,omitempty"`
	Attributes map[string]any  `json:"attributes,omitempty"`
	Into       string          `json:"into,omitempty"`
}

type Route struct {
	Kind string
	ID   string
}

const IssueStatusTriage = "triage"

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

var (
	IssueStatusesInFlight = []string{"in_progress", "testing", "needs_review", "retro"}
	IssueStatusesParked   = []string{"icebox", "backlog"}
)

var issueStatusSet = func() map[string]struct{} {
	statuses := make(map[string]struct{}, len(IssueStatuses))
	for _, status := range IssueStatuses {
		statuses[status] = struct{}{}
	}
	return statuses
}()

func IsIssueStatus(status string) bool {
	_, ok := issueStatusSet[status]
	return ok
}

var (
	roleRoutePattern    = regexp.MustCompile(`^role:([a-z0-9-]+)$`)
	sessionRoutePattern = regexp.MustCompile(`^session:([A-Za-z0-9_-]+)$`)
)

func ParseRoute(s string) (Route, error) {
	if match := roleRoutePattern.FindStringSubmatch(s); match != nil {
		return Route{Kind: "role", ID: match[1]}, nil
	}
	if match := sessionRoutePattern.FindStringSubmatch(s); match != nil {
		return Route{Kind: "session", ID: match[1]}, nil
	}
	return Route{}, fmt.Errorf("invalid route %q", s)
}

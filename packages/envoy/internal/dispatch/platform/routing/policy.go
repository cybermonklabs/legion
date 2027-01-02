package routing

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"net/url"
	"reflect"
	"time"
)

// String names what the rule holds a request to, for its refusal: `state answered`, `the member
// asked_of`, `waiting_on=me`.
func (rule AuthorityRule) String() string {
	switch {
	case rule.Where.In == PartQuery && rule.Absent:
		return "a read with no " + rule.Where.Name
	case rule.Where.In == PartQuery && rule.Value != "":
		return rule.Where.Name + "=" + rule.Value
	case rule.Where.In == PartQuery:
		return "the query key " + rule.Where.Name
	case rule.Where.In == PartHeader && rule.Absent:
		return "a request with no header " + rule.Where.Name
	case rule.Where.In == PartHeader:
		return "the header " + rule.Where.Name
	case rule.Value != "":
		return rule.Where.Name + " " + rule.Value
	}
	return "the member " + rule.Where.Name
}

type DelegationWrite string

const (
	DelegationIssueComment    DelegationWrite = "issue-comment"
	DelegationDocumentComment DelegationWrite = "document-comment"
	DelegationCommentReply    DelegationWrite = "comment-reply"
	DelegationDirectReply     DelegationWrite = "direct-reply"
	DelegationIssueMessage    DelegationWrite = "issue-message"
	DelegationMessageReply    DelegationWrite = "message-reply"
	DelegationResolve         DelegationWrite = "resolve"
)

// Freshness is how fresh a route's answer must be. Its zero value is every route's today.
type Freshness int

// JudgeAdmission admits the Dispatch judge's credential to a route: the judge's read-only,
// project-free credential calls only the GET routes that state one and the caller-introspection
// routes, and the limited-token gate answers it 401 on every other route. On a route whose query
// the /api/v2 decoder reads, Queries holds each whole query the judge may send. The judge is
// answered 401 on any other query there, because a query key can name another document or ask for
// more of an issue or an ask.
type JudgeAdmission struct {
	Slug    string
	Queries []url.Values
}

// KeptAnswer says what the kept success of a keyed write names, where the write's path names no row of
// a project and its sight class lets it answer one: a repeat of the request answers the kept success
// only to a caller that may still see it.
type KeptAnswer int

const (
	// KeptUnstated is a write that nobody has judged. The server does not start with one.
	KeptUnstated KeptAnswer = iota
	// KeptIssue names the issue of the answer's member key.
	KeptIssue
	// KeptProject names the project of the answer's member key.
	KeptProject
	// KeptQuestion names the project that a question was asked of, in the member project, or none.
	KeptQuestion
	// KeptNoProject holds the caller's own things, what the request sent, or rows that every full
	// member reads.
	KeptNoProject
	// KeptBroadcast is KeptNoProject with a refusal that names sessions by their titles.
	KeptBroadcast
	// KeptCheck names a check of a result, which can stand on the parent of the issue in the path, in
	// another project.
	KeptCheck
	// KeptDryRun is the dry run of a KeptCheck write, which does not say where its check stands.
	KeptDryRun
	// KeptMarks is a write whose request names targets that its caller can lose sight of, so each
	// kept answer, a refusal too, goes only to a caller who still sees them.
	KeptMarks
	// KeptRun is the caller's own command run, which can be about a project they no longer see.
	KeptRun
	// KeptAgent holds what the agent of the path said.
	KeptAgent
	// KeptReminder holds a receipt or a refusal for its writer alone, also where the issue is public.
	KeptReminder
	// KeptAssistantStart is a question, judged as KeptQuestion, or a run, judged as KeptRun. The stored answer says which.
	KeptAssistantStart
	// KeptAssistantEnd is a withdrawn question, whose words go to its writer while they see its project, or a stopped
	// run, which the hook of the route judges.
	KeptAssistantEnd
)

// Policy is every fact of one route that the chain of layers around its handler reads and that is
// no part of its request and answer types: who may call it, what its write belongs to, what a
// limited credential may do there, how its body is bounded and keyed, its shape columns, its
// refusals and its command bindings. A route file's declaration and a row state these as flat
// fields (policy), and a module's defaults fill each field a declaration leaves at its zero value
// (WithDefaults). TestHook is a route that only a server with the test-hooks flag serves, at its
// /api/v1 path and at a twin under /api/v2/_test.
type Policy struct {
	Caller                  Caller
	Authorities             []AuthorityRule
	Sight                   SightClass
	OwnerRules              []ownerrule.Rule
	AdminsReach             bool
	AccessAccountsReach     bool
	PrivacyStoresReach      bool
	FullMembersOnly         bool
	OnRequestPool           bool
	Read                    Read
	Scope                   WriteScope
	ProjectOf               ProjectPath
	SessionPath             string
	DocumentOwner           DocumentOwnerKind
	IDs                     *IDRoute
	HidesRow                func(id string) error
	ApproveOnly             bool
	ApproveStates           []string
	ApproveApprovalAsks     bool
	Delegation              DelegationWrite
	DelegationState         string
	DelegationRead          bool
	ResultsScope            bool
	DeploysScope            bool
	Judge                   *JudgeAdmission
	PublisherReads          bool
	TargetsPathIssue        bool
	OutsideTeam             OutsideTeam
	ProjectScopedCallers    bool
	CallerIntrospection     bool
	CreatesCredential       bool
	CreatesCredentialStates []string
	VariesOnAsks            bool
	BodyLimit               BodyLimit
	NoRequestKey            bool
	SessionOwnsKey          bool
	RequiresRequestKey      bool
	NoWriteRecipients       bool
	KeptAnswer              KeptAnswer
	Resumes                 bool
	AnswerHoldsSecret       bool
	NoSession               bool
	Versions                Versions
	Undecoded               bool
	Resource                string
	Kind                    ResourceKind
	Key                     string
	TimeFields              []string
	Position                PositionField
	CrossProject            bool
	OwnProjectOnly          bool
	CacheControl            string
	List                    ListBounds
	Orders                  []keyset.Order
	OwnPage                 OwnPage
	Refusals                []apicode.Refusal
	CLI                     []CLIBinding
	NoCommand               string
	DataChecks              []DataCheck
	Freshness               Freshness
	Deadline                time.Duration
	StatusChangeForm        bool
	RefusesCut              bool
	RefusesClosedOwner      bool
	AbsentFields            []absent.Field
	TestHook                bool
}

// WithDefaults is p with each field it leaves at its zero value taken from defaults.
func (p Policy) WithDefaults(defaults Policy) Policy {
	filled := reflect.ValueOf(&p).Elem()
	source := reflect.ValueOf(defaults)
	for index := range filled.NumField() {
		if field := filled.Field(index); field.IsZero() {
			field.Set(source.Field(index))
		}
	}
	return p
}

// OutsideTeam is where a request names the team of another project that it acts for. A route that
// states one admits that project's proven daemon beside the daemon of the path's issue: a team of
// another project takes a task by naming a team issue of its own project, then confirms, retires
// and releases the attempt recorded with its project. The native handler still decides the team's
// authority in its own transaction.
type OutsideTeam int

const (
	OutsideTeamOfTake OutsideTeam = iota + 1
	OutsideTeamOfRun
	OutsideTeamWithAttempt
)

type Caller struct {
	Kind CallerKind
	// Refusal is the code a callerBearer route answers a person at a browser with, since each
	// bearer route names its own (bearerRefusalMessage). A callerNamedSession route that names one
	// gives it to every caller that is not the session of its path, and answers a path that holds no
	// session id INVALID_INPUT. Every other kind's code is its kind's (callerRuleRefusalCode), and
	// register refuses a rule of another kind that names one.
	Refusal apicode.Code
	// Record is the record a callerLegionDaemon or callerStepWriter route writes, as its refusal of
	// a writer that is no daemon of the issue names it: "a step record", "a plan"
	// (refuseNotTheDaemon).
	Record string
	// NativeSessionID makes a callerNamedSession route read the session id of its path in the form
	// Envoy routes (native.ValidNativeSessionID), which holds / and no :, since a check-in names its
	// session in that form; every other such route reads RequestSessionID's form.
	NativeSessionID bool
}

type CallerKind uint8

const (
	CallerUndeclared CallerKind = iota
	CallerNone
	CallerSignedIn
	CallerBearer
	CallerBrowser
	CallerPerson
	CallerPersonApprove
	CallerOwnSession
	CallerLegionDaemon
	CallerFenceRaiser
	CallerRoleHolderDaemon
	CallerNoticeDaemon
	CallerResultsToken
	CallerAuthor
	CallerFollower
	CallerProjectRepositoryReader
	CallerAccessAccount
	CallerServiceAlone
	CallerSubscriptionRemover
	CallerUnscoped
	CallerProjectController
	CallerIssueCreator
	CallerStepWriter
	CallerProjectDaemon
	CallerPageOrBrokerToken
	CallerExclusionRosterReader
	CallerThePerson
	CallerPersonalCredential
	CallerAdmin
	CallerAdminApprove
	CallerSettings
	CallerSettingsOrController
	CallerBoxSession
	CallerSessionMoveConsumer
	CallerBrowserSignIn
	CallerProvenSession
	CallerPrivacyStore
	CallerSignInPerson
	CallerSignInApprove
	CallerReportSession
	CallerReportDaemon
	CallerNamedSession
	CallerIssuePlan
	CallerTaskExecutionDaemon
	CallerTaskRelease
	CallerWorkflowWaitSession
	CallerIssueCloser
	CallerResultSupersession
)

type StatusBody struct {
	Status      int
	Body        any
	Advice      any
	OtherAdvice []any
}

type IDRoute struct {
	Kind            string
	WithinIssue     bool
	Blocks          bool
	NotFound        apicode.Code
	NotFoundMessage string
	BlockNotFound   apicode.Code
	Reason          string
	Opaque          bool
}

// ScopeRule is the rule that admits a credential lacking the scopes of a route's caller kind: none
// (NoScopeRule), where the scopes alone decide, or the rule of a project's registered Legion
// controller (ControllerRule, controller_rule.go).
type ScopeRule uint8

type Scopes []string

type WriteScope string

const (
	NoScopeRule ScopeRule = iota
	ControllerRule
)

const (
	ScopeProject       WriteScope = "project"
	ScopeSession       WriteScope = "session"
	ScopeDeployment    WriteScope = "deployment"
	ScopeProjectInBody WriteScope = "project-in-body"
	ScopeNoWrite       WriteScope = "no-write"
)

func (rule ScopeRule) String() string {
	if rule == ControllerRule {
		return "controller"
	}
	return ""
}

// AuthorityRule is the right that a request needs which sends the member, the query key or the header Where,
// with Value where the rule names one. It states one of Scopes, Caller and Anyone. Caller is a caller rule for
// such a request beside the route's own, and its kind is one that a late gate alone decides. Scope is
// ScopeDeployment where such a request belongs to the deployment and the route's others do not: a credential
// that names a project is then refused before the right is read. CreatesCredential is the route's field of that
// name for such a request alone, and RefusesApproveOnly keeps such a request from an approve-only token, which
// the route admits to its others.
//
// A header is there or it is not, whatever it holds, so the rules on one come in pairs: one for the request
// that sends it and one, Absent, for the request that does not.
type AuthorityRule struct {
	Where       AuthorityWhere
	Value       string
	Absent      bool
	Anyone      bool
	Scopes      Scopes
	Alternative ScopeRule
	Caller      Caller
	Scope       WriteScope

	CreatesCredential  bool
	RefusesApproveOnly bool
}

// AnyoneChanges states of each field of a body that a caller whom the row admits may change it,
// whatever the scopes of its token are.
func AnyoneChanges(fields ...string) []AuthorityRule {
	rules := make([]AuthorityRule, 0, len(fields))
	for _, field := range fields {
		rules = append(rules, AuthorityRule{Where: AuthorityWhere{In: PartBody, Name: field}, Anyone: true})
	}
	return rules
}

type AuthorityWhere struct {
	In   RequestPart
	Name string
}

type BodyKind int

type BodyLimit struct {
	Bytes   int64
	Code    apicode.Code
	Message string
}

type DocumentOwnerKind int

type ListBounds struct {
	Default int
	Max     int
	Whole   bool
	Counts  bool
}

type PositionField struct {
	Field string
	Type  PositionType
}

type PositionType string

// ProjectPath is the object of a route's path whose project the project check resolves.
type ProjectPath int

// RequestBody is what a route reads of its request's body. WritesContent is an upload whose bytes
// the server writes to a document.
type RequestBody struct {
	Kind          BodyKind
	Type          any
	Arms          map[string]reflect.Type
	Optional      bool
	Opaque        string
	TextChecked   bool
	Sensitive     bool
	WritesContent bool
}

type RequestPart string

type ResourceKind string

type Versions int

const (
	BodyNone BodyKind = iota
	BodyJSON
	BodyUpload
	BodyStateUnion
	BodyKindUnion
	BodyBytes
)

const (
	DocumentOwnerNone DocumentOwnerKind = iota
	DocumentOwnerIssue
	DocumentOwnerProject
)

const (
	KindCollection  ResourceKind = "collection"
	KindLog         ResourceKind = "log"
	KindItem        ResourceKind = "item"
	KindSingleton   ResourceKind = "singleton"
	KindState       ResourceKind = "state"
	KindReport      ResourceKind = "report"
	KindComputation ResourceKind = "computation"
	KindBytes       ResourceKind = "bytes"
	KindStream      ResourceKind = "stream"
)

const (
	OnlyV2 Versions = iota + 1
	OnlyInternal
)

const (
	PartBody  RequestPart = "body"
	PartPath  RequestPart = "path"
	PartQuery RequestPart = "query"

	PartHeader RequestPart = "header"
)

const (
	PositionInteger   PositionType = "integer"
	PositionTimeAndID PositionType = "time,id"
)

const (
	ProjectPathNone ProjectPath = iota
	ProjectPathIssue
	ProjectPathProject
	ProjectPathArtifact
	ProjectPathAsk
	ProjectPathComment
	ProjectPathMessage
	ProjectPathResult
	ProjectPathSession
)

func (bounds ListBounds) Limits() (least, fallback, most int) {
	least, fallback, most = 1, bounds.Default, bounds.Max
	if bounds.Counts {
		least = 0
	}
	if bounds == (ListBounds{}) {
		fallback, most = DefaultListLimit, MaxListLimit
	}
	return least, fallback, most
}

type SightClass int

const (
	SightUnset SightClass = iota
	SightPath
	SightFiltered
	SightUntilPrivate
	SightOpenOnly
	SightOwn
	SightDeployment
	SightProjectSettings
)

// String is the class as a route's declaration names it, for a refusal of the table and a test's
// message.
func (class SightClass) String() string {
	switch class {
	case SightPath:
		return "sightPath"
	case SightFiltered:
		return "sightFiltered"
	case SightUntilPrivate:
		return "sightUntilPrivate"
	case SightOpenOnly:
		return "sightOpenOnly"
	case SightOwn:
		return "sightOwn"
	case SightDeployment:
		return "sightDeployment"
	case SightProjectSettings:
		return "sightProjectSettings"
	}
	return "sightUnset"
}

type RouteIndexPosition struct {
	Field string `json:"field"`
	Type  string `json:"type"`
}

const RecipientPreference = `return=representation; include="dispatch-recipients"`

const WriteRecipientAnswerDescription = "The optional write_recipients member names receiving people, sessions and addressed roles. " +
	"It is a write-time routing snapshot, not a delivery receipt. " +
	"It leaves out the events of a project that the caller does not see. The report of an unsubscribe request is the exception: it names its own event. " +
	"It leaves out each session, and each role of a project, that the caller does not see. " +
	"One that the caller's own comment or message is addressed to stays, with the state of its delivery. " +
	"For a role of a project that the caller does not see, that state is queued, whether or not a session holds the role. " +
	"No session_id names a session that the caller does not see, and a role on the route that such a session holds reads as one that nobody holds. " +
	"For a limited member the snapshot names only people visible on items in the event's project. An inbox subscription alone does not make a person visible. " +
	"What a limited member writes reaches only a session whose login names the project in which it stands or, for a direct message, one that its writer sees. " +
	"An event that also shows a limited member's question or answer counts as what they write, except for the session that asked the question: it gets each answer of a full member. " +
	"A session of which no login ever named such a project is left out, and a delivery addressed to it is failed. " +
	"A role then reads will_keep, or queued in a delivery, without a session_id, because its holder's login is judged when the copy is handed over. " +
	"An event-bearing write by a limited member never claims the audience is complete. " +
	"An event or a recipient that is left out does not change known, so a known empty audience does not say that nobody receives the event. " +
	"Unknown and absent audiences never mean nobody. Claims and routes can change before publication, whose record remains authoritative. " +
	"For an array or bodiless success, Prefer: " + RecipientPreference + " requests an object with value holding the original answer and optional write_recipients beside it. " +
	"A negotiated bodiless 204 becomes 200 with value null. Without that preference, the original array or 204 is unchanged. " +
	"Preference changes neither the write's idempotency identity nor its canonical recovery answer."

// OnWire says that a request or an answer carries the field. The tag dispatch:"private" keeps a field
// off the wire that another package needs exported.
func OnWire(field reflect.StructField) bool {
	return field.IsExported() && field.Tag.Get("dispatch") != "private"
}

package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

type Versions int

const (
	OnlyV2 Versions = iota + 1
)

func versionPrefix(version apiVersion) string {
	if version == apiV2 {
		return "/api/v2"
	}
	return "/api/v1"
}

type successor struct {
	Method  string
	Pattern string
	Query   string
	Path    map[string]string
	Deleted bool
	None    string
}

func successorIs(method, target string, bindings ...string) successor {
	pattern, query, _ := strings.Cut(target, "?")
	next := successor{Method: method, Pattern: pattern, Query: query}
	for _, binding := range bindings {
		name, value, _ := strings.Cut(binding, "=")
		if next.Path == nil {
			next.Path = map[string]string{}
		}
		next.Path[name] = value
	}
	return next
}

func deletedFor(method, target string, bindings ...string) successor {
	next := successorIs(method, target, bindings...)
	next.Deleted = true
	return next
}

func (next successor) whenNone(pattern string) successor {
	next.None = pattern
	return next
}

func testHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}

type ResourceKind string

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

type PositionType string

const (
	PositionInteger   PositionType = "integer"
	PositionTimeAndID PositionType = "time,id"
)

type PositionField struct {
	Field string
	Type  PositionType
}

type ListBounds struct {
	Default int
	Max     int
	Whole   bool
	Counts  bool
}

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

type BodyKind int

const (
	BodyNone BodyKind = iota
	BodyJSON
	BodyUpload
	BodyStateUnion
	BodyKindUnion
	BodyBytes
)

type RequestBody struct {
	Kind        BodyKind
	Type        any
	Arms        map[string]any
	Optional    bool
	Opaque      string
	TextChecked bool
	Sensitive   bool
}

type BodyLimit struct {
	Bytes   int64
	Code    apicode.Code
	Message string
}

var (
	jsonBodyLimit              = bodyLimitOf(maxJSONRequestBytes, errJSONTooLarge)
	uploadBodyLimit            = bodyLimitOf(keyedBodyMax, errUploadTooLarge)
	handoffBodyLimit           = bodyLimitOf(handoffRequestLimit, errHandoffTooLarge)
	markdownRoundTripBodyLimit = bodyLimitOf(markdownRoundTripLimit, errMarkdownRoundTripTooLarge)
	fileRoundTripBodyLimit     = bodyLimitOf(fileRoundTripLimit, errFileRoundTripTooLarge)
)

func bodyLimitOf(bytes int64, tooLarge *apiError) BodyLimit {
	return BodyLimit{Bytes: bytes, Code: tooLarge.code, Message: tooLarge.message}
}

func bodyLimitRefusal(limit BodyLimit) *apiError {
	switch {
	case limit.Code.IsZero():
		return nil
	case limit == uploadBodyLimit:
		return errUploadTooLarge
	}
	return errorf(limit.Code, "%s", limit.Message)
}

type RequestPart string

const (
	PartBody  RequestPart = "body"
	PartPath  RequestPart = "path"
	PartQuery RequestPart = "query"
)

type AuthorityWhere struct {
	In   RequestPart
	Name string
}

type AuthorityRule struct {
	Where       AuthorityWhere
	Value       string
	Absent      bool
	Scopes      Scopes
	Alternative ScopeRule
}

// resolver the project check calls (withinProjectScope, projectResolver): the project of the
type ProjectPath int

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
	ProjectPathMarkedDocument
)

type DocumentOwnerKind int

const (
	DocumentOwnerNone DocumentOwnerKind = iota
	DocumentOwnerIssue
	DocumentOwnerProject
)

type routeRow struct {
	Method       string
	Pattern      string
	Caller       callerRule
	Sight        sightClass
	Description  string
	Handler      http.HandlerFunc
	VariesOnAsks bool
	Versions     routeVersions
	OfINFRA979   bool

	Resource     string
	Kind         resourceKind
	Key          string
	TimeFields   []string
	Position     positionField
	CrossProject bool

	Query       any
	Body        requestBody
	Shape       routeShape
	Refusals    []apicode.Refusal
	RefusalForm RefusalForm
	List        listBounds

	Authorities             []authorityRule
	CreatesCredential       bool
	CreatesCredentialStates []string
	Scope                   writeScope
	WritesContent           bool
	ProjectOf               projectPath
	HidesRow                func(id string) error
	AdminsReach             bool
	AccessAccountsReach     bool
	PrivacyStoresReach      bool
	SessionPath             string
	IDs                     *idRoute
	Read                    readEntry
	// the limited-token gate (refuseLimitedToken) lets a results-only, an approve-only, a read-only
	CallerIntrospection bool
	DelegationRead      bool
	Judge               *JudgeAdmission
	PublisherReads      bool
	DeploysScope        bool
	TargetsPathIssue    bool
	SendsOnLaterPost    bool
	OutsideTeam         OutsideTeam

	CLI        []cliBinding
	NoCommand  string
	DataChecks []dataCheck

	BodyLimit              routeBodyLimit
	RefusesClosedOwner     bool
	NoRequestKey           bool
	RequiresRequestKey     bool
	NoWriteRecipients      bool
	NoSession              bool
	AuthorizeRequestKey    func(http.ResponseWriter, *http.Request) bool
	AuthorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) bool
	ProjectScopedCallers   bool
	OwnProjectOnly         bool
	Replay                 keyedReplay
	Reread                 keyedReread
	Resumes                bool
	RefuseKey              func(*server, http.ResponseWriter, *http.Request, error, json.RawMessage)
	KeyedFor               func(*http.Request) (keyedRoute, bool)
	AnswerHoldsSecret      bool
	CacheControl           string
	DocumentOwner          documentOwnerKind
	StatusChangeForm       bool
	AnswersLatency         bool
	RefusesCut             bool
	AbsentFields           []asof.AbsentField
	Freshness              Freshness
	Deadline               Deadline
	DecisionBlockExempt    string
	GoingExempt            string
}

func (row routeRow) bodyLimit() routeBodyLimit {
	switch {
	case !row.BodyLimit.Code.IsZero():
		return row.BodyLimit
	case row.Body.Kind == BodyUpload:
		return uploadBodyLimit
	default:
		return jsonBodyLimit
	}
}

type apiRoute struct {
	routeRow
	Version   apiVersion
	Successor successor
	// /api/v2. The limited-token gate (refuseLimitedToken) refuses it on every route of both
	ResultsScope bool
	// (refuseLimitedToken) refuses an approve-only token on every other route of both versions
	ApproveOnly bool
	// past refuseLimitedToken on such a route and is held to these states once the decoder has
	ApproveStates       []string
	ApproveApprovalAsks bool
	Delegation          delegationWrite
	DelegationState     string
	storesNothing       bool
	columns             bool
	ref                 RouteRef
	handlerKey          HandlerKey
}

func (route apiRoute) shape() routeShape {
	shape := route.Shape
	if reportsWriteRecipients(route) {
		if shape.Status == http.StatusNoContent {
			shape.Also = append(slices.Clone(shape.Also), routeAnswer{Status: http.StatusOK, Body: writeEmptyResponse{}})
		}
	}
	if !route.columns {
		return shape
	}
	if route.refusalForm() == apirefusal.V2Problem && slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == apicode.ArtifactDeleted }) {
		shape.Refusals = append(slices.Clone(shape.Refusals), routeAnswer{Status: apicode.ArtifactDeleted.Status(), Body: artifactDeletedBody{}})
	}
	shape.Params = route.Query
	switch route.Body.Kind {
	case BodyJSON, BodyUpload:
		shape.Request = route.Body.Type
		shape.Multipart = route.Body.Kind == BodyUpload
	case BodyBytes:
		shape.OpaqueRequest = route.Body.Opaque
	}
	shape.OptionalRequest = route.Body.Optional
	return shape
}

func v1Route(s *server, declaration routeDecl) apiRoute {
	row := routeRow{
		Method: declaration.Method, Pattern: declaration.Pattern, Caller: declaration.Caller, Sight: declaration.Sight,
		Description: declaration.Description,
		Scope:       declaration.WriteClass, WritesContent: declaration.WritesContent, Shape: declaration.Shape,
		IDs: declaration.ID, Read: declaration.Read, CreatesCredential: declaration.CreatesCredential,
		DelegationRead: declaration.DelegationRead, VariesOnAsks: declaration.VariesOnAsks, HidesRow: declaration.HidesRow, BodyLimit: declaration.bodyLimit(),
		RefusesClosedOwner: declaration.RefusesClosedOwner, Resumes: declaration.Resumes,
		Reread: declaration.Reread, AnswerHoldsSecret: declaration.AnswerHoldsSecret,
		StatusChangeForm: declaration.StatusChangeForm, AnswersLatency: declaration.AnswersLatency,
		AbsentFields: declaration.AbsentFields, Freshness: declaration.Freshness, Deadline: declaration.Deadline,
		GoingExempt: declaration.GoingExempt, Judge: declaration.Judge, DeploysScope: declaration.DeploysScope,
		TargetsPathIssue: declaration.TargetsPathIssue, SendsOnLaterPost: declaration.SendsOnLaterPost, ProjectOf: projectPathOf(declaration.ProjectOf, declaration.Pattern),
	}
	switch {
	case declaration.HandlerKey != "":
		row.Handler = s.deps.BoundHandlers[declaration.HandlerKey]
	case declaration.Handler != nil:
		row.Handler = s.bound(declaration.Handler)
	}
	if strings.Contains(row.Pattern, "{session_id}") {
		row.SessionPath = "session_id"
	}
	if declaration.Replay != nil {
		row.Replay = declaration.Replay(s)
	}
	row.RefuseKey = declaration.RefuseKey
	row.DocumentOwner = documentOwnerOf(row.Pattern)
	if declaration.ResolvesQueryIDPrefix {
		row.Refusals = []apicode.Refusal{refPrefixAmbiguousRefusal}
	}
	return apiRoute{
		routeRow: row, Version: apiV1, Successor: declaration.Successor, ResultsScope: declaration.ResultsScope,
		handlerKey: declaration.HandlerKey,
	}
}

func (declaration routeDecl) bodyLimit() routeBodyLimit {
	if !declaration.BodyLimit.Code.IsZero() {
		return declaration.BodyLimit
	}
	return jsonBodyLimit
}

func documentOwnerOf(pattern string) documentOwnerKind {
	switch {
	case addresses(pattern, "/api/v1/issues/{key}/artifacts/{slug}"):
		return DocumentOwnerIssue
	case addresses(pattern, "/api/v1/projects/{key}/artifacts/{slug}"):
		return DocumentOwnerProject
	}
	return DocumentOwnerNone
}

func mountRow(row routeRow) []apiRoute {
	row.ProjectOf = projectPathOf(row.ProjectOf, row.Pattern)
	versions := []apiVersion{apiV1, apiV2}
	if row.Versions == OnlyV2 {
		versions = []apiVersion{apiV2}
	}
	routes := make([]apiRoute, 0, len(versions))
	for _, version := range versions {
		mounted := apiRoute{routeRow: row, Version: version, columns: true}
		mounted.Pattern = versionPrefix(version) + row.Pattern
		mounted.BodyLimit = row.bodyLimit()
		if version == apiV1 {
			mounted.Successor = successor{Method: row.Method, Pattern: row.Pattern}
		}
		routes = append(routes, mounted)
	}
	return routes
}

func testHookRoutes(s *server, hook routeDecl) []apiRoute {
	atV1 := v1Route(s, hook)
	atV2 := atV1
	atV2.Pattern = testHookV2Pattern(hook.Pattern)
	atV2.Version = apiV2
	atV1.Successor = successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []apiRoute{atV1, atV2}
}

func servedAt(version apiVersion, routes []apiRoute) []apiRoute {
	count := 0
	for index := range routes {
		if routes[index].Version == version {
			count++
		}
	}
	served := slices.Grow(routes[:0:0], count)
	for index := range routes {
		if routes[index].Version == version {
			served = append(served, routes[index])
		}
	}
	return served
}

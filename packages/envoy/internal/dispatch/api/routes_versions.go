package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Versions is routing.Versions: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type Versions = routing.Versions

// OnlyV2 is routing.OnlyV2: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const OnlyV2 = routing.OnlyV2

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

func testHookV2Pattern(pattern string) string { return routing.TestHookV2Path(pattern) }

// ResourceKind is routing.ResourceKind: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type ResourceKind = routing.ResourceKind

// KindCollection is routing.KindCollection: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindCollection = routing.KindCollection

// KindLog is routing.KindLog: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindLog = routing.KindLog

// KindItem is routing.KindItem: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindItem = routing.KindItem

// KindSingleton is routing.KindSingleton: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindSingleton = routing.KindSingleton

// KindState is routing.KindState: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindState = routing.KindState

// KindReport is routing.KindReport: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindReport = routing.KindReport

// KindComputation is routing.KindComputation: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindComputation = routing.KindComputation

// KindBytes is routing.KindBytes: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindBytes = routing.KindBytes

// KindStream is routing.KindStream: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const KindStream = routing.KindStream

// PositionType is routing.PositionType: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type PositionType = routing.PositionType

// PositionInteger is routing.PositionInteger: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const PositionInteger = routing.PositionInteger

// PositionTimeAndID is routing.PositionTimeAndID: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const PositionTimeAndID = routing.PositionTimeAndID

// PositionField is routing.PositionField: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type PositionField = routing.PositionField

// ListBounds is routing.ListBounds: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type ListBounds = routing.ListBounds

// BodyKind is routing.BodyKind: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type BodyKind = routing.BodyKind

// BodyNone is routing.BodyNone: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const BodyNone = routing.BodyNone

// BodyJSON is routing.BodyJSON: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const BodyJSON = routing.BodyJSON

// BodyUpload is routing.BodyUpload: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const BodyUpload = routing.BodyUpload

// BodyStateUnion is routing.BodyStateUnion: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const BodyStateUnion = routing.BodyStateUnion

// BodyKindUnion is routing.BodyKindUnion: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const BodyKindUnion = routing.BodyKindUnion

// BodyBytes is routing.BodyBytes: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const BodyBytes = routing.BodyBytes

// RequestBody is routing.RequestBody: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type RequestBody = routing.RequestBody

// BodyLimit is routing.BodyLimit: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type BodyLimit = routing.BodyLimit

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

// RequestPart is routing.RequestPart: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type RequestPart = routing.RequestPart

// PartBody is routing.PartBody: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const PartBody = routing.PartBody

// PartPath is routing.PartPath: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const PartPath = routing.PartPath

// PartQuery is routing.PartQuery: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const PartQuery = routing.PartQuery

// AuthorityWhere is routing.AuthorityWhere: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type AuthorityWhere = routing.AuthorityWhere

// AuthorityRule is routing.AuthorityRule: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type AuthorityRule = routing.AuthorityRule

// ProjectPath is routing.ProjectPath: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type ProjectPath = routing.ProjectPath

// ProjectPathNone is routing.ProjectPathNone: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathNone = routing.ProjectPathNone

// ProjectPathIssue is routing.ProjectPathIssue: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathIssue = routing.ProjectPathIssue

// ProjectPathProject is routing.ProjectPathProject: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathProject = routing.ProjectPathProject

// ProjectPathArtifact is routing.ProjectPathArtifact: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathArtifact = routing.ProjectPathArtifact

// ProjectPathAsk is routing.ProjectPathAsk: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathAsk = routing.ProjectPathAsk

// ProjectPathComment is routing.ProjectPathComment: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathComment = routing.ProjectPathComment

// ProjectPathMessage is routing.ProjectPathMessage: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathMessage = routing.ProjectPathMessage

// ProjectPathResult is routing.ProjectPathResult: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathResult = routing.ProjectPathResult

// ProjectPathSession is routing.ProjectPathSession: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathSession = routing.ProjectPathSession

// ProjectPathMarkedDocument is routing.ProjectPathMarkedDocument: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const ProjectPathMarkedDocument = routing.ProjectPathMarkedDocument

// DocumentOwnerKind is routing.DocumentOwnerKind: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
type DocumentOwnerKind = routing.DocumentOwnerKind

// DocumentOwnerNone is routing.DocumentOwnerNone: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const DocumentOwnerNone = routing.DocumentOwnerNone

// DocumentOwnerIssue is routing.DocumentOwnerIssue: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const DocumentOwnerIssue = routing.DocumentOwnerIssue

// DocumentOwnerProject is routing.DocumentOwnerProject: move 20261228030435-dispatch-route-policy put the declaration there.
//
//go:fix inline
const DocumentOwnerProject = routing.DocumentOwnerProject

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

	Query    any
	Body     requestBody
	Shape    routeShape
	Refusals []apicode.Refusal
	List     listBounds

	Authorities             []authorityRule
	CreatesCredential       bool
	CreatesCredentialStates []string
	Scope                   writeScope
	WritesContent           bool
	ProjectOf               projectPath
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

	CLI        []cliBinding
	NoCommand  string
	DataChecks []dataCheck

	BodyLimit              routeBodyLimit
	RefusesClosedOwner     bool
	NoRequestKey           bool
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
	// replaces is the reference of the row of package api whose route a module's operation serves,
	// and zero where it serves no row's.
	replaces   RouteRef
	handlerKey HandlerKey
	// hooks are the lookups that a module's binding gives the layers of its operation; a row has
	// none, and the layers read package api's own.
	hooks routing.Hooks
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
		DelegationRead: declaration.DelegationRead, VariesOnAsks: declaration.VariesOnAsks, BodyLimit: declaration.bodyLimit(),
		RefusesClosedOwner: declaration.RefusesClosedOwner, Resumes: declaration.Resumes,
		Reread: declaration.Reread, AnswerHoldsSecret: declaration.AnswerHoldsSecret,
		StatusChangeForm: declaration.StatusChangeForm, AnswersLatency: declaration.AnswersLatency,
		AbsentFields: declaration.AbsentFields, Freshness: declaration.Freshness, Deadline: declaration.Deadline,
		GoingExempt: declaration.GoingExempt, Judge: declaration.Judge, DeploysScope: declaration.DeploysScope,
		TargetsPathIssue: declaration.TargetsPathIssue, ProjectOf: projectPathOf(declaration.ProjectOf, declaration.Pattern),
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

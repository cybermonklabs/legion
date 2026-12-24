package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
)

type routeVersions = apiroute.Versions

const onlyV2 = apiroute.OnlyV2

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

type resourceKind = apiroute.ResourceKind

const (
	kindCollection  = apiroute.KindCollection
	kindLog         = apiroute.KindLog
	kindItem        = apiroute.KindItem
	kindSingleton   = apiroute.KindSingleton
	kindState       = apiroute.KindState
	kindReport      = apiroute.KindReport
	kindComputation = apiroute.KindComputation
	kindBytes       = apiroute.KindBytes
	kindStream      = apiroute.KindStream
)

type positionType = apiroute.PositionType

const (
	positionInteger   = apiroute.PositionInteger
	positionTimeAndID = apiroute.PositionTimeAndID
)

type positionField = apiroute.PositionField

type listBounds apiroute.ListBounds

func (bounds listBounds) limits() (least, fallback, most int) {
	least, fallback, most = 1, bounds.Default, bounds.Max
	if bounds.Counts {
		least = 0
	}
	if bounds == (listBounds{}) {
		fallback, most = defaultListLimit, maxListLimit
	}
	return least, fallback, most
}

type bodyKind = apiroute.BodyKind

const (
	bodyNone       = apiroute.BodyNone
	bodyJSON       = apiroute.BodyJSON
	bodyUpload     = apiroute.BodyUpload
	bodyStateUnion = apiroute.BodyStateUnion
	bodyKindUnion  = apiroute.BodyKindUnion
	bodyBytes      = apiroute.BodyBytes
)

type requestBody = apiroute.RequestBody

type routeBodyLimit struct {
	Bytes    int64
	TooLarge *apiError
}

var (
	jsonBodyLimit              = routeBodyLimit{maxJSONRequestBytes, errJSONTooLarge}
	uploadBodyLimit            = routeBodyLimit{keyedBodyMax, errUploadTooLarge}
	handoffBodyLimit           = routeBodyLimit{handoffRequestLimit, errHandoffTooLarge}
	markdownRoundTripBodyLimit = routeBodyLimit{markdownRoundTripLimit, errMarkdownRoundTripTooLarge}
	fileRoundTripBodyLimit     = routeBodyLimit{fileRoundTripLimit, errFileRoundTripTooLarge}
)

type requestPart = apiroute.RequestPart

const (
	partBody  = apiroute.PartBody
	partPath  = apiroute.PartPath
	partQuery = apiroute.PartQuery
)

type authorityWhere = apiroute.AuthorityWhere
type authorityRule = apiroute.AuthorityRule

// resolver the project check calls (withinProjectScope, projectResolver): the project of the
type projectPath = apiroute.ProjectPath

const (
	projectPathNone           = apiroute.ProjectPathNone
	projectPathIssue          = apiroute.ProjectPathIssue
	projectPathProject        = apiroute.ProjectPathProject
	projectPathArtifact       = apiroute.ProjectPathArtifact
	projectPathAsk            = apiroute.ProjectPathAsk
	projectPathComment        = apiroute.ProjectPathComment
	projectPathMessage        = apiroute.ProjectPathMessage
	projectPathResult         = apiroute.ProjectPathResult
	projectPathSession        = apiroute.ProjectPathSession
	projectPathMarkedDocument = apiroute.ProjectPathMarkedDocument
)

type documentOwnerKind int

const (
	documentOwnerNone documentOwnerKind = iota
	documentOwnerIssue
	documentOwnerProject
)

type routeRow struct {
	Method       string
	Pattern      string
	Auth         routeAuth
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

	OAuthScopes             routeScopeSet
	OAuthAlternative        scopeRule
	Authorities             []authorityRule
	CreatesCredential       bool
	CreatesCredentialStates []string
	Scope                   writeScope
	WritesContent           bool
	ProjectOf               projectPath
	AdminsReach             bool
	AccessAccountsReach     bool
	PrivacyStoresReach       bool
	// (`session_id`), which withinSessionScope holds a credential that proved a session to;
	SessionPath string
	IDs         *idRoute
	Read        readEntry
	// the limited-token gate (refuseLimitedToken) lets a results-only, an approve-only, a read-only
	CallerIntrospection bool
	DelegationRead      bool

	CLI        []cliBinding
	NoCommand  string
	DataChecks []dataCheck

	BodyLimit routeBodyLimit
	// spooled (refuseUploadToAClosedIssue).
	RefusesClosedOwner   bool
	NoRequestKey         bool
	NoSession            bool
	ProjectScopedCallers bool
	Replay               keyedReplay
	Reread               keyedReread
	Resumes              bool
	RefuseKey            func(http.ResponseWriter, *http.Request, error, json.RawMessage)
	KeyedFor             func(*http.Request) (keyedRoute, bool)
	AnswerHoldsSecret    bool
	DocumentOwner        documentOwnerKind
}

// bindDomainRow brings a domain declaration into the existing catalogue. A
// caller sets any assembly-only fields (for example, keyed replay) separately.
func bindDomainRow(row apiroute.Row) routeRow {
	return routeRow{
		Method: row.Method, Pattern: row.Pattern, Auth: row.Auth, Sight: sightClass(row.Sight),
		Description: row.Description, Handler: row.Handler, VariesOnAsks: row.VariesOnAsks,
		Versions: row.Versions, OfINFRA979: row.OfINFRA979,
		Resource: row.Resource, Kind: row.Kind, Key: row.Key, TimeFields: row.TimeFields,
		Position: row.Position, CrossProject: row.CrossProject,
		Query: row.Query, Body: row.Body, Shape: routeShape(row.Shape), Refusals: row.Refusals,
		List:        listBounds(row.List),
		OAuthScopes: row.OAuthScopes, OAuthAlternative: row.OAuthAlternative,
		Authorities: row.Authorities, CreatesCredential: row.CreatesCredential,
		CreatesCredentialStates: row.CreatesCredentialStates, Scope: row.Scope, ProjectOf: row.ProjectOf,
		AdminsReach: row.AdminsReach, AccessAccountsReach: row.AccessAccountsReach, SessionPath: row.SessionPath,
		IDs: (*idRoute)(row.IDs), Read: row.Read, CallerIntrospection: row.CallerIntrospection,
		DelegationRead: row.DelegationRead, NoRequestKey: row.NoRequestKey, NoSession: row.NoSession,
		ProjectScopedCallers: row.ProjectScopedCallers,
	}
}

func (s *server) writeRetryAfter(w http.ResponseWriter, r *http.Request, code apicode.Code, retryAfter int, message string) {
	refusal := errorf(code, "%s", message)
	refusal.retryAfter = retryAfter
	s.writeHandlerError(w, r, refusal)
}

func (row routeRow) bodyLimit() routeBodyLimit {
	switch {
	case row.BodyLimit.TooLarge != nil:
		return row.BodyLimit
	case row.Body.Kind == bodyUpload:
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
	case bodyJSON, bodyUpload:
		shape.Request = route.Body.Type
		shape.Multipart = route.Body.Kind == bodyUpload
	case bodyBytes:
		shape.OpaqueRequest = route.Body.Opaque
	}
	shape.OptionalRequest = route.Body.Optional
	return shape
}

func v1Route(s *server, declaration routeDecl, replays map[string]keyedRoute) apiRoute {
	row := routeRow{
		Method: declaration.Method, Pattern: declaration.Pattern, Auth: declaration.Auth, Sight: declaration.Sight,
		Description: declaration.Description, Handler: s.bound(declaration.Handler),
		Scope: declaration.WriteClass, WritesContent: declaration.WritesContent, OAuthScopes: declaration.OAuthScopes, OAuthAlternative: declaration.OAuthAlternative,
		Shape: declaration.Shape, IDs: declaration.ID, Read: declaration.Read, CreatesCredential: declaration.CreatesCredential,
		VariesOnAsks: declaration.VariesOnAsks,
	}
	name := row.Method + " " + row.Pattern
	row.ProjectOf = projectPathOf(row.Pattern)
	if strings.Contains(row.Pattern, "{session_id}") {
		row.SessionPath = "session_id"
	}
	limit, tooLarge := routeBody(row.Method, row.Pattern)
	row.BodyLimit = routeBodyLimit{limit, tooLarge}
	row.RefusesClosedOwner = name == issueUploadRoute
	keyed := replays[name]
	row.Replay, row.Resumes, row.RefuseKey = keyed.replay, keyed.resumes, keyed.refuse
	row.Reread = keyedRereads[name]
	row.AnswerHoldsSecret = answerHoldsSecret[name]
	row.DocumentOwner = documentOwnerOf(row.Pattern)
	return apiRoute{routeRow: row, Version: apiV1, Successor: declaration.Successor, ResultsScope: declaration.ResultsScope}
}

func documentOwnerOf(pattern string) documentOwnerKind {
	switch {
	case addresses(pattern, "/api/v1/issues/{key}/artifacts/{slug}"):
		return documentOwnerIssue
	case addresses(pattern, "/api/v1/projects/{key}/artifacts/{slug}"):
		return documentOwnerProject
	}
	return documentOwnerNone
}

func mountRow(row routeRow) []apiRoute {
	if row.ProjectOf == projectPathNone {
		row.ProjectOf = projectPathOf(row.Pattern)
	}
	versions := []apiVersion{apiV1, apiV2}
	if row.Versions == onlyV2 {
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
	atV1 := v1Route(s, hook, nil)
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

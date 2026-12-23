package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type routeVersions int

const (
	onlyV2 routeVersions = iota + 1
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

type resourceKind string

const (
	kindCollection  resourceKind = "collection"
	kindLog         resourceKind = "log"
	kindItem        resourceKind = "item"
	kindSingleton   resourceKind = "singleton"
	kindState       resourceKind = "state"
	kindReport      resourceKind = "report"
	kindComputation resourceKind = "computation"
	kindBytes       resourceKind = "bytes"
	kindStream      resourceKind = "stream"
)

type positionType string

const (
	positionInteger   positionType = "integer"
	positionTimeAndID positionType = "time,id"
)

type positionField struct {
	Field string
	Type  positionType
}

type listBounds struct {
	Default int
	Max     int
	Whole   bool
	Counts  bool
}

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

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
	bodyUpload
	bodyStateUnion
	bodyKindUnion
	bodyBytes
)

type requestBody struct {
	Kind        bodyKind
	Type        any
	Arms        map[string]any
	Optional    bool
	Opaque      string
	TextChecked bool
}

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

type requestPart string

const (
	partBody  requestPart = "body"
	partPath  requestPart = "path"
	partQuery requestPart = "query"
)

type authorityWhere struct {
	In   requestPart
	Name string
}

type authorityRule struct {
	Where       authorityWhere
	Value       string
	Absent      bool
	Scopes      routeScopeSet
	Alternative scopeRule
}

// resolver the project check calls (withinProjectScope, projectResolver): the project of the
type projectPath int

const (
	projectPathNone projectPath = iota
	projectPathIssue
	projectPathProject
	projectPathArtifact
	projectPathAsk
	projectPathComment
	projectPathMessage
	projectPathResult
	projectPathSession
	projectPathMarkedDocument
)

type documentOwnerKind int

const (
	documentOwnerNone documentOwnerKind = iota
	documentOwnerIssue
	documentOwnerProject
)

type routeRow struct {
	Method  string
	Pattern string
	// Caller is who may call the route (callerRule, route_callers.go), which the router enforces
	// before the handler (gateCallerRule, gateCallerRuleLate) and register refuses a row that does
	// not state (callerRuleRefusals).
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

	// Authorities are the scopes one value of a request needs beside the scopes the caller rule
	// implies (R1.8).
	Authorities []authorityRule
	// CreatesCredential marks a whole route a box sign-in with approve cannot call.
	// CreatesCredentialStates marks only the listed states of a route that takes several.
	// The gates refuse before the handler and the keyed layer.
	CreatesCredential       bool
	CreatesCredentialStates []string
	Scope                   writeScope
	ProjectOf               projectPath
	AdminsReach             bool
	AccessAccountsReach     bool
	SessionPath             string
	IDs                     *idRoute
	Read                    readEntry
	// the limited-token gate (refuseLimitedToken) lets a results-only, an approve-only, a read-only
	CallerIntrospection bool
	DelegationRead      bool

	CLI        []cliBinding
	NoCommand  string
	DataChecks []dataCheck

	BodyLimit routeBodyLimit
	// spooled (refuseUploadToAClosedIssue).
	RefusesClosedOwner bool
	NoRequestKey       bool
	// one project, so the project check (withinProjectScope) answers before the handler: a key of
	ProjectScopedCallers bool
	// OwnProjectOnly declares that a credential scoped to one project reaches the route on that
	// project alone, a public one of another included: the project check (withinProjectScope)
	// reads that credential's project as narrowing every project, as a results token's does, and
	// refuses another project's key 403 PROJECT_SCOPE before the handler.
	OwnProjectOnly    bool
	Replay            keyedReplay
	Reread            keyedReread
	Resumes           bool
	RefuseKey         func(http.ResponseWriter, *http.Request, error, json.RawMessage)
	KeyedFor          func(*http.Request) (keyedRoute, bool)
	AnswerHoldsSecret bool
	// CacheControl is the Cache-Control the route's handler sets before its first check, which a
	// refusal of the route's caller rule carries too, since the caller gate writes it in the
	// handler's place (refusingGate, gateCallerRuleLate); "" for a route whose handler sets none
	// before its checks.
	CacheControl  string
	DocumentOwner documentOwnerKind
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
		Method: declaration.Method, Pattern: declaration.Pattern, Caller: declaration.Caller, Sight: declaration.Sight,
		Description: declaration.Description, Handler: s.bound(declaration.Handler),
		Scope: declaration.WriteClass, Shape: declaration.Shape,
		IDs: declaration.ID, Read: declaration.Read, CreatesCredential: declaration.CreatesCredential,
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

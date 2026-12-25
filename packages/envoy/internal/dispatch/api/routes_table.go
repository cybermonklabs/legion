package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

type Auth string

const (
	AuthPublic  Auth = "public"
	AuthAny     Auth = "any"
	AuthBearer  Auth = "bearer"
	AuthBrowser Auth = "browser"
)

type WriteScope string

const (
	ScopeProject WriteScope = "project"
	//     `PUT /api/v1/me/agents/{session_id}/state` — are held to it by withinSessionScope,
	//     credential past the session check (withinSessionScope).
	ScopeSession    WriteScope = "session"
	ScopeDeployment WriteScope = "deployment"
	// withinProjectScope passes the row through by this class rather than by a name it compares.
	ScopeProjectInBody WriteScope = "project-in-body"
	// answer belongs to, so the project check passes it through (withinProjectScope) and this
	ScopeNoWrite WriteScope = "no-write"
)

type IDRoute struct {
	Kind            string
	WithinIssue     bool
	Blocks          bool
	NotFound        apicode.Code
	NotFoundMessage string
	NoNotFound      bool
	BlockNotFound   apicode.Code
	Reason          string
}

func resolves(route IDRoute) bool { return route.Kind != "" || route.Blocks }

func hasIDWildcard(pattern string) bool {
	return strings.Contains(pattern, "{id}") || strings.Contains(pattern, "{block_id}")
}

func undecidedIDRoutes(routes []apiRoute) []string {
	var undecided []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		entry := route.IDs
		source := "its ID"
		if route.columns {
			source = "its IDs column"
		}
		if !hasIDWildcard(route.Pattern) {
			if entry != nil {
				undecided = append(undecided, name+": "+source+" says what an id names there, and its pattern carries no id")
			}
			continue
		}
		switch {
		case entry == nil && route.columns:
			undecided = append(undecided, name+": its IDs column says neither what its id names nor why no prefix is resolved there")
		case entry == nil:
			undecided = append(undecided, name+": it states no ID, which says neither what its id names nor why no prefix is resolved there")
		case resolves(*entry) && entry.Reason != "":
			undecided = append(undecided, name+": "+source+" names a kind to resolve and a reason not to")
		case !resolves(*entry) && strings.TrimSpace(entry.Reason) == "":
			undecided = append(undecided, name+": "+source+" resolves no prefix there and gives no reason")
		case entry.Kind != "" && entry.NotFound.IsZero() && !entry.NoNotFound:
			undecided = append(undecided, name+": "+source+" resolves an id there and does not say what 404 the route answers for one it does not hold")
		case entry.NoNotFound && !entry.NotFound.IsZero():
			undecided = append(undecided, name+": "+source+" says the route answers no 404 for an id it does not hold and names one anyway")
		case entry.Blocks && entry.BlockNotFound.IsZero():
			undecided = append(undecided, name+": "+source+" resolves a block id there and does not say what 404 the route answers for one the document does not hold")
		case !resolves(*entry) && (!entry.NotFound.IsZero() || !entry.BlockNotFound.IsZero() || entry.NoNotFound):
			undecided = append(undecided, name+": "+source+" resolves nothing there and names a not-found answer anyway")
		}
	}
	sort.Strings(undecided)
	return slices.Compact(undecided)
}

type Scopes []string

var (
	v2PersonScope  = routeScopeSet{model.ScopePerson}
	v2SettlesScope = routeScopeSet{model.ScopePerson, model.ScopeApprove}
	settingsScope  = routeScopeSet{model.ScopeSettings}
)

// ScopeRule is the rule that admits a credential lacking a route's OAuthScopes: none
// (NoScopeRule), where the scopes alone decide, or the rule of a project's registered Legion
// controller (ControllerRule, controller_rule.go).
type ScopeRule uint8

const (
	NoScopeRule ScopeRule = iota
	ControllerRule
)

func (rule ScopeRule) String() string {
	if rule == ControllerRule {
		return "controller"
	}
	return ""
}

type routeDecl struct {
	Method      string
	Pattern     string
	Auth        routeAuth
	Sight       sightClass
	Description string
	Handler     func(*server, http.ResponseWriter, *http.Request)

	VariesOnAsks bool

	Successor successor

	TestHook bool

	WriteClass writeScope

	WritesContent bool

	ID *idRoute

	// priority of 0 on an issue whose own priority is not 0 (refuseP0WithoutScope or decidePatchP0),
	// (refuseNewChildP0WithoutScope). Their personal tokens hold the set each token's row
	// (CreatesCredential, refuseLimitedToken); and a Dispatch sign-in's token, which holds the ones
	// caller must hold, and no person holds that one. The limited-token gate (refuseLimitedToken)
	// call the route at all, or a results token may call it (refuseLimitedToken) - and it only
	OAuthScopes      routeScopeSet
	OAuthAlternative scopeRule

	// (refuseLimitedToken) admits a read-only credential on a readWritesNothing route or a
	// (refuseLimitedToken): 403 AS_OF_TOKEN_NOT_SERVED for one that carries a cut, 403
	// (refuseDocumentSocketCredential).
	// limited-token gate and the as_of gate read it (refuseLimitedToken, asOfGate), and routes()
	Read readEntry

	// (refuseLimitedToken), so a route added later stays closed to it until its declaration admits
	ResultsScope bool
	Judge        *JudgeAdmission

	DeploysScope bool

	// (refuseLimitedToken). Lookup is included with the credential decisions it prepares.
	CreatesCredential bool

	// APPROVE_ONLY_TOKEN before anything else the route does (refuseLimitedToken), so a route added
	ApproveOnly         bool
	ApproveState        string
	ApproveApprovalAsks bool

	Delegation      delegationWrite
	DelegationState string
	DelegationRead  bool

	Shape routeShape

	HandlerKey HandlerKey

	BodyLimit         routeBodyLimit
	Replay            func(*server) keyedReplay
	Resumes           bool
	RefuseKey         func(s *server, w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage)
	Reread            keyedReread
	AnswerHoldsSecret bool

	StatusChangeForm    bool
	AnswersLatency      bool
	RefusesClosedOwner  bool
	AbsentFields        []asof.AbsentField
	Freshness           Freshness
	Deadline            Deadline
	DecisionBlockExempt string
	GoingExempt         string
}

var routeDescriptionNumbers = message.NewPrinter(language.English)

func wholeDurationUnits(d, unit time.Duration) int {
	if d%unit != 0 {
		panic(fmt.Sprintf("route description: %s is not a whole number of %s units", d, unit))
	}
	return int(d / unit)
}

func countInWords(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return countWord(n) + " " + unit
}

func countWord(n int) string {
	words := [...]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return strconv.Itoa(n)
}

func intervalInWords(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return countInWords(n, unit)
}

func countAsFrequency(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	default:
		return countInWords(n, "time")
	}
}

func declaredRoute(name string) (routeDecl, bool) {
	return packageRegistries().declared(name)
}

func (pair routeRegistries) declared(name string) (routeDecl, bool) {
	for _, registry := range []*routeRegistry{pair.api, pair.v1Legacy} {
		declarations := registry.declarations()
		for index := range declarations {
			if route := &declarations[index]; namesRoute(name, route.Method, route.Pattern) {
				return *route, true
			}
		}
	}
	return routeDecl{}, false
}

func namesRoute(name, method, pattern string) bool {
	return len(name) == len(method)+1+len(pattern) && name[len(method)] == ' ' &&
		strings.HasPrefix(name, method) && strings.HasSuffix(name, pattern)
}

// the limited-token gate (refuseLimitedToken); it does not refuse one of those routes without the
func readClassRefusals(routes []apiRoute) []string {
	var refused []string
	for _, route := range routes {
		name, entry := route.Method+" "+route.Pattern, route.Read
		if route.CallerIntrospection {
			if !callerIntrospectionRoutes(name) {
				refused = append(refused, name+": this route may not state CallerIntrospection")
			}
			if route.CreatesCredential || len(route.CreatesCredentialStates) > 0 {
				refused = append(refused, name+": a caller-introspection route may not create a credential")
			}
		}
		if route.Method != http.MethodGet {
			if entry != (readEntry{}) {
				refused = append(refused, name+": a route that is not a GET states a read class, and a write is no read")
			}
			continue
		}
		switch {
		case entry.Writes == ReadWritesUnset:
			refused = append(refused, name+": a GET route stating no read class")
		case entry.Writes != readWritesNothing && entry.Writes != readWritesState:
			refused = append(refused, name+": its read class is "+strconv.Itoa(int(entry.Writes))+", which is neither readWritesNothing nor readWritesState")
		case entry.Writes == readWritesState && strings.TrimSpace(entry.WriteNote) == "":
			refused = append(refused, name+": a GET that writes (readWritesState) stating no WriteNote naming what it writes")
		}
		switch entry.AsOf {
		case asOfAnswers, asOfNoHistory:
		case asOfCaller:
			if !asOfCallerRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfCaller, which only "+asOfCallerRow+" and "+asOfCallerV2Row+" may hold: the route would answer a read-only token's cut with the present")
			}
		case asOfMemberReads:
			if !asOfMemberReadsRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfMemberReads, which only "+asOfMemberReadsRow+" and "+asOfMemberReadsV2Row+" may hold: the route must leave each single read to answer a read-only token's cut")
			}
		case asOfUnset:
			refused = append(refused, name+": a GET route whose read class leaves AsOf unset")
		default:
			refused = append(refused, name+": its read class's AsOf is "+strconv.Itoa(int(entry.AsOf))+", which is neither asOfAnswers, asOfNoHistory, asOfCaller nor asOfMemberReads")
		}
		switch {
		case entry.AsOf == asOfAnswers && strings.TrimSpace(entry.AtACut) == "":
			refused = append(refused, name+": a route of kind asOfAnswers whose read class has no AtACut saying what it answers at a cut")
		case entry.AsOf != asOfAnswers && entry.AtACut != "":
			refused = append(refused, name+": its read class has an AtACut, and the route is not of kind asOfAnswers")
		}
	}
	sort.Strings(refused)
	return refused
}

type routeIndexEntry struct {
	Method      string    `json:"method"`
	Path        string    `json:"path"`
	Auth        routeAuth `json:"auth"`
	Scopes      []string  `json:"scopes,omitempty"`
	Description string    `json:"description"`
}

const routeIndexDocs = "skills/using-dispatch/SKILL.md"

//carry:part route_text_search.go

//carry:part route_text_threads.go

//carry:part route_text_documents.go

//carry:part route_text_results.go

//carry:part route_text_going.go

//carry:part route_text_threads.go

//carry:part route_text_graph.go

//carry:part route_text_threads.go

func (s *server) routes() []apiRoute {
	declared := s.registries().sortedDeclarations()
	rows := s.registeredRows()
	size := 2 * len(rows)
	for index := range declared {
		switch {
		case !declared[index].decl.TestHook:
			size++
		case s.deps.TestHooksEnabled:
			size += 2
		}
	}
	routes := make([]apiRoute, 0, size)
	for _, declaration := range declared {
		switch {
		case !declaration.decl.TestHook:
			route := v1Route(s, declaration.decl)
			route.ref = declaration.ref
			routes = append(routes, route)
		case s.deps.TestHooksEnabled:
			for _, route := range testHookRoutes(s, declaration.decl) {
				route.ref = declaration.ref
				routes = append(routes, route)
			}
		}
	}
	computations := map[string]bool{}
	for _, row := range rows {
		if row.row.Kind == kindComputation {
			computations[row.row.Method+" "+row.row.Pattern] = true
		}
		for _, route := range mountRow(row.row) {
			route.ref = row.ref
			routes = append(routes, route)
		}
	}
	for index, route := range routes {
		routes[index].storesNothing = route.Kind == kindComputation ||
			(!route.columns && computations[route.Successor.Method+" "+route.Successor.Pattern])
		if route.Sight == sightProjectSettings {
			routes[index].Description += " A limited member, including one using a personal agent token, gets 403 RESTRICTED_MEMBER and changes nothing."
		}
		if !route.decoded() {
			routes[index].Description += AsOfDescription(route.Read, route.AbsentFields)
		}
		if route.OAuthAlternative == controllerRule {
			routes[index].Description += controllerRuleText
		}
	}
	if faults := applyApprovePolicy(routes, approveList(declared)); len(faults) > 0 {
		panic("api: the route table's approve list is an invalid mapping: " + strings.Join(faults, "; "))
	}
	if faults := applyDelegationPolicy(routes, declared); len(faults) > 0 {
		panic("api: the route table's delegation list is an invalid mapping: " + strings.Join(faults, "; "))
	}
	return routes
}

type registeredDecl struct {
	decl routeDecl
	ref  RouteRef
}

type registeredRow struct {
	row routeRow
	ref RouteRef
}

func (pair routeRegistries) sortedDeclarations() []registeredDecl {
	var declared []registeredDecl
	for _, registry := range []*routeRegistry{pair.api, pair.v1Legacy} {
		for index, decl := range registry.declarations() {
			declared = append(declared, registeredDecl{decl: decl, ref: RouteRef{module: registry.module, index: index}})
		}
	}
	slices.SortFunc(declared, func(left, right registeredDecl) int { return byPatternThenMethod(left.decl, right.decl) })
	return declared
}

func (s *server) registeredRows() []registeredRow {
	registry := s.registries().api
	builders := registry.rowBuilders()
	rows := make([]registeredRow, 0, len(builders))
	for index, build := range builders {
		rows = append(rows, registeredRow{row: build(s), ref: RouteRef{module: registry.module, row: true, index: index}})
	}
	slices.SortFunc(rows, func(left, right registeredRow) int { return byRowPatternThenMethod(left.row, right.row) })
	return rows
}

func (s *server) routeRows() []routeRow {
	refs := s.registeredRows()
	rows := make([]routeRow, len(refs))
	for index, row := range refs {
		rows[index] = row.row
	}
	return rows
}

func patternThenMethod(leftPattern, leftMethod, rightPattern, rightMethod string) int {
	return cmp.Or(strings.Compare(leftPattern, rightPattern), strings.Compare(leftMethod, rightMethod))
}

func byPatternThenMethod(left, right routeDecl) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

func byRowPatternThenMethod(left, right routeRow) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

func (s *server) bound(handler func(*server, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { handler(s, w, r) }
}

func routeIndexEntries(routes []apiRoute) []routeIndexEntry {
	entries := make([]routeIndexEntry, len(routes))
	for index, route := range routes {
		entries[index] = routeIndexEntry{
			Method:      route.Method,
			Path:        route.Pattern,
			Auth:        route.Auth,
			Scopes:      route.OAuthScopes,
			Description: route.Description,
		}
	}
	sort.Slice(entries, func(left, right int) bool {
		if entries[left].Path != entries[right].Path {
			return entries[left].Path < entries[right].Path
		}
		return entries[left].Method < entries[right].Method
	})
	return entries
}

type routeIndex struct {
	Docs   string            `json:"docs"`
	Routes []routeIndexEntry `json:"routes"`
}

func routeIndexBody(entries []routeIndexEntry) routeIndex {
	return routeIndex{Docs: routeIndexDocs, Routes: entries}
}

func (s *server) getRouteIndex(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, routeIndexBody(s.routeIndex))
}

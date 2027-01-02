package api

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apirequestkit "github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func hasIDWildcard(pattern string) bool {
	return strings.Contains(pattern, "{id}") || strings.Contains(pattern, "{block_id}")
}

func undecidedIDRoutes(routes []core.ApiRoute) []string {
	var undecided []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		entry := route.IDs
		source := "its ID"
		if route.Columns {
			source = "its IDs column"
		}
		if !hasIDWildcard(route.Pattern) {
			if entry != nil {
				undecided = append(undecided, name+": "+source+" says what an id names there, and its pattern carries no id")
			}
			continue
		}
		switch {
		case entry == nil && route.Columns:
			undecided = append(undecided, name+": its IDs column says neither what its id names nor why no prefix is resolved there")
		case entry == nil:
			undecided = append(undecided, name+": it states no ID, which says neither what its id names nor why no prefix is resolved there")
		case core.Resolves(*entry) && entry.Reason != "":
			undecided = append(undecided, name+": "+source+" names a kind to resolve and a reason not to")
		case !core.Resolves(*entry) && strings.TrimSpace(entry.Reason) == "":
			undecided = append(undecided, name+": "+source+" resolves no prefix there and gives no reason")
		case entry.Kind != "" && entry.NotFound.IsZero():
			undecided = append(undecided, name+": "+source+" resolves an id there and does not say what 404 the route answers for one it does not hold")
		case entry.Blocks && entry.BlockNotFound.IsZero():
			undecided = append(undecided, name+": "+source+" resolves a block id there and does not say what 404 the route answers for one the document does not hold")
		case !core.Resolves(*entry) && (!entry.NotFound.IsZero() || !entry.BlockNotFound.IsZero()):
			undecided = append(undecided, name+": "+source+" resolves nothing there and names a not-found answer anyway")
		}
	}
	sort.Strings(undecided)
	return slices.Compact(undecided)
}

func readClassRefusals(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		name, entry := route.Method+" "+route.Pattern, route.Read
		if route.CallerIntrospection {
			if !apirequestkit.CallerIntrospectionRoutes(name) {
				refused = append(refused, name+": this route may not state CallerIntrospection")
			}
			if route.CreatesCredential || len(route.CreatesCredentialStates) > 0 {
				refused = append(refused, name+": a caller-introspection route may not create a credential")
			}
		}
		if route.Method != http.MethodGet {
			if entry != (routing.Read{}) {
				refused = append(refused, name+": a route that is not a GET states a read class, and a write is no read")
			}
			continue
		}
		switch {
		case entry.Writes == routing.ReadWritesUnset:
			refused = append(refused, name+": a GET route stating no read class")
		case entry.Writes != routing.ReadWritesNothing && entry.Writes != routing.ReadWritesState:
			refused = append(refused, name+": its read class is "+strconv.Itoa(int(entry.Writes))+", which is neither readWritesNothing nor readWritesState")
		case entry.Writes == routing.ReadWritesState && strings.TrimSpace(entry.WriteNote) == "":
			refused = append(refused, name+": a GET that writes (readWritesState) stating no WriteNote naming what it writes")
		}
		switch entry.AsOf {
		case routing.AsOfAnswers, routing.AsOfNoHistory:
		case routing.AsOfCaller:
			if !usecases.AsOfCallerRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfCaller, which only "+apiaccess.AsOfCallerRow+" and "+apirequestkit.AsOfCallerV2Row+" may hold: the route would answer a read-only token's cut with the present")
			}
		case routing.AsOfMemberReads:
			if !apirequestkit.AsOfMemberReadsRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfMemberReads, which only "+apirequestkit.AsOfMemberReadsRow+" and "+apirequestkit.AsOfMemberReadsV2Row+" may hold: the route must leave each single read to answer a read-only token's cut")
			}
		case routing.AsOfUnset:
			refused = append(refused, name+": a GET route whose read class leaves AsOf unset")
		default:
			refused = append(refused, name+": its read class's AsOf is "+strconv.Itoa(int(entry.AsOf))+", which is neither asOfAnswers, asOfNoHistory, asOfCaller nor asOfMemberReads")
		}
		switch {
		case entry.AsOf == routing.AsOfAnswers && strings.TrimSpace(entry.AtACut) == "":
			refused = append(refused, name+": a route of kind asOfAnswers whose read class has no AtACut saying what it answers at a cut")
		case entry.AsOf != routing.AsOfAnswers && entry.AtACut != "":
			refused = append(refused, name+": its read class has an AtACut, and the route is not of kind asOfAnswers")
		}
		if entry.AsOf == routing.AsOfAnswers && route.AbsentFields == nil {
			refused = append(refused, name+": a route of kind asOfAnswers stating no AbsentFields; one whose answer at a cut leaves out no member states an empty list")
		}
	}
	sort.Strings(refused)
	return refused
}

const routeIndexDocs = "skills/using-dispatch/SKILL.md"

func (s *server) routes() []core.ApiRoute {
	routes, _ := s.routesWithBrokerReplays()
	return routes
}

func (s *server) routesWithBrokerReplays() ([]core.ApiRoute, map[string]bool) {
	operations := composedOperations(s.Deps.Routes)
	served := make(map[string]bool, len(operations))
	for index, operation := range operations {
		operations[index] = s.withKeyedHooks(operation)
		served[operation.Method+" "+operation.Pattern] = true
	}
	table := slices.DeleteFunc(s.tableRoutes(), func(row core.ApiRoute) bool { return served[row.Method+" "+row.Pattern] })
	routes := append(table, operations...)
	if faults := stampRoutes(routes); len(faults) > 0 {
		panic(strings.Join(faults, "; "))
	}
	return routes, s.mountBrokerReplays(routes)
}

func (s *server) tableRoutes() []core.ApiRoute {
	declared := requestkit.Of(s.Server).ServedDeclarations(s.Registries().SortedDeclarations())
	rows := s.registeredRows()
	routes := make([]core.ApiRoute, 0, len(declared)+2*len(rows))
	for _, declaration := range declared {
		for _, route := range requestkit.TestHookRoutes(declaration.Decl, requestkit.V1Route(s.Server, declaration.Decl)) {
			route.Ref = declaration.Ref
			routes = append(routes, route)
		}
	}
	for _, row := range rows {
		for _, route := range requestkit.MountRow(row.Row) {
			route.SetRef(row.Ref)
			routes = append(routes, route)
		}
	}
	return routes
}

func stampRoutes(routes []core.ApiRoute) []string {
	computations := map[string]bool{}
	note := func(route core.ApiRoute) {
		if route.Columns && route.Version == core.ApiV2 {
			name := route.Method + " " + strings.TrimPrefix(route.Pattern, core.VersionPrefix(core.ApiV2))
			computations[name] = computations[name] || route.Kind == routing.KindComputation
		}
	}
	for _, route := range routes {
		note(route)
		for _, entry := range route.Entries {
			note(entry.Route)
		}
	}
	for route := range core.AnsweringRoutes(routes) {
		route.StoresNothing = route.Kind == routing.KindComputation ||
			(!route.Columns && computations[route.Successor.Method+" "+route.Successor.Pattern])
		switch {
		case route.FullMembersOnly:
			route.Description += " A limited member, including one using a personal agent token, gets 403 RESTRICTED_MEMBER before a row is read, unless an earlier check refuses them."
		case route.Sight == routing.SightProjectSettings:
			route.Description += " A limited member, including one using a personal agent token, gets 403 RESTRICTED_MEMBER and changes nothing."
		}
		if !route.Decoded() || route.Read.AsOf == routing.AsOfAnswers {
			route.Description += routing.AsOfDescription(route.Read, route.AbsentFields)
		}
		if requestkit.CallerRuleAlternative(route.Caller) == routing.ControllerRule {
			route.Description += apiaccess.ControllerRuleText
		}
	}
	for index := range routes {
		routes[index].Description += pastTimesOfCases(routes[index])
	}
	judged := core.RoutesAndEntries(routes)
	if faults := asks.ApprovePolicyFaults(judged); len(faults) > 0 {
		return []string{"api: the route table's grants to an approve-only token are invalid: " + strings.Join(faults, "; ")}
	}
	if faults := apiaccess.DelegationPolicyFaults(withKnownSuccessors(judged, computations)); len(faults) > 0 {
		return []string{"api: the route table's grants to a delegation-only token are invalid: " + strings.Join(faults, "; ")}
	}
	return nil
}

// withKnownSuccessors is routes without each /api/v1 computation read whose /api/v2 successor is not in
// known. Package api states its own rows alone for its part of the document, and the successor can be
// a module's operation. StampRoutes judges that grant over every route that the server serves.
func withKnownSuccessors(routes []core.ApiRoute, known map[string]bool) []core.ApiRoute {
	return slices.DeleteFunc(routes, func(route core.ApiRoute) bool {
		_, held := known[route.Successor.Method+" "+route.Successor.Pattern]
		return route.DelegationRead && !route.Columns && !held
	})
}

func (s *server) registeredRows() []core.RegisteredRow {
	registry := s.Registries().Api
	builders := registry.RowBuilders()
	rows := make([]core.RegisteredRow, 0, len(builders))
	for index, build := range builders {
		rows = append(rows, core.RegisteredRow{Row: build(s.Server), Ref: core.RouteRef{Module: registry.Module, Row: true, Index: index}})
	}
	slices.SortFunc(rows, func(left, right core.RegisteredRow) int { return core.ByRowPatternThenMethod(left.Row, right.Row) })
	return rows
}

func routeIndexEntries(routes []core.ApiRoute) []core.RouteIndexEntry {
	entries := make([]core.RouteIndexEntry, len(routes))
	for index, route := range routes {
		entries[index] = core.RouteIndexEntry{
			Method:      route.Method,
			Path:        route.Pattern,
			Auth:        apirequestkit.CallerRuleAuth(route.Caller),
			Scopes:      apirequestkit.CallerRuleScopes(route.Caller),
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
	Docs   string                 `json:"docs"`
	Routes []core.RouteIndexEntry `json:"routes"`
}

func routeIndexBody(entries []core.RouteIndexEntry) routeIndex {
	return routeIndex{Docs: routeIndexDocs, Routes: entries}
}

func (s *server) getRouteIndex(w http.ResponseWriter, _ *http.Request) {
	routing.WriteJSON(w, http.StatusOK, routeIndexBody(s.RouteIndex))
}

package api

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		case entry.Kind != "" && entry.NotFound.IsZero() && !entry.NoNotFound:
			undecided = append(undecided, name+": "+source+" resolves an id there and does not say what 404 the route answers for one it does not hold")
		case entry.NoNotFound && !entry.NotFound.IsZero():
			undecided = append(undecided, name+": "+source+" says the route answers no 404 for an id it does not hold and names one anyway")
		case entry.Blocks && entry.BlockNotFound.IsZero():
			undecided = append(undecided, name+": "+source+" resolves a block id there and does not say what 404 the route answers for one the document does not hold")
		case !core.Resolves(*entry) && (!entry.NotFound.IsZero() || !entry.BlockNotFound.IsZero() || entry.NoNotFound):
			undecided = append(undecided, name+": "+source+" resolves nothing there and names a not-found answer anyway")
		}
	}
	sort.Strings(undecided)
	return slices.Compact(undecided)
}

func countAsFrequency(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	default:
		return core.CountInWords(n, "time")
	}
}

func readClassRefusals(routes []core.ApiRoute) []string {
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
			if !asOfCallerRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfCaller, which only "+apiaccess.AsOfCallerRow+" and "+asOfCallerV2Row+" may hold: the route would answer a read-only token's cut with the present")
			}
		case routing.AsOfMemberReads:
			if !asOfMemberReadsRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfMemberReads, which only "+asOfMemberReadsRow+" and "+asOfMemberReadsV2Row+" may hold: the route must leave each single read to answer a read-only token's cut")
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
	served := make(map[string]int, len(operations))
	for index, operation := range operations {
		operations[index] = s.withKeyedHooks(operation)
		served[operation.Method+" "+operation.Pattern] = index
	}
	table := slices.DeleteFunc(s.tableRoutes(), func(row core.ApiRoute) bool {
		index, moved := served[row.Method+" "+row.Pattern]
		if moved {
			operations[index].Replaces = row.Ref
		}
		return moved
	})
	routes := append(table, operations...)
	if faults := stampRoutes(routes, s.Registries()); len(faults) > 0 {
		panic(strings.Join(faults, "; "))
	}
	return routes, s.mountBrokerReplays(routes)
}

func (s *server) tableRoutes() []core.ApiRoute {
	declared := s.servedDeclarations()
	rows := s.registeredRows()
	size := 2 * len(rows)
	for index := range declared {
		if declared[index].Decl.TestHook {
			size += 2
		} else {
			size++
		}
	}
	routes := make([]core.ApiRoute, 0, size)
	for _, declaration := range declared {
		if !declaration.Decl.TestHook {
			route := core.V1Route(s.Server, declaration.Decl)
			route.Ref = declaration.Ref
			routes = append(routes, route)
			continue
		}
		for _, route := range testHookRoutes(s, declaration.Decl) {
			route.Ref = declaration.Ref
			routes = append(routes, route)
		}
	}
	for _, row := range rows {
		for _, route := range mountRow(row.Row) {
			route.Ref = row.Ref
			routes = append(routes, route)
		}
	}
	return routes
}

func stampRoutes(routes []core.ApiRoute, registries core.RouteRegistries) []string {
	computations := map[string]bool{}
	for _, route := range routes {
		if route.Columns && route.Version == core.ApiV2 && route.Kind == routing.KindComputation {
			computations[route.Method+" "+strings.TrimPrefix(route.Pattern, core.VersionPrefix(core.ApiV2))] = true
		}
	}
	for index, route := range routes {
		routes[index].StoresNothing = route.Kind == routing.KindComputation ||
			(!route.Columns && computations[route.Successor.Method+" "+route.Successor.Pattern])
		if route.Sight == routing.SightProjectSettings {
			routes[index].Description += " A limited member, including one using a personal agent token, gets 403 RESTRICTED_MEMBER and changes nothing."
		}
		if !route.Decoded() {
			routes[index].Description += routing.AsOfDescription(route.Read, route.AbsentFields)
		}
		if callerRuleAlternative(route.Caller) == routing.ControllerRule {
			routes[index].Description += core.ControllerRuleText
		}
	}
	declared := registries.SortedDeclarations()
	if !slices.ContainsFunc(routes, func(route core.ApiRoute) bool { return route.TestHook }) {
		declared = slices.DeleteFunc(declared, func(declaration core.RegisteredDecl) bool { return declaration.Decl.TestHook })
	}
	if faults := core.ApplyApprovePolicy(routes, core.ApproveList(declared)); len(faults) > 0 {
		return []string{"api: the route table's approve list is an invalid mapping: " + strings.Join(faults, "; ")}
	}
	if faults := core.ApplyDelegationPolicy(routes, declared); len(faults) > 0 {
		return []string{"api: the route table's delegation list is an invalid mapping: " + strings.Join(faults, "; ")}
	}
	if faults := applyRefusalForms(routes, registries); len(faults) > 0 {
		return []string{"api: the route table's refusal forms are invalid: " + strings.Join(faults, "; ")}
	}
	return nil
}

func applyRefusalForms(routes []core.ApiRoute, registries core.RouteRegistries) []string {
	var faults []string
	for index := range routes {
		route := &routes[index]
		if route.RefusalForm == 0 {
			route.RefusalForm = registries.Of(route.Ref.Module).Defaults.RefusalForm
		}
		if route.RefusalForm == routing.RefusalProblem && !route.Decoded() {
			faults = append(faults, fmt.Sprintf("%s %s states the problem form, which only a row the rules of /api/v2 bind answers in",
				route.Method, route.Pattern))
		}
	}
	return faults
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

func (s *server) routeRows() []core.RouteRow {
	refs := s.registeredRows()
	rows := make([]core.RouteRow, len(refs))
	for index, row := range refs {
		rows[index] = row.Row
	}
	return rows
}

func routeIndexEntries(routes []core.ApiRoute) []core.RouteIndexEntry {
	entries := make([]core.RouteIndexEntry, len(routes))
	for index, route := range routes {
		entries[index] = core.RouteIndexEntry{
			Method:      route.Method,
			Path:        route.Pattern,
			Auth:        callerRuleAuth(route.Caller),
			Scopes:      callerRuleScopes(route.Caller),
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

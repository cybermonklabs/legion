package api

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiusecases "github.com/sjawhar/envoy/internal/dispatch/api/usecases"
)

func (s *server) caseFaults(routes []core.ApiRoute) []string {
	var faults []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		for _, fault := range s.caseFaultsOf(route) {
			faults = append(faults, name+": "+fault)
		}
	}
	faults = append(faults, driftFaults(routes)...)
	slices.Sort(faults)
	return faults
}

func (s *server) caseFaultsOf(route core.ApiRoute) []string {
	if !route.HasCases() {
		if route.By.Stated() || len(route.DryRun) > 0 {
			return []string{"it states By or DryRun, and no Cases that either is for"}
		}
		return nil
	}
	var faults []string
	refuse := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	for _, column := range columnsOfEntries(route.RouteRow) {
		refuse("it states Cases and %s, which only an entry reads, so there it would hold nobody", column)
	}
	for _, fault := range route.By.Faults() {
		refuse("%s", fault)
	}
	if route.Shape.NoETag != "" && !slices.ContainsFunc(route.Entries, func(entry core.CaseEntry) bool { return entry.Route.Shape.NoETag != "" }) {
		refuse("it states Shape.NoETag, and no entry of it does")
	}
	if !slices.Contains([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, route.Method) {
		refuse("its method is %s, and a route with cases is a GET, POST, PUT, PATCH or DELETE: the checks of an entry go by those", route.Method)
	}
	if route.BodyLimit != largestLimit(route) {
		refuse("it states Cases and BodyLimit, which each entry states for itself")
	}
	alone := []core.ApiRoute{route}
	for _, fault := range slices.Concat(apiusecases.UndecodableRoutes(alone), requestkit.ShapelessRoutes(alone)) {
		refuse("%s", strings.TrimPrefix(fault, route.Method+" "+route.Pattern+": "))
	}
	if route.Method == http.MethodGet && going.GoingAgentReadRoute(route.Pattern) || going.GoingWriteRoute(route.Method, route.Pattern) {
		refuse("it states Cases and stands in the lists of a run of the command bar, which would reach each of them")
	}
	if route.Version != core.ApiV2 {
		refuse("it states Cases and is served at /api/v1, where only the addresses of the entries are")
	}
	names := slices.Sorted(maps.Keys(route.Cases))
	for _, name := range slices.Sorted(maps.Keys(route.DryRun)) {
		if _, stated := route.Cases[name]; !stated {
			names = append(names, name)
		}
	}
	inner := map[string]string{}
	for _, stated := range []struct {
		what  string
		cases core.Cases
	}{{"the case", route.Cases}, {"the dry run of", route.DryRun}} {
		for _, name := range slices.Sorted(maps.Keys(stated.cases)) {
			what, held := stated.what+" "+name, stated.cases[name]
			for _, fault := range entryFaults(route, held) {
				refuse("%s: %s", what, fault)
			}
			if held.Entry.Method == "" || held.Entry.Pattern == "" {
				continue
			}
			entry := held.Entry.Method + " " + held.Entry.Pattern
			if other := inner[entry]; other != "" {
				refuse("%s and %s have the same entry, %s, so the kept answer of one would answer the other under its Idempotency-Key", other, what, entry)
			}
			inner[entry] = what
			if stated.what == "the dry run of" && held.Entry.Kind != core.KindComputationForAPI {
				refuse("%s is no computation, so a request that asks for a try would write", what)
			}
		}
	}
	if len(faults) > 0 {
		return faults
	}
	served := s.newRouteSwitch(route)
	faults = append(faults, choiceFaults(served, names)...)
	faults = append(faults, ownerFaults(served)...)
	faults = append(faults, uploadFaults(served)...)
	faults = append(faults, fieldFaults(served)...)
	return append(faults, dryRunFaults(served)...)
}

func entryFaults(route core.ApiRoute, held core.Case) []string {
	entry := held.Entry
	if entry.Method == "" || entry.Pattern == "" {
		return []string{"its entry has no name: an entry states its own Method and Pattern, by which an Idempotency-Key and the check for hidden things know it"}
	}
	var faults []string
	for _, column := range unlikeTheRoute(route.RouteRow, entry) {
		faults = append(faults, fmt.Sprintf("its entry and the route differ in %s, which the route decides for each request", column))
	}
	if entry.HasCases() {
		faults = append(faults, "its entry states Cases of its own")
	}
	if (entry.Method == http.MethodGet) != (route.Method == http.MethodGet) {
		faults = append(faults, fmt.Sprintf("its entry %s %s and the route are not both reads or both writes", entry.Method, entry.Pattern))
	}
	if entry.Versions == core.OnlyInternal {
		faults = append(faults, fmt.Sprintf("its entry %s %s is served under %s alone, and a case would keep its answers under another address", entry.Method, entry.Pattern, core.InternalPrefix))
	}
	wildcards := core.PatternWildcards(entry.Pattern)
	for _, wildcard := range slices.Sorted(maps.Keys(held.Path)) {
		if !slices.Contains(wildcards, wildcard) {
			faults = append(faults, fmt.Sprintf("its Path states {%s}, which %s does not have", wildcard, entry.Pattern))
		}
	}
	for _, field := range held.Takes {
		if !slices.Contains(route.By.Fields, field) {
			faults = append(faults, fmt.Sprintf("its Takes states %s, which the By of the route does not read", field))
		}
	}
	for _, wildcard := range wildcards {
		if held.Path[wildcard] == "" && !core.PatternNames(route.Pattern, wildcard) {
			faults = append(faults, fmt.Sprintf("its entry reads {%s}, and neither its Path nor the route's own pattern gives it a value", wildcard))
		}
	}
	return faults
}

func largestLimit(route core.ApiRoute) core.BodyLimit {
	var largest core.BodyLimit
	for _, entry := range route.Entries {
		if entry.Route.BodyLimit.Bytes > largest.Bytes {
			largest = entry.Route.BodyLimit
		}
	}
	return largest
}

func unlikeTheRoute(route, entry core.RouteRow) []string {
	var columns []string
	for _, column := range []struct {
		name   string
		unlike bool
	}{
		{"Shape.NoETag", route.Shape.NoETag == "" && entry.Shape.NoETag != ""},
		{"List", route.List != entry.List},
		{"NoSession", route.NoSession != entry.NoSession},
		{"Body.Optional", entry.Body.Optional && readsJSON(route.Body) && !route.Body.Optional && !inBody(route, route.By.Value)},
	} {
		if column.unlike {
			columns = append(columns, column.name)
		}
	}
	return columns
}

func inBody(route core.RouteRow, field string) bool {
	return field != "" && !core.PatternNames(route.Pattern, field) && len(bodyMembersNamed(route.Body, field)) > 0
}

func choiceFaults(served *routeSwitch, names []string) []string {
	by := served.route.By
	if _, read := served.places["session"]; read {
		return []string{"its switch reads session, which names the session that a request acts for on every route"}
	}
	if by.Pick == nil {
		if len(names) > 1 {
			return []string{fmt.Sprintf("it states no By, and %d cases to choose from: %s", len(names), strings.Join(names, ", "))}
		}
		return nil
	}
	answers := by.Names
	if by.Value != "" {
		if answers = served.valuesOf(by.Value); len(answers) == 0 {
			return []string{fmt.Sprintf("its By reads the case from %s, whose field states no enum: the values it takes", by.Value)}
		}
	}
	var faults []string
	for _, field := range by.Fields {
		if served.takers(func(held *switchCase) bool { return served.ownField(held, field) || held.reads(field) }) == "" {
			faults = append(faults, fmt.Sprintf("its By reads %s, which no case takes: an entry states it, or the case names it in Takes", field))
		}
	}
	for _, answer := range slices.Sorted(slices.Values(answers)) {
		if !slices.Contains(names, answer) {
			faults = append(faults, fmt.Sprintf("it takes %s, which has no case", served.caseText(answer)))
		}
	}
	for _, name := range names {
		if !slices.Contains(answers, name) {
			faults = append(faults, fmt.Sprintf("no request is for its case %s, which its By never answers", name))
		}
		for _, held := range []*switchCase{served.cases[name], served.dry[name]} {
			if held != nil && slices.Contains(by.Fields, name) && !held.reads(name) {
				faults = append(faults, fmt.Sprintf("its case %s is for a request that sends that field, and %s never gets it: neither its Path nor its Takes names it, and the entry does not declare it", name, held.what()))
			}
		}
	}
	return append(faults, pastFaults(served)...)
}

func pastFaults(served *routeSwitch) []string {
	if !served.route.By.LooksUp() {
		return nil
	}
	var past, present *switchCase
	for held := range served.entries() {
		if held.answersAtACut() {
			past = cmp.Or(past, held)
		} else {
			present = cmp.Or(present, held)
		}
	}
	if past == nil || present == nil {
		return nil
	}
	return []string{fmt.Sprintf("its By looks a thing up, and %s answers at a past time and %s does not, so no time is right for the look-up", past.what(), present.what())}
}

func (held *switchCase) what() string {
	if held.dry {
		return "the dry run of " + held.name
	}
	return "the entry of " + held.name
}

func (held *switchCase) answersAtACut() bool { return answersAtACut(held.entry) }

func answersAtACut(route core.ApiRoute) bool {
	return route.Method == http.MethodGet && route.Read.AsOf == core.AsOfAnswersForAPI
}

func (held *switchCase) reads(field string) bool {
	if _, parameter := held.query.Field(field); parameter || core.DeclaresMember(held.members, field) || slices.Contains(held.takes, field) {
		return true
	}
	return slices.Contains(slices.Collect(maps.Values(held.path)), field)
}

func zero(columns ...any) {
	for _, column := range columns {
		reflect.ValueOf(column).Elem().SetZero()
	}
}

func columnsOfEntries(row core.RouteRow) []string {
	zero(&row.Method, &row.Pattern, &row.Description, &row.Versions, &row.Internal, &row.Resource, &row.Kind, &row.Key, &row.TimeFields, &row.Position, &row.CrossProject,
		&row.Query, &row.Body, &row.Shape, &row.Refusals, &row.RefusalForm, &row.List, &row.CLI, &row.NoCommand, &row.DataChecks, &row.BodyLimit, &row.NoSession,
		&row.By, &row.Cases, &row.DryRun)
	var stated []string
	value := reflect.ValueOf(row)
	for index := range value.NumField() {
		if !value.Field(index).IsZero() {
			stated = append(stated, value.Type().Field(index).Name)
		}
	}
	return stated
}

func driftFaults(routes []core.ApiRoute) []string {
	rows := make(map[string]core.RouteRow, len(routes))
	for _, route := range routes {
		if !route.HasCases() {
			rows[route.Method+" "+route.Pattern] = route.RouteRow
		}
	}
	var faults []string
	for _, route := range routes {
		for _, entry := range route.Entries {
			name := entry.Route.Method + " " + entry.Route.Pattern
			row, served := rows[name]
			if !served {
				rows[name] = entry.Route.RouteRow
				continue
			}
			refuse := func(format string, words ...any) {
				faults = append(faults, fmt.Sprintf("%s %s: the entry of %s is %s, and another row of that name ", route.Method, route.Pattern, entry.Name, name)+fmt.Sprintf(format, words...))
			}
			if columns := differingColumns(withoutForm(row), withoutForm(entry.Route.RouteRow)); len(columns) > 0 {
				refuse("differs from it in %s", strings.Join(columns, ", "))
			}
			if row.Method == http.MethodGet {
				continue
			}
			if here, there := apiusecases.KeptCutsOf(entry.Route.Shape), apiusecases.KeptCutsOf(row.Shape); !slices.Equal(here, there) {
				refuse("hides other things in a kept answer: this one cuts %s, and that one %s, and a repeat under an Idempotency-Key at either address gets the answer of the other",
					cutsIn(here), cutsIn(there))
			}
			if here, there := answersDeliveries(entry.Route), answersDeliveries(core.ApiRoute{RouteRow: row}); here != there {
				refuse("answers other deliveries: one of the two answers what became of a message and the other does not, and a kept answer of both is cut by one rule")
			}
		}
	}
	return faults
}

func withoutForm(row core.RouteRow) core.RouteRow {
	zero(&row.Shape.Status, &row.Shape.Response, &row.Shape.Also, &row.Shape.Refusals, &row.Shape.Headers, &row.Shape.Nullable, &row.Shape.Advice, &row.Shape.OtherAdvice,
		&row.Refusals, &row.RefusalForm, &row.Caller.Refusal)
	if row.Method == http.MethodGet {
		zero(&row.Query, &row.Position, &row.List)
	}
	return row
}

func cutsIn(cuts []string) string {
	if len(cuts) == 0 {
		return "nothing"
	}
	return strings.Join(cuts, " and ")
}

func differingColumns(left, right core.RouteRow) []string {
	for _, row := range []*core.RouteRow{&left, &right} {
		zero(&row.Handler, &row.Description, &row.CLI, &row.NoCommand, &row.Versions, &row.By, &row.Cases, &row.DryRun)
	}
	var columns []string
	one, other := reflect.ValueOf(left), reflect.ValueOf(right)
	for index := range one.NumField() {
		if !alike(one.Field(index), other.Field(index)) {
			columns = append(columns, one.Type().Field(index).Name)
		}
	}
	return columns
}

func alike(one, other reflect.Value) bool {
	if one.Type() == reflect.TypeFor[reflect.Type]() {
		return one.Equal(other)
	}
	switch one.Kind() {
	case reflect.Interface:
		if one.IsNil() || other.IsNil() {
			return one.IsNil() == other.IsNil()
		}
		return one.Elem().Type() == other.Elem().Type() && alike(one.Elem(), other.Elem())
	case reflect.Map:
		for _, key := range one.MapKeys() {
			if value := other.MapIndex(key); !value.IsValid() || !alike(one.MapIndex(key), value) {
				return false
			}
		}
		return one.Len() == other.Len()
	case reflect.Func:
		return one.IsNil() == other.IsNil()
	case reflect.Struct:
		for index := range one.NumField() {
			if !alike(one.Field(index), other.Field(index)) {
				return false
			}
		}
		return true
	case reflect.Pointer:
		if one.IsNil() || other.IsNil() {
			return one.IsNil() == other.IsNil()
		}
		return alike(one.Elem(), other.Elem())
	case reflect.Slice:
		if one.Len() != other.Len() {
			return false
		}
		for index := range one.Len() {
			if !alike(one.Index(index), other.Index(index)) {
				return false
			}
		}
		return true
	default:
		return one.Equal(other)
	}
}

func ownerFaults(served *routeSwitch) []string {
	var faults []string
	refuse := func(held *switchCase, target, place string) {
		faults = append(faults, fmt.Sprintf("%s reads %s from the %s, where no rule refuses a hidden one: give it a case, or state its scope", held.what(), target, place))
	}
	for held := range served.entries() {
		name := held.name
		if held.entry.Scope == core.ScopeProjectInBodyForAPI {
			continue
		}
		for _, target := range []string{"agent", "artifact", "asked_of", "document", "ids", "issue", "project"} {
			ofAnotherCase := target != name && served.cases[target] != nil && slices.Contains(served.route.By.Fields, target)
			if ofAnotherCase || slices.Contains(slices.Collect(maps.Values(held.path)), target) {
				continue
			}
			filters := slices.Contains([]string{"agent", "asked_of", "ids"}, target)
			if core.DeclaresMember(held.members, target) && (target == "agent" || !filters) {
				refuse(held, target, "body")
			}
			parameter, declared := held.query.Field(target)
			several := parameter.Comma || parameter.Kind == core.QueryList || filters
			sighted := held.entry.Sight == core.SightFilteredForAPI || held.entry.Sight == core.SightOpenOnlyForAPI || filters && held.entry.Sight == core.SightPathForAPI
			if declared && (!several || !sighted) {
				refuse(held, target, "query")
			}
		}
	}
	return faults
}

func uploadFaults(served *routeSwitch) []string {
	if served.route.Body.Kind != core.BodyUploadForAPI {
		return nil
	}
	var faults []string
	stated := membersOfBody(served.route.Body)
	for _, field := range slices.Sorted(maps.Keys(served.places)) {
		if place := served.places[field]; place != core.PartBody && core.DeclaresMember(stated, field) {
			faults = append(faults, fmt.Sprintf("its upload takes the form field %s, which its switch reads from the %s: a target stands in one place", field, place))
		}
	}
	for held := range served.entries() {
		for _, field := range slices.Sorted(maps.Keys(stated)) {
			if !core.DeclaresMember(held.members, field) {
				faults = append(faults, fmt.Sprintf("its upload takes the form field %s and %s does not, which the switch cannot refuse: it reads no form", field, held.what()))
			}
		}
	}
	return faults
}

func fieldFaults(served *routeSwitch) []string {
	route := served.route
	var faults []string
	declared := membersOfBody(route.Body)
	read, parameters := map[string]bool{}, map[string]bool{dryRunKey: true}
	for field, place := range served.places {
		switch _, stated := declared[field]; {
		case place == core.PartQuery:
			parameters[field] = true
		case place == core.PartBody && !stated:
			faults = append(faults, fmt.Sprintf("its switch reads %s, which neither its pattern nor its Query nor its Body states", field))
		case place == core.PartBody && !readsJSON(route.Body):
			faults = append(faults, fmt.Sprintf("its switch reads %s from a body that is no JSON: an upload names its case and its target in the query", field))
		case place == core.PartBody:
			read[field] = true
			if _, alike := wholeNumber(route.Body, field); !alike {
				faults = append(faults, fmt.Sprintf("its switch reads %s, which its Body states as a whole number for one kind and not for another", field))
			}
		}
	}
	for held := range served.entries() {
		for member := range held.members {
			read[member] = true
			if _, stated := declared[member]; !stated {
				faults = append(faults, fmt.Sprintf("%s reads the member %s, which its Body does not state", held.what(), member))
			}
		}
		for _, field := range held.query.Fields {
			parameters[field.Key] = true
			if _, stated := served.query.Field(field.Key); !stated {
				faults = append(faults, fmt.Sprintf("%s reads the parameter %s, which its Query does not state", held.what(), field.Key))
			}
		}
	}
	for _, member := range slices.Sorted(maps.Keys(declared)) {
		if !read[member] {
			faults = append(faults, fmt.Sprintf("its Body states %s, which neither its switch nor an entry reads", member))
		}
	}
	for _, field := range served.query.Fields {
		if !parameters[field.Key] {
			faults = append(faults, fmt.Sprintf("its Query states %s, which neither its switch nor an entry reads", field.Key))
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(faults)))
}

func dryRunFaults(served *routeSwitch) []string {
	_, takes := served.query.Field(dryRunKey)
	held := len(served.dry) > 0
	for _, entry := range served.cases {
		_, declared := entry.query.Field(dryRunKey)
		held = held || declared
	}
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(served.dry)) {
		if served.cases[name] == nil {
			continue
		}
		if _, declared := served.cases[name].query.Field(dryRunKey); declared {
			faults = append(faults, fmt.Sprintf("the entry of %s takes dry_run itself, so its DryRun states one for it that no request reaches", name))
		}
		for _, member := range slices.Sorted(maps.Keys(served.cases[name].members)) {
			if _, read := served.dry[name].members[member]; !read {
				faults = append(faults, fmt.Sprintf("the dry run of %s does not read the member %s, which its entry does", name, member))
			}
		}
	}
	switch {
	case takes && !held:
		return []string{"it takes dry_run and states no DryRun, so it doesn't say what such a request does"}
	case !takes && len(served.dry) > 0:
		return []string{"it states DryRun, and its Query does not state dry_run"}
	}
	return faults
}

func (served *routeSwitch) valuesOf(field string) []string {
	if parameter, declared := served.query.Field(field); declared {
		return parameter.Enum
	}
	body := served.route.Body
	if body.Kind == core.BodyKindUnionForAPI && field == "kind" || body.Kind == core.BodyStateUnionForAPI && field == "state" {
		return slices.Collect(maps.Keys(body.Arms))
	}
	var values []string
	for _, member := range bodyMembersNamed(body, field) {
		if enum := member.Tag.Get("enum"); enum != "" {
			values = append(values, strings.Split(enum, ",")...)
		}
	}
	slices.Sort(values)
	return slices.Compact(values)
}

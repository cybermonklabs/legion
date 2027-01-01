package api

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
)

// caseFaults are what keeps the server from starting in the routes that give a request to one of
// several entries: a case that no request reaches or none that a request names, a dry run that the
// route doesn't decide on, two entries of one name, and a value that an entry looks for and the
// switch doesn't give it.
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
		if route.By.Pick != nil || len(route.DryRun) > 0 {
			return []string{"it states By or DryRun, and no Cases that either is for"}
		}
		return nil
	}
	var faults []string
	refuse := func(format string, args ...any) { faults = append(faults, fmt.Sprintf(format, args...)) }
	for _, column := range columnsOfEntries(route.RouteRow) {
		refuse("it states Cases and %s, which only an entry reads, so there it would hold nobody", column)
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
			refuse("its DryRun states %s, which is none of its Cases", name)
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
	faults = append(faults, rightFaults(served)...)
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
	if entry.HasCases() {
		faults = append(faults, "its entry states Cases of its own")
	}
	if (entry.Method == http.MethodGet) != (route.Method == http.MethodGet) {
		faults = append(faults, fmt.Sprintf("its entry %s %s and the route are not both reads or both writes", entry.Method, entry.Pattern))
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
	for _, answer := range slices.Sorted(slices.Values(answers)) {
		if !slices.Contains(names, answer) {
			faults = append(faults, fmt.Sprintf("it takes %s, which has no case", served.caseText(answer)))
		}
	}
	for _, name := range names {
		if !slices.Contains(answers, name) {
			faults = append(faults, fmt.Sprintf("no request is for its case %s, which its By never answers", name))
		}
		if slices.Contains(by.Fields, name) && !served.cases[name].reads(name) {
			faults = append(faults, fmt.Sprintf("its case %s is for a request that sends that field, and the entry never gets it: neither its Path nor its Takes names it, and the entry does not declare it", name))
		}
	}
	return faults
}

// reads reports whether the request of a case hands the value of field to its entry, or says in
// Takes that the choice alone uses it.
func (held *switchCase) reads(field string) bool {
	if _, parameter := held.query.Field(field); parameter || core.DeclaresMember(held.members, field) || slices.Contains(held.takes, field) {
		return true
	}
	return slices.Contains(slices.Collect(maps.Values(held.path)), field)
}

// columnsOfEntries are the columns that a row with cases states and only its entries may: a rule
// stated beside Cases would read as one that holds, and hold nobody.
func columnsOfEntries(row core.RouteRow) []string {
	own := []string{"Method", "Pattern", "Description", "Versions", "OfINFRA979", "Resource", "Kind", "Key", "TimeFields", "Position", "CrossProject",
		"Query", "Body", "Shape", "Refusals", "RefusalForm", "List", "CLI", "NoCommand", "DataChecks", "BodyLimit", "NoSession", "By", "Cases", "DryRun"}
	var stated []string
	value := reflect.ValueOf(row)
	for index := range value.NumField() {
		if name := value.Type().Field(index).Name; !value.Field(index).IsZero() && !slices.Contains(own, name) {
			stated = append(stated, name)
		}
	}
	return stated
}

// driftFaults are the entries that another row with the same name serves by other rules. The
// checks of the table judge that row alone, and the two would answer one kept request.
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
			} else if columns := differingColumns(row, entry.Route.RouteRow); len(columns) > 0 {
				faults = append(faults, fmt.Sprintf("%s %s: the entry of %s is %s, and another row of that name differs from it in %s",
					route.Method, route.Pattern, entry.Name, name, strings.Join(columns, ", ")))
			}
		}
	}
	return faults
}

func differingColumns(left, right core.RouteRow) []string {
	words := []string{"Handler", "Description", "CLI", "NoCommand", "Versions", "By", "Cases", "DryRun"}
	var columns []string
	one, other := reflect.ValueOf(left), reflect.ValueOf(right)
	for index := range one.NumField() {
		if name := one.Type().Field(index).Name; !slices.Contains(words, name) && !alike(one.Field(index), other.Field(index)) {
			columns = append(columns, name)
		}
	}
	return columns
}

// alike compares two values of one type as reflect.DeepEqual does, but for a function, of which it
// reads whether it is there: two functions are never equal.
func alike(one, other reflect.Value) bool {
	switch one.Kind() {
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

// rightFaults are the members of a PATCH that a case states no right for, where its entry has such
// a list: a new field of it stops the server until somebody has decided who may change it.
func rightFaults(served *routeSwitch) []string {
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(served.cases)) {
		entry := served.cases[name].entry
		stated := map[string]bool{"actor": true}
		for _, rule := range entry.Authorities {
			stated[rule.Where.Name] = stated[rule.Where.Name] || rule.Where.In == core.PartBodyForAPI
		}
		if entry.Method != http.MethodPatch || len(stated) == 1 {
			continue
		}
		for _, member := range slices.Sorted(maps.Keys(served.cases[name].members)) {
			if !stated[member] {
				faults = append(faults, fmt.Sprintf("the entry of %s lists who may change a field and not who may change %s: state its right in Authorities, or Anyone", name, member))
			}
		}
	}
	return faults
}

// ownerFaults are the cases that read their target from the body or the query, and by no rule that
// a hidden target is refused by. A filter of several targets leaves the hidden ones out, and so
// does a filter by an agent: both state the sight of their rows.
func ownerFaults(served *routeSwitch) []string {
	var faults []string
	refuse := func(name, target, place string) {
		faults = append(faults, fmt.Sprintf("the entry of %s reads %s from the %s, where no rule refuses a hidden one: give it a case, or state its scope", name, target, place))
	}
	for _, name := range slices.Sorted(maps.Keys(served.cases)) {
		held := served.cases[name]
		if held.entry.Scope == core.ScopeProjectInBodyForAPI {
			continue
		}
		for _, target := range []string{"agent", "artifact", "document", "issue", "project"} {
			ofAnotherCase := target != name && served.cases[target] != nil && slices.Contains(served.route.By.Fields, target)
			if ofAnotherCase || slices.Contains(slices.Collect(maps.Values(held.path)), target) {
				continue
			}
			if core.DeclaresMember(held.members, target) {
				refuse(name, target, "body")
			}
			parameter, declared := held.query.Field(target)
			several := parameter.Comma || parameter.Kind == core.QueryList || target == "agent"
			if declared && (!several || held.entry.Sight != core.SightFilteredForAPI) {
				refuse(name, target, "query")
			}
		}
	}
	return faults
}

// uploadFaults are the form fields that only some cases of an upload take: the switch reads no
// form, so it could refuse none of them.
func uploadFaults(served *routeSwitch) []string {
	if served.route.Body.Kind != core.BodyUploadForAPI {
		return nil
	}
	var faults []string
	stated := membersOfBody(served.route.Body)
	for _, name := range slices.Sorted(maps.Keys(served.cases)) {
		for _, field := range slices.Sorted(maps.Keys(stated)) {
			if !core.DeclaresMember(served.cases[name].members, field) {
				faults = append(faults, fmt.Sprintf("its upload takes the form field %s and the entry of %s does not, which the switch cannot refuse: it reads no form", field, name))
			}
		}
	}
	return faults
}

// fieldFaults hold what the route declares to what its switch and its entries read, so a caller
// reads no field in the API's description that is refused or dropped, and misses none.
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
		}
	}
	for _, cases := range []map[string]*switchCase{served.cases, served.dry} {
		for _, name := range slices.Sorted(maps.Keys(cases)) {
			held := cases[name]
			for member := range held.members {
				read[member] = true
				if _, stated := declared[member]; !stated {
					faults = append(faults, fmt.Sprintf("the entry of %s reads the member %s, which its Body does not state", name, member))
				}
			}
			for _, field := range held.query.Fields {
				parameters[field.Key] = true
				if _, stated := served.query.Field(field.Key); !stated {
					faults = append(faults, fmt.Sprintf("the entry of %s reads the parameter %s, which its Query does not state", name, field.Key))
				}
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

// valuesOf are the values that the route states for field, in the arms of a body, in a body of one
// form, or in the query.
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

package api

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	if route.Handler != nil {
		refuse("it states Cases and a Handler of its own, which no request would reach")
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
		}
	}
	if len(faults) > 0 {
		return faults
	}
	served := s.newRouteSwitch(route)
	faults = append(faults, choiceFaults(served, names)...)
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
	for _, wildcard := range wildcards {
		if held.Path[wildcard] == "" && !core.PatternNames(route.Pattern, wildcard) {
			faults = append(faults, fmt.Sprintf("its entry reads {%s}, and neither its Path nor the route's own pattern gives it a value", wildcard))
		}
	}
	return faults
}

func choiceFaults(served *routeSwitch, names []string) []string {
	by := served.route.By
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
	switch {
	case takes && !held:
		return []string{"it takes dry_run and states no DryRun, so it doesn't say what such a request does"}
	case !takes && len(served.dry) > 0:
		return []string{"it states DryRun, and its Query does not state dry_run"}
	}
	return nil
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
	types := slices.Collect(maps.Values(body.Arms))
	if body.Type != nil {
		types = append(types, reflect.TypeOf(body.Type))
	}
	var values []string
	for _, typ := range types {
		for _, member := range reflect.VisibleFields(typ) {
			name, _, _ := strings.Cut(member.Tag.Get("json"), ",")
			if enum := member.Tag.Get("enum"); name == field && enum != "" {
				values = append(values, strings.Split(enum, ",")...)
			}
		}
	}
	slices.Sort(values)
	return slices.Compact(values)
}

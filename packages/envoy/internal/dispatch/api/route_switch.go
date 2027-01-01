package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	apiusecases "github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const dryRunKey = "dry_run"

type routeSwitch struct {
	server *server
	route  core.ApiRoute
	query  routing.QuerySchema
	inBody bool
	places map[string]routing.RequestPart
	whole  map[string]bool
	cases  map[string]*switchCase
	dry    map[string]*switchCase
	past   *switchCase
}

type switchCase struct {
	name    string
	entry   core.ApiRoute
	path    map[string]string
	takes   []string
	dry     bool
	query   routing.QuerySchema
	members map[string]struct{}
	clears  map[string]struct{}
	handler http.HandlerFunc

	admits, admitsNarrow http.HandlerFunc
}

type askedGatesKey struct{}

type askedGates struct {
	admitted bool
	reached  int
}

func (s *server) newRouteSwitch(route core.ApiRoute) *routeSwitch {
	served := &routeSwitch{server: s, route: route, places: map[string]routing.RequestPart{}, whole: map[string]bool{},
		cases: map[string]*switchCase{}, dry: map[string]*switchCase{}}
	served.query, _ = core.V2QuerySchemaFor(reflect.TypeOf(route.Query))
	for _, entry := range route.Entries {
		held := &switchCase{name: entry.Name, entry: entry.Route, path: entry.Path, takes: entry.Takes, dry: entry.DryRun,
			members: membersOfBody(entry.Route.Body), clears: membersThatNullClears(entry.Route.Body)}
		held.query, _ = core.V2QuerySchemaFor(reflect.TypeOf(entry.Route.Query))
		if entry.DryRun {
			served.dry[entry.Name] = held
		} else {
			served.cases[entry.Name] = held
		}
		if route.By.LooksUp() && held.answersAtACut() {
			served.past = held
		}
	}
	served.inBody = readsJSON(route.Body)
	for _, field := range served.fields() {
		served.places[field] = served.placeOf(field)
		whole, _ := wholeNumber(route.Body, field)
		served.whole[field] = whole && served.places[field] == routing.PartBody
	}
	return served
}

func (served *routeSwitch) entries() iter.Seq[*switchCase] {
	return func(yield func(*switchCase) bool) {
		for _, cases := range []map[string]*switchCase{served.cases, served.dry} {
			for _, name := range slices.Sorted(maps.Keys(cases)) {
				if !yield(cases[name]) {
					return
				}
			}
		}
	}
}

func (served *routeSwitch) fields() []string {
	fields := slices.Clone(served.route.By.Fields)
	for held := range served.entries() {
		fields = slices.AppendSeq(fields, maps.Values(held.path))
	}
	slices.Sort(fields)
	return slices.DeleteFunc(slices.Compact(fields), func(field string) bool { return slices.Contains(served.route.By.Finds, field) })
}

func (served *routeSwitch) placeOf(field string) routing.RequestPart {
	if routing.PatternNames(served.route.Pattern, field) {
		return routing.PartPath
	}
	if _, declared := served.query.Field(field); declared {
		return routing.PartQuery
	}
	return routing.PartBody
}

func (served *routeSwitch) readsRulePath(held *switchCase) bool {
	read := core.CallerKindFactsOf(held.entry.Caller.Kind).Path
	if core.CallerKindFactsOf(held.entry.Caller.Kind).OwnSession {
		read = held.entry.SessionPath
	}
	field := held.path[read]
	return read != "" && (field != read || !routing.PatternNames(served.route.Pattern, field))
}

func (s *server) entryHandler(entry core.ApiRoute) http.HandlerFunc {
	handler := apiusecases.Of(s.Server).AddInvocationStepsToRefusals(entry, s.routeLayers(entry))
	handler = s.HoldServiceAccountToEntry(handler)
	if entry.StatusChangeForm {
		handler = requestkit.AddChangedToRefusals(handler)
	}
	return withMountedRoute(entry, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, handler)
}

func (s *server) credentialGates(entry core.ApiRoute, withoutRule, narrow bool) http.HandlerFunc {
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if asked, held := r.Context().Value(askedGatesKey{}).(*askedGates); held {
			asked.admitted = true
		}
	})
	for place, layer := range routeLayerTable() {
		if layer.reads == credentialNone || layer.reads == credentialRule && withoutRule || narrow && layer.reads != credentialNarrow || !layer.applies(entry) {
			continue
		}
		handler = notingPlace(place, layer.wrap(s, entry, handler))
	}
	return withMountedRoute(entry, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.HoldServiceAccountToEntry(handler))
}

func notingPlace(place int, layer http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if asked, held := r.Context().Value(askedGatesKey{}).(*askedGates); held {
			asked.reached = place
		}
		layer(w, r)
	}
}

func (s *server) switchHandler(route core.ApiRoute) http.HandlerFunc {
	served := s.newRouteSwitch(route)
	for held := range served.entries() {
		held.handler = s.entryHandler(held.entry)
		held.admits = s.credentialGates(held.entry, served.readsRulePath(held), false)
		held.admitsNarrow = s.credentialGates(held.entry, true, true)
	}
	return served.serve
}

func (served *routeSwitch) serve(w http.ResponseWriter, r *http.Request) {
	admitted := served.admission(w, r)
	if admitted.refused != nil {
		served.answerItself(w, admitted.request, admitted.refused.answer)
		return
	}
	refuse := func(err error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Add("Vary", texttrees.Header)
			addHeader(w.Header(), admitted.header)
			requestkit.Of(served.server.Server).WriteV2DecodeError(w, r, err)
		}
	}
	var body []byte
	if served.inBody {
		read := false
		served.answerItself(w, admitted.request, func(w http.ResponseWriter, r *http.Request) {
			var err error
			if body, err = served.readBody(r, admitted.limit); err != nil {
				refuse(err)(w, r)
				return
			}
			read = true
		})
		if !read {
			return
		}
	}
	chosen, entryRequest, err := served.choose(w, admitted, body)
	var gate *gateRefusal
	switch {
	case errors.As(err, &gate):
		served.answerItself(w, admitted.request, gate.kept.answer)
	case err != nil:
		served.answerItself(w, admitted.request, refuse(err))
	default:
		chosen.handler(w, entryRequest)
	}
}

func (served *routeSwitch) answerItself(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc) {
	if requestkit.RouteWrites(served.route) {
		handler = requestkit.Of(served.server.Server).DrainBeforeAnswer(served.route, handler)
	}
	apiusecases.Of(served.server.Server).AddInvocationStepsToRefusals(served.route, func(w http.ResponseWriter, r *http.Request) {
		core.NoteLimitedCaller(r)
		handler(w, r)
	})(w, r)
}

func (served *routeSwitch) readBody(r *http.Request, limit routing.BodyLimit) ([]byte, error) {
	if served.route.Body.Optional && r.ContentLength == 0 {
		return nil, nil
	}
	if refusal := core.JsonContentTypeRefusal(r); refusal != nil {
		return nil, refusal
	}
	return core.ReadBounded(r, limit)
}

type admission struct {
	request *http.Request
	limit   routing.BodyLimit
	header  http.Header
	refused *keptRefusal
}

func (served *routeSwitch) admission(w http.ResponseWriter, r *http.Request) admission {
	if _, decided := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller); !decided {
		r = served.server.WithResolvedCaller(r)
	}
	asked := served.reachable(r)
	slices.SortStableFunc(asked, func(left, right *switchCase) int {
		return cmp.Compare(right.entry.BodyLimit.Bytes, left.entry.BodyLimit.Bytes)
	})
	var furthest *keptRefusal
	var furthestName string
	for _, held := range asked {
		kept, admitted := ask(held.admits, w, r)
		if admitted {
			return admission{request: r, limit: held.entry.BodyLimit, header: kept.header}
		}
		if kept.status >= http.StatusInternalServerError {
			return admission{request: r, refused: kept}
		}
		if furthest == nil || cmp.Or(cmp.Compare(kept.reached, furthest.reached), cmp.Compare(held.name, furthestName)) < 0 {
			furthest, furthestName = kept, held.name
		}
	}
	return admission{request: r, refused: furthest}
}

func (served *routeSwitch) reachable(r *http.Request) []*switchCase {
	dry := r.URL.Query().Get(dryRunKey) == "true"
	reachedBy := func(name string) *switchCase { return cmp.Or(served.caseOf(name, dry), served.cases[name]) }
	if held := reachedBy(served.namedByTheQuery(r)); held != nil {
		return []*switchCase{held}
	}
	var reached []*switchCase
	for _, name := range served.names() {
		if held := reachedBy(name); held != nil {
			reached = append(reached, held)
		}
	}
	return reached
}

func (served *routeSwitch) namedByTheQuery(r *http.Request) string {
	by := served.route.By
	if by.Pick == nil || by.LooksUp() {
		return ""
	}
	query, texts := r.URL.Query(), map[string]string{}
	for _, field := range by.Fields {
		given := query[field]
		if served.places[field] != routing.PartQuery || len(given) > 1 {
			return ""
		}
		if len(given) == 1 {
			texts[field] = given[0]
		}
	}
	name, err := by.Pick(r, core.NewCaseFields(false, nil, texts), nil)
	if err != nil {
		return ""
	}
	return name
}

func (served *routeSwitch) names() []string {
	names := slices.AppendSeq(slices.Collect(maps.Keys(served.cases)), maps.Keys(served.dry))
	slices.Sort(names)
	return slices.Compact(names)
}

func (served *routeSwitch) caseOf(name string, dry bool) *switchCase {
	held := served.cases[name]
	if !dry {
		return held
	}
	if held != nil {
		if _, takes := held.query.Field(dryRunKey); takes {
			return held
		}
	}
	return served.dry[name]
}

func ask(gates http.HandlerFunc, w http.ResponseWriter, r *http.Request) (*keptRefusal, bool) {
	asked, kept := &askedGates{reached: math.MaxInt}, &keptRefusal{outer: w, header: http.Header{}}
	gates(kept, r.WithContext(context.WithValue(r.Context(), askedGatesKey{}, asked)))
	kept.reached = asked.reached
	return kept, asked.admitted
}

type gateRefusal struct{ kept *keptRefusal }

func (*gateRefusal) Error() string { return "a gate of a case refuses the request" }

func (served *routeSwitch) narrowRefusal(w http.ResponseWriter, r *http.Request) *gateRefusal {
	for _, held := range served.reachable(r) {
		if kept, admitted := ask(held.admitsNarrow, w, r); !admitted {
			return &gateRefusal{kept: kept}
		}
	}
	return nil
}

func (served *routeSwitch) refusalOfTheLookUp(w http.ResponseWriter, admitted admission, found *switchCase, err error) *gateRefusal {
	refused := &keptRefusal{outer: w, header: admitted.header.Clone()}
	if err != nil {
		requestkit.Of(served.server.Server).WriteV2DecodeError(refused, admitted.request, err)
	} else if kept, admits := ask(found.admits, w, admitted.request); admits {
		return nil
	} else {
		refused = kept
	}
	if refused.status < http.StatusInternalServerError {
		if narrow := served.narrowRefusal(w, admitted.request); narrow != nil {
			return narrow
		}
	}
	return &gateRefusal{kept: refused}
}

func (served *routeSwitch) choose(w http.ResponseWriter, admitted admission, body []byte) (*switchCase, *http.Request, error) {
	r := admitted.request
	read, storable, dated := r, r, served.takers((*switchCase).answersAtACut) != ""
	if dated {
		storable = withoutAsOf(r)
		if readsAtItsCut(core.ResolvedCredential(r.Context())) {
			read, dated = storable, false
		}
	}
	if refusal := apiaccess.UnstorableParameter(storable, routing.PatternWildcards(served.route.Pattern)); refusal != nil {
		return nil, nil, refusal
	}
	query, err := url.ParseQuery(read.URL.RawQuery)
	if err != nil && dated && graph.QueryNames(r.URL.RawQuery, core.AsOfParameter) {
		return nil, nil, core.Errorf(apicode.InvalidAsOf, undecodableAsOf, err)
	}
	if err != nil {
		return nil, nil, core.Errorf(apicode.InvalidQuery, "the query is no query string the decoder can read: %v", err)
	}
	if err := served.refuseUnknownParameter(query); err != nil {
		return nil, nil, err
	}
	dry, err := dryRunOf(query)
	if err != nil {
		return nil, nil, err
	}
	members, sent, err := served.sentFields(r, query, body)
	if err != nil {
		return nil, nil, err
	}
	name, looked, err := served.caseName(w, admitted, sent, dry)
	chosen := served.caseOf(name, dry)
	if looked {
		if refusal := served.refusalOfTheLookUp(w, admitted, cmp.Or(chosen, served.cases[name]), err); refusal != nil {
			return nil, nil, refusal
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if chosen == nil {
		return nil, nil, core.InputErrorf(dryRunKey, apicode.InvalidQuery, "dry_run is not taken for %s, and nothing was written", served.caseText(name))
	}
	values := make(map[string]string, len(chosen.path))
	for wildcard, field := range chosen.path {
		value, found := sent.Found(field)
		if !found {
			value = sent.Text(field)
		}
		if err := sent.Refusal(); err != nil {
			return nil, nil, err
		}
		if value == "" {
			return nil, nil, sent.Refuse(field, "%s is required%s", field, served.forCase(name))
		}
		values[wildcard] = value
	}
	if err := served.refuseFieldOfAnotherCase(chosen, name, query, members); err != nil {
		return nil, nil, err
	}
	return chosen, served.entryRequest(r, chosen, values, body, members), nil
}

func (served *routeSwitch) refuseUnknownParameter(query url.Values) error {
	for _, key := range slices.Sorted(maps.Keys(query)) {
		if _, declared := served.query.Field(key); declared || key == "session" && !served.route.NoSession ||
			key == core.AsOfParameter && served.takers((*switchCase).answersAtACut) != "" {
			continue
		}
		declared := served.query.Declared()
		if served.route.NoSession {
			declared = slices.DeleteFunc(declared, func(key string) bool { return key == "session" })
		}
		return &requestkit.QueryKeyUnknownError{Key: key, Declared: declared}
	}
	return nil
}

func dryRunOf(query url.Values) (bool, error) {
	switch given := query[dryRunKey]; {
	case len(given) == 0:
		return false, nil
	case len(given) == 1 && (given[0] == "true" || given[0] == "false"):
		return given[0] == "true", nil
	}
	return false, core.InputErrorf(dryRunKey, apicode.InvalidQuery, "dry_run is true or false, once")
}

func (served *routeSwitch) sentFields(r *http.Request, query url.Values, body []byte) ([]core.BodyMember, *core.CaseFields, error) {
	values, texts := map[string]json.RawMessage{}, map[string]string{}
	var members []core.BodyMember
	if served.inBody && (len(body) > 0 || !served.route.Body.Optional) {
		var err error
		if members, err = core.BodyMembers(body); err != nil {
			return nil, nil, err
		}
	}
	for _, field := range slices.Sorted(maps.Keys(served.places)) {
		if err := served.refuseSecondPlace(field, query, members); err != nil {
			return nil, nil, err
		}
		switch served.places[field] {
		case routing.PartPath:
			texts[field] = r.PathValue(field)
		case routing.PartQuery:
			given := query[field]
			if len(given) > 1 {
				return nil, nil, core.InputErrorf(field, apicode.InvalidQuery, "%s is given %d times; it holds one value", field, len(given))
			}
			if len(given) == 1 {
				texts[field] = given[0]
			}
		case routing.PartBody:
			for _, member := range members {
				if !strings.EqualFold(member.Name, field) {
					continue
				}
				if member.Name != field {
					return nil, nil, core.InputErrorf(field, apicode.InvalidBody, "the body names %s, and the member is %s", member.Name, field)
				}
				if _, twice := values[field]; twice {
					return nil, nil, core.InputErrorf(field, apicode.InvalidBody, "the body names %s twice; it holds one value", field)
				}
				value := member.Value
				if served.whole[field] && member.Sent() {
					if value = digitsAsText(value); value == nil {
						return nil, nil, core.InputErrorf(field, apicode.InvalidBody, "%s must be a whole number, written with digits alone", field)
					}
				}
				if slices.Contains(served.route.By.Fields, field) {
					if refusal := core.UnstorableJSON(field, value); refusal != nil {
						return nil, nil, refusal
					}
				}
				values[field] = value
			}
		}
	}
	return members, core.NewCaseFields(served.inBody, values, texts), nil
}

func (served *routeSwitch) refuseSecondPlace(field string, query url.Values, members []core.BodyMember) error {
	place := served.places[field]
	if _, given := query[field]; given && place != routing.PartQuery {
		return core.InputErrorf(field, apicode.InvalidQuery, "%s stands in the query; send it in the %s alone", field, place)
	}
	if place == routing.PartBody {
		return nil
	}
	for _, member := range members {
		if strings.EqualFold(member.Name, field) {
			return core.StandsInTheBody(field, string(place))
		}
	}
	return nil
}

func (served *routeSwitch) viewer(r *http.Request) (model.Viewer, error) {
	caller, _ := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller)
	if caller.Err != nil {
		return model.Viewer{}, caller.Err
	}
	viewer, err := served.server.ViewerAt(r.Context(), caller.Actor)
	token, tie := caller.Actor.Credential, core.ProjectOfCaller(r, caller.Actor)
	writesElsewhere := func(held *switchCase) bool { return !apiusecases.HeldToItsProject(token, &held.entry) }
	if err != nil || !tie.Tied() || !requestkit.RouteWrites(served.route) || slices.ContainsFunc(served.reachable(r), writesElsewhere) {
		return viewer, err
	}
	sees := []string{}
	if tie.Credential(viewer, token).Sees(tie.Key(), true) {
		sees = append(sees, tie.Key())
	}
	viewer.All, viewer.Open, viewer.Restricted, viewer.Sees = false, false, true, sees
	return viewer, nil
}

func (served *routeSwitch) caseName(w http.ResponseWriter, admitted admission, sent *core.CaseFields, dry bool) (name string, looked bool, err error) {
	by := served.route.By
	if by.Pick == nil {
		return served.names()[0], false, nil
	}
	if refused := served.atTheTimeOfTheCase(w, admitted, func(r *http.Request) {
		name, err = by.Pick(r, sent, sync.OnceValues(func() (model.Viewer, error) {
			looked = true
			return served.viewer(r)
		}))
	}); refused != nil {
		return "", false, refused
	}
	if err == nil && by.Value == "" {
		err = sent.Refusal()
	}
	if err != nil {
		return "", looked, err
	}
	if served.cases[name] != nil || dry && served.dry[name] != nil {
		return name, looked, nil
	}
	names := slices.Sorted(maps.Keys(served.cases))
	written := slices.DeleteFunc(slices.Clone(by.Fields), func(field string) bool { return served.cases[field] == nil })
	switch {
	case by.Value == "" && served.dry[name] != nil && len(written) > 0:
		return "", looked, core.RefuseNoCase(sent, written)
	case by.Value == "":
		return "", looked, core.Errorf(apicode.InvalidKind, "this request is for none of the cases that the route has: %s", strings.Join(names, ", "))
	case by.Value == "kind":
		return "", looked, core.InputErrorf(by.Value, apicode.InvalidKind, "kind must be one of %s", strings.Join(names, ", "))
	case by.Value == "state":
		return "", looked, core.InputErrorf(by.Value, apicode.StateInvalid, "state must be one of %s", strings.Join(names, ", "))
	}
	return "", looked, sent.Refuse(by.Value, "%s must be one of %s", by.Value, strings.Join(names, ", "))
}

func (served *routeSwitch) atTheTimeOfTheCase(w http.ResponseWriter, admitted admission, read func(*http.Request)) error {
	if served.past == nil {
		read(admitted.request)
		return nil
	}
	reached, kept := false, &keptRefusal{outer: w, header: admitted.header.Clone()}
	served.server.asOfGateOf(served.past.entry, resolvedCredential, func(_ http.ResponseWriter, r *http.Request) {
		reached = true
		read(r)
	})(kept, admitted.request)
	if !reached {
		return &gateRefusal{kept: kept}
	}
	return nil
}

func (served *routeSwitch) caseText(name string) string {
	if served.route.By.Value != "" {
		return served.route.By.Value + " " + name
	}
	return name
}

func (served *routeSwitch) forCase(name string) string {
	if len(served.names()) == 1 {
		return ""
	}
	return " for " + served.caseText(name)
}

func (served *routeSwitch) refuseFieldOfAnotherCase(chosen *switchCase, name string, query url.Values, members []core.BodyMember) error {
	for _, key := range slices.Sorted(maps.Keys(query)) {
		takes := func(held *switchCase) bool {
			_, declared := held.query.Field(key)
			return declared || served.ownField(held, key) || key == core.AsOfParameter && held.answersAtACut()
		}
		if key == dryRunKey || key == "session" || takes(chosen) {
			continue
		}
		return core.InputErrorf(key, apicode.InvalidQuery, "%s is taken with %s, and not with %s", key, served.takers(takes), served.caseText(name))
	}
	for _, member := range members {
		if apiusecases.NamesDryRun(member.Name) && !core.DeclaresMember(chosen.members, member.Name) {
			return apiusecases.DryRunOutsideTheQuery(member.Name)
		}
		if served.ownField(chosen, member.Name) || core.DeclaresMember(chosen.members, member.Name) {
			continue
		}
		if takers := served.takers(func(held *switchCase) bool {
			if !member.Sent() {
				return core.DeclaresMember(held.clears, member.Name)
			}
			return core.DeclaresMember(held.members, member.Name) || served.ownField(held, member.Name)
		}); takers != "" {
			return core.InputErrorf(member.Name, apicode.InvalidBody, "%s is taken with %s, and not with %s", member.Name, takers, served.caseText(name))
		}
	}
	return nil
}

func (served *routeSwitch) ownField(held *switchCase, field string) bool {
	if field == served.route.By.Value || slices.Contains(held.takes, field) ||
		field == held.name && slices.Contains(served.route.By.Fields, field) {
		return true
	}
	for _, value := range held.path {
		if value == field {
			return true
		}
	}
	return false
}

func (served *routeSwitch) takers(takes func(*switchCase) bool) string {
	var names []string
	for _, name := range served.names() {
		if held := served.cases[name]; held != nil && takes(held) {
			names = append(names, served.caseText(name))
		} else if held := served.dry[name]; held != nil && takes(held) {
			names = append(names, "a dry run of "+served.caseText(name))
		}
	}
	return strings.Join(names, ", ")
}

func (served *routeSwitch) entryRequest(r *http.Request, chosen *switchCase, values map[string]string, body []byte, members []core.BodyMember) *http.Request {
	entry := r.Clone(r.Context())
	entry.Pattern = chosen.entry.Method + " " + chosen.entry.Pattern
	for wildcard, value := range values {
		entry.SetPathValue(wildcard, value)
	}
	var parameters, fields []string
	for field, place := range served.places {
		switch place {
		case routing.PartQuery:
			if _, declared := chosen.query.Field(field); !declared {
				parameters = append(parameters, field)
			}
		case routing.PartBody:
			if _, declared := chosen.members[field]; !declared {
				fields = append(fields, field)
			}
		}
	}
	if _, declared := chosen.query.Field(dryRunKey); !declared {
		parameters = append(parameters, dryRunKey)
	}
	cut := url.Values{}
	for name, given := range entry.URL.Query() {
		if slices.Contains(parameters, name) {
			cut[name] = given
		}
	}
	entry = core.WithCutParameters(entry, cut)
	entry.URL.RawQuery = core.WithoutParameters(entry.URL.RawQuery, parameters)
	if !served.inBody {
		return entry
	}
	left := core.WithoutMembers(body, members, fields)
	entry.Body, entry.ContentLength = io.NopCloser(bytes.NewReader(left)), int64(len(left))
	entry.Header.Del("Expect")
	if entry.Header.Get("Content-Length") != "" {
		entry.Header.Set("Content-Length", strconv.Itoa(len(left)))
	}
	return entry
}

func wholeNumber(body routing.RequestBody, field string) (whole, alike bool) {
	alike = true
	for index, member := range bodyMembersNamed(body, field) {
		typ := member.Type
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		is := typ.Kind() >= reflect.Int && typ.Kind() <= reflect.Uint64
		alike = alike && (index == 0 || is == whole)
		whole = whole || is
	}
	return whole, alike
}

func digitsAsText(value json.RawMessage) json.RawMessage {
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return nil
		}
	}
	return slices.Concat(json.RawMessage(`"`), value, json.RawMessage(`"`))
}

func bodyMembersNamed(body routing.RequestBody, name string) []reflect.StructField {
	types := slices.Collect(maps.Values(body.Arms))
	if body.Type != nil {
		types = append(types, reflect.TypeOf(body.Type))
	}
	var named []reflect.StructField
	for _, typ := range types {
		for _, field := range reflect.VisibleFields(typ) {
			if stated, _, _ := strings.Cut(field.Tag.Get("json"), ","); stated == name {
				named = append(named, field)
			}
		}
	}
	return named
}

func membersThatNullClears(body routing.RequestBody) map[string]struct{} {
	clears := map[string]struct{}{}
	for member := range membersOfBody(body) {
		for _, field := range bodyMembersNamed(body, member) {
			given := reflect.New(field.Type)
			if err := json.Unmarshal([]byte("null"), given.Interface()); err == nil && !given.Elem().IsZero() {
				clears[member] = struct{}{}
			}
		}
	}
	return clears
}

func readsJSON(body routing.RequestBody) bool {
	return body.Kind == routing.BodyJSON || body.Kind == routing.BodyKindUnion || body.Kind == routing.BodyStateUnion
}

func membersOfBody(body routing.RequestBody) map[string]struct{} {
	members := map[string]struct{}{}
	if body.Type != nil {
		maps.Copy(members, core.MembersDeclaredBy(reflect.TypeOf(body.Type)))
	}
	for _, arm := range body.Arms {
		maps.Copy(members, core.MembersDeclaredBy(arm))
	}
	return members
}

func addHeader(header, more http.Header) {
	for name, values := range more {
		if name == "Vary" {
			values = slices.Concat(header[name], values)
		}
		header[name] = values
	}
}

type keptRefusal struct {
	outer   http.ResponseWriter
	name    string
	header  http.Header
	status  int
	body    bytes.Buffer
	reached int
}

func (kept *keptRefusal) Header() http.Header { return kept.header }

// Unwrap gives the access log the request's own writer, by which it knows that the client left.
func (kept *keptRefusal) Unwrap() http.ResponseWriter { return kept.outer }

func (kept *keptRefusal) WriteHeader(status int) {
	if kept.status == 0 {
		kept.status = status
	}
}

func (kept *keptRefusal) Write(body []byte) (int, error) {
	kept.WriteHeader(http.StatusOK)
	return kept.body.Write(body)
}

// HoldRefusal keeps the name of the refusal for the line of the access log.
func (kept *keptRefusal) HoldRefusal(name string) { kept.name = name }

func (kept *keptRefusal) answer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Add("Vary", texttrees.Header)
	addHeader(w.Header(), kept.header)
	if kept.name != "" {
		accesslog.NoteRefusal(w, kept.name)
	}
	w.WriteHeader(kept.status)
	_, _ = w.Write(kept.body.Bytes())
}

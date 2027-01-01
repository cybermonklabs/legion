package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiusecases "github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const dryRunKey = "dry_run"

// A routeSwitch gives each request of a route with cases to the entry of its case, which answers
// it as if its own address had been called: with its own caller's rule, sight, limit and keyed
// answer, under its own mount. Of the request, the entry reads everything but what the switch
// alone reads, byte for byte.
type routeSwitch struct {
	server *server
	route  core.ApiRoute
	query  core.QuerySchema
	inBody bool
	places map[string]core.RequestPart
	whole  map[string]bool
	cases  map[string]*switchCase
	dry    map[string]*switchCase
}

type switchCase struct {
	name    string
	entry   core.ApiRoute
	path    map[string]string
	takes   []string
	query   core.QuerySchema
	members map[string]struct{}
	clears  map[string]bool
	handler http.HandlerFunc
	admits  http.HandlerFunc
}

type admittedKey struct{}

func (s *server) newRouteSwitch(route core.ApiRoute) *routeSwitch {
	served := &routeSwitch{server: s, route: route, places: map[string]core.RequestPart{}, whole: map[string]bool{},
		cases: map[string]*switchCase{}, dry: map[string]*switchCase{}}
	served.query, _ = core.V2QuerySchemaFor(reflect.TypeOf(route.Query))
	for _, entry := range route.Entries {
		held := &switchCase{name: entry.Name, entry: entry.Route, path: entry.Path, takes: entry.Takes,
			members: membersOfBody(entry.Route.Body), clears: membersThatNullClears(entry.Route.Body)}
		held.query, _ = core.V2QuerySchemaFor(reflect.TypeOf(entry.Route.Query))
		if entry.DryRun {
			served.dry[entry.Name] = held
		} else {
			served.cases[entry.Name] = held
		}
	}
	served.inBody = readsJSON(route.Body)
	for _, field := range served.fields() {
		served.places[field] = served.placeOf(field)
		served.whole[field] = served.places[field] == core.PartBody && declaresWholeNumber(route.Body, field)
	}
	return served
}

// fields are what the switch itself reads: what the choice reads, and where the entries' path
// values stand.
func (served *routeSwitch) fields() []string {
	fields := slices.Clone(served.route.By.Fields)
	for _, cases := range []map[string]*switchCase{served.cases, served.dry} {
		for _, held := range cases {
			fields = slices.AppendSeq(fields, maps.Values(held.path))
		}
	}
	slices.Sort(fields)
	return slices.DeleteFunc(slices.Compact(fields), func(field string) bool { return slices.Contains(served.route.By.Finds, field) })
}

func (served *routeSwitch) placeOf(field string) core.RequestPart {
	if core.PatternNames(served.route.Pattern, field) {
		return requestkit.PartPath
	}
	if _, declared := served.query.Field(field); declared {
		return core.PartQuery
	}
	return core.PartBody
}

// readsRulePath reports whether the entry's caller rule reads a path value that the request holds
// somewhere else than in its own path, so the rule is asked only by the entry itself.
func (served *routeSwitch) readsRulePath(held *switchCase) bool {
	read := core.CallerKindFactsOf(held.entry.Caller.Kind).Path
	if core.CallerKindFactsOf(held.entry.Caller.Kind).OwnSession {
		read = held.entry.SessionPath
	}
	field := held.path[read]
	return read != "" && (field != read || !core.PatternNames(served.route.Pattern, field))
}

// entryHandler is an entry's whole chain from its mount to its handler. What routeHandler puts
// around a route for its transport stands around the switch once.
func (s *server) entryHandler(entry core.ApiRoute) http.HandlerFunc {
	handler := apiusecases.Of(s.Server).AddInvocationStepsToRefusals(entry, s.routeLayers(entry))
	handler = s.HoldServiceAccountToEntry(handler)
	if entry.StatusChangeForm {
		handler = requestkit.AddChangedToRefusals(handler)
	}
	return withMountedRoute(entry, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, handler)
}

// credentialGates are the layers of an entry that read the credential and no more, around a
// handler that only notes that they admitted it.
func (s *server) credentialGates(entry core.ApiRoute, withoutRule bool) http.HandlerFunc {
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if admitted, asked := r.Context().Value(admittedKey{}).(*bool); asked {
			*admitted = true
		}
	})
	for _, layer := range routeLayerTable() {
		if layer.reads == credentialNone || layer.reads == credentialRule && withoutRule || !layer.applies(entry) {
			continue
		}
		handler = layer.wrap(s, entry, handler)
	}
	return withMountedRoute(entry, core.LoneCRWarner{Callers: &s.LoneCRCallers, Clock: s.Clock()}, s.HoldServiceAccountToEntry(handler))
}

func (s *server) switchHandler(route core.ApiRoute) http.HandlerFunc {
	served := s.newRouteSwitch(route)
	for _, cases := range []map[string]*switchCase{served.cases, served.dry} {
		for _, held := range cases {
			held.handler = s.entryHandler(held.entry)
			held.admits = s.credentialGates(held.entry, served.readsRulePath(held))
		}
	}
	return served.serve
}

// serve asks the gates first, so a credential that no case admits reaches no look-up of a case and
// no byte of its body is read. Of a body no more is read than the largest limit among the cases
// that admit the credential.
func (served *routeSwitch) serve(w http.ResponseWriter, r *http.Request) {
	served.noteOnlyCase(w)
	admitted := served.admission(r)
	if admitted.refused != nil {
		served.refuseBy(w, admitted, admitted.refused.answer)
		return
	}
	var body []byte
	var err error
	if served.inBody {
		body, err = served.readBody(admitted.request, admitted.limit)
	}
	var chosen *switchCase
	var entryRequest *http.Request
	if err == nil {
		chosen, entryRequest, err = served.choose(w, admitted.request, body)
	}
	if err != nil {
		served.refuseBy(w, admitted, func(w http.ResponseWriter, r *http.Request) {
			addHeader(w.Header(), admitted.header)
			requestkit.Of(served.server.Server).WriteV2DecodeError(w, r, err)
		})
		return
	}
	chosen.handler(w, entryRequest)
}

// refuseBy answers a request that reaches no entry, with what the layers of an entry put around
// each refusal: the body that is still to come is drained, and in a command of several steps the
// refusal names the steps that are done.
func (served *routeSwitch) refuseBy(w http.ResponseWriter, admitted admission, refuse http.HandlerFunc) {
	refuse = requestkit.Of(served.server.Server).DrainBeforeAnswer(served.route, requestkit.VaryOnDisplayTrees(refuse))
	apiusecases.Of(served.server.Server).AddInvocationStepsToRefusals(served.route, refuse)(w, admitted.request)
}

func (served *routeSwitch) readBody(r *http.Request, limit core.BodyLimit) ([]byte, error) {
	if served.route.Body.Optional && r.ContentLength == 0 {
		return nil, nil
	}
	if refusal := core.JsonContentTypeRefusal(r); refusal != nil {
		return nil, refusal
	}
	return core.ReadBounded(r, limit)
}

// admission is what the gates of the cases say of a credential: the limit of a body and the
// headers of the first case that admits it, or the refusal. The request holds its caller.
type admission struct {
	request *http.Request
	limit   core.BodyLimit
	header  http.Header
	refused *keptRefusal
}

// admission asks each case that the request can still be for whether it admits the credential, from
// the largest limit of a body down, and answers the limit of the first that does. Where none does,
// it answers the refusal of the first case by name. The caller is resolved once, for all of them.
func (served *routeSwitch) admission(r *http.Request) admission {
	if _, decided := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller); !decided {
		r = served.server.WithResolvedCaller(r)
	}
	asked := slices.Collect(maps.Values(served.cases))
	if r.URL.Query().Get(dryRunKey) == "true" {
		asked = slices.AppendSeq(asked, maps.Values(served.dry))
	}
	slices.SortFunc(asked, func(left, right *switchCase) int {
		if by := right.entry.BodyLimit.Bytes - left.entry.BodyLimit.Bytes; by != 0 {
			return int(by)
		}
		return strings.Compare(left.name, right.name)
	})
	var first *keptRefusal
	var firstName string
	for _, held := range asked {
		admitted, kept := false, &keptRefusal{header: http.Header{}}
		held.admits(kept, r.WithContext(context.WithValue(r.Context(), admittedKey{}, &admitted)))
		if admitted {
			return admission{request: r, limit: held.entry.BodyLimit, header: kept.header}
		}
		if first == nil || held.name < firstName {
			first, firstName = kept, held.name
		}
	}
	return admission{request: r, refused: first}
}

// choose finds the case of a request and the request that its entry reads. Each refusal here names
// the field, and no entry has run.
func (served *routeSwitch) choose(w http.ResponseWriter, r *http.Request, body []byte) (*switchCase, *http.Request, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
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
	name, err := served.caseName(r, sent)
	if err != nil {
		return nil, nil, err
	}
	held := served.entryOf(name, dry)
	accesslog.NoteCase(w, held.name)
	if !core.ReachesEntry(r.Context(), held.entry) {
		return notListed, r, nil
	}
	chosen := served.cases[name]
	if dry {
		if _, takes := chosen.query.Field(dryRunKey); !takes {
			if chosen = served.dry[name]; chosen == nil {
				return nil, nil, core.InputErrorf(dryRunKey, apicode.InvalidQuery, "dry_run is not taken for %s, and nothing was written", served.caseText(name))
			}
		}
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
		if _, declared := served.query.Field(key); declared || key == "session" && !served.route.NoSession {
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

// sentFields reads what the switch reads of a request, and refuses a field that stands there twice
// or, in a body, in another spelling, since the decoder of an entry takes either and would read
// another value than the switch.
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
		case requestkit.PartPath:
			texts[field] = r.PathValue(field)
		case core.PartQuery:
			given := query[field]
			if len(given) > 1 {
				return nil, nil, core.InputErrorf(field, apicode.InvalidQuery, "%s is given %d times; it holds one value", field, len(given))
			}
			if len(given) == 1 {
				texts[field] = given[0]
			}
		case core.PartBody:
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
				values[field] = value
			}
		}
	}
	return members, core.NewCaseFields(served.inBody, values, texts), nil
}

// refuseSecondPlace refuses a field that stands in two parts of a request, since the switch reads
// one of them and an entry could read the other.
func (served *routeSwitch) refuseSecondPlace(field string, query url.Values, members []core.BodyMember) error {
	place := served.places[field]
	if _, given := query[field]; given && place != core.PartQuery {
		return core.InputErrorf(field, apicode.InvalidQuery, "%s stands in the query too; send it in the %s alone", field, place)
	}
	if place == core.PartBody {
		return nil
	}
	for _, member := range members {
		if _, given := query[field]; strings.EqualFold(member.Name, field) && (given || place == requestkit.PartPath) {
			return core.InputErrorf(field, apicode.InvalidBody, "%s stands in the body too; send it in the %s alone", field, place)
		}
	}
	return nil
}

func (served *routeSwitch) viewer(r *http.Request) (model.Viewer, error) {
	caller, _ := r.Context().Value(core.ResolvedCallerKey{}).(core.ResolvedCaller)
	if caller.Err != nil {
		return model.Viewer{}, caller.Err
	}
	return served.server.ViewerAt(r.Context(), caller.Actor)
}

func (served *routeSwitch) caseName(r *http.Request, sent *core.CaseFields) (string, error) {
	by := served.route.By
	if by.Pick == nil {
		for name := range served.cases {
			return name, nil
		}
	}
	name, err := by.Pick(r, sent, sync.OnceValues(func() (model.Viewer, error) { return served.viewer(r) }))
	if err == nil && by.Value == "" {
		err = sent.Refusal()
	}
	if err != nil {
		return "", err
	}
	if served.cases[name] != nil {
		return name, nil
	}
	names := strings.Join(slices.Sorted(maps.Keys(served.cases)), ", ")
	switch by.Value {
	case "":
		return "", core.Errorf(apicode.InvalidKind, "this request is for none of the cases that the route has: %s", names)
	case "kind":
		return "", core.InputErrorf(by.Value, apicode.InvalidKind, "kind must be one of %s", names)
	case "state":
		return "", core.InputErrorf(by.Value, apicode.StateInvalid, "state must be one of %s", names)
	}
	return "", sent.Refuse(by.Value, "%s must be one of %s", by.Value, names)
}

// caseText names a case to the sender of a request, by what chose it.
func (served *routeSwitch) caseText(name string) string {
	if served.route.By.Value != "" {
		return served.route.By.Value + " " + name
	}
	return name
}

func (served *routeSwitch) forCase(name string) string {
	if len(served.cases) == 1 {
		return ""
	}
	return " for " + served.caseText(name)
}

// refuseFieldOfAnotherCase refuses a field that the case does not take and another one of the route
// does, since to leave it out would change what the request asks for. A member that no case
// declares goes on to the entry, which treats it as its own address does.
func (served *routeSwitch) refuseFieldOfAnotherCase(chosen *switchCase, name string, query url.Values, members []core.BodyMember) error {
	for _, key := range slices.Sorted(maps.Keys(query)) {
		if served.ownField(chosen, key) || key == dryRunKey || key == "session" {
			continue
		}
		if _, declared := chosen.query.Field(key); !declared {
			return core.InputErrorf(key, apicode.InvalidQuery, "%s is taken with %s, and not with %s", key, served.takers(func(held *switchCase) bool {
				_, declared := held.query.Field(key)
				return declared || served.ownField(held, key)
			}), served.caseText(name))
		}
	}
	for _, member := range members {
		if member.Name == dryRunKey && !core.DeclaresMember(chosen.members, member.Name) {
			return core.InputErrorf(member.Name, apicode.InvalidBody, "dry_run is a parameter of the query, and nothing was written")
		}
		if served.ownField(chosen, member.Name) || core.DeclaresMember(chosen.members, member.Name) {
			continue
		}
		if takers := served.takers(func(held *switchCase) bool {
			if !member.Sent() {
				return held.clears[member.Name]
			}
			return core.DeclaresMember(held.members, member.Name) || served.ownField(held, member.Name)
		}); takers != "" {
			return core.InputErrorf(member.Name, apicode.InvalidBody, "%s is taken with %s, and not with %s", member.Name, takers, served.caseText(name))
		}
	}
	return nil
}

// ownField reports whether the switch uses the field up for this case: to choose it, or as a value
// of its path.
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
	for _, name := range slices.Sorted(maps.Keys(served.cases)) {
		if takes(served.cases[name]) {
			names = append(names, served.caseText(name))
		}
	}
	return strings.Join(names, ", ")
}

// entryRequest is the request that an entry reads: its own pattern and path values, and the query
// and the body without what only the switch reads. The address stays the one that was called.
func (served *routeSwitch) entryRequest(r *http.Request, chosen *switchCase, values map[string]string, body []byte, members []core.BodyMember) *http.Request {
	entry := r.Clone(r.Context())
	entry.Pattern = chosen.entry.Method + " " + chosen.entry.Pattern
	for wildcard, value := range values {
		entry.SetPathValue(wildcard, value)
	}
	var parameters, fields []string
	for field, place := range served.places {
		switch place {
		case core.PartQuery:
			if _, declared := chosen.query.Field(field); !declared {
				parameters = append(parameters, field)
			}
		case core.PartBody:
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
	entry.TransferEncoding = nil
	entry.Header.Del("Expect")
	if entry.Header.Get("Content-Length") != "" {
		entry.Header.Set("Content-Length", strconv.Itoa(len(left)))
	}
	return entry
}

// declaresWholeNumber reports whether a body states field as a whole number, which the path of an
// entry takes as its digits.
func declaresWholeNumber(body core.RequestBodyForAPI, field string) bool {
	for _, member := range bodyMembersNamed(body, field) {
		typ := member.Type
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		return typ.Kind() >= reflect.Int && typ.Kind() <= reflect.Uint64
	}
	return false
}

func digitsAsText(value json.RawMessage) json.RawMessage {
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return nil
		}
	}
	return slices.Concat(json.RawMessage(`"`), value, json.RawMessage(`"`))
}

// bodyMembersNamed are the fields that a body's type or its arms give the member name.
func bodyMembersNamed(body core.RequestBodyForAPI, name string) []reflect.StructField {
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

// membersThatNullClears are the members of a body whose null is not a member left out: the
// decoder keeps what was sent there, and the entry clears what the member names.
func membersThatNullClears(body core.RequestBodyForAPI) map[string]bool {
	clears := map[string]bool{}
	for member := range membersOfBody(body) {
		for _, field := range bodyMembersNamed(body, member) {
			given := reflect.New(field.Type)
			if err := json.Unmarshal([]byte("null"), given.Interface()); err == nil && !given.Elem().IsZero() {
				clears[member] = true
			}
		}
	}
	return clears
}

func readsJSON(body core.RequestBodyForAPI) bool {
	return body.Kind == core.BodyJSONForAPI || body.Kind == core.BodyKindUnionForAPI || body.Kind == core.BodyStateUnionForAPI
}

func membersOfBody(body core.RequestBodyForAPI) map[string]struct{} {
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

// A keptRefusal holds what a case's gates answer a credential, until no other case admits it.
type keptRefusal struct {
	name   string
	header http.Header
	status int
	body   bytes.Buffer
}

func (kept *keptRefusal) Header() http.Header { return kept.header }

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
	addHeader(w.Header(), kept.header)
	if kept.name != "" {
		accesslog.NoteRefusal(w, kept.name)
	}
	w.WriteHeader(kept.status)
	_, _ = w.Write(kept.body.Bytes())
}

package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

func init() { sightWalkSeeds = append(sightWalkSeeds, seedConfiguredHiddenSession) }

func seedConfiguredHiddenSession(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	requireTaken(t, "configure HIDDEN's agent as the new-issue session", dispatchRequest(t, tour.handler, http.MethodPut,
		"/api/v1/settings/new-issue", map[string]any{"label": "", "session": f.hiddenSession}, "alice"), http.StatusOK)
}

const (
	sightHiddenRole    = "night-watch"
	typedHiddenAgent   = "session:" + sightHiddenSession
	sightHiddenFailure = "session " + sightHiddenSession + " (HIDDEN's session) does not advertise btw"
)

var hiddenAgentTexts = []string{sightHiddenSession, "HIDDEN's session", "2027-01-15T08:00:00", "1800000000000",
	hiddenWriterOfNoProject, hiddenWriterOfSeen, hiddenWriterOfAPerson}

// hiddenTextsIn answers each id and title of HIDDEN's agent, and each key, id and title of HIDDEN's items, that text holds.
func (f *sightFixture) hiddenTextsIn(text string) []string {
	var found []string
	for _, hidden := range f.hiddenTexts {
		if strings.Contains(text, hidden) {
			found = append(found, hidden)
		}
	}
	return found
}

// hiddenIn says whether text holds something of HIDDEN that the request itself did not name.
func (f *sightFixture) hiddenIn(text string, call sightCall) bool {
	return slices.ContainsFunc(f.hiddenTextsIn(text), func(hidden string) bool {
		return !slices.ContainsFunc(call.sent, func(sent string) bool { return strings.Contains(sent, hidden) })
	})
}

type shownAgentText struct {
	field, value string
	targeted     bool
	event        string
}

func (text shownAgentText) is(members ...string) bool {
	return slices.Contains(members, text.field[strings.LastIndex(text.field, ".")+1:])
}

func (text shownAgentText) endsIn(fields ...string) bool {
	return slices.ContainsFunc(fields, func(field string) bool {
		return text.field == field || strings.HasSuffix(text.field, "."+field) || strings.HasSuffix(text.field, "]."+field)
	})
}

func (f *sightFixture) shownHiddenTexts(body string, call sightCall) []shownAgentText {
	names := func(text string) bool { return f.hiddenIn(text, call) }
	if !names(body) {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return []shownAgentText{{field: "(body)", value: body}}
	}
	var found []shownAgentText
	var walk func(at shownAgentText, value any)
	walk = func(at shownAgentText, value any) {
		switch value := value.(type) {
		case map[string]any:
			at.targeted = at.targeted || value["target"] == typedHiddenAgent
			if kind, typed := value["type"].(string); typed && value["payload"] != nil {
				at.event = kind
			}
			for _, key := range slices.Sorted(maps.Keys(value)) {
				inner := at
				inner.field = strings.TrimPrefix(at.field+"."+key, ".")
				if names(key) {
					found = append(found, shownAgentText{field: inner.field + membersName, value: key, event: at.event})
				}
				walk(inner, value[key])
			}
		case []any:
			at.field += "[]"
			for _, inner := range value {
				walk(at, inner)
			}
		case string:
			if names(value) {
				at.value = value
				found = append(found, at)
			}
		case json.Number:
			if names(value.String()) {
				at.value = value.String()
				found = append(found, at)
			}
		}
	}
	walk(shownAgentText{}, decoded)
	return found
}

type agentTextRule struct {
	what   string
	reason string
	holds  func(route string, text shownAgentText) bool
}

func hiddenAgentExceptions(f *sightFixture) []agentTextRule {
	const receiver = "INFRA-10021 hides the receiver of a delivery: remove this once that is in"
	delivery := func(text shownAgentText) bool {
		return slices.Contains([]string{"comment.delivery", "message.delivery", "message.accepted", "message.withdrawn"}, text.event)
	}
	const mark = "the reader set this mark, and it names the agent to nobody else"
	marked := func(text shownAgentText) bool { return text.value == sightHiddenSession }
	return []agentTextRule{
		{"an address in a text", "somebody typed it, and typed text stays as it was typed", func(_ string, text shownAgentText) bool {
			typed := strings.NewReplacer("<mark>", "", "</mark>", "").Replace(text.value)
			return text.is("body", "text", "markdown", "title", "snippet", "answer") &&
				len(f.hiddenTextsIn(typedHiddenAddress.ReplaceAllString(typed, ""))) == 0
		}},
		{"an agent as the key of the reader's marks", mark, func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/me/agents/state") && marked(text) && text.field == sightHiddenSession+membersName
		}},
		{"an agent in the list of the reader's marks", mark, func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/me/marks") && marked(text) && text.field == "items[].id"
		}},
		{"an agent in the event of the reader's mark", mark, func(_ string, text shownAgentText) bool {
			return text.event == "user_agent_state.updated" && marked(text) && text.endsIn("payload.session_id")
		}},
		{"the target of a document's reference", "INFRA-10020 leaves out a target that the reader cannot see: remove this once that is in",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/artifacts/{id}/references") && text.field == "outgoing[].to_id"
			}},
		{"the issue of a constraint in a person's list", "INFRA-10020 gives a graph's node its project's rule: remove this once that is in",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/nodes") && text.field == "items[].href"
			}},
		{"a route or a target", "somebody typed it, and typed text stays as it was typed", func(_ string, text shownAgentText) bool {
			return text.value == typedHiddenAgent && text.is("route", "suppressed_route", "target", "thread_target", "named_targets[]")
		}},
		{"the session of a delivery whose own target names it", "every reader reads the target, so a blank would tell a hidden agent from one that does not exist",
			func(_ string, text shownAgentText) bool { return text.targeted && text.is("session_id") }},
		{"the session that a post reached through its role", receiver, func(_ string, text shownAgentText) bool {
			return !text.targeted && text.endsIn("mentions[].session_id", "deliveries[].session_id")
		}},
		{"the error of a delivery", receiver, func(_ string, text shownAgentText) bool {
			return text.endsIn("deliveries[].error", "deliveries[].resolve_error")
		}},
		{"the session in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return !text.targeted && delivery(text) && text.endsIn("payload.session_id")
		}},
		{"the error in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return delivery(text) && text.endsIn("payload.error")
		}},
		{"the agent's title in a delivery's event", receiver, func(_ string, text shownAgentText) bool {
			return delivery(text) && text.endsIn("payload.title")
		}},
		{"a subscriber", "INFRA-10021 leaves a hidden subscriber out: remove this once that is in", func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/subscribers") && text.is("session_id", "title", "last_seen")
		}},
	}
}

const (
	refusedField = "(refusal) "
	membersName  = " (the member's name)"
)

func logHiddenColumns(t *testing.T, f *sightFixture) {
	t.Helper()
	ctx := t.Context()
	rows, err := f.rig.database.Pool.Query(ctx, `
		select c.table_name || '.' || c.column_name, format('
			select count(*) filter (where agent), count(*) filter (where item), coalesce(min(left(v, 160)) filter (where agent or item), ''-'')
			from (select v, position($1 in v) > 0 as agent, exists (select from unnest($2::text[]) h where position(h in v) > 0) as item
				from (select %I::text as v from public.%I) held) judged', c.column_name, c.table_name)
		from information_schema.columns c join information_schema.tables t using (table_schema, table_name)
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE' and c.data_type in ('text', 'jsonb', 'json', 'ARRAY', 'uuid', 'character varying')
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	type column struct{ Name, Count string }
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[column])
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range columns {
		var agents, items int
		var sample string
		if err := f.rig.database.Pool.QueryRow(ctx, column.Count, sightHiddenSession, f.hiddenTexts[len(hiddenAgentTexts):]).Scan(&agents, &items, &sample); err != nil {
			t.Errorf("COLUMN %s: %v", column.Name, err)
			continue
		}
		if agents+items > 0 {
			t.Logf("COLUMN %s agent=%d item=%d %q", column.Name, agents, items, sample)
		}
	}
}

// hiddenAgentPlaces are the places that the API's document declares without a name: a time, a member of an event's payload, a
// member of a refusal, and the keys of a map.
func hiddenAgentPlaces() []agentTextRule {
	return []agentTextRule{
		{what: "the claim holder's last sign of life", holds: func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/issues/{key}") && text.endsIn("last_seen")
		}},
		{what: "who deleted a document, in the refusal of its read", holds: func(_ string, text shownAgentText) bool {
			return strings.HasPrefix(text.field, refusedField) && strings.Contains(text.field, "deleted_by")
		}},
		{what: "the session that a comment's route reached", holds: func(_ string, text shownAgentText) bool {
			return text.endsIn("payload.suppressed_route_session_id")
		}},
		{what: "the agents of a question's thread, in the list of a comment's event", holds: func(_ string, text shownAgentText) bool {
			return text.endsIn("payload.ask_sessions[]")
		}},
		{what: "the agents that an answer's text names, in the list of its event", holds: func(_ string, text shownAgentText) bool {
			return text.endsIn("payload.named_targets[]")
		}},
		{what: "the agents that a reader marked, as the keys of their marks", holds: func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/me/agents/state") && text.field == sightHiddenSession+membersName
		}},
	}
}

// hiddenNameMember matches the members of an answer that name an agent or an item, by an id, a key or a title.
var hiddenNameMember = regexp.MustCompile(`(^|_)(id|ids|key|keys|session|sessions|issue|issues|ask|comment|document|item|items|node|ref|root|` +
	`title|titles|name|names|target|route|holder|claimant|href|address|subject|slug|blocks|agent|parent|in_reply_to|answers|needs|by|blockedBy)$`)

// hiddenNameless matches the members whose names look like one of hiddenNameMember's and that name a place in a text, a run, a
// machine or a credential.
var hiddenNameless = regexp.MustCompile(`^(block_id|mark_id|(question|attester|task|check)_block_id|(ask_)?question_document|token_(id|name)|envelope_id|` +
	`send_request_key|(pane|window|machine|search|record|run|check_run|step)_id|(window|session)_name|workflow_ref|event_name)$`)

// answerTypes reads which members an answer declares, from the API's own document of one version.
type answerTypes struct{ document map[string]any }

func answerTypesOf(t *testing.T, version apiVersion) answerTypes {
	t.Helper()
	tree, _ := readOpenAPITreeOf(t, version)
	document, isObject := tree.(map[string]any)
	if !isObject {
		t.Fatalf("the document of /api/v%d is %T, want an object", version, tree)
	}
	return answerTypes{document}
}

func (types answerTypes) answer(pattern string) map[string]any {
	return openAPIAt(types.document, "paths", pattern, "get", "responses", "200", "content", "application/json", "schema")
}

type answerArm struct {
	holder string
	named  bool
	schema map[string]any
}

// arms follows the references and unions of a schema. An actor takes the name of the member that holds it, so that each
// member that can hold one is a field of its own.
func (types answerTypes) arms(schema map[string]any, holder, member string, named bool) []answerArm {
	if reference, refers := schema["$ref"].(string); refers {
		name := strings.TrimPrefix(reference, "#/components/schemas/")
		held := name
		if name == "Actor" {
			held = holder + "." + member
		}
		return types.arms(openAPIAt(types.document, "components", "schemas", name), held, member, true)
	}
	arms := []answerArm{{holder, named, schema}}
	for _, union := range []string{"allOf", "anyOf", "oneOf"} {
		inner, _ := schema[union].([]any)
		for _, arm := range inner {
			if arm, isObject := arm.(map[string]any); isObject {
				arms = append(arms, types.arms(arm, holder, member, named)...)
			}
		}
	}
	return arms
}

func (types answerTypes) declared(schema map[string]any, holder, member string, within []string, add func(field string)) {
	for _, arm := range types.arms(schema, holder, member, false) {
		inside := within
		if arm.named {
			if slices.Contains(within, arm.holder) {
				continue
			}
			inside = append(slices.Clone(within), arm.holder)
		}
		properties, _ := arm.schema["properties"].(map[string]any)
		for name, inner := range properties {
			if inner, isObject := inner.(map[string]any); isObject {
				types.declared(inner, arm.holder, name, inside, add)
			}
		}
		for _, elements := range []string{"items", "additionalProperties"} {
			if inner, isObject := arm.schema[elements].(map[string]any); isObject {
				types.declared(inner, arm.holder, member, inside, add)
			}
		}
		if openMember(arm.schema) && member != "" {
			add(arm.holder + "." + member)
		}
		_, listed := arm.schema["enum"]
		_, fixed := arm.schema["const"]
		if openAPITypeHolds(arm.schema["type"], "string") && !listed && !fixed && arm.schema["format"] != "date-time" && hiddenNameMember.MatchString(member) && !hiddenNameless.MatchString(member) {
			add(arm.holder + "." + member)
		}
	}
}

// openMember says that a member declares no type, so anything can stand in it.
func openMember(schema map[string]any) bool {
	for _, says := range []string{"type", "$ref", "properties", "items", "enum", "const", "allOf", "anyOf", "oneOf"} {
		if _, said := schema[says]; said {
			return false
		}
	}
	return true
}

func (types answerTypes) shown(schema map[string]any, holder, member string, value any, visit func(field, text string)) {
	for _, arm := range types.arms(schema, holder, member, false) {
		if openMember(arm.schema) && member != "" {
			if encoded, err := json.Marshal(value); err == nil {
				visit(arm.holder+"."+member, string(encoded))
			}
			continue
		}
		switch value := value.(type) {
		case map[string]any:
			properties, _ := arm.schema["properties"].(map[string]any)
			values, _ := arm.schema["additionalProperties"].(map[string]any)
			for name, inner := range value {
				if property, declared := properties[name].(map[string]any); declared {
					types.shown(property, arm.holder, name, inner, visit)
				} else if values != nil {
					types.shown(values, arm.holder, member, inner, visit)
				}
			}
		case []any:
			if items, declared := arm.schema["items"].(map[string]any); declared {
				for _, inner := range value {
					types.shown(items, arm.holder, member, inner, visit)
				}
			}
		case string:
			visit(arm.holder+"."+member, value)
		}
	}
}

// hiddenWalkQueries are the reads that show more of a row than its bare address does, or that a row needs to answer at all.
var hiddenWalkQueries = map[string][]string{
	"/api/v1/issues/{key}/asks":      {"thread=1&state=all"},
	"/api/v1/projects/{key}/related": {"title=Some+work&text=A+passage."},
	"/api/v1/references":             {"from=dispatch://{issue}"},
	"/api/v2/artifacts/{id}/asks":    {"include=thread,mark&state=all"},
	"/api/v2/asks":                   {"project={key}&include=thread,mark&state=all"},
	"/api/v2/issues/{key}":           {"include=blocks,open_asks,children,progress,design_gates,reach,legion,blocker_evidence"},
	"/api/v2/issues/{key}/asks":      {"include=thread,mark&state=all"},
	"/api/v2/references":             {"from=dispatch://{issue}"},
	"/api/v2/me/threads":             {"kind=agent", "state=inbox"},
	"/api/v2/nodes":                  {"person=alice"},
	"/api/v1/block-links":            {"from=dispatch://{issue}&to=dispatch://{issue}"},
	"/api/v2/reference-targets":      {"ref=dispatch://{issue}"},
}

func (f *sightFixture) hiddenWalkCalls(route apiRoute, of projectFixture) []sightCall {
	calls := f.calls(route, of)
	for _, query := range hiddenWalkQueries[route.Pattern] {
		query = strings.NewReplacer("{issue}", of.issue, "{key}", of.key).Replace(query)
		calls = append(calls, sightCall{target: calls[0].target + "?" + query, sent: append(slices.Clone(calls[0].sent), query)})
	}
	return calls
}

type hiddenRead struct {
	route apiRoute
	call  sightCall
}

func (read hiddenRead) name() string { return read.route.Method + " " + read.route.Pattern }

func eachHiddenRead[T any](reads []hiddenRead, answer func(hiddenRead) T) []T {
	answers, next := make([]T, len(reads)), make(chan int)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for at := range next {
				answers[at] = answer(reads[at])
			}
		})
	}
	for at := range reads {
		next <- at
	}
	close(next)
	workers.Wait()
	return answers
}

// fieldsThatNameNothingHidden are the declared fields that no row can fill with something of HIDDEN, each with its reason.
var fieldsThatNameNothingHidden = map[string]string{}

// TestNoAnswerNamesAHiddenProjectsAgent sends every GET row that the server mounts, at rows of SEEN that name HIDDEN's agent
// and items in each place where a row can, and at HIDDEN's own rows. No answer to a full member without the grant, a limited
// member or a token of SEEN holds the agent's id, title or last_seen, or the key, id or title of an item, but for what the
// request itself named and hiddenAgentExceptions. A member of HIDDEN is the control: every field that an answer declares and
// that can name an agent or an item shows one, in an answer that the full member gets too. Refusals are searched the same way.
func TestNoAnswerNamesAHiddenProjectsAgent(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	var naming []projectFixture
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		naming = seedHiddenNamesInSeen(t, tour, f)
		f.hiddenTexts = slices.Concat(hiddenAgentTexts, hiddenItemTexts(t, f))
	})
	awaitBackgroundWrites(t, f.rig.served)
	logHiddenColumns(t, f)

	var reads []hiddenRead
	var routes []apiRoute
	for _, route := range f.rig.served.routes() {
		if route.Method != http.MethodGet || strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		routes = append(routes, route)
		targets := map[string]bool{}
		for _, of := range append([]projectFixture{f.seen, f.hidden}, naming...) {
			for _, call := range f.hiddenWalkCalls(route, of) {
				if !targets[call.target] {
					targets[call.target] = true
					reads = append(reads, hiddenRead{route, call})
				}
			}
		}
	}

	type answer struct {
		code  int
		texts []shownAgentText
	}
	token := newReportReadWorker(t, f.rig, sightSeen, sightOutsider)
	const fullMember = "a full member without the grant"
	exceptions, needed, reported := hiddenAgentExceptions(f), map[string]bool{}, map[string]bool{}
	fullMemberGot := make([]int, len(reads))
	for _, reader := range []struct {
		name string
		send func(read hiddenRead) *httptest.ResponseRecorder
	}{
		{fullMember, func(read hiddenRead) *httptest.ResponseRecorder { return f.serve(read.route, read.call, sightOutsider) }},
		{"a limited member", func(read hiddenRead) *httptest.ResponseRecorder {
			return f.serve(read.route, read.call, sightRestricted)
		}},
		{"a token of SEEN", func(read hiddenRead) *httptest.ResponseRecorder {
			return f.rig.serve(token.Broker.presenting(t, http.MethodGet, read.call.target, token.Token, nil))
		}},
	} {
		answered := 0
		for at, got := range eachHiddenRead(reads, func(read hiddenRead) answer {
			response := reader.send(read)
			return answer{response.Code, f.shownHiddenTexts(response.Body.String(), read.call)}
		}) {
			if got.code == http.StatusOK {
				answered++
			}
			if reader.name == fullMember {
				fullMemberGot[at] = got.code
			}
			name := reads[at].name()
			for _, text := range got.texts {
				if at := slices.IndexFunc(exceptions, func(exception agentTextRule) bool { return exception.holds(name, text) }); at >= 0 {
					needed[exceptions[at].what] = true
					continue
				}
				if key := reader.name + " " + name + " " + text.event + " " + text.field; !reported[key] {
					reported[key] = true
					t.Errorf("%s at %s to %s: the field %q shows %q of HIDDEN: %.300q (event %q)", name, reads[at].call.target, reader.name,
						text.field, f.hiddenTextsIn(text.value), text.value, text.event)
				}
			}
		}
		if answered == 0 {
			t.Fatalf("no GET row answered %s, so the walk shows nothing", reader.name)
		}
	}
	for _, exception := range exceptions {
		if !needed[exception.what] {
			t.Errorf("no answer shows %s any more, so its exception is not needed: remove it from hiddenAgentExceptions (%s)", exception.what, exception.reason)
		}
	}

	for login, named := range map[string]bool{sightOutsider: true, sightRestricted: false} {
		comments := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/issues/"+f.seen.issue+"/comments", nil, login)
		requireTaken(t, "read SEEN's comments as "+login, comments, http.StatusOK)
		for _, writer := range []string{unplacedWriter, unstoredWriter} {
			if strings.Contains(comments.Body.String(), writer) != named {
				t.Errorf("%s reads the comment of %s, of which Dispatch knows no project, with its name: %t, want %t", login, writer, !named, named)
			}
		}
	}

	places := hiddenAgentPlaces()
	types := map[apiVersion]answerTypes{apiV1: answerTypesOf(t, apiV1), apiV2: answerTypesOf(t, apiV2)}
	type filled struct {
		code   int
		fields map[string]bool
	}
	shown := func(read hiddenRead, login string) filled {
		response := f.serve(read.route, read.call, login)
		schema := types[read.route.Version].answer(read.route.Pattern)
		fields := map[string]bool{}
		var body any
		if response.Code == http.StatusOK && schema != nil && json.Unmarshal(response.Body.Bytes(), &body) == nil {
			types[read.route.Version].shown(schema, "", "", body, func(field, text string) {
				if f.hiddenIn(text, read.call) {
					fields[field] = true
				}
			})
		}
		for _, text := range f.shownHiddenTexts(response.Body.String(), read.call) {
			if response.Code != http.StatusOK {
				text.field = refusedField + text.field
			}
			for _, place := range places {
				if place.holds(read.name(), text) {
					fields[place.what] = true
				}
			}
			if _, member, inPayload := strings.Cut(text.field, "payload."); inPayload {
				fields["LOG "+text.event+" "+member] = true
			}
		}
		return filled{response.Code, fields}
	}
	firstAt, answers := map[string]map[string]int{}, map[string]bool{}
	for at, got := range eachHiddenRead(reads, func(read hiddenRead) filled { return shown(read, sightControl) }) {
		if got.code != fullMemberGot[at] {
			continue
		}
		name := reads[at].name()
		answers[name] = answers[name] || got.code == http.StatusOK
		if firstAt[name] == nil {
			firstAt[name] = map[string]int{}
		}
		for field := range got.fields {
			if _, found := firstAt[name][field]; !found {
				firstAt[name][field] = at
			}
		}
	}
	for _, place := range places {
		if !slices.ContainsFunc(slices.Collect(maps.Values(firstAt)), func(fields map[string]int) bool { _, found := fields[place.what]; return found }) {
			t.Errorf("no answer shows a member of HIDDEN %s, so the walk could not see it leak", place.what)
		}
	}
	logged := map[string]bool{}
	for _, fields := range firstAt {
		for field := range fields {
			if text, isLog := strings.CutPrefix(field, "LOG "); isLog {
				logged[text] = true
				delete(fields, field)
			}
		}
	}
	t.Logf("payload members that show HIDDEN: %q", slices.Sorted(maps.Keys(logged)))
	anywhere := map[string]bool{}
	for _, fields := range firstAt {
		for field := range fields {
			anywhere[field] = true
		}
	}
	empty, excused := map[string][]string{}, map[string]bool{}
	for _, route := range routes {
		name, schema := route.Method+" "+route.Pattern, types[route.Version].answer(route.Pattern)
		if schema == nil || !contentSecurityRoute(route) {
			continue
		}
		if _, blind := sightBlindExempt[name]; !answers[name] && !blind && route.Sight != sightOwn {
			t.Errorf("%s answers a full member at no row of the walk, so the walk could not see it leak", name)
			continue
		}
		if !answers[name] {
			continue
		}
		types[route.Version].declared(schema, "", "", nil, func(field string) {
			if anywhere[field] {
				return
			}
			if _, stated := fieldsThatNameNothingHidden[field]; stated {
				excused[field] = true
				return
			}
			if !slices.Contains(empty[field], route.Pattern) {
				empty[field] = append(empty[field], route.Pattern)
			}
		})
	}
	for _, field := range slices.Sorted(maps.Keys(empty)) {
		t.Errorf("%s shows a member of HIDDEN nothing of HIDDEN, so the walk could not see it leak, at %s", field, strings.Join(empty[field], " "))
	}
	for field, reason := range fieldsThatNameNothingHidden {
		if !excused[field] {
			t.Errorf("fieldsThatNameNothingHidden needs no %s (%s)", field, reason)
		}
	}

	f.hiddenNoLonger(t)
	fieldsAt := map[int][]string{}
	for _, fields := range firstAt {
		for field, at := range fields {
			fieldsAt[at] = append(fieldsAt[at], field)
		}
	}
	filledReads := slices.Sorted(maps.Keys(fieldsAt))
	again := make([]hiddenRead, len(filledReads))
	for at, place := range filledReads {
		again[at] = reads[place]
	}
	for at, got := range eachHiddenRead(again, func(read hiddenRead) filled { return shown(read, sightOutsider) }) {
		for _, field := range slices.Sorted(slices.Values(fieldsAt[filledReads[at]])) {
			if !got.fields[field] {
				t.Errorf("with every project public, %s at %s shows the full member nothing of HIDDEN in %s, so its silence before proves nothing",
					again[at].name(), again[at].call.target, field)
			}
		}
	}
}

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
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

// hiddenTextsIn answers each id and title of HIDDEN's agent, and each key, id and title of HIDDEN's items, that text holds, and
// HIDDEN's own key where it stands alone: a writer whose name is taken out must not keep its project.
func (f *sightFixture) hiddenTextsIn(text string) []string {
	var found []string
	for _, hidden := range f.hiddenTexts {
		if strings.Contains(text, hidden) {
			found = append(found, hidden)
		}
	}
	if text == sightHidden || strings.Contains(text, `"`+sightHidden+`"`) {
		found = append(found, sightHidden)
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
	const receiver = "nothing takes a hidden receiver out of a delivery yet"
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
		{"the target of a document's reference", "the document writes this address, and one that no document holds answers the same",
			func(route string, text shownAgentText) bool {
				return strings.HasSuffix(route, "/artifacts/{id}/references") && (text.field == "outgoing[].to_id" || text.field == "items[].to_id")
			}},
		{"an attribute of a document's block", "somebody typed it, and typed text stays as it was typed", func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/artifacts/{id}/blocks") && text.field == "[].attributes[].value"
		}},
		{"the words of a search", "a person decides before the first project turns private whether they stay (dispatch://INFRA-7181, \"Its words can tell of hidden work\")", func(route string, text shownAgentText) bool {
			return strings.HasSuffix(route, "/search-records") && text.field == "items[].words"
		}},
		{"the issue of a constraint in a person's list", "no migration installs the row security of the graph's nodes yet",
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
		{"a subscriber", "nothing leaves a hidden subscriber out yet", func(route string, text shownAgentText) bool {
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

// seedSeenReads lets SEEN answer at each address where HIDDEN alone had a row: a file of its agent's conversation, a mark and a
// broadcast that no other project's agent got. The document that it answers is one that an earlier build marked as deleted, where
// this one keeps no row; HIDDEN's agent deleted it for a person.
func seedSeenReads(t *testing.T, tour *routeTour, f *sightFixture) projectFixture {
	t.Helper()
	uploaded := multipartRequest(t, tour.handler, "/api/v1/agents/"+f.seenSession+"/artifacts",
		map[string]string{"name": "SEEN.txt"}, "SEEN.txt", "text/plain", []byte("Notes of SEEN's session."), "alice")
	requireTaken(t, "upload the notes of SEEN's session", uploaded, http.StatusCreated)
	slug := decodeBody[artifactUploadResponse](t, uploaded).Artifact.Slug
	for _, pattern := range []string{"/api/v1/agents/{session_id}/artifacts/{slug}", "/api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}"} {
		f.seenValues["GET "+pattern+" {slug}"] = slug
	}
	const mark = "GET /api/v2/me/marks/{kind}/{id}"
	f.seenValues[mark+" {kind}"], f.seenValues[mark+" {id}"] = "issue", f.seen.issue

	sent := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/broadcasts",
		map[string]any{"body": "A word to SEEN's agent.", "delivery": "btw", "session_ids": []string{f.seenSession}}, "alice")
	requireTaken(t, "broadcast to SEEN's agent alone", sent, http.StatusCreated)
	own := decodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	f.alsoRead = map[string]string{}
	for _, pattern := range []string{"/api/v1/broadcasts/{id}", "/api/v2/broadcasts/{id}"} {
		toBoth := "GET " + pattern + " {id}"
		f.alsoRead[pattern], f.seenValues[toBoth] = f.seenValues[toBoth], own
	}

	removed := f.seen
	removed.document = uploadDocument(t, tour.handler, "/api/v1/issues/"+f.seen.issue, "removed.md", "# Removed\n\nThis is gone.\n").Artifact.ID
	awaitSettled(t, tour.database, removed.document)
	markDeleted(t, tour.database, removed.document, 1)
	seedExec(t, tour.database, "name HIDDEN's agent in the mark", `update artifact_deletions
		set deleted_by = jsonb_build_object('kind', 'user', 'id', 'alice', 'act', jsonb_build_object('session', $2::text)) where artifact_id = $1::uuid`,
		removed.document, f.hiddenSession)
	return removed
}

const hiddenProjectName = "The project out of sight"

func hiddenAgentSends(t *testing.T, tour *routeTour, f *sightFixture) agentCall {
	return func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": f.hiddenSession, "origin": map[string]any{"session_title": "HIDDEN's session"}}
		response := bearerRequest(t, tour.handler, method, path, body)
		softlyTaken(t, method+" "+path+" as HIDDEN's agent", response, status)
		return response
	}
}

// seedHiddenBesideSeen fills what the shared rows leave empty: plans of all three issues that serve a requirement of HIDDEN, a decision, a review and a move of
// HIDDEN's agent in SEEN, words of HIDDEN to SEEN's agent, and what the agent set up or recorded for SEEN's project.
func seedHiddenBesideSeen(t *testing.T, tour *routeTour, f *sightFixture) []projectFixture {
	t.Helper()
	agent := hiddenAgentSends(t, tour, f)
	seen, hidden := "/api/v1/issues/"+f.seen.issue, "/api/v1/issues/"+f.hidden.issue
	file := func(what string, body map[string]any) string {
		t.Helper()
		body["title"], body["force"] = what, true
		return createdIssue(t, "file "+what, dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", body, "alice")).Key
	}

	awaitSettled(t, tour.database, uploadDocument(t, tour.handler, hidden, "rules.md", ":::requirement{#r1}\nHIDDEN's rule holds.\n:::\n").Artifact.ID)
	plan := ":::plan_task{#step steps=\"implementer\" serves=\"dispatch://" + f.hidden.issue + "/artifact/rules-md#b-r1\"}\nDo the change.\n:::\n"
	reviewed, citing := f.seen, f.seen
	reviewed.document = uploadDocument(t, tour.handler, seen, "plan.md", plan).Artifact.ID
	for _, issue := range []string{f.hidden.issue, f.hiddenChild} {
		uploadDocument(t, tour.handler, "/api/v1/issues/"+issue, "plan.md", plan)
	}
	agent(http.MethodPost, "/api/v1/artifacts/"+reviewed.document+"/plan-reviews", map[string]any{"version": 1}, http.StatusCreated)
	agent(http.MethodPost, seen+"/artifacts", map[string]any{"name": "agent-decides.md",
		"content": ":::decision{#agents-way}\nThe agent decides the way.\n:::\n"}, http.StatusCreated)
	agent(http.MethodPatch, "/api/v1/issues/"+file("What the agent moves", map[string]any{"project": sightSeen}),
		map[string]any{"status": "backlog"}, http.StatusOK)
	file("HIDDEN's step of its child", map[string]any{"project": sightHidden, "parent": f.hiddenChild})
	citing.document = uploadDocument(t, tour.handler, seen, "cites-a-file.md", "# Files\n\nIt reads dispatch://agent/"+f.hiddenSession+
		"/artifact/"+f.lookup(`select slug from artifacts where id::text = $1`, f.hiddenFile)+".\n").Artifact.ID
	awaitSettled(t, tour.database, reviewed.document, citing.document)

	word := dispatchRequest(t, tour.handler, http.MethodPost, hidden+"/messages",
		map[string]any{"body": "A word of HIDDEN to SEEN's agent.", "target": "session:" + f.seenSession, "delivery": "btw"}, "alice")
	softlyTaken(t, "write to SEEN's agent on HIDDEN's issue", word, http.StatusCreated)
	agent(http.MethodPost, hidden+"/messages", map[string]any{"body": "HIDDEN's agent adds a word.", "in_reply_to": decodeBody[struct {
		ID string `json:"id"`
	}](t, word).ID}, http.StatusCreated)
	citing.message = f.lookup(`select id::text from messages where broadcast_id is not null and target = $1 order by created_at limit 1`, "session:"+f.seenSession)

	seedLegionObservation(t, tour.database, sightSeen, legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": [], "waiting": ["`+
		f.hiddenChild+`", "`+f.seen.issue+`"], "blocked": [{"issue": "`+f.hiddenChild+`", "blockedBy": ["`+f.seen.issue+`"]}, {"issue": "`+
		f.seen.issue+`", "blockedBy": ["`+f.hiddenChild+`"]}]}`, time.Now().UTC().Add(-5*time.Minute))
	seedLegionObservation(t, tour.database, sightSeen, f.hiddenChild, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, time.Now().UTC().Add(-5*time.Minute))
	awaitBackgroundWrites(t, f.rig.served)
	for _, row := range []struct {
		what, statement string
		args            []any
	}{
		{"hand the note to HIDDEN's agent on to SEEN's", `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
			values ($1::uuid, 7, 'btw', $2, 'sent')`, []any{f.seen.message, f.seenSession}},
		{"publish HIDDEN's words to SEEN's agent", `update events set published_destinations = array[$2::text], published_at = now()
			where issue_key = $1 and actor->>'kind' = 'user' and type in ('ask.answered', 'comment.created', 'message.created')`,
			[]any{f.hidden.issue, contracts.LegacyAgentSubject(f.seenSession)}},
		{"set up SEEN's architecture as HIDDEN's agent", `update architecture_sources
			set created_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text) where project_key = $1`,
			[]any{sightSeen, f.hiddenSession, sightHidden}},
		{"set up SEEN's spec files as HIDDEN's agent", `insert into spec_sources (project_key, repo, branch, enabled, created_by)
			values ($1, 'acme/spec', 'main', true, jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text))`,
			[]any{sightSeen, f.hiddenSession, sightHidden}},
		{"name SEEN's daemon as HIDDEN's agent", `update legion_settings
			set created_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text) where project = $1`,
			[]any{sightSeen, f.hiddenSession, sightHidden}},
		{"record SEEN's spec check as its CI run", `insert into spec_check_results
			(project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
			values ($1, 'acme/spec', 'k1', $2, 'digest', 'spec', 'leg', 2, 2, 1, 'pass',
				jsonb_build_object('predicate', jsonb_build_object('recorder', jsonb_build_object('session', $3::text, 'principal', 'ci'))), $3)`,
			[]any{sightSeen, headCommit, "ci-results:acme/spec/.github/workflows/spec.yml"}},
		{"record a search of HIDDEN's agent, as an answer run that it asks for does", `update search_records
			set source = 'answerer', caller_kind = 'session', caller_id = $1 where words = 'Hidden'`, []any{f.hiddenSession}},
		{"name HIDDEN by words", `update projects set name = $2 where key = $1`, []any{sightHidden, hiddenProjectName}},
	} {
		seedExec(t, tour.database, row.what, row.statement, row.args...)
	}
	return []projectFixture{reviewed, citing}
}

// seedReadersOnHidden gives a member of HIDDEN and both persons outside it the same rows of their own: on HIDDEN an answer and a
// reply, a review of its spec and one that its agent asked for, an agreement, a definition of its words and two questions to them,
// and on SEEN an answer, an agreement and a definition that went through HIDDEN's agent. Once every project is public their own
// lists show it.
func seedReadersOnHidden(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	agent := hiddenAgentSends(t, tour, f)
	spec := f.lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, f.hidden.issue)
	for _, login := range []string{sightControl, sightOutsider, sightRestricted} {
		send := func(method, path string, body map[string]any, as string, status int) {
			t.Helper()
			softlyTaken(t, method+" "+path+" as "+as, dispatchRequest(t, tour.handler, method, path, body, as), status)
		}
		who, _, _ := strings.Cut(login, "@")
		asked := createProjectDocument(t, tour.handler, sightHidden, "questions-of-"+who+".md",
			"# Questions\n\n"+questionBlockText("question-of-"+who, "Which way for HIDDEN and "+who+"?")).ID
		awaitSettled(t, tour.database, asked)
		question := f.lookup(`select id::text from asks where block_artifact_id::text = $1`, asked)
		send(http.MethodPost, "/api/v1/asks/"+question+"/answer", map[string]any{"text": "The way that HIDDEN went before."}, login, http.StatusOK)
		send(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, login, http.StatusCreated)
		agreed := tour.ask(t, tourIssue{Key: f.hidden.issue})
		send(http.MethodPost, "/api/v1/asks/"+agreed+"/answer", map[string]any{"text": "Alice's answer to " + who + " on HIDDEN."}, "alice", http.StatusOK)
		answer := f.lookup(`select id::text from events where type = 'ask.answered' and payload->>'id' = $1`, agreed)
		send(http.MethodPut, "/api/v1/asks/"+agreed+"/agreement", map[string]any{"answer_event_id": json.RawMessage(answer), "agreed": true}, login, http.StatusOK)
		send(http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": agreed, "words": []string{"tour"}}, login, http.StatusCreated)
		send(http.MethodPost, "/api/v1/definitions", map[string]any{"document": asked, "version": 1, "words": []string{"HIDDEN"}}, login, http.StatusCreated)
		send(http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/asks", map[string]any{"question": "What does HIDDEN ask of " + who + "?", "asked_of": login},
			"alice", http.StatusCreated)
		send(http.MethodPost, "/api/v1/artifacts/"+asked+"/asks", map[string]any{"question": "Which page of HIDDEN does " + who + " mean?", "asked_of": login},
			"alice", http.StatusCreated)
		send(http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/comments", map[string]any{"body": "A reply of " + who + ".", "ask_id": agreed}, login, http.StatusCreated)
		agent(http.MethodPost, "/api/v1/artifacts/"+asked+"/approval-requests", map[string]any{}, http.StatusCreated)
		send(http.MethodPost, "/api/v1/artifacts/"+asked+"/reviews", map[string]any{"state": "approved"}, login, http.StatusCreated)

		own, alices := tour.ask(t, tourIssue{Key: f.seen.issue}), tour.ask(t, tourIssue{Key: f.seen.issue})
		send(http.MethodPost, "/api/v1/asks/"+own+"/answer", map[string]any{"text": "The answer of " + who + " on SEEN."}, login, http.StatusOK)
		send(http.MethodPost, "/api/v1/asks/"+alices+"/answer", map[string]any{"text": "Alice's answer to " + who + " on SEEN."}, "alice", http.StatusOK)
		answer = f.lookup(`select id::text from events where type = 'ask.answered' and payload->>'id' = $1`, alices)
		send(http.MethodPut, "/api/v1/asks/"+alices+"/agreement", map[string]any{"answer_event_id": json.RawMessage(answer), "agreed": true}, login, http.StatusOK)
		send(http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": alices, "words": []string{"tour"}}, login, http.StatusCreated)
		seedExec(t, tour.database, "answer through HIDDEN's agent", `update events set actor = actor || jsonb_build_object('act', jsonb_build_object(
			'session', $2::text, 'session_proven', true, 'token_id', gen_random_uuid(), 'token_name', 'architect', 'scopes', jsonb_build_array('person')))
			where type = 'ask.answered' and payload->>'id' = $1`, own, f.hiddenSession)
		seedExec(t, tour.database, "agree through HIDDEN's agent", `update answer_agreements set session = $2 where ask_id::text = $1`, alices, f.hiddenSession)
		seedExec(t, tour.database, "ask HIDDEN's agent for the word", `update definitions set writer = $2, agent_question = 'Which tour?' where ask_id::text = $1`,
			alices, f.hiddenSession)
	}
}

// readsOfTheirOwner are the reads that refuse every other caller whole, by the reason, so no row of the walk opens one.
var readsOfTheirOwner = map[string]string{
	"GET /api/v1/search/coverage": "the report answers who may read every project",
	"GET /api/v2/search-coverage": "the report answers who may read every project",
	"GET /api/v1/words":           "a person reads the words that they asked about, and nobody else's",
	"GET /api/v2/words":           "a person reads the words that they asked about, and nobody else's",
}

// fieldsThatNameNothingHidden are the declared fields that no row of the walk can fill with something of HIDDEN, by the reason.
var fieldsThatNameNothingHidden = fieldsByName(map[string]string{
	"a part of a text, a table or a list, by its place": `
		AskAnswerWithTrees.id AskOptionWithTrees.id BlockAttributeValue.name BlockPath.id BlockPathEntry.id BlockTableCell.id BlockTableRow.id
		GraphFrame.data GraphFrame.name TablePosition.id TextWordingWithTrees.title`,
	"the texts of the payload once more, as the trees that Dispatch-Trees: 1 asks for": `
		Event.trees ScopedEvent.trees`,
	"a word of the program, its API or its setup": `
		ActorAct.agent AttestationSubject.name GoingAction.example GoingActionV2.example GoingRouteV2.body LegionBoardResponse.settings
		LegionIssueWaitingOn.answered_by SearchStep.name SpecCheckRun.ref TextRewriteWithTrees.by ToolField.name`,
	"a component, a priority or a task, which is no item": `
		ArchitectureComponentRead.id ArchitectureComponentRead.parent ArchitectureComponentRead.title ArchitectureTreeDependency.id
		ArchitectureTreeRetired.ids IssueAdvance.id IssueBlockerTask.id IssueBlockerTask.needs IssueComponents.ids MeInboxPriorityRank.id MeInboxPriorityRank.name`,
	"a person, who is no agent": `
		Artifact.deleted_by.id ArtifactApproval.by.id ArtifactV2.deleted_by.id ArtifactWithTrees.deleted_by.id
		AskApprovalApproved.by.id AskThreadRow.asked_of_by AskV2.asked_of_by BroadcastRead.author.id BroadcastSummary.author.id
		AskWithTrees.asked_of_by DecisionEntry.answered_by DecisionEntry.kept_by DecisionKeep.kept_by InboxRow.asked_of_by IssueAskRow.asked_of_by
		IssueOpenAsk.asked_of_by MeInboxAsk.asked_of_by MyAgreementChange.by.id MyAnswerReply.deleted_by.id MyReviewRow.actor.id
		SessionAnswer.author.id SessionAnswer.deleted_by.id TextAsk.answered_by`,
	"what the request itself named": `
		AgentPodRow.session_id AskListV2.document BlockPin.ref IssueEventPageV2.issue_key KnownSession.session_id OpenAsksResponse.session_id
		ReferenceQuestions.document SessionAnswersChanges.session_id SessionAnswersResponse.session_id SessionAnswersV2.session_id`,
	"the id of a record, which is no item": `
		Definition.id MyReviewRow.id NearCopyCheck.id SearchRecordRead.id StepRecord.id`,
	"a mark that the reader set": `
		MarkV2.pinned_items`,
	"only a write, or another read of the same type, fills it": `
		ArtifactApproval.requested_by.id CommentThreadRow.replaced_session DuplicateCandidate.href DuplicateCandidate.key
		DuplicateCandidate.title IssueTreeNode.deleted_by.id MessageThreadRow.replaced_session MessageThreadV2.broadcast_id
		WriteRecipient.id WriteRecipient.session_id WriteRecipientAttempt.item_id WriteRecipientAttempt.session_id WriteRecipientAttempt.target`,
	"a search finds no deleted post (TestADeletedPostLeavesTheKeywordSearchBeforeTheSearchItemsWorkerRuns)": `
		SearchResult.deleted_by.id`,
	"the session that the caller took over from, by the listener's word and for the same principal": `
		CommentRead.replaced_session MessageRead.replaced_session`,
	"what left a list since a cursor, from rows that TestNoTableShowsARequestAnythingOfAHiddenItem keeps to their readers": `
		SessionAnswerRef.id`,
	"a number of the telemetry store, which TestALimitedMembersBoardShowsNoNumberOfAHiddenProject keeps to its project's readers": `
		IssueSegmentFigure.issue_key IssueStageFigure.issue_key`,
	"the parent that approved a child's document, which TestParentApprovalDoesNotApproveAnotherProjectsRoot keeps to the child's project": `
		ArtifactReviewRead.actor.id ArtifactReviewRead.parent_issue_key MyReviewRow.ask_id MyReviewRow.parent_issue_key`,
	"the first message of a conversation, which answers none": `
		AgentMessageV2.in_reply_to`,
	"the board reads the titles of its own project's issues alone": `
		LegionBoardCard.title`,
	"the claim of a role of the step's own issue": `
		StepRecord.agent`,
	"a CI run's own name, which no agent has": `
		SpecCheckRecorder.session`,
	"an agent's file, which a document's references leave out for everybody once a project is private": `
		Artifact.session_id`,
	"a copy keeps to its own issue or project, so its source is as visible as the copy": `
		TextAsk.copied_from_document`,
})

// fieldsOfTheReadRow are the fields that hold the address of the row that a read asks for, or of a part of it. HIDDEN's own row is
// their only way to HIDDEN, and the walk shows at that row that whoever cannot see it is refused the whole answer.
var fieldsOfTheReadRow = fieldsByName(map[string]string{
	"the row that the path names, or a part of it": `
		Anchor.artifact_id ArtifactBlock.id ArtifactBlockChange.id DocumentReferenceSummary.name
		DocumentReferenceSummary.slug IssueDecisions.document IssueDecisionsV2.document IssueDesignGate.artifact_id IssueDetails.decisions_artifact_id
		IssueReadV2.decisions_artifact_id IssueTreeDocument.slug SpecFormFinding.artifact_id SpecFormFinding.document SpecFormFinding.node SpecFormRead.name
		SpecFormRead.root SpecFormTerm.document SpecFormTerm.issue SpecFormUnread.artifact_id SpecFormUnread.document SpecFormUnread.issue`,
	"an issue of the project that the path names": `
		ArchitectureTreeIssue.key ArchitectureTreeIssue.title ArchitectureTreeRetired.key ArchitectureTreeRetired.title`,
	"a post on the row that the path names, which its readers see": `
		ArtifactApproval.ask_id ArtifactApprovalWithTrees.ask_id ArtifactReviewRead.ask_id ArtifactReviewRead.id AskThreadRow.artifact_id
		AskThreadRow.id AskThreadRow.issue_key CheckResult.id CommentBodyBlockV2.id CommentDelivery.comment_id CommentDelivery.reply_id
		CommentReadV2.answers CommentReadV2.artifact_id CommentReadV2.ask_id DecisionEntry.from_ask DecisionKeep.artifact_id DecisionReading.artifact_id
		Handoff.id HandoffBody.id HandoffSummary.id HandoffV2.id IssueAskRow.artifact_id IssueOpenAsk.artifact_id ItemBlock.id
		LegionIssueWaitingOn.artifact_id LegionIssueWaitingOn.ask MessageDelivery.reply_id MessageReadV2.in_reply_to MessageThreadV2.in_reply_to
		MessageWithTrees.in_reply_to SpecCheckResult.id`,
})

func fieldsByName(byReason map[string]string) map[string]string {
	byName := map[string]string{}
	for reason, fields := range byReason {
		for field := range strings.FieldsSeq(fields) {
			byName[field] = reason
		}
	}
	return byName
}

// TestNoAnswerNamesAHiddenProjectsAgent sends every GET row that the server mounts, at rows of SEEN that name HIDDEN's agent
// and items in each place where a row can, and at HIDDEN's own rows. No answer to a full member without the grant, a limited
// member or a token of SEEN holds the agent's id, title, project or last_seen, or the key, id or title of an item, but for what the
// request itself named and hiddenAgentExceptions. A member of HIDDEN is the control: every field that an answer declares and
// that can name an agent or an item shows one, in an answer that the full member gets too, or that they are refused whole.
// Refusals are searched the same way.
func TestNoAnswerNamesAHiddenProjectsAgent(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	var naming []projectFixture
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		naming = append(seedHiddenNamesInSeen(t, tour, f), seedSeenReads(t, tour, f))
		naming = append(naming, seedHiddenBesideSeen(t, tour, f)...)
		seedReadersOnHidden(t, tour, f)
		f.hiddenTexts = slices.Concat(hiddenAgentTexts, []string{hiddenProjectName}, hiddenItemTexts(t, f))
	})
	awaitBackgroundWrites(t, f.rig.served)
	logHiddenColumns(t, f)

	routes, reads := f.hiddenWalkReads(naming)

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
		values map[string]string
	}
	shown := func(read hiddenRead, login string) filled {
		response := f.serve(read.route, read.call, login)
		schema := types[read.route.Version].answer(read.route.Pattern)
		fields, values := map[string]bool{}, map[string]string{}
		var body any
		if response.Code == http.StatusOK && schema != nil && json.Unmarshal(response.Body.Bytes(), &body) == nil {
			types[read.route.Version].shown(schema, "", "", body, func(field, text string) {
				if f.hiddenIn(text, read.call) {
					fields[field] = true
				}
				if text != "" && len(values[field]) == 0 {
					values[field] = text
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
		return filled{response.Code, fields, values}
	}
	controls, codes := slices.Clone(reads), map[string][]int{}
	for at, read := range reads {
		if fullMemberGot[at] >= http.StatusBadRequest {
			controls[at].call.sent = nil
		}
		codes[read.name()] = append(codes[read.name()], fullMemberGot[at])
	}
	stood := map[string][]string{}
	firstAt, answers, refusedWhole := map[string]map[string]int{}, map[string]bool{}, map[string]bool{}
	for at, got := range eachHiddenRead(controls, func(read hiddenRead) filled { return shown(read, sightControl) }) {
		for field, value := range got.values {
			stood[field] = append(stood[field], fmt.Sprintf("%.60q in %s (%d, the full member %d)", value, reads[at].call.target, got.code, fullMemberGot[at]))
		}
		if got.code != fullMemberGot[at] {
			for field := range got.fields {
				refusedWhole[field] = refusedWhole[field] || got.code == http.StatusOK && fullMemberGot[at] >= http.StatusBadRequest
			}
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
		_, blind := sightBlindExempt[name]
		if reason, owned := readsOfTheirOwner[name]; owned {
			blind = true
			if answers[name] {
				t.Errorf("%s answers a full member too, so it is no read of its owner alone (%s)", name, reason)
			}
		}
		if !answers[name] && !blind && route.Sight != sightOwn {
			t.Errorf("%s answers a full member at no row of the walk (%v), so the walk could not see it leak", name, codes[name])
			continue
		}
		if !answers[name] {
			continue
		}
		types[route.Version].declared(schema, "", "", nil, func(field string) {
			own, nameless := fieldsOfTheReadRow[field] != "", fieldsThatNameNothingHidden[field] != ""
			if anywhere[field] || !own && refusedWhole[field] {
				return
			}
			if own || nameless {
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
		t.Logf("STOOD %s: %d values, such as %s", field, len(stood[field]), strings.Join(stood[field][:min(4, len(stood[field]))], " | "))
	}
	for field, reason := range fieldsOfTheReadRow {
		if anywhere[field] {
			t.Errorf("%s shows HIDDEN in an answer that the full member gets too, so it is more than %s", field, reason)
		}
	}
	for _, stated := range []map[string]string{fieldsThatNameNothingHidden, fieldsOfTheReadRow} {
		for field, reason := range stated {
			if !excused[field] {
				t.Errorf("%s needs no reason, since a member of HIDDEN sees HIDDEN there or no answer declares it: take it out (%s)", field, reason)
			}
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
		if slices.ContainsFunc(fieldsAt[filledReads[at]], func(field string) bool { return !got.fields[field] }) {
			response := f.serve(again[at].route, again[at].call, sightOutsider)
			t.Logf("SILENT %s: %d %.1500s", again[at].call.target, response.Code, response.Body)
			control := f.serve(again[at].route, again[at].call, sightControl)
			t.Logf("SILENT to the control %s: %d %.1500s", again[at].call.target, control.Code, control.Body)
		}
		for _, field := range slices.Sorted(slices.Values(fieldsAt[filledReads[at]])) {
			if !got.fields[field] {
				t.Errorf("with every project public, %s at %s answers the full member %d and shows nothing of HIDDEN in %s, so its silence before proves nothing",
					again[at].name(), again[at].call.target, got.code, field)
			}
		}
	}
}

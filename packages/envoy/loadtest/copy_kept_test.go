package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func scrubbedField(t *testing.T, kept copyKept, field, value string, seed uint64) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{field: value})
	if err != nil {
		t.Fatal(err)
	}
	out, err := scrubColumnValue(raw, colTypeInfo{dataType: "jsonb", udtName: "jsonb"}, seed, nil, kept)
	if err != nil {
		t.Fatalf("scrub {%q: %q}: %v", field, value, err)
	}
	var held map[string]string
	if err := json.Unmarshal([]byte(out.(string)), &held); err != nil {
		t.Fatalf("decode the scrubbed %v: %v", out, err)
	}
	return held[field]
}

// TestEachKeptFieldOfAWritersWordKeepsOnlyItsFixedSet scrubs, as each rule's private rows are
// scrubbed, one value its rule keeps and one it replaces for each kept field whose value a person or
// a plan's author chooses: a handoff's phase, which the handoff route takes as any lower-case slug
// (contracts.HandoffPhasePattern); a step's, a task's or a claim's role, which a result names as any
// slug of at most 32 characters; a task's type, which a plan names as any such slug; an
// interaction's source, an attribute name any supertag can hold; and an upload's media type, whose
// parameters the uploader writes. A value of the field's fixed set stays
// as written, the media type loses its parameters, a type with no subtype, which the upload's parse
// also takes, is the uploader's word, and any other value reads, in every row that holds it, as one
// made-up value of its length.
func TestEachKeptFieldOfAWritersWordKeepsOnlyItsFixedSet(t *testing.T) {
	t.Parallel()
	const custom = "acme-merger"
	type keptCase struct{ table, field, keep, want, replace string }
	var tasks []keptCase
	for _, table := range copyTaskTables {
		tasks = append(tasks, keptCase{table, "role", "tester", "tester", custom}, keptCase{table, "type", "testing", "testing", custom})
	}
	for _, c := range append(tasks, []keptCase{
		{"events", "phase", "implement", "implement", custom},
		{"events", "role", "planner", "planner", custom},
		{"events", "role", "verification", "verification", custom},
		{"events", "role", "acceptance", "acceptance", custom},
		{"legion_current", "role", "reviewer", "reviewer", custom},
		{"legion_observations", "role", "merger", "merger", custom},
		{"workflow_nodes", "role", "implementer", "implementer", custom},
		{"graph_nodes", "source", "going_requests", "going_requests", custom},
		{"graph_nodes", "source", "going_runs", "going_runs", custom},
		{"events", "mime", `application/pdf; name="Proprietary Harbor"`, "application/pdf", "Proprietary Harbor"},
		{"events", "mime", "text/markdown", "text/markdown", custom},
	}...) {
		kept := copyKept{fields: copyRules[c.table].KeptJSONFields, seed: 23}
		if got := scrubbedField(t, kept, c.field, c.keep, 1); got != c.want {
			t.Errorf("%s.%s holds %q after the scrub of %q, want %q", c.table, c.field, got, c.keep, c.want)
		}
		first, second := scrubbedField(t, kept, c.field, c.replace, 1), scrubbedField(t, kept, c.field, c.replace, 2)
		if first == c.replace || len(first) != len(c.replace) || strings.Contains(first, "acme") || strings.Contains(first, "Harbor") {
			t.Errorf("%s.%s holds %q after the scrub of %q, want a made-up value of its length", c.table, c.field, first, c.replace)
		}
		if c.field != "mime" && first != second {
			t.Errorf("%s.%s holds %q in one row and %q in another after the scrub of %q, want one made-up value wherever it stands", c.table, c.field, first, second, c.replace)
		}
	}
}

// copyTaskTables hold a stored task, attempt or import whose fields copyTaskKeptFields keeps.
var copyTaskTables = []string{"workflow_plan_cancellation_answers", "workflow_task_attempts", "workflow_task_import_continuations", "workflow_task_imports"}

// TestEachServerWrittenKeptFieldIsKeptByItsOwnRuleAlone scrubs, for each kept field whose value
// only the server's or the Legion daemon's own code writes, a value of the server's under the rule
// that keeps it and under a rule that keeps no field (legion_event_parts'): the first keeps it as
// written, the second replaces it, so each rule keeps its own fields and no field name is kept
// everywhere. Every field a rule keeps is named here or in
// TestEachKeptFieldOfAWritersWordKeepsOnlyItsFixedSet, so a kept field with neither test fails.
func TestEachServerWrittenKeptFieldIsKeptByItsOwnRuleAlone(t *testing.T) {
	t.Parallel()
	writers := map[string]bool{"events.phase": true, "events.role": true, "events.roles": true, "events.mime": true,
		"legion_current.role": true, "legion_observations.role": true, "graph_nodes.source": true, "workflow_nodes.role": true}
	cases := map[string]string{
		"events.kind":                "user",
		"events.type":                "paragraph",
		"events.status":              "todo",
		"events.state":               "answered",
		"events.visibility":          "private",
		"events.urgency":             "blocking",
		"events.verdict":             "pass",
		"events.surface":             "cli",
		"going_events.kind":          "comment",
		"going_events.state":         "done",
		"going_events.code":          "NO_MODEL_CONFIGURED",
		"events.answer.user":         "alice",
		"asks.kind":                  "declined",
		"asks.user":                  "alice",
		"spec_check_results.verdict": "could_not_run",
		"legion_current.kind":        "ask",
		"legion_current.state":       "working",
		"legion_observations.kind":   "gate",
		"legion_observations.state":  "idle",
	}
	for _, table := range copyTaskTables {
		writers[table+".role"], writers[table+".type"] = true, true
		cases[table+".workspace"] = "worktree"
		cases[table+".team_issue"], cases[table+".child_issue"] = "TEAM-1", "TEAM-2"
		for _, field := range []string{"attempt", "previous_attempt", "team_run", "fixes_defect"} {
			cases[table+"."+field] = "126904ab-c3d4-4567-89ab-cdef01234567"
		}
	}
	none := copyKept{fields: copyRules["legion_event_parts"].KeptJSONFields, seed: 29}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		table, field, _ := strings.Cut(name, ".")
		value := cases[name]
		if got := scrubbedField(t, copyKept{fields: copyRules[table].KeptJSONFields, seed: 29}, field, value, 3); got != value {
			t.Errorf("%s holds %q after the scrub of %q under its own rule, want it kept", name, got, value)
		}
		if got := scrubbedField(t, none, field, value, 3); got == value {
			t.Errorf("%s's value %q is kept under a rule that keeps no field, want it replaced", name, value)
		}
	}
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		for field := range copyRules[table].KeptJSONFields {
			if name := table + "." + field; !writers[name] && cases[name] == "" {
				t.Errorf("%s is kept and no test names a value of it the copy keeps and one it replaces", name)
			}
		}
	}
}

func TestAnEventKeepsThePersonOfItsAnswerAlone(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"answer": {"user": "alice", "text": "Ship the harbor."}, "note": {"user": "harbor master"}}`)
	out, err := scrubColumnValue(raw, colTypeInfo{dataType: "jsonb", udtName: "jsonb"}, 5, nil, copyKept{fields: copyRules["events"].KeptJSONFields, seed: 5})
	if err != nil {
		t.Fatal(err)
	}
	if held := out.(string); !strings.Contains(held, `"user":"alice"`) || strings.Contains(held, "harbor") {
		t.Errorf("the scrub leaves %s, want the answer's person as written and every other word replaced", held)
	}
}

// TestTheServerRefusesAPersonsWordInAServerWrittenKeptField sends, through the server, an issue's
// status, an ask's urgency and a result's verdict outside the server's set of each: the server
// refuses each (INVALID_STATUS, INVALID_ASK, RESULT_INPUT), which is why the copy keeps those
// fields as written: no person's word reaches them.
func TestTheServerRefusesAPersonsWordInAServerWrittenKeptField(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler := newCopyTestServer(t, database)
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"REFUSE","name":"Refusals"}`)
	copyTestPost(t, handler, "/api/v1/issues", `{"project":"REFUSE","title":"Refused words","spec":"The spec."}`)
	copyTestPost(t, handler, "/api/v1/issues/REFUSE-1/artifacts", `{"name":"verification.md","content":":::check{#k1 surface=\"cli\" run=\"go test\" negative_control=\"Break it.\"}\nA check.\n:::\n"}`)
	for _, c := range []struct {
		method, path, body, code string
	}{
		{http.MethodPatch, "/api/v1/issues/REFUSE-1", `{"status":"acme-merger"}`, "INVALID_STATUS"},
		{http.MethodPost, "/api/v1/issues/REFUSE-1/asks", `{"question":"Ship?","urgency":"acme-merger","options":[{"label":"Yes","description":"Ship"}]}`, "INVALID_ASK"},
		{http.MethodPost, "/api/v1/issues/REFUSE-1/results", `{"check":"k1","surface":"cli","run":"go test","observed":"ok","commit":"0123456789abcdef0123456789abcdef01234567","negative_control":"Break it.","verdict":"acme-merger"}`, "RESULT_INPUT"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dispatch-User", "alice")
		answer := httptest.NewRecorder()
		if handler.ServeHTTP(answer, req); answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), c.code) {
			t.Errorf("%s %s with a person's word answered %d: %s, want 400 %s", c.method, c.path, answer.Code, answer.Body.String(), c.code)
		}
	}
}

// TestTheCopysDocumentRolesAreTheServers holds the document roles a private payload keeps
// (copyDocumentRoles) to the roles the server writes (model.ArtifactRoles), so a role the server
// adds fails here rather than reading as a made-up word in the copy.
func TestTheCopysDocumentRolesAreTheServers(t *testing.T) {
	t.Parallel()
	if got, want := slices.Sorted(slices.Values(copyDocumentRoles)), slices.Sorted(slices.Values(model.ArtifactRoles)); !slices.Equal(got, want) {
		t.Errorf("the copy keeps the document roles %v, want the server's %v", got, want)
	}
}

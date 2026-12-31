//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireIssueWaits(t *testing.T, what string, fields map[string]json.RawMessage, want []string) {
	t.Helper()
	for _, field := range []string{"needs", "blocked_by"} {
		var got []string
		if err := json.Unmarshal(fields[field], &got); err != nil || got == nil || !slices.Equal(got, want) {
			t.Fatalf("%s %s = %s, want %v, err %v", what, field, fields[field], want, err)
		}
	}
}

func requireIssueSummaryWaits(t *testing.T, what string, issue displaymodel.IssueSummary, want []string) {
	t.Helper()
	if issue.Needs == nil || issue.BlockedBy == nil || !slices.Equal(issue.Needs, want) || !slices.Equal(issue.BlockedBy, want) {
		t.Fatalf("%s needs = %v, blocked_by = %v, want both %v", what, issue.Needs, issue.BlockedBy, want)
	}
}

func requireDependencyIssueUnchanged(t *testing.T, handler http.Handler, what string, before model.Issue) {
	t.Helper()
	after := apitest.ReadTestIssue(t, handler, before.Key)
	if after.Title != before.Title || after.LastSeq != before.LastSeq || !slices.Equal(after.BlockedBy, before.BlockedBy) {
		t.Fatalf("%s changed the issue: before %+v, after %+v", what, before, after)
	}
}

func issueStaleNeedsTuples(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	const staleNeedsKind = "needs"
	tuples, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindIssue, issue, []string{staleNeedsKind})
	if err != nil {
		t.Fatal(err)
	}
	ends := make([]string, len(tuples))
	for index, tuple := range tuples {
		ends[index] = tuple.ToKind + ":" + tuple.ToID
	}
	slices.Sort(ends)
	return ends
}

func TestIssueDependencySpellingsShareAnswersAndEvents(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	keys := apitest.CreateListedIssues(t, handler, "DUALS", 3)
	for _, version := range []string{"v1", "v2"} {
		for _, spelling := range []string{"blocked_by", "needs", "both", "ignored malformed blocked_by"} {
			body := func(target string) map[string]any {
				fields := map[string]any{}
				switch spelling {
				case "blocked_by":
					fields["blocked_by"] = []string{target}
				case "both":
					fields["needs"] = []string{target}
					fields["blocked_by"] = []string{keys[2]}
				case "ignored malformed blocked_by":
					fields["needs"] = []string{target}
					fields["blocked_by"] = 42
				default:
					fields["needs"] = []string{target}
				}
				return fields
			}
			path := "/api/" + version + "/issues"
			fields := body(keys[0])
			fields["project"], fields["title"], fields["force"] = "DUALS", "A waiting issue", true
			created := apitest.DispatchRequest(t, handler, http.MethodPost, path, fields, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("%s %s create: %d %s", version, spelling, created.Code, created.Body.String())
			}
			key := apitest.DecodeBody[model.Issue](t, created).Key
			check := func(what string, fields map[string]json.RawMessage, target string) {
				t.Helper()
				requireIssueWaits(t, version+" "+spelling+" "+what, fields, []string{target})
				var agrees bool
				if err := database.Pool.QueryRow(t.Context(), `select count(*) = 1 and bool_and(target_key = $2)
					from issue_links where issue_key = $1 and kind = 'blocked_by'`, key, target).Scan(&agrees); err != nil || !agrees {
					t.Fatalf("%s %s %s projection agrees=%t, err=%v", version, spelling, what, agrees, err)
				}
			}
			check("create", apitest.DecodeBody[map[string]json.RawMessage](t, created), keys[0])
			requireIssueWaits(t, "issue.created", apitest.NewestEventPayload[map[string]json.RawMessage](t, database, "issue.created", key), []string{keys[0]})
			patched := apitest.DispatchRequest(t, handler, http.MethodPatch, path+"/"+key, body(keys[1]), "alice")
			if patched.Code != http.StatusOK {
				t.Fatalf("%s %s patch: %d %s", version, spelling, patched.Code, patched.Body.String())
			}
			check("patch", apitest.DecodeBody[map[string]json.RawMessage](t, patched), keys[1])
			requireIssueWaits(t, "issue.updated", apitest.NewestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", key), []string{keys[1]})
			closed := apitest.DispatchRequest(t, handler, http.MethodPatch, path+"/"+key, map[string]any{"status": "done"}, "alice")
			if closed.Code != http.StatusOK {
				t.Fatalf("%s %s close: %d %s", version, spelling, closed.Code, closed.Body.String())
			}
			check("close", apitest.DecodeBody[map[string]json.RawMessage](t, closed), keys[1])
			requireIssueWaits(t, "issue.closed", apitest.NewestEventPayload[map[string]json.RawMessage](t, database, "issue.closed", key), []string{keys[1]})
		}
	}
}

func TestIssueDependencyReadsKeepNeedsAndDeployedArtifactFields(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	keys := apitest.CreateListedIssues(t, handler, "READREL", 2)
	patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{keys[1]}}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set needs: %d %s", patched.Code, patched.Body.String())
	}
	requireNeeds := func(what string, fields map[string]json.RawMessage) {
		t.Helper()
		requireIssueWaits(t, what, fields, []string{keys[1]})
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0] + "?exclude=artifacts"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", path, response.Code, response.Body.String())
		}
		fields := apitest.DecodeBody[map[string]json.RawMessage](t, response)
		requireNeeds(path, fields)
		for _, member := range []string{"verification_artifact_id", "plan_artifact_id"} {
			var value string
			if err := json.Unmarshal(fields[member], &value); err != nil || string(fields[member]) == "null" {
				t.Errorf("%s no longer serves %s as a string: %s, err %v", path, member, fields[member], err)
			}
		}
	}
	requireIssueSummaryWaits(t, "the v1 summary",
		apitest.ListedIssue(t, handler, "/api/v1/issues?project=READREL", keys[0]), []string{keys[1]})
	listedV2 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?project=READREL", nil, "alice")
	if listedV2.Code != http.StatusOK {
		t.Fatalf("v2 list: %d %s", listedV2.Code, listedV2.Body.String())
	}
	v2Page := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, listedV2)
	summary, found := listedRow(v2Page.Items, keys[0])
	if !found {
		t.Fatal("the v2 listing contains no waiting issue")
	}
	requireIssueSummaryWaits(t, "the v2 summary", summary, []string{keys[1]})
	requireNeeds("the event", apitest.NewestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", keys[0]))
}

func TestIssueDependencySpellingRefusalsAndLegacySemantics(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	keys := apitest.CreateListedIssues(t, handler, "SPELL", 3)

	for _, row := range []struct {
		method, path, field, code, wantSubstr string
	}{
		{http.MethodPost, "/api/v1/issues", "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0], "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPost, "/api/v2/issues", "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0], "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPost, "/api/v1/issues", "blocked_by", "INVALID_JSON", "blocked_by takes a list, not a string"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0], "blocked_by", "INVALID_JSON", "blocked_by takes a list, not a string"},
		{http.MethodPost, "/api/v2/issues", "blocked_by", "INVALID_JSON", "blocked_by takes a list, not a string"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0], "blocked_by", "INVALID_JSON", "blocked_by takes a list, not a string"},
	} {
		before := apitest.ReadTestIssue(t, handler, keys[0])
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", "force": true, row.field: "not an array"}
		response := apitest.DispatchRequest(t, handler, row.method, row.path, body, "alice")
		apitest.RequireRefusal(t, fmt.Sprintf("%s %s malformed %s", row.method, row.path, row.field), response, row.code, row.wantSubstr)
		requireDependencyIssueUnchanged(t, handler, row.method+" "+row.path, before)
	}

	for _, row := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/issues"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0]},
		{http.MethodPost, "/api/v2/issues"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0]},
	} {
		before := apitest.ReadTestIssue(t, handler, keys[0])
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", "force": true, "needs": nil, "blocked_by": "not an array"}
		response := apitest.DispatchRequest(t, handler, row.method, row.path, body, "alice")
		apitest.RequireRefusal(t, row.method+" "+row.path+" needs:null beside malformed blocked_by", response, "INVALID_JSON", "blocked_by takes a list, not a string")
		requireDependencyIssueUnchanged(t, handler, row.method+" "+row.path, before)
	}

	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/issues"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0]},
		{http.MethodPost, "/api/v2/issues"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0]},
	} {
		const head = `{"project":"SPELL","title":"Refused relation write`
		for _, row := range []struct {
			name, raw, code, text string
		}{
			{"trailing bytes", head + `","needs":["SPELL-2"]}{}`, "INVALID_JSON", "request body must contain one JSON value"},
			{"a malformed needs before trailing bytes", head + `","needs":"bad"}{}`, "NEEDS_INPUT", "needs must be an array of issue keys"},
			{"blocked_by before trailing bytes", head + `","blocked_by":"bad"}{}`, "INVALID_JSON", "blocked_by takes a list, not a string"},
			{"an element of blocked_by before trailing bytes", head + `","blocked_by":[7]}{}`, "INVALID_JSON", "blocked_by.0 takes a string, not a number"},
			{"blocked_by before labels", head + `","blocked_by":"bad","labels":42}`, "INVALID_JSON", "blocked_by takes a list, not a string"},
			{"labels before blocked_by", head + `","labels":42,"blocked_by":"bad"}`, "INVALID_JSON", "labels takes a list, not a number"},
			{"an element of blocked_by", head + `","blocked_by":["SPELL-2",7]}`, "INVALID_JSON", "blocked_by.1 takes a string, not a number"},
			{"blocked_by beside a NUL", head + `\u0000","blocked_by":"bad"}`, "INVALID_JSON", "blocked_by takes a list, not a string"},
			{"a NUL beside a sound needs", head + `\u0000","needs":["SPELL-2"]}`, "NUL_CHARACTER", "NUL character"},
			{"equal lists with different whitespace", head + `","needs":[ "SPELL-999" ],"blocked_by":["SPELL-999"]}`, "NEEDS_INPUT", "needs issue SPELL-999 not found"},
			{"equal lists with different escapes", head + `","needs":["SPELL-\u0039\u0039\u0039"],"blocked_by":["SPELL-999"]}`, "NEEDS_INPUT", "needs issue SPELL-999 not found"},
			{"malformed duplicate before labels", head + `","blocked_by":"bad","labels":42,"blocked_by":[]}`, "INVALID_JSON", "blocked_by takes a list, not a string"},
			{"labels before malformed duplicate", head + `","blocked_by":[],"labels":42,"blocked_by":"bad"}`, "INVALID_JSON", "labels takes a list, not a number"},
		} {
			before := apitest.ReadTestIssue(t, handler, keys[0])
			request := apitest.RawJSONRequest(route.method, route.path, row.raw)
			request.Header.Set("X-Dispatch-User", "alice")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, request)
			step := route.method + " " + route.path + " " + row.name
			apitest.RequireRefusal(t, step, rec, row.code, row.text)
			requireDependencyIssueUnchanged(t, handler, step, before)
		}
	}

	for _, row := range []struct {
		field, code, key string
	}{
		{"blocked_by", "INVALID_JSON", "bad-blocked-by-idem"},
		{"needs", "NEEDS_INPUT", "bad-needs-idem"},
	} {
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", row.field: "bad"}
		rec := apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice", row.key)
		apitest.RequireRefusal(t, "keyed malformed "+row.field, rec, row.code, "")
		var stored int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, row.key).Scan(&stored); err != nil || stored != 0 {
			t.Fatalf("keyed malformed %s stored %d request_keys rows, err %v", row.field, stored, err)
		}
	}

	cached := core.CreateIssueInputForTest{Needs: json.RawMessage(`["SPELL-2","SPELL-1","SPELL-2"]`)}
	if err := cached.ValidateJSONBody(nil); err != nil {
		t.Fatalf("ValidateJSONBody: %v", err)
	}
	resolved, err := core.ResolveIssueWaitsForTest(core.CreateIssueInputWaitsForTest(&cached))
	if err != nil || !slices.Equal(core.IssueWaitsInputTargetsForTest(&resolved), []string{"SPELL-1", "SPELL-2"}) {
		t.Fatalf("resolveIssueWaits = %+v, err %v", resolved, err)
	}

	set := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[1]}}, "alice")
	if set.Code != http.StatusOK {
		t.Fatalf("seed blocker: %d %s", set.Code, set.Body.String())
	}
	nulls := []struct {
		name string
		body map[string]any
	}{
		{"blocked_by:null", map[string]any{"blocked_by": nil}},
		{"needs:null", map[string]any{"needs": nil}},
		{"needs:null and blocked_by:null", map[string]any{"needs": nil, "blocked_by": nil}},
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0]} {
		for _, row := range nulls {
			before := apitest.ReadTestIssue(t, handler, keys[0])
			keep := apitest.DispatchRequest(t, handler, http.MethodPatch, path, row.body, "alice")
			if keep.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", path, row.name, keep.Code, keep.Body.String())
			}
			requireIssueWaits(t, path+" "+row.name, apitest.DecodeBody[map[string]json.RawMessage](t, keep), []string{keys[1]})
			if after := apitest.ReadTestIssue(t, handler, keys[0]); after.LastSeq != before.LastSeq {
				t.Fatalf("%s %s appended an event: last_seq %d, want %d", path, row.name, after.LastSeq, before.LastSeq)
			}
		}
	}
	for _, row := range nulls {
		body := map[string]any{"status": "todo", "dry_run": true}
		for field, value := range row.body {
			body[field] = value
		}
		allowed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], body, "alice")
		if allowed.Code != http.StatusOK {
			t.Fatalf("v2 status-change with %s = %d %s, want 200", row.name, allowed.Code, allowed.Body.String())
		}
	}
	arrayOpt := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], map[string]any{
		"status": "todo", "blocked_by": []string{}, "dry_run": true,
	}, "alice")
	apitest.RequireRefusal(t, "v2 status-change with a blocked_by array", arrayOpt, "STATUS_CHANGE_INPUT", "")
	for _, row := range []struct {
		name, path string
		body       map[string]any
		want       []string
	}{
		{"needs:null beside blocked_by [X]", "/api/v2/issues/" + keys[0], map[string]any{"needs": nil, "blocked_by": []string{keys[2]}}, []string{keys[2]}},
		{"needs [] beside blocked_by [X]", "/api/v1/issues/" + keys[0], map[string]any{"needs": []string{}, "blocked_by": []string{keys[1]}}, []string{}},
	} {
		written := apitest.DispatchRequest(t, handler, http.MethodPatch, row.path, row.body, "alice")
		if written.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", row.path, row.name, written.Code, written.Body.String())
		}
		requireIssueWaits(t, row.path+" "+row.name, apitest.DecodeBody[map[string]json.RawMessage](t, written), row.want)
	}

	selfLegacy := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[0]}}, "alice")
	apitest.RequireRefusal(t, "legacy self", selfLegacy, "BLOCKED_BY_INPUT", keys[0]+" cannot be blocked by itself")
	selfNeeds := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{keys[0]}}, "alice")
	apitest.RequireRefusal(t, "needs self", selfNeeds, "NEEDS_INPUT", "needs cannot name "+keys[0]+" itself")
	missingLegacy := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{"SPELL-999"}}, "alice")
	apitest.RequireRefusal(t, "legacy missing target", missingLegacy, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found")
	missingNeeds := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{"SPELL-999"}}, "alice")
	apitest.RequireRefusal(t, "needs missing target", missingNeeds, "NEEDS_INPUT", "needs issue SPELL-999 not found")
	tooMany := make([]string, contracts.MaxIssueBlockers+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("SPELL-%d", i+1000)
	}
	for _, row := range []struct{ field, code string }{
		{"blocked_by", "BLOCKED_BY_INPUT"},
		{"needs", "NEEDS_INPUT"},
	} {
		over := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{row.field: tooMany}, "alice")
		apitest.RequireRefusal(t, row.field+" cap exceeded", over, row.code, "")
	}
	for _, row := range []struct {
		name, method, path string
		list               any
		code, text         string
	}{
		{"unknown target", http.MethodPost, "/api/v1/issues", []string{"SPELL-999"}, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found"},
		{"unknown target", http.MethodPost, "/api/v2/issues", []string{"SPELL-999"}, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found"},
		{"unknown target", http.MethodPatch, "/api/v1/issues/" + keys[0], []string{"SPELL-999"}, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found"},
		{"self", http.MethodPatch, "/api/v1/issues/" + keys[0], []string{keys[0]}, "BLOCKED_BY_INPUT", keys[0] + " cannot be blocked by itself"},
		{"self", http.MethodPatch, "/api/v2/issues/" + keys[0], []string{keys[0]}, "BLOCKED_BY_INPUT", keys[0] + " cannot be blocked by itself"},
		{"over the cap", http.MethodPost, "/api/v1/issues", tooMany, "BLOCKED_BY_INPUT", "blocked_by is 1 over the"},
		{"over the cap", http.MethodPatch, "/api/v2/issues/" + keys[0], tooMany, "BLOCKED_BY_INPUT", "blocked_by is 1 over the"},
		{"no array", http.MethodPost, "/api/v2/issues", "bad", "INVALID_JSON", "blocked_by takes a list, not a string"},
		{"no array", http.MethodPatch, "/api/v1/issues/" + keys[0], "bad", "INVALID_JSON", "blocked_by takes a list, not a string"},
	} {
		before := apitest.ReadTestIssue(t, handler, keys[0])
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", "force": true, "needs": row.list, "blocked_by": row.list}
		refusal := apitest.DispatchRequest(t, handler, row.method, row.path, body, "alice")
		apitest.RequireRefusal(t, row.method+" "+row.path+" identical JSON bytes, "+row.name, refusal, row.code, row.text)
		requireDependencyIssueUnchanged(t, handler, row.method+" "+row.path, before)
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0]} {
		both := apitest.DispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"needs": []string{keys[2]}, "blocked_by": []string{keys[2]}}, "alice")
		if both.Code != http.StatusOK {
			t.Fatalf("%s one list under both names: %d %s", path, both.Code, both.Body.String())
		}
		requireIssueWaits(t, path+" one list under both names", apitest.DecodeBody[map[string]json.RawMessage](t, both), []string{keys[2]})
	}
	if link := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"blocked_by": []string{keys[0]}}, "alice"); link.Code != http.StatusOK {
		t.Fatalf("link for cycle: %d %s", link.Code, link.Body.String())
	}
	cycleV1 := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[1]}}, "alice")
	if cycleV1.Code != http.StatusConflict || !strings.Contains(cycleV1.Body.String(), "DEPENDENCY_CYCLE") ||
		!strings.Contains(cycleV1.Body.String(), keys[0]+" would wait on itself through blocked_by and parent links") {
		t.Fatalf("v1 cycle = %d %s", cycleV1.Code, cycleV1.Body.String())
	}
	cycleV2 := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], map[string]any{"needs": []string{keys[1]}}, "alice")
	if cycleV2.Code != http.StatusConflict || !strings.Contains(cycleV2.Body.String(), "ISSUE_CYCLE") ||
		!strings.Contains(cycleV2.Body.String(), keys[0]+" would wait on itself through blocked_by and parent links") {
		t.Fatalf("v2 cycle = %d %s", cycleV2.Code, cycleV2.Body.String())
	}

	var refused int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from issues where title = 'Refused relation write'`).Scan(&refused); err != nil || refused != 0 {
		t.Fatalf("refused writes stored %d issues, err %v", refused, err)
	}
}

func TestPredecessorShapedDependencySQLStaysConsistentWithStaleTuple(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	ctx := t.Context()
	keys := apitest.CreateListedIssues(t, handler, "MIXED", 4)
	subject, targets := keys[0], keys[1:]

	readCountAndBlocks := func(key string) (int, []string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", key, response.Code, response.Body.String())
		}
		read := apitest.DecodeBody[struct {
			Count  *int     `json:"referenced_by_count"`
			Blocks []string `json:"blocks"`
		}](t, response)
		if read.Count == nil {
			t.Fatalf("%s answers no backlink count", key)
		}
		return *read.Count, read.Blocks
	}
	baseCounts := make(map[string]int, len(targets))
	for _, target := range targets {
		baseCounts[target], _ = readCountAndBlocks(target)
	}

	const staleNeedsKind = "needs"
	now := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx,
			[]graphstore.Node{
				graphstore.IssueNode(subject, "MIXED", alice, now),
				graphstore.IssueNode(targets[0], "MIXED", alice, now),
			},
			[]graphstore.Tuple{{
				FromKind: graphstore.KindIssue, FromID: subject,
				Kind:   staleNeedsKind,
				ToKind: graphstore.KindIssue, ToID: targets[0],
				At: now, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
			}},
		)
	}); err != nil {
		t.Fatalf("seed stale tuple: %v", err)
	}
	if got := issueStaleNeedsTuples(t, database, subject); !slices.Equal(got, []string{"issue:" + targets[0]}) {
		t.Fatalf("seeded stale tuple = %v, want [issue:%s]", got, targets[0])
	}

	predecessorWrite := func(deps []string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `delete from issue_links where issue_key = $1 and kind = 'blocked_by'`, subject); err != nil {
				return err
			}
			if len(deps) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, `
				insert into issue_links (issue_key, kind, target_key)
				select $1, 'blocked_by', target_key from unnest($2::text[]) as target_key
			`, subject, deps)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	assertViews := func(phase string, want []string) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + subject, "/api/v2/issues/" + subject + "?exclude=artifacts"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s GET %s: %d %s", phase, path, response.Code, response.Body.String())
			}
			requireIssueWaits(t, phase+" "+path, apitest.DecodeBody[map[string]json.RawMessage](t, response), want)
		}
		requireIssueSummaryWaits(t, phase+" list",
			apitest.ListedIssue(t, handler, "/api/v1/issues?project=MIXED", subject), want)
		for _, target := range targets {
			expectedEdge := 0
			expectedBlocks := []string{}
			if slices.Contains(want, target) {
				expectedEdge = 1
				expectedBlocks = []string{subject}
			}
			refsResp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to=dispatch://"+target+"&kind=blocked_by", nil, "alice")
			if refsResp.Code != http.StatusOK {
				t.Fatalf("%s references %s: %d %s", phase, target, refsResp.Code, refsResp.Body.String())
			}
			edges := apitest.DecodeBody[struct {
				Edges []json.RawMessage `json:"edges"`
			}](t, refsResp).Edges
			if len(edges) != expectedEdge {
				t.Fatalf("%s %s blocked_by edges = %d, want %d", phase, target, len(edges), expectedEdge)
			}
			gotCount, gotBlocks := readCountAndBlocks(target)
			if gotCount != baseCounts[target]+expectedEdge {
				t.Fatalf("%s %s referenced_by_count = %d, want %d", phase, target, gotCount, baseCounts[target]+expectedEdge)
			}
			if !slices.Equal(gotBlocks, expectedBlocks) {
				t.Fatalf("%s %s blocks = %v, want %v", phase, target, gotBlocks, expectedBlocks)
			}
		}
		retitle := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"title": "After " + phase}, "alice")
		if retitle.Code != http.StatusOK {
			t.Fatalf("%s retitle: %d %s", phase, retitle.Code, retitle.Body.String())
		}
		requireIssueWaits(t, phase+" retitle answer", apitest.DecodeBody[map[string]json.RawMessage](t, retitle), want)
		requireIssueWaits(t, phase+" issue.updated event", apitest.NewestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", subject), want)
	}

	predecessorWrite([]string{targets[0], targets[1]})
	assertViews("predecessor-create", []string{targets[0], targets[1]})

	predecessorWrite([]string{targets[2]})
	if got := issueStaleNeedsTuples(t, database, subject); !slices.Equal(got, []string{"issue:" + targets[0]}) {
		t.Fatalf("stale tuple control failed after replace: got %v", got)
	}
	assertViews("predecessor-replace", []string{targets[2]})

	predecessorWrite(nil)
	if got := issueStaleNeedsTuples(t, database, subject); !slices.Equal(got, []string{"issue:" + targets[0]}) {
		t.Fatalf("stale tuple control failed after remove: got %v", got)
	}
	assertViews("predecessor-remove", []string{})

	currentPatch := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"needs": []string{targets[1]}}, "alice")
	if currentPatch.Code != http.StatusOK {
		t.Fatalf("dependency patch: %d %s", currentPatch.Code, currentPatch.Body.String())
	}
	assertViews("current-patch", []string{targets[1]})
}

func TestARecoveryPointAnEarlierBuildWroteAnswersNeedsBesideBlockedBy(t *testing.T) {
	t.Parallel()
	earlier := func(key string, blockedBy []string) map[string]any {
		return map[string]any{"key": key, "project": "OLD", "title": "Written by an earlier build", "status": "done", "blocked_by": blockedBy,
			"eligible": false, "unmet_blockers": blockedBy}
	}
	point, err := json.Marshal(map[string]any{
		"changed": []map[string]any{
			{"key": "OLD-2", "status": "done", "parent": "OLD-1", "previous_last_seq": 3, "issue": earlier("OLD-2", []string{"OLD-9"})},
			{"key": "OLD-1", "status": "done", "parent": nil, "previous_last_seq": 4, "issue": earlier("OLD-1", []string{"OLD-8", "OLD-9"})},
		},
		"events": []int64{}, "withdrawn": []string{}, "moved": []any{}, "finished": true,
		"issue": earlier("OLD-1", []string{"OLD-8", "OLD-9"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &api.ServerForTest{Server: &core.Server{}}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/OLD-1/status-change", nil)
	api.ReplayRecoveredForTest(s, api.ServerReplayStatusChangeFuncForTest(s))(response, request, *core.NewHeldRequestKeyForTest(core.HeldRequestKeyFieldsForTest{Recovery: point}), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("replay = %d %s, want 200", response.Code, response.Body.String())
	}
	var answer struct {
		Issue   map[string]json.RawMessage `json:"issue"`
		Changed []struct {
			Issue map[string]json.RawMessage `json:"issue"`
		} `json:"changed"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	requireIssueWaits(t, "the replayed answer's issue", answer.Issue, []string{"OLD-8", "OLD-9"})
	if len(answer.Changed) != 2 {
		t.Fatalf("the replay answers %d changed entries, want 2: %s", len(answer.Changed), response.Body.String())
	}
	requireIssueWaits(t, "the replayed OLD-2 entry", answer.Changed[0].Issue, []string{"OLD-9"})
	requireIssueWaits(t, "the replayed OLD-1 entry", answer.Changed[1].Issue, []string{"OLD-8", "OLD-9"})
	for _, issue := range []map[string]json.RawMessage{answer.Issue, answer.Changed[0].Issue, answer.Changed[1].Issue} {
		requireNoIssueEligibility(t, "the replayed v1 status change", issue)
	}
}

func TestIssueBlockedByDecodeKeepsTheStringListDecoderText(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	keys := apitest.CreateListedIssues(t, handler, "DUPDEC", 3)
	first, last := fmt.Sprintf(`[%q]`, keys[1]), fmt.Sprintf(`[%q]`, keys[2])
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/issues"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0]},
		{http.MethodPost, "/api/v2/issues"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0]},
	} {
		for _, sent := range []struct{ body, named string }{
			{`{"blocked_by":5,"title":7}`, "blocked_by takes a list, not a number"},
			{`{"title":7,"blocked_by":5}`, "title takes a string, not a number"},
		} {
			request := apitest.RawJSONRequest(route.method, route.path, sent.body)
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if got := apitest.DecodeBody[core.ErrorBodyForTest](t, response); response.Code != http.StatusBadRequest || got.Code != "INVALID_JSON" || !strings.Contains(got.Error, sent.named) {
				t.Errorf("%s %s of %s: answered %d %+v, want 400 INVALID_JSON for its first mistyped member, %q", route.method, route.path, sent.body, response.Code, got, sent.named)
			}
		}
		for _, row := range []struct {
			name, members string
			want          []string
			refusal       string
		}{
			{"malformed first, valid last", `"blocked_by":"bad","blocked_by":` + last, nil, "blocked_by takes a list, not a string"},
			{"case-folded malformed first", `"Blocked_By":"bad","blocked_by":` + last, nil, "Blocked_By takes a list, not a string"},
			{"malformed element first", `"blocked_by":[7],"blocked_by":` + last, nil, "blocked_by.0 takes a string, not a number"},
			{"malformed first, null last", `"blocked_by":"bad","blocked_by":null`, nil, "blocked_by takes a list, not a string"},
			{"malformed first, identical final pair", `"blocked_by":"bad","blocked_by":` + last + `,"needs":` + last, nil, "blocked_by takes a list, not a string"},
			{"valid repeated arrays", `"blocked_by":` + first + `,"blocked_by":` + last, []string{keys[2]}, ""},
			{"case-folded valid repeated arrays", `"Blocked_By":` + first + `,"blocked_by":` + last, []string{keys[2]}, ""},
			{"valid repeated identical arrays", `"blocked_by":` + last + `,"blocked_by":` + last, []string{keys[2]}, ""},
			{"valid repeated array then empty", `"blocked_by":` + first + `,"blocked_by":[]`, []string{}, ""},
			{"different needs after malformed duplicate", `"blocked_by":"bad","blocked_by":` + first + `,"needs":` + last, []string{keys[2]}, ""},
			{"different needs before malformed duplicate", `"needs":` + last + `,"blocked_by":"bad","Blocked_By":` + first, []string{keys[2]}, ""},
		} {
			t.Run(route.method+" "+route.path+"/"+row.name, func(t *testing.T) {
				body := `{"project":"DUPDEC","title":"Duplicate dependency members","force":true,` + row.members + `}`
				before := apitest.ReadTestIssue(t, handler, keys[0])
				count := apitest.CountRows(t, database, `select count(*) from issues where project_key = 'DUPDEC'`)
				request := apitest.RawJSONRequest(route.method, route.path, body)
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if row.refusal != "" {
					apitest.RequireRefusal(t, row.name, response, "INVALID_JSON", `"invalid JSON body: `+row.refusal+`"`)
					requireDependencyIssueUnchanged(t, handler, row.name, before)
					if after := apitest.CountRows(t, database, `select count(*) from issues where project_key = 'DUPDEC'`); after != count {
						t.Fatalf("refused write changed the issue count from %d to %d", count, after)
					}
					return
				}
				status := http.StatusOK
				if route.method == http.MethodPost {
					status = http.StatusCreated
				}
				if response.Code != status {
					t.Fatalf("write = %d %s, want %d", response.Code, response.Body.String(), status)
				}
				requireIssueWaits(t, row.name, apitest.DecodeBody[map[string]json.RawMessage](t, response), row.want)
			})
		}
	}
}

func TestRecoveryDependencyCopiesFollowStoredBlockedBy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		issue string
		want  []string
	}{
		{`{"blocked_by":null,"needs":["IGNORED-1"]}`, []string{}},
		{`{"blocked_by":[],"needs":["IGNORED-1"]}`, []string{}},
		{`{"blocked_by":["STORED-1"],"needs":["IGNORED-1"]}`, []string{"STORED-1"}},
	} {
		var point core.StatusChangeRecoveryForTest
		body := `{"issue":` + row.issue + `,"changed":[{"issue":` + row.issue + `}]}`
		if err := json.Unmarshal([]byte(body), &point); err != nil {
			t.Fatal(err)
		}
		if point.Issue == nil || len(point.Changed) != 1 || point.Changed[0].Issue == nil {
			t.Fatalf("recovery point lost its issues: %+v", point)
		}
		for _, issue := range []*model.Issue{point.Issue, point.Changed[0].Issue} {
			if issue.BlockedBy == nil || issue.Needs == nil || !slices.Equal(issue.BlockedBy, row.want) || !slices.Equal(issue.Needs, row.want) {
				t.Fatalf("recovery of %s: blocked_by %v, needs %v, want both %v", row.issue, issue.BlockedBy, issue.Needs, row.want)
			}
		}
	}
}

func TestPointerWritesDuplicateOfAndFiledFrom(t *testing.T) {
	t.Parallel()
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.CreateListedIssues(t, handler, "SRC", 3)
	outside := apitest.CreateListedIssues(t, handler, "OUT", 1)[0]
	comment := apitest.CreateReferenceAPIComment(t, handler, keys[1], "Question about sizing")
	other := apitest.CreateReferenceAPIComment(t, handler, outside, "A different project")
	ask := apitest.CreateReferenceAPIAsk(t, handler, keys[2], "Another source?")
	const messageBody = "A message that became an issue."
	message := apitest.CreateIssueMessage(t, handler, keys[2], map[string]any{"body": messageBody}, "alice")
	path := "/api/v1/issues/" + keys[0] + apitest.NodePath("dispatch://"+keys[0], "pointers")
	write := func(kind, action, to, from string, want int) {
		t.Helper()
		body := map[string]string{"kind": kind, "action": action, "to": to}
		if from != "" {
			body["from"] = from
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if response.Code != want || (want == http.StatusBadRequest && !strings.Contains(response.Body.String(), "INVALID_POINTER")) {
			t.Fatalf("%s %s to %s: %d %s; want %d", action, kind, to, response.Code, response.Body.String(), want)
		}
	}
	local := "dispatch://" + keys[1] + "/comment/" + comment.ID
	question := "dispatch://" + keys[2] + "/ask/" + ask.ID
	write("filed_from", "append", "dispatch://"+outside+"/comment/"+other.ID, "", http.StatusBadRequest)
	write("filed_from", "append", "dispatch://"+keys[1], "", http.StatusBadRequest)
	write("duplicate_of", "append", local, "", http.StatusBadRequest)
	write("duplicate_of", "append", "dispatch://"+keys[1], "", http.StatusOK)
	write("duplicate_of", "append", "dispatch://"+keys[2], "", http.StatusConflict)
	write("filed_from", "append", local, "", http.StatusOK)
	write("filed_from", "retarget", question, local, http.StatusOK)
	read := func(kind string) []graphstore.Tuple {
		t.Helper()
		rows, err := graphstore.CurrentOut(t.Context(), db.Pool, "issue", keys[0], []string{kind})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if rows := read("duplicate_of"); len(rows) != 1 || rows[0].ToKind != "issue" || rows[0].ToID != keys[1] {
		t.Fatalf("duplicate target: %+v", rows)
	}
	if rows := read("filed_from"); len(rows) != 1 || rows[0].ToKind != "ask" || rows[0].ToID != ask.ID {
		t.Fatalf("filing target: %+v", rows)
	}
	issuePath := "/api/v1/issues/" + keys[0]
	response := apitest.DispatchRequest(t, handler, http.MethodGet, issuePath, nil, "alice")
	apitest.WantStatus(t, "read after retargeting to an ask", response, http.StatusOK)
	fields := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	if string(fields["filed_from"]) != fmt.Sprintf("%q", question) || string(fields["filed_from_line"]) != `"Another source?"` {
		t.Fatalf("retargeted issue: filed_from=%s filed_from_line=%s", fields["filed_from"], fields["filed_from_line"])
	}
	messageRef := "dispatch://" + keys[2] + "/message/" + message.ID
	write("filed_from", "retarget", messageRef, question, http.StatusOK)
	response = apitest.DispatchRequest(t, handler, http.MethodGet, issuePath, nil, "alice")
	apitest.WantStatus(t, "read after retargeting to a message", response, http.StatusOK)
	fields = apitest.DecodeBody[map[string]json.RawMessage](t, response)
	if string(fields["filed_from"]) != fmt.Sprintf("%q", messageRef) || string(fields["filed_from_line"]) != fmt.Sprintf("%q", messageBody) {
		t.Fatalf("retargeted issue: filed_from=%s filed_from_line=%s", fields["filed_from"], fields["filed_from_line"])
	}
	write("filed_from", "retract", messageRef, "", http.StatusOK)
	if rows := read("filed_from"); len(rows) != 0 {
		t.Fatalf("still filed from %+v after retraction", rows)
	}
	response = apitest.DispatchRequest(t, handler, http.MethodGet, issuePath, nil, "alice")
	apitest.WantStatus(t, "read after retracting the filing relation", response, http.StatusOK)
	fields = apitest.DecodeBody[map[string]json.RawMessage](t, response)
	if fields["filed_from"] != nil || fields["filed_from_line"] != nil {
		t.Fatalf("issue after retraction: filed_from=%s filed_from_line=%s", fields["filed_from"], fields["filed_from_line"])
	}
}

func TestIssueReadCarriesItsRelations(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, _ := testserver.TracedIssueReadOptions(t, counter)
	handler, db, deps, served := testserver.NewRegisteredTestServer(t, options)
	keys := apitest.CreateListedIssues(t, handler, "REL", 2)
	testserver.CreateIssueDocument(t, handler, keys[0], "relation.md", "# Relation\n\nA document that takes the second batch.\n")
	duplicate := apitest.CreateListedIssues(t, handler, "RELTO", 1)[0]
	const title = "A duplicate **with its title written exactly**"
	apitest.WantStatus(t, "set the duplicate title", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+duplicate,
		map[string]any{"title": title}, "alice"), http.StatusOK)
	const commentText = "**The reason**\nfor the [sizing\nnotes](https://example.test/sizing)."
	const commentLine = "**The reason** for the [sizing notes](https://example.test/sizing)."
	comment := apitest.CreateReferenceAPIComment(t, handler, keys[1], commentText)
	const restricted = "relation-reader@example.test"
	testserver.SeedMember(t, db, deps, restricted, "restricted", "REL")
	issuePath := "/api/v1/issues/" + keys[0]
	read := func(login, path string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		apitest.WantStatus(t, "read "+path+" as "+login, response, http.StatusOK)
		return response
	}
	expectString := func(fields map[string]json.RawMessage, name, want string) {
		t.Helper()
		var got string
		raw := fields[name]
		if err := json.Unmarshal(raw, &got); err != nil || string(raw) == "null" || got != want {
			t.Errorf("%s = %s, want %q", name, raw, want)
		}
	}
	expectAbsent := func(fields map[string]json.RawMessage, names ...string) {
		t.Helper()
		for _, name := range names {
			if raw := fields[name]; raw != nil {
				t.Errorf("%s = %s, want no field", name, raw)
			}
		}
	}
	relationFields := []string{"duplicate_of", "duplicate_of_title", "filed_from", "filed_from_line", "filed_from_edited_at", "filed_from_deleted_at", "filed_from_deleted_by"}
	get := func() (map[string]json.RawMessage, int, int) {
		t.Helper()
		response := countedIssueRead(t, handler, keys[0])
		if response.Code != http.StatusOK {
			t.Fatalf("issue read: %d %s", response.Code, response.Body.String())
		}
		trips, batch := counter.TakeBatched()
		return apitest.DecodeBody[map[string]json.RawMessage](t, response), len(apitest.WithoutViewerResolve(t, trips)), len(batch)
	}
	before, trips, queries := get()
	expectAbsent(before, relationFields...)
	if trips != 2 || queries == 0 {
		t.Fatalf("unlinked issue: trips=%d, statements=%d, want two trips", trips, queries)
	}
	origin := "dispatch://" + keys[1] + "/comment/" + comment.ID
	pointer := func(kind, action, to, from string) {
		t.Helper()
		body := map[string]string{"action": action, "kind": kind, "to": to}
		if from != "" {
			body["from"] = from
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, issuePath+apitest.NodePath("issue/"+keys[0], "pointers"), body, "alice")
		apitest.WantStatus(t, action+" "+kind, response, http.StatusOK)
	}
	pointer("duplicate_of", "append", "dispatch://"+duplicate, "")
	pointer("filed_from", "append", origin, "")
	after, linkedTrips, linkedQueries := get()
	expectString(after, "duplicate_of", duplicate)
	expectString(after, "duplicate_of_title", title)
	expectString(after, "filed_from", origin)
	expectString(after, "filed_from_line", commentLine)
	if trips != linkedTrips || queries != linkedQueries {
		t.Fatalf("issue read trips and statements changed from %d/%d to %d/%d", trips, queries, linkedTrips, linkedQueries)
	}

	testserver.MakeProjectPrivate(t, db, deps, "RELTO")
	limited := apitest.DecodeBody[map[string]json.RawMessage](t, read(restricted, issuePath))
	expectAbsent(limited, "duplicate_of", "duplicate_of_title")
	expectString(limited, "filed_from", origin)
	expectString(limited, "filed_from_line", commentLine)
	owner := apitest.DecodeBody[map[string]json.RawMessage](t, read("alice", issuePath))
	expectString(owner, "duplicate_of_title", title)

	draft := testserver.SeedAuthorOnlyComment(t, db, keys[1], model.Actor{Kind: "user", ID: "alice"}, "Only the author reads these words")
	apitest.SeedExec(t, db, "put the author-only node in REL", `update graph_nodes set project_key = 'REL' where kind = 'comment' and id = $1`, draft)
	draftRef := "dispatch://" + keys[1] + "/comment/" + draft
	pointer("filed_from", "retarget", draftRef, origin)
	expectString(apitest.DecodeBody[map[string]json.RawMessage](t, read("alice", issuePath)), "filed_from_line", "Only the author reads these words")
	expectAbsent(apitest.DecodeBody[map[string]json.RawMessage](t, read(restricted, issuePath)),
		"filed_from", "filed_from_line", "filed_from_edited_at", "filed_from_deleted_at", "filed_from_deleted_by")
	pointer("filed_from", "retarget", origin, draftRef)

	statusBody := "Dispatch reopened " + duplicate + " because the child reopened."
	apitest.SeedExec(t, db, "set wording of a status comment naming a private issue",
		`update comments set body = $2, author = jsonb_build_object('kind', 'system', 'id', $3::text) where id = $1::uuid`,
		comment.ID, statusBody, contracts.DispatchStatusCommentActor)
	expectString(apitest.DecodeBody[map[string]json.RawMessage](t, read("alice", issuePath)), "filed_from_line", statusBody)
	expectString(apitest.DecodeBody[map[string]json.RawMessage](t, read(restricted, issuePath)),
		"filed_from_line", "Dispatch reopened an issue because the child reopened.")

	apitest.SeedExec(t, db, "append a paragraph longer than the preview bound after the link",
		`update comments set body = $2 || E'\n\n' || repeat('x', 4097) where id = $1::uuid`, comment.ID, commentText)
	long := apitest.DecodeBody[map[string]json.RawMessage](t, read(restricted, issuePath))
	expectString(long, "filed_from", origin)
	expectString(long, "filed_from_line", commentLine)

	t.Run("a long first block keeps its early link", func(t *testing.T) {
		destination := "dispatch://" + keys[1]
		tail := strings.Repeat(" café 🧪", 700) + " end of the first block"
		body := "Équipe [sizing notes](" + destination + ")." + tail
		apitest.SeedExec(t, db, "write the long first paragraph",
			`update comments set body = $2 where id = $1::uuid`, comment.ID, body)
		fields := apitest.DecodeBody[map[string]json.RawMessage](t, read(restricted, issuePath))
		expectString(fields, "filed_from", origin)
		var preview string
		if err := json.Unmarshal(fields["filed_from_line"], &preview); err != nil || len(preview) == 0 || len(preview) > 4096 {
			t.Fatalf("long first block returned %d bytes of Markdown, want 1 to 4096: %v", len(preview), err)
		}
		tree := pmdoc.ReadForDisplay(preview, pmdoc.DisplayBody)
		if len(tree.Children) != 1 || tree.Children[0].Type != "paragraph" {
			t.Fatalf("excerpt does not read as the first paragraph: %q", preview)
		}
		words := strings.TrimSuffix(pmdoc.TextContent(tree), "…")
		if len(words) < 100 || !strings.HasPrefix("Équipe sizing notes."+tail, words) || strings.Contains(words, "end of the first block") {
			t.Errorf("excerpt does not preserve the opening Unicode words and cut the tail: %q", words)
		}
		var links []string
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			for _, mark := range node.Marks {
				if link, ok := mark.Attrs.Core.(pmdoc.LinkAttrs); mark.Type == "link" && ok {
					links = append(links, link.Href.Value())
				}
			}
			return true
		})
		if !slices.Equal(links, []string{destination}) {
			t.Errorf("excerpt links = %q, want the full destination %q", links, destination)
		}
	})

	apitest.SeedExec(t, db, "set an edited source with an empty line",
		`update comments set body = '', edited_at = statement_timestamp() where id = $1::uuid`, comment.ID)
	blank := apitest.DecodeBody[map[string]json.RawMessage](t, read(restricted, issuePath))
	expectString(blank, "filed_from", origin)
	expectString(blank, "filed_from_line", "")
	if edited := blank["filed_from_edited_at"]; edited == nil || string(edited) == "null" {
		t.Errorf("edited source has no filed_from_edited_at: %v", blank)
	}

	apitest.SeedExec(t, db, "keep a visible deletion mark and seed words that must not leak",
		`update comments set body = 'Deleted source words', deleted_at = statement_timestamp(),
			deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = $1::uuid`, comment.ID)
	deleted := apitest.DecodeBody[map[string]json.RawMessage](t, read(restricted, issuePath))
	expectString(deleted, "filed_from", origin)
	expectAbsent(deleted, "filed_from_line", "filed_from_edited_at")
	if at := deleted["filed_from_deleted_at"]; at == nil || string(at) == "null" {
		t.Errorf("deleted source has no filed_from_deleted_at: %v", deleted)
	}
	var actor model.Actor
	if err := json.Unmarshal(deleted["filed_from_deleted_by"], &actor); err != nil || actor.Kind != "user" || actor.ID != "alice" {
		t.Errorf("filed_from_deleted_by = %s, want alice, err %v", deleted["filed_from_deleted_by"], err)
	}

	testserver.SettleServed(t, served)
	cut := testserver.WithAsOf(t, issuePath, apitest.DatabaseCut(t, db))
	historical := read("alice", cut)
	expectAbsent(apitest.DecodeBody[map[string]json.RawMessage](t, historical), relationFields...)
	omitted := apitest.AbsentPointers(historical.Header().Get(contracts.DispatchAsOfAbsentHeader))
	for _, name := range relationFields {
		if !slices.Contains(omitted, "/"+name) {
			t.Errorf("historical omissions %v did not name %s", omitted, name)
		}
	}

	apitest.SeedExec(t, db, "remove the filing target from the visible graph",
		`update graph_nodes set state = 'gone' where kind = 'comment' and id = $1`, comment.ID)
	gone := apitest.DecodeBody[map[string]json.RawMessage](t, read("alice", issuePath))
	expectAbsent(gone, "filed_from", "filed_from_line", "filed_from_edited_at", "filed_from_deleted_at", "filed_from_deleted_by")
}

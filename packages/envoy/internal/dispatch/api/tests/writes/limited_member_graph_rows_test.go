//go:build testhooks

package writes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var savesOfALimitedMember = []string{
	"PATCH /api/v1/issues/{key}", "POST /api/v1/issues/{key}/comments", "POST /api/v1/issues/{key}/messages", "POST /api/v1/issues/{key}/asks",
	"POST /api/v1/issues/{key}/constraints", "POST /api/v2/issues/{key}/lenses",
	"PATCH /api/v1/comments/{id}", "DELETE /api/v1/comments/{id}", "POST /api/v1/comments/{id}/resolve",
	"PATCH /api/v1/asks/{id}", "POST /api/v1/asks/{id}/answer",
}

// TestALimitedMembersSavesLeaveTheSameGraphUnderTheRowPolicies makes one save of each sort as a limited member, next to a private
// project that the member doesn't see, and compares the nodes and the tuples that the saves leave as requests under the row policies
// and as the tables' owner. Each save also names an issue of the private project, so the graph that it writes touches rows that are
// hidden from its writer. A save of a document and a comment on one write as the owner both times, since a request has no right to
// each of the document's tables. With the node of the member's own issue kept for the private project, the two don't end alike.
func TestALimitedMembersSavesLeaveTheSameGraphUnderTheRowPolicies(t *testing.T) {
	t.Parallel()
	asOwner, held := graphAfterSaves(t, `select`, false), graphAfterSaves(t, `select`, true)
	for _, save := range asOwner.saves {
		if !save.taken {
			t.Errorf("as the owner, the save %q answers %s", save.name, save.answer)
		}
	}
	for _, save := range held.saves {
		if !save.taken {
			t.Errorf("under the policies, the save %q answers %s", save.name, save.answer)
		}
	}
	requireSameGraphRows(t, held, asOwner)

	const narrow = `set local session_replication_role = replica;
		update graph_nodes set subject_project = 'HIDE' where kind = 'issue' and id = 'CORE-1'`
	narrowedOwner, narrowed := graphAfterSaves(t, narrow, false), graphAfterSaves(t, narrow, true)
	if !slices.ContainsFunc(narrowed.saves, func(save limitedSave) bool { return !save.taken }) && slices.Equal(narrowed.rows, narrowedOwner.rows) {
		t.Error("with the node of the issue kept for the private project every save under the policies leaves what it leaves as the owner, so the comparison shows no narrower node")
	}
}

type limitedSave struct {
	name, answer string
	taken        bool
}

type savedGraph struct {
	saves []limitedSave
	rows  []string
}

func requireSameGraphRows(t *testing.T, with, without savedGraph) {
	t.Helper()
	if len(without.rows) == 0 {
		t.Fatal("the saves left no row of the graph, so nothing is compared")
	}
	for _, row := range without.rows {
		if !slices.Contains(with.rows, row) {
			t.Errorf("the policies lose the row %s", row)
		}
	}
	for _, row := range with.rows {
		if !slices.Contains(without.rows, row) {
			t.Errorf("the policies add the row %s", row)
		}
	}
	t.Logf("%d saves left %d rows of the graph", len(without.saves), len(without.rows))
}

var (
	savedMoment = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[0-9.]*(Z|[+-]\d\d:\d\d)`)
	savedUUID   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

func graphAfterSaves(t *testing.T, prepare string, policies bool) savedGraph {
	t.Helper()
	const member = "limited@example.com"
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	saving := handler
	apitest.CreateTestProject(t, handler, "CORE", "HIDE")
	hidden := testserver.CreateProjectIssue(t, handler, "HIDE", "A hidden issue", "")
	open := testserver.CreateProjectIssue(t, handler, "CORE", "An issue of the member", "")
	child := testserver.CreateProjectIssue(t, handler, "CORE", "A child", "")
	var names []string
	named := map[string]bool{}
	var learn func(where string, value any)
	learn = func(where string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(value)) {
				learn(where+"."+key, value[key])
			}
		case []any:
			for index, item := range value {
				learn(where+"."+strconv.Itoa(index), item)
			}
		case string:
			address := strings.HasSuffix(where, ".block_id") || savedUUID.FindString(value) == value
			if address && len(value) >= 8 && !named[value] {
				named[value] = true
				names = append(names, value, "<"+where+">")
			}
		}
	}
	send := func(name, login, method, path string, body any) (answer string, taken bool, decoded map[string]any) {
		t.Helper()
		serving := handler
		if login == member {
			serving = saving
		}
		response := apitest.DispatchRequest(t, serving, method, path, body, login)
		_ = json.Unmarshal(response.Body.Bytes(), &decoded)
		learn(name, decoded)
		return strconv.Itoa(response.Code) + " " + response.Body.String(), response.Code < http.StatusMultipleChoices, decoded
	}
	byAlice := func(name, path string, body any) string {
		t.Helper()
		answer, taken, decoded := send(name, "alice", http.MethodPost, path, body)
		if !taken {
			t.Fatalf("alice's %s: %s", name, answer)
		}
		id, _ := decoded["id"].(string)
		return id
	}
	hiddenLink, openLink := "dispatch://"+hidden, "dispatch://"+open
	byAlice("hidden comment", "/api/v1/issues/"+hidden+"/comments", map[string]any{"body": "It waits for " + openLink + "."})
	byAlice("hidden question", "/api/v1/issues/"+hidden+"/asks", map[string]any{"question": "Does " + openLink + " hold it?"})
	root := byAlice("comment", "/api/v1/issues/"+open+"/comments", map[string]any{"body": "Where does this stand?"})
	question := byAlice("question", "/api/v1/issues/"+open+"/asks", map[string]any{"question": "Which way?", "options": []map[string]any{{"label": "Left"}, {"label": "Right"}}})
	testserver.SeedMember(t, database, deps, member, "restricted", "CORE")
	testserver.MakeProjectPrivate(t, database, deps, "HIDE")
	storetest.AsFilled(t, database)
	apitest.SeedExec(t, database, "the nodes of this run", prepare)
	roles := &storetest.RequestRoles{}
	if policies {
		saving = testserver.RoutesUnderPolicies(t, database, served, handler, roles, savesOfALimitedMember...)
	}

	var graph savedGraph
	save := func(name, method, path string, body any) map[string]any {
		t.Helper()
		answer, taken, decoded := send(name, member, method, path, body)
		graph.saves = append(graph.saves, limitedSave{name: name, answer: answer, taken: taken})
		if decoded == nil {
			decoded = map[string]any{}
		}
		return decoded
	}
	text := func(decoded map[string]any, path ...string) string {
		for _, key := range path[:len(path)-1] {
			decoded, _ = decoded[key].(map[string]any)
		}
		value, _ := decoded[path[len(path)-1]].(string)
		return value
	}
	words := " It names " + openLink + " and " + hiddenLink + "."

	save("give an issue a parent", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": open})
	save("move an issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": nil})
	save("change an issue", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "A renamed child", "status": "in_progress", "labels": []string{"graph"}, "blocked_by": []string{open}})
	comment := text(save("comment", http.MethodPost, "/api/v1/issues/"+open+"/comments", map[string]any{"body": "A remark." + words}), "id")
	save("reply", http.MethodPost, "/api/v1/issues/"+open+"/comments", map[string]any{"body": "An answer." + words, "reply_to": root})
	save("edit a comment", http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "A changed remark." + words})
	save("resolve a comment", http.MethodPost, "/api/v1/comments/"+comment+"/resolve", map[string]any{})
	gone := text(save("comment to delete", http.MethodPost, "/api/v1/issues/"+open+"/comments", map[string]any{"body": "A slip." + words}), "id")
	save("delete a comment", http.MethodDelete, "/api/v1/comments/"+gone, nil)
	save("comment for a person and a role", http.MethodPost, "/api/v1/issues/"+open+"/comments", map[string]any{
		"body": "For [Alice](dispatch://person/alice) and [the worker](dispatch://role/legion-core-worker).",
	})
	save("message", http.MethodPost, "/api/v1/issues/"+open+"/messages", map[string]any{"body": "A message." + words})
	ask := text(save("ask", http.MethodPost, "/api/v1/issues/"+open+"/asks", map[string]any{"question": "Is it enough?" + words}), "id")
	save("edit a question", http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{"question": "Is it enough now?" + words})
	save("answer a question", http.MethodPost, "/api/v1/asks/"+question+"/answer", map[string]any{"selected": []string{"Left"}})
	save("comment under a question", http.MethodPost, "/api/v1/issues/"+open+"/comments", map[string]any{"body": "Because." + words, "ask_id": ask})
	notes := save("document", http.MethodPost, "/api/v1/issues/"+open+"/artifacts", map[string]any{"name": "notes.md", "content": "# Notes\n\nA first line." + words + "\n"})
	document := text(notes, "artifact", "id")
	save("edit a document", http.MethodPost, "/api/v2/artifacts/"+document+"/edits", map[string]any{"ops": []map[string]any{{"op": "replace", "find": "A first line.", "with": "A better line."}}})
	requests := saving
	saving = handler
	save("comment on a document", http.MethodPost, "/api/v1/issues/"+open+"/comments", map[string]any{
		"body": "On the notes." + words, "anchor": map[string]any{"artifact": text(notes, "artifact", "slug"), "quote": "A better line."},
	})
	saving = requests
	save("review a document", http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", map[string]any{"state": "approved"})
	save("lens", http.MethodPost, "/api/v2/issues/"+open+"/lenses", map[string]any{"on": openLink, "kind": graphstore.LensKindPreMortem, "findings": []string{"It can fail." + words}})
	save("constraint", http.MethodPost, "/api/v1/issues/"+open+"/constraints", map[string]any{"standard": "It answers within a second.", "reference": "The notes." + words})
	empty := text(save("empty document", http.MethodPost, "/api/v1/issues/"+open+"/artifacts", map[string]any{"name": "empty.md"}), "artifact", "id")
	save("delete a document", http.MethodDelete, "/api/v2/artifacts/"+empty, nil)

	names = append(names, member, "<the member>")
	clean := strings.NewReplacer(names...)
	for _, query := range []string{
		`select (to_jsonb(n) - array['made_at', 'source_event'])::text from graph_nodes n where n.supertag not in ('supertag', 'attribute')`,
		`select (to_jsonb(g) - array['seq', 'at', 'source_event', 'legacy_source_seq'])::text from graph_tuples g where g.from_kind not in ('supertag', 'attribute')`,
	} {
		rows, err := database.Pool.Query(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			graph.rows = append(graph.rows, savedUUID.ReplaceAllString(savedMoment.ReplaceAllString(clean.Replace(row), "<then>"), "<unnamed>"))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(graph.rows)
	if policies {
		roles.Require(t, "the saves of the limited member", store.RequestRole)
	}
	return graph
}

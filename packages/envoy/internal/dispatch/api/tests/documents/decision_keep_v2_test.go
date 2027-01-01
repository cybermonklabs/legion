//go:build testhooks

package documents_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func keepersOf(t *testing.T, tour *testserver.RouteTour, block string, documents ...string) map[string]string {
	t.Helper()
	keepers := map[string]string{}
	for _, document := range documents {
		rows, err := tour.Database.Pool.Query(t.Context(),
			`select kept_by from decision_keeps where artifact_id = $1::uuid and block_id = $2`, document, block)
		if err != nil {
			t.Fatalf("read the keep of %s in %s: %v", block, document, err)
		}
		for rows.Next() {
			var keeper string
			if err := rows.Scan(&keeper); err != nil {
				t.Fatalf("scan the keep of %s in %s: %v", block, document, err)
			}
			keepers[document] = keeper
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the keep of %s in %s: %v", block, document, err)
		}
	}
	return keepers
}

func TestTheKeepOfADocumentsDecisionNamesItsDocument(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	const block = "shared"
	const decision = ":::decision{#shared}\nUse the same transport.\n:::\n"
	first := tour.IssueDocument(t, issue.Key, "first.md", decision).ID
	second := tour.IssueDocument(t, issue.Key, "second.md", decision).ID
	var sum string
	held := 0
	for _, read := range testserver.ReadIssueDecisions(t, tour.Handler, issue.Key).Decisions {
		if read.BlockID == block {
			sum = read.TextSHA256
			held++
		}
	}
	if held != 2 || sum == "" {
		t.Fatalf("the issue holds %d decisions at block %s with the sum %q, want one in each of two documents", held, block, sum)
	}
	requireKeepers := func(step string, want map[string]string) {
		t.Helper()
		if got := keepersOf(t, tour, block, first, second); !maps.Equal(got, want) {
			t.Fatalf("%s: the documents' keepers are %v, want %v", step, got, want)
		}
	}
	keep := func(path, login string) model.DecisionKeep {
		t.Helper()
		response := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, path, map[string]string{"state": "kept", "text_sha256": sum}, login)
		if response.Code != http.StatusOK {
			t.Fatalf("PUT %s by %s: %d %s, want 200", path, login, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.DecisionKeep](t, response)
	}
	inSecond := "/api/v2/artifacts/" + second + "/decisions/" + block + "/state"

	kept := keep(inSecond, "alice")
	if kept.ArtifactID != second || kept.BlockID != block || kept.KeptBy != "alice" {
		t.Fatalf("the keep answers %+v, want alice's keep of %s in %s", kept, block, second)
	}
	requireKeepers("alice keeps the second document's decision", map[string]string{second: "alice"})

	events := tour.EventCount(t, issue.Key, "decision.kept")
	if again := keep(inSecond, "alice"); again != kept {
		t.Fatalf("the same keep again answers %+v, want the standing keep %+v", again, kept)
	}
	if after := tour.EventCount(t, issue.Key, "decision.kept"); after != events {
		t.Fatalf("the same keep again appended %d decision.kept events, want none", after-events)
	}

	if moved := keep(inSecond, "bob"); moved.ArtifactID != second || moved.KeptBy != "bob" {
		t.Fatalf("bob's keep answers %+v, want the keep of the second document moved to bob", moved)
	}
	requireKeepers("bob keeps it too", map[string]string{second: "bob"})

	if oldest := keep("/api/v2/issues/"+issue.Key+"/decisions/"+block+"/state", "alice"); oldest.ArtifactID != first {
		t.Fatalf("the keep that names the issue answers %+v, want the oldest document %s", oldest, first)
	}
	requireKeepers("alice keeps the issue's decision", map[string]string{first: "alice", second: "bob"})
}

func TestTheKeepOfADocumentsDecisionRefusesAsTheOldKeepDoes(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	const decision = ":::decision{#d1}\nUse this transport.\n:::\n"
	inIssue := tour.IssueDocument(t, issue.Key, "choice.md", decision).ID
	inProject := testserver.CreateProjectDocument(t, tour.Handler, tour.ProjectOf(t, issue), "project-choice.md", decision).ID
	ofSession := tour.AgentFile(t, "session-keep-"+uuid.NewString()[:8]).ID
	for _, row := range []struct {
		name, document, block, sum string
		status                     int
		code                       apicode.Code
	}{
		{"no such document", uuid.NewString(), "d1", "digest", http.StatusNotFound, apicode.ArtifactNotFound},
		{"a document of a project", inProject, "d1", "digest", http.StatusNotFound, apicode.BlockNotFound},
		{"a file of a session", ofSession, "d1", "digest", http.StatusNotFound, apicode.BlockNotFound},
		{"no such decision", inIssue, "absent", "digest", http.StatusNotFound, apicode.BlockNotFound},
		{"a decision that changed", inIssue, "d1", "stale", http.StatusConflict, apicode.DecisionChanged},
		{"no digest", inIssue, "d1", "", http.StatusBadRequest, apicode.InvalidKeep},
	} {
		t.Run(row.name, func(t *testing.T) {
			old := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+row.document+"/blocks/"+row.block+"/keep",
				map[string]string{"text_sha256": row.sum}, "alice")
			current := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/artifacts/"+row.document+"/decisions/"+row.block+"/state",
				map[string]string{"state": "kept", "text_sha256": row.sum}, "alice")
			if code, _ := testserver.RefusalOf(t, old); old.Code != row.status || code != row.code.V1Name() {
				t.Errorf("the old keep: %d %s, want %d %s", old.Code, old.Body.String(), row.status, row.code.V1Name())
			}
			if code, _ := testserver.RefusalOf(t, current); current.Code != row.status || code != row.code.Name() {
				t.Errorf("the new keep: %d %s, want %d %s", current.Code, current.Body.String(), row.status, row.code.Name())
			}
		})
	}
	unknown := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v2/artifacts/"+inIssue+"/decisions/d1/state",
		map[string]string{"state": "replaced", "text_sha256": "digest"}, "alice")
	if code, _ := testserver.RefusalOf(t, unknown); unknown.Code != http.StatusBadRequest || code != apicode.StateInvalid.Name() {
		t.Errorf("a state other than kept: %d %s, want 400 %s", unknown.Code, unknown.Body.String(), apicode.StateInvalid.Name())
	}
	if count := tour.EventCount(t, issue.Key, "decision.kept"); count != 0 {
		t.Fatalf("the refused keeps appended %d decision.kept events, want none", count)
	}
}

func TestTwoEqualKeepsAtOnceAppendOneEvent(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	service := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "TWICE")
	issue := apitest.CreateSpecIssue(t, handler, "TWICE", "# Spec\n\nThe store holds the corpus.\n")
	sums := map[string]string{}
	blocks := testserver.UploadIssueDocument(t, handler, issue.Key, "choices.md",
		":::decision{#d1}\nUse one transport.\n:::\n\n:::decision{#d2}\nUse two transports.\n:::\n\n:::decision{#d3}\nUse three transports.\n:::\n").ID
	for _, read := range testserver.ReadIssueDecisions(t, handler, issue.Key).Decisions {
		sums[read.BlockID] = read.TextSHA256
	}
	titles := []string{"## The census runs first", "## The census runs twice", "## The census runs last"}
	headings := apitest.SeedDecisionsDocument(t, database, service, issue.Key,
		"# Decisions\n\n"+titles[0]+"\n\nIt reads the corpus.\n\n"+titles[1]+"\n\nIt reads the views.\n\n"+titles[2]+"\n\nIt reads the log.\n")
	ids := testserver.BlockIDsByText(t, handler, headings)
	for _, title := range titles {
		section, found, err := service.DecisionHeading(t.Context(), database.Pool, headings, ids[title])
		if err != nil || !found {
			t.Fatalf("the heading %q (%s) reads no section (%t, %v)", title, ids[title], found, err)
		}
		sums[ids[title]] = section.TextSHA256
	}
	keptEvents := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'decision.kept'`, issue.Key).Scan(&count); err != nil {
			t.Fatalf("count the decision.kept events of %s: %v", issue.Key, err)
		}
		return count
	}
	inDocument := func(document, block string) (string, string) {
		return http.MethodPut, "/api/v2/artifacts/" + document + "/decisions/" + block + "/state"
	}
	inIssue := func(_, block string) (string, string) {
		return http.MethodPut, "/api/v2/issues/" + issue.Key + "/decisions/" + block + "/state"
	}
	old := func(document, block string) (string, string) {
		return http.MethodPost, "/api/v1/artifacts/" + document + "/blocks/" + block + "/keep"
	}
	for _, row := range []struct {
		name, document, block string
		route                 func(document, block string) (method, path string)
		events                int
	}{
		{"a block, by its document", blocks, "d1", inDocument, 1},
		{"a block, by its issue", blocks, "d2", inIssue, 1},
		{"a block, by the old keep", blocks, "d3", old, 2},
		{"a heading, by its document", headings, ids[titles[0]], inDocument, 1},
		{"a heading, by its issue", headings, ids[titles[1]], inIssue, 1},
		{"a heading, by the old keep", headings, ids[titles[2]], old, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			method, path := row.route(row.document, row.block)
			body := map[string]string{"text_sha256": sums[row.block]}
			if method == http.MethodPut {
				body["state"] = "kept"
			}
			before := keptEvents()
			hold := apitest.HoldKeyOwner(t, database, issue.Key)
			defer hold.Release()
			answers := make(chan *httptest.ResponseRecorder, 2)
			for range 2 {
				go func() { answers <- apitest.DispatchRequest(t, handler, method, path, body, "alice") }()
			}
			apitest.AwaitLockWaiters(t, database, 2)
			hold.Release()
			var kept []model.DecisionKeep
			for range 2 {
				answer := apitest.AwaitAnswer(t, answers, method+" "+path)
				if answer.Code != http.StatusOK {
					t.Fatalf("%s %s: %d %s, want 200", method, path, answer.Code, answer.Body.String())
				}
				kept = append(kept, apitest.DecodeBody[model.DecisionKeep](t, answer))
			}
			if row.events == 1 && kept[0] != kept[1] {
				t.Errorf("two equal keeps at once answer %+v and %+v, want one keep", kept[0], kept[1])
			}
			if appended := keptEvents() - before; appended != row.events {
				t.Errorf("two equal keeps at once appended %d decision.kept events, want %d", appended, row.events)
			}
		})
	}
}

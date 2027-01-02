//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheConversationsOfAnIssuesRunsKeepTheirIndexesInTheRoleOfRequests: one run's session has a direct post, one is
// mentioned by a comment and one has neither. The steps and the runs name the first two, as the tables' owner and as
// store.RequestRole alike. The statement that finds them searches comment_mentions by the mention's target under the
// policies too. The control computes that target inside the condition: it answers the same and loses the search.
// How the functions of the policies read their own tables needs rows that this test doesn't give; the catalogue of
// storetest/request_calls.go proves that.
func TestTheConversationsOfAnIssuesRunsKeepTheirIndexesInTheRoleOfRequests(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "alice", "full", "")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Runs whose conversations are found by index")
	const direct, mentioned, silent = "ses-direct", "ses-mentioned", "ses-silent"
	sessions := []string{direct, mentioned, silent}
	for i, session := range sessions {
		apitest.PutStepOK(t, handler, issue, uuid.NewString(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")),
			map[string]any{"session": session, "started_at": apitest.StepStart.Add(time.Duration(i) * time.Minute)}))
	}
	testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/"+direct+"/comments",
		map[string]any{"body": "Take the run.", "delivery": "btw"}, "alice"))
	testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Take the other run.", "mentions": []map[string]any{{"target": "session:" + mentioned}}, "delivery": "btw",
	}, "alice"))

	const stepsRoute, runsRoute = "GET /api/v1/issues/{key}/steps", "GET /api/v2/issues/{key}/runs"
	requests := testserver.RoutesOnRequests(t, database, served, stepsRoute, runsRoute)
	routes, sent := storetest.WithOwnRequestStatements(t.Context())
	named := func(on http.Handler, path string) []string {
		t.Helper()
		response := httptest.NewRecorder()
		on.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice").WithContext(routes))
		answer := apitest.DecodeBody[struct {
			Sessions []string `json:"conversation_sessions"`
		}](t, apitest.WantStatus(t, "read "+path, response, http.StatusOK))
		return answer.Sessions
	}
	want := []string{direct, mentioned}
	for _, path := range []string{"/api/v1/issues/" + issue + "/steps", "/api/v2/issues/" + issue + "/runs?include=conversation_sessions"} {
		for pool, on := range map[string]http.Handler{"the owner's pool": handler, "the request pool": requests} {
			if got := named(on, path); !slices.Equal(got, want) {
				t.Errorf("GET %s on %s names the conversations %v, want %v", path, pool, got, want)
			}
		}
	}

	texts := slices.DeleteFunc(sent.Texts(), func(text string) bool {
		return !strings.Contains(text, "comment_mentions") || !strings.Contains(text, "comment_deliveries")
	})
	if len(texts) != 1 {
		t.Fatalf("the steps and the runs sent %d statements that read the mentions and the deliveries as %s, want the one of the conversations: %v", len(texts), store.RequestRole, texts)
	}
	const fenced, leaky = "m.target = session.target", "m.target = 'session:' || session.id"
	control := strings.Replace(texts[0], fenced, leaky, 1)
	if control == texts[0] {
		t.Fatalf("the statement of the conversations does not hold %q, so there is no control: %s", fenced, texts[0])
	}
	judged, statements := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Sees: []string{"LEG"}, Person: "alice", Open: true}))
	pool := storetest.Request(t, database).Pool
	for name, statement := range map[string]string{"as the routes send it": texts[0], "with the target inside the condition": control} {
		rows, err := pool.Query(judged, statement, sessions, access.VisibilityArgument(apitest.EveryProjectViewer))
		if err != nil {
			t.Fatal(err)
		}
		var rooted []string
		var session string
		var hasRoot bool
		if _, err := pgx.ForEachRow(rows, []any{&session, &hasRoot}, func() error {
			if hasRoot {
				rooted = append(rooted, session)
			}
			return nil
		}); err != nil {
			t.Fatalf("read the conversations %s: %v", name, err)
		}
		slices.Sort(rooted)
		if !slices.Equal(rooted, want) {
			t.Errorf("the statement %s finds %v, want %v", name, rooted, want)
		}
	}
	server, loses := storetest.ServerLosesLeakyIndexConditions(t, database.Pool)
	if !loses {
		t.Logf("the index check is not applicable here: PostgreSQL %s keeps the index condition that the control loses on PostgreSQL 18.7 and later", server)
		return
	}
	lost := map[string][]storetest.IndexFault{}
	for _, fault := range statements.LostIndexes(t) {
		if fault.Function == "" || fault.Refused == nil {
			lost[fault.SQL] = append(lost[fault.SQL], fault)
		}
	}
	if faults := lost[texts[0]]; len(faults) != 0 {
		t.Errorf("the statement of the conversations loses an index as %s (PostgreSQL %s): %v", store.RequestRole, server, faults)
	}
	if !slices.ContainsFunc(lost[control], func(fault storetest.IndexFault) bool {
		return fault.Table == "comment_mentions" && fault.Refused == nil && !fault.Check && !fault.Closed && (fault.Whole || slices.Contains(fault.Without, "target"))
	}) {
		t.Errorf("control: with the target inside the condition the check finds %v, want the lost search of comment_mentions by target (PostgreSQL %s)", lost[control], server)
	}
}

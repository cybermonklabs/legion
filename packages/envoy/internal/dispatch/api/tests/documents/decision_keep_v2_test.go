//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoEqualKeepsAtOnceAppendOneEvent(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: 20 * time.Millisecond})
	apitest.CreateReferenceAPIProject(t, handler, "TWICE")
	issue := apitest.CreateSpecIssue(t, handler, "TWICE", "# Spec\n\nThe store holds the corpus.\n")
	sums := map[string]string{}
	blocks := testserver.UploadIssueDocument(t, handler, issue.Key, "choices.md",
		":::decision{#d1}\nUse one transport.\n:::\n\n:::decision{#d2}\nUse two transports.\n:::\n").ID
	for _, read := range testserver.ReadIssueDecisions(t, handler, issue.Key).Decisions {
		sums[read.BlockID] = read.TextSHA256
	}
	keptEvents := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'decision.kept'`, issue.Key).Scan(&count); err != nil {
			t.Fatalf("count the decision.kept events of %s: %v", issue.Key, err)
		}
		return count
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
		{"a block, by its issue", blocks, "d1", inIssue, 1},
		{"a block, by the old keep", blocks, "d2", old, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			method, path := row.route(row.document, row.block)
			body := map[string]string{"text_sha256": sums[row.block]}
			if method == http.MethodPut {
				body["state"] = "kept"
			}
			before := keptEvents()
			apitest.AwaitNoSettlementOwed(t, database)
			hold := apitest.HoldKeyOwner(t, database, issue.Key)
			defer hold.Release()
			answers := make(chan *httptest.ResponseRecorder, 2)
			for range 2 {
				go func() { answers <- apitest.DispatchRequest(t, handler, method, path, body, "alice") }()
			}
			type places struct{ AtLock, InMemory int }
			testwait.Until(t, "one keep to wait for the issue's owner lock in Postgres, and the other behind it in memory", func() (places, bool) {
				waiting := places{apitest.LockWaiters(t, database), database.Pool.WritersInMemoryForTest()}
				return waiting, waiting == places{1, 1}
			})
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

func TestAKeepSentAgainUnderItsKeyIsWrittenOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "ONCE")
	issue := apitest.CreateSpecIssue(t, handler, "ONCE", "# Spec\n\nThe store holds the corpus.\n")
	testserver.UploadIssueDocument(t, handler, issue.Key, "choices.md", ":::decision{#d1}\nUse one transport.\n:::\n")
	body := map[string]string{"state": "kept", "text_sha256": testserver.ReadIssueDecisions(t, handler, issue.Key).Decisions[0].TextSHA256}
	const key = "a-decision-kept-once"
	keep := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue.Key+"/decisions/d1/state", body, "alice", key)
	}
	first := keep()
	if first.Code != http.StatusOK || !apitest.CommittedAt(t, database, key) {
		t.Fatalf("the keep: %d %s, want 200 and its key marked committed", first.Code, first.Body.String())
	}
	events := apitest.IssueEventTypes(t, handler, issue.Key)
	apitest.RequireAnswerAgain(t, "the keep sent again", first, keep())
	apitest.LoseAnswer(t, database, key)
	lost := keep()
	if code, _ := testserver.RefusalOf(t, lost); lost.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
		t.Errorf("the keep sent again after its answer was lost: %d %s, want 409 %s", lost.Code, lost.Body.String(), contracts.IdempotencyKeyCommitted)
	}
	if after := apitest.IssueEventTypes(t, handler, issue.Key); !slices.Equal(after, events) {
		t.Errorf("the repeats moved the issue's events from %v to %v", events, after)
	}
}

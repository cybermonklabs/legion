//go:build testhooks

package requests_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The question that the close settles gets an event, so the sequence that the body names is no longer the last one.
func TestARefusedStatusWriteStoresAnUnsettledQuestionOnce(t *testing.T) {
	t.Parallel()
	tables := []string{"asks", "ask_followers", "artifact_versions", "doc_updates", "event_write_ids"}
	for _, write := range []struct {
		session bool
		settled map[string]int
	}{
		{false, map[string]int{"asks": 1, "artifact_versions": 1}},
		{true, map[string]int{"asks": 1, "ask_followers": 1}},
	} {
		author := "a person"
		if write.session {
			author = "a session"
		}
		t.Run("over the question of "+author, func(t *testing.T) {
			t.Parallel()
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				TestHooks: true, DocumentTestHooks: true, DocumentClock: clocktest.New(time.Now()), BrowserPeers: true,
			})
			service, ok := testserver.DocumentServiceOf(deps.Docs)
			if !ok {
				t.Fatalf("a browser's text needs a document service, got %T", deps.Docs)
			}
			tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served}
			issue := tour.Issue(t)
			if write.session {
				apitest.OutsideSession(apitest.TourSession).Must(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.Document+"/edits",
					map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": apitest.TourQuestionBlock}}}, http.StatusOK)
			} else {
				asked, err := pmdoc.Parse(apitest.TourQuestionBlock)
				if err != nil {
					t.Fatal(err)
				}
				peer, stored := apitest.ConnectBrowserPeer(t, service, issue.Document), apitest.StoredUpdateCount(t, database, issue.Document)
				testcleanup.Add(t, peer.Close)
				peer.Edit(t, func(tree *pmdoc.Node) error {
					tree.Children = append(tree.Children, asked.Children...)
					return nil
				})
				peer.Barrier(t)
				apitest.AwaitStoredUpdates(t, database, issue.Document, stored+1)
			}
			apitest.AwaitOwedSettlement(t, database, issue.Document)

			closing := func() map[string]any {
				return map[string]any{"status": "done", "expected_sequence": apitest.IssueLastSeq(t, database, issue.Key), "write_id": uuid.NewString()}
			}
			send := func(what, key string, body map[string]any, status int, want map[string]int) {
				t.Helper()
				before := storedRows(t, database, tables...)
				if answer := apitest.KeyedSend(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/status-writes", body)(key); answer.Code != status {
					t.Fatalf("%s: %d %s, want %d", what, answer.Code, answer.Body.String(), status)
				}
				if apitest.CountRows(t, database, `select count(*) from doc_settlements_pending where artifact_id = $1`, issue.Document) != 0 {
					service.SettleNow(issue.Document)
				}
				testserver.AwaitSettledDocuments(t, database)
				requireStored(t, what, before, storedRows(t, database, tables...), want)
			}
			refused, key := closing(), uuid.NewString()
			send("the close over an unsettled question", key, refused, http.StatusConflict, write.settled)
			send("its repeat", key, refused, http.StatusConflict, nil)
			send("a new close with the new sequence", uuid.NewString(), closing(), http.StatusOK, map[string]int{"event_write_ids": 1})
			closed, err := api.ServerLoadIssueForTest(served, t.Context(), database.Pool, issue.Key)
			if err != nil || closed.Status != "done" {
				t.Fatalf("the issue after the new close: %q, %v, want done", closed.Status, err)
			}
			if _, version := testserver.DocumentTexts(t, handler, issue.Document); !strings.Contains(version, "Which way does the block go?") || strings.Contains(version, "state=") {
				t.Fatalf("the newest version after the new close reads:\n%s\nwant the question, with no state", version)
			}
			if withdrawn := apitest.CountRows(t, database, `select count(*) from asks where state = 'resolved' and resolution->>'kind' = 'withdrawn'`); withdrawn != 1 {
				t.Fatalf("the new close withdrew %d asks, want the question's", withdrawn)
			}
		})
	}
}

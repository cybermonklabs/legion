//go:build !race && testhooks

package plain_test

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//nolint:paralleltest // each document holds about a million CRDT items.
func TestAnIssueClosesBesideADocumentAtTheItemLimit(t *testing.T) {
	routes := []struct {
		method string
		path   func(key string) string
		body   func(status string) map[string]string
	}{
		{http.MethodPut, apitest.IssueStatePath, func(status string) map[string]string { return map[string]string{"state": status} }},
		{http.MethodPatch, func(key string) string { return "/api/v1/issues/" + key }, func(status string) map[string]string { return map[string]string{"status": status} }},
	}
	for _, test := range []struct {
		name, typed string
		settled     bool
	}{
		{name: "new blocks and a new question", typed: "Typed first.\n\n" + itemLimitQuestion},
		{name: "an open question", typed: itemLimitQuestion, settled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			pauses := &closePauseClock{Clock: clock.Real()}
			handler, database, documents := testserver.ClosedSettlementHandlerSettlingAfter(t, time.Hour, func(input *api.DepsInput) { input.Clock = pauses })
			issue := apitest.CreateInteractionIssue(t, handler, "FULL", "Close beside a full document", "Context\n")
			notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "Notes\n").ID
			settle := func() {
				t.Helper()
				if err := documents.SettleIssueDocuments(t.Context(), issue.Key); err != nil {
					t.Fatal(err)
				}
				if err := documents.Evict(t.Context(), notes); err != nil {
					t.Fatal(err)
				}
			}
			settle()
			typeWithoutBlockIDs(t, database, notes, test.typed)
			if test.settled {
				settle()
			}
			full := fillToItemLimit(t, database, notes)
			question := func() string {
				t.Helper()
				return apitest.FindBlockAsk(t, handler, issue.Key, notes, "full-question")
			}
			reads := func(when, text, state string) {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes+"/text", nil, "alice")
				apitest.RequireTaken(t, "read the document "+when, response, http.StatusOK)
				read := apitest.DecodeBody[struct {
					Markdown string `json:"markdown"`
					Asks     []struct {
						BlockID string `json:"block_id"`
						State   string `json:"state"`
					} `json:"asks"`
				}](t, response)
				if read.Markdown != text {
					t.Errorf("the document reads %q %s, want %q", read.Markdown, when, text)
				}
				if state != "" && (len(read.Asks) != 1 || read.Asks[0].BlockID != "full-question" || read.Asks[0].State != state) {
					t.Errorf("the document's asks are %+v %s, want its question %s", read.Asks, when, state)
				}
			}
			asked := question()
			if (asked != "") != test.settled {
				t.Fatalf("before the close the question has the ask %q, want one: %t", asked, test.settled)
			}
			closed, reopened := "", ""
			if test.settled {
				closed, reopened = "resolved", "open"
			}

			for _, route := range routes {
				move := func(status string) {
					t.Helper()
					apitest.RequireTaken(t, route.method+" moves the issue to "+status, apitest.DispatchRequest(t, pauses.during(handler), route.method, route.path(issue.Key), route.body(status), "alice"), http.StatusOK)
				}
				move("done")
				if paused := pauses.count.Swap(0); paused != 0 {
					t.Errorf("the close with %s paused %d times to try the full document again, want no pause: no room comes from waiting", route.method, paused)
				}
				if err := documents.Evict(t.Context(), notes); err != nil {
					t.Fatal(err)
				}
				if count := storedItems(t, database, notes); count != full {
					t.Errorf("the close with %s left the document %d items, want the %d it held", route.method, count, full)
				}
				if owes := apitest.DocumentOwesSettlement(t, database, notes); owes == test.settled {
					t.Errorf("after the close with %s the document owes a settlement: %t, want %t", route.method, owes, !test.settled)
				}
				if test.settled {
					testserver.RequireWithdrawn(t, handler, issue.Key, asked, model.Actor{Kind: "user", ID: "alice", Proven: true})
				}
				reads("after the close with "+route.method, "Notes\n\n"+test.typed, closed)
				move("todo")
				reads("after the reopen with "+route.method, "Notes\n\n"+test.typed, reopened)
			}

			apitest.RequireTaken(t, "edit the full document", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+notes+"/edits", map[string]any{
				"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "replace", "find": "Notes", "with": "Edited"}},
			}), http.StatusOK)
			settle()
			if apitest.DocumentOwesSettlement(t, database, notes) {
				t.Error("the document still owes a settlement after an edit rebuilt its history")
			}
			if now := question(); now == "" || test.settled && now != asked {
				t.Errorf("once the document has room its question has the ask %q, want one, and the one before the close, %q, where there was one", now, asked)
			}
			reads("once it has room again", "Edited\n\n"+test.typed, "open")
		})
	}
}

const itemLimitQuestion = ":::ask{#full-question urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\nTyped last.\n"

type closePauseKey struct{}

type closePauseClock struct {
	clock.Clock
	count atomic.Int64
}

func (c *closePauseClock) Sleep(ctx context.Context, delay time.Duration) error {
	if ctx.Value(closePauseKey{}) != nil {
		c.count.Add(1)
	}
	return c.Clock.Sleep(ctx, delay)
}

func (c *closePauseClock) during(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), closePauseKey{}, true)))
	})
}

func typeWithoutBlockIDs(t *testing.T, database *store.Store, document, markdown string) {
	t.Helper()
	typed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	for _, block := range typed.Children {
		if block.ID() != "full-question" {
			block.Attrs.BlockID = pmdoc.Attr[string]{}
		}
	}
	if err := docs.AppendStoredChangeForTest(t.Context(), database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		tree, err := pmdoc.ReadInTransaction(transaction, fragment)
		if err != nil {
			return err
		}
		tree.Children = append(tree.Children, typed.Children...)
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatal(err)
	}
}

func storedItems(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	loaded, err := docs.NewPgVersioned(database).LoadDocument(t.Context(), document)
	if err != nil {
		t.Fatalf("load the document: %v", err)
	}
	return loaded.Doc.StructCount()
}

func fillToItemLimit(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	full := docs.MaxUpdateItems()
	fill := full - storedItems(t, database, document)
	if err := docs.AppendStoredChangeForTest(t.Context(), database, document, func(transaction *crdt.Transaction, _ *crdt.YXmlFragment) error {
		docs.FillItemsForTest(transaction, "stored", fill)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if folded, err := docs.NewPgVersioned(database).Compact(t.Context(), document, 1); err != nil || folded == 0 {
		t.Fatalf("fold the stored history into one update: %d updates folded, error %v", folded, err)
	}
	if count := storedItems(t, database, document); count != full {
		t.Fatalf("the stored document holds %d items, want %d", count, full)
	}
	return full
}

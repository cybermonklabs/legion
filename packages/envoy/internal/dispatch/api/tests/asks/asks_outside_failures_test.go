//go:build testhooks

package asks_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func outsideAskMarks(t *testing.T, rig outsideRig, document string) []string {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
	defer peer.CloseAndWait(t)
	tree, err := pmdoc.Read(peer.Doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the document a browser opens: %v", err)
	}
	marked := []string{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if slices.ContainsFunc(node.Marks, func(mark pmdoc.Mark) bool { return mark.Type == "dispatchAsk" }) {
			marked = append(marked, node.Text)
		}
		return true
	})
	return marked
}

func lateFailure(t *testing.T, database *store.Store, table, condition string) (attempts func() int, end func()) {
	t.Helper()
	apitest.SeedExec(t, database, "a failure at the commit of a write to "+table, `
		create sequence dispatch_test_late_failures;
		create function dispatch_test_fail_late() returns trigger language plpgsql as $$
		begin
			perform nextval('dispatch_test_late_failures');
			raise exception 'dispatch test: the commit fails';
		end $$;
		create constraint trigger dispatch_test_fail_late after insert on `+table+`
		deferrable initially deferred for each row when (`+condition+`) execute function dispatch_test_fail_late();`)
	attempts = func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end from dispatch_test_late_failures`).Scan(&count); err != nil {
			t.Fatalf("count the failed commits: %v", err)
		}
		return count
	}
	return attempts, func() {
		t.Helper()
		apitest.SeedExec(t, database, "the failure ended", `drop trigger dispatch_test_fail_late on `+table)
	}
}

func TestAnAskWhoseWriteFailsAtTheEndLeavesNothingOfItself(t *testing.T) {
	t.Parallel()
	session := apitest.OutsideSession("session-write-fails-late")
	for _, failure := range []struct {
		name, table, condition string
		ofSessionsAlone        bool
	}{
		{name: "with its event", table: "events", condition: "new.type = 'ask.opened'"},
		{name: "with its node", table: "graph_nodes", condition: "new.kind = 'ask'"},
		{name: "with its follower", table: "graph_tuples", condition: "new.from_kind = 'ask' and new.kind = 'followed_by'", ofSessionsAlone: true},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutsideRig(t)
			handler := apitest.WithDeadline(t, rig.handler)
			const spec = "The quick brown fox.\n"
			anchored := apitest.CreateOutsideIssue(t, handler, "LATE", "An anchored question", spec)
			approved := apitest.CreateOutsideIssue(t, handler, "LATE", "An approval request", spec)
			inserted := apitest.CreateOutsideIssue(t, handler, "LATE", "A question block of an edit", spec)
			typed := apitest.CreateOutsideIssue(t, handler, "LATE", "A question block typed in a browser", spec)
			for _, issue := range []apitest.OutsideIssue{anchored, approved, inserted, typed} {
				rig.Settle(t, issue.Spec)
			}
			authors := map[string]apitest.OutsideActor{anchored.Key: session.Actor(), approved.Key: session.Actor(), inserted.Key: session.Actor()}
			issues, blocks := []apitest.OutsideIssue{anchored, approved, inserted}, []apitest.OutsideIssue{inserted}
			if !failure.ofSessionsAlone {
				authors[typed.Key] = apitest.OutsidePerson("alice").Actor()
				issues, blocks = append(issues, typed), append(blocks, typed)
			}
			block := apitest.OutsideAskBlock("late", "Which way?\n\n- Left: West.\n- Right: East.")
			session.Must(t, handler, http.MethodPost, "/api/v2/artifacts/"+inserted.Spec+"/edits", apitest.OutsideInsert(block), http.StatusOK)
			routes := map[string]func() *httptest.ResponseRecorder{
				"the anchored question": func() *httptest.ResponseRecorder {
					return session.Send(t, handler, http.MethodPost, "/api/v2/issues/"+anchored.Key+"/asks", map[string]any{
						"question": "Why brown?", "anchor": map[string]any{"artifact": "spec", "quote": "brown"},
					})
				},
				"the approval request": func() *httptest.ResponseRecorder {
					return session.Send(t, handler, http.MethodPost, apitest.ApprovalRequestsAt("v1", approved.Spec), map[string]any{"summary": "As it stands."})
				},
			}
			stored := func() map[string][2]int {
				counts := map[string][2]int{}
				for _, issue := range issues {
					counts[issue.Key] = [2]int{len(outsideEventsOf(t, handler, issue.Key)), len(apitest.DocumentVersions(t, handler, issue.Spec))}
				}
				return counts
			}
			before := stored()

			attempts, end := lateFailure(t, rig.database, failure.table, failure.condition)
			for what, send := range routes {
				failed := attempts()
				response := send()
				t.Run(what+" whose commit fails", func(t *testing.T) {
					apitest.RequireRefused(t, response, http.StatusInternalServerError, "INTERNAL")
				})
				if attempts() == failed {
					t.Fatalf("%s reached no failing commit, so this proves nothing", what)
				}
			}
			peer := apitest.ConnectBrowserPeer(t, rig.documents, typed.Spec)
			for _, issue := range blocks {
				failed := attempts()
				if issue == typed {
					peer.AppendParagraph(t, block)
					peer.Barrier(t)
				}
				rig.documents.SettleNow(issue.Spec)
				testwait.Until(t, "the settlement of the question block of "+issue.Key+" to reach its failing commit (the failed commits)", func() (int, bool) {
					count := attempts()
					return count, count > failed
				})
			}

			for _, issue := range issues {
				if asks := apitest.OutsideAsksOf(t, handler, issue.Key, "all"); len(asks) != 0 {
					t.Errorf("%s holds the asks %s after the failed write, want none", issue.Key, apitest.AsJSON(t, asks))
				}
			}
			if after := stored(); !maps.Equal(after, before) {
				t.Errorf("the failed writes took the events and the document versions of the issues from %v to %v, want no change", before, after)
			}
			if marks := outsideAskMarks(t, rig, anchored.Spec); len(marks) != 0 {
				t.Errorf("the failed question left its mark on %q", marks)
			}
			if approval := apitest.ReadApproval(t, handler, approved.Spec).Approval; approval == nil || approval.State != "draft" {
				t.Errorf("the failed request left the approval %+v, want a draft", approval)
			}

			end()
			peer.CloseAndWait(t)
			for what, send := range routes {
				if again := send(); again.Code != http.StatusCreated {
					t.Fatalf("%s sent again: status=%d body=%s, want 201", what, again.Code, again.Body.String())
				}
			}
			for _, issue := range blocks {
				rig.Settle(t, issue.Spec)
			}
			for _, issue := range issues {
				asks, author := apitest.OutsideAsksOf(t, handler, issue.Key, "open"), authors[issue.Key]
				follows, edges := []string{}, []string{}
				if author.Kind == "session" {
					follows, edges = []string{author.ID}, []string{"followed_by session " + author.ID}
				}
				if len(asks) != 1 || asks[0].Author != author || !slices.Equal(asks[0].Followers(), follows) {
					t.Fatalf("%s holds the open asks %s, want one by %+v, followed by %v", issue.Key, apitest.AsJSON(t, asks), author, follows)
				}
				if stated := outsideReferences(t, handler, asks[0], "followed_by"); !slices.Equal(stated, edges) {
					t.Errorf("the graph states the followers %v of the ask of %s, want %v", stated, issue.Key, edges)
				}
				if opened := outsideEventsOfType(outsideEventsOf(t, handler, issue.Key), "ask.opened"); len(opened) != 1 || opened[0].Payload.ID != asks[0].ID {
					t.Errorf("%s holds the ask.opened %+v, want one, of its ask", issue.Key, opened)
				}
			}
			if marks := outsideAskMarks(t, rig, anchored.Spec); !slices.Equal(marks, []string{"brown"}) {
				t.Errorf("the question sent again marks %q, want its quote", marks)
			}
		})
	}
}

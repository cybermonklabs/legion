//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type correctionRunRig struct {
	handler  http.Handler
	database *store.Store
	issue    string
	run      string
}

func newCorrectionRunRig(t *testing.T, project string) correctionRunRig {
	t.Helper()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, project, "The issue whose posts a run corrects")
	run, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(deps), context.Background(), model.Actor{Kind: "user", ID: "alice"}, "", "Correct my posts on the issue.")
	if err != nil {
		t.Fatalf("record alice's run: %v", err)
	}
	apitest.RunWindowAhead(t, database, run.ID)
	return correctionRunRig{handler: handler, database: database, issue: issue, run: run.ID}
}

func (r correctionRunRig) requireNoChangeByRun(t *testing.T, what, kind, id string) {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), r.database.Pool, kind, id, []string{graphstore.TupleChangedByRun})
	if err != nil {
		t.Fatalf("read the changed_by_run of %s/%s: %v", kind, id, err)
	}
	if len(held) != 0 {
		t.Errorf("%s, made for no run, left %s/%s stating the changed_by_run %+v, want none", what, kind, id, held)
	}
	if count := apitest.TuplesIntoRun(t, r.database, r.run); count != 0 {
		t.Errorf("%s, made for no run, left %d tuples pointing at run %s, want none", what, count, r.run)
	}
}

func (r correctionRunRig) requireOneChangeByRun(t *testing.T, what, kind, id, eventType string) {
	t.Helper()
	ctx := context.Background()
	held, err := graphstore.CurrentOut(ctx, r.database.Pool, kind, id, []string{graphstore.TupleChangedByRun})
	if err != nil {
		t.Fatalf("read the changed_by_run of %s/%s: %v", kind, id, err)
	}
	t.Logf("%s, made for run %s, left %s/%s stating the changed_by_run %+v", what, r.run, kind, id, held)
	if len(held) != 1 || held[0].ToKind != graphstore.KindInteraction || held[0].ToID != r.run {
		t.Fatalf("%s, made for run %s, left %s/%s stating the changed_by_run %+v, want one to the run's interaction",
			what, r.run, kind, id, held)
	}
	mark := held[0]
	if alice := (model.Actor{Kind: "user", ID: "alice"}); !mark.Who.SameAs(alice) {
		t.Errorf("the changed_by_run of %s/%s is signed by %+v, want alice, who made %s", kind, id, mark.Who, what)
	}
	var cause string
	if err := r.database.Pool.QueryRow(ctx, `select type from events where id = $1`, mark.SourceEvent).Scan(&cause); err != nil {
		t.Fatalf("read the event %d the changed_by_run of %s/%s is caused by: %v", mark.SourceEvent, kind, id, err)
	}
	if cause != eventType {
		t.Errorf("the changed_by_run of %s/%s is caused by event %d, a %s, want the %s %s appended", kind, id, mark.SourceEvent, cause, eventType, what)
	}
	if into, want := apitest.ChangedByRunInto(t, r.database, r.run), []string{kind + "/" + id}; !slices.Equal(into, want) {
		t.Errorf("the nodes holding a changed_by_run to run %s are %v, want %v alone, the one %s changed", r.run, into, want, what)
	}
}

func TestAMessageEditMadeForARunNamesTheMessageChangedByIt(t *testing.T) {
	t.Parallel()
	rig := newCorrectionRunRig(t, "RME")
	unrun := apitest.CreateIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "A message alice edits for no run."}, "alice")
	edited := apitest.CreateIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "A message alice edits for her run."}, "alice")

	apitest.EditIssueMessage(t, rig.handler, unrun.ID, "A message alice edited for no run.", "alice")
	rig.requireNoChangeByRun(t, "the edit of message "+unrun.ID, graphstore.KindMessage, unrun.ID)

	const body = "A message alice edited for her run."
	response := apitest.RequestForRun(t, rig.handler, http.MethodPatch, "/api/v1/messages/"+edited.ID, map[string]any{"body": body}, "alice", rig.run)
	t.Logf("alice's edit of message %s under run %s: status=%d body=%s", edited.ID, rig.run, response.Code, response.Body.String())
	if response.Code != http.StatusOK || apitest.DecodeBody[model.Message](t, response).Body != body {
		t.Fatalf("edit message %s under run %s's header: status=%d body=%s, want 200 with the new body", edited.ID, rig.run, response.Code, response.Body.String())
	}
	rig.requireOneChangeByRun(t, "the edit of message "+edited.ID, graphstore.KindMessage, edited.ID, "message.edited")
}

func TestACommentDeleteMadeForARunNamesTheCommentChangedByIt(t *testing.T) {
	t.Parallel()
	rig := newCorrectionRunRig(t, "RCD")
	unrun := apitest.CreateThreadComment(t, rig.handler, rig.issue, map[string]any{"body": "A remark alice deletes for no run."}, "alice")
	deleted := apitest.CreateThreadComment(t, rig.handler, rig.issue, map[string]any{"body": "A remark alice deletes for her run."}, "alice")

	apitest.DeleteThreadComment(t, rig.handler, unrun.ID, "alice")
	rig.requireNoChangeByRun(t, "the delete of comment "+unrun.ID, graphstore.KindComment, unrun.ID)

	response := apitest.RequestForRun(t, rig.handler, http.MethodDelete, "/api/v1/comments/"+deleted.ID, nil, "alice", rig.run)
	t.Logf("alice's delete of comment %s under run %s: status=%d body=%s", deleted.ID, rig.run, response.Code, response.Body.String())
	if response.Code != http.StatusOK || apitest.DecodeBody[model.Comment](t, response).DeletedAt == nil {
		t.Fatalf("delete comment %s under run %s's header: status=%d body=%s, want 200 with the delete mark", deleted.ID, rig.run, response.Code, response.Body.String())
	}
	rig.requireOneChangeByRun(t, "the delete of comment "+deleted.ID, graphstore.KindComment, deleted.ID, "comment.deleted")
}

func TestAMessageDeleteMadeForARunNamesTheMessageChangedByIt(t *testing.T) {
	t.Parallel()
	rig := newCorrectionRunRig(t, "RMD")
	unrun := apitest.CreateIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "A message alice deletes for no run."}, "alice")
	deleted := apitest.CreateIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "A message alice deletes for her run."}, "alice")

	apitest.DeleteIssueMessage(t, rig.handler, unrun.ID, "alice")
	rig.requireNoChangeByRun(t, "the delete of message "+unrun.ID, graphstore.KindMessage, unrun.ID)

	response := apitest.RequestForRun(t, rig.handler, http.MethodDelete, "/api/v1/messages/"+deleted.ID, nil, "alice", rig.run)
	t.Logf("alice's delete of message %s under run %s: status=%d body=%s", deleted.ID, rig.run, response.Code, response.Body.String())
	if response.Code != http.StatusOK || apitest.DecodeBody[model.Message](t, response).DeletedAt == nil {
		t.Fatalf("delete message %s under run %s's header: status=%d body=%s, want 200 with the delete mark", deleted.ID, rig.run, response.Code, response.Body.String())
	}
	rig.requireOneChangeByRun(t, "the delete of message "+deleted.ID, graphstore.KindMessage, deleted.ID, "message.deleted")
}

func TestEachCorrectionOverV2MadeForARunNamesWhatItChanged(t *testing.T) {
	t.Parallel()
	for _, correction := range []struct {
		project, kind, method, path, event string
		body                               any
		made                               func(t *testing.T, rig correctionRunRig) string
	}{
		{
			project: "RVA", kind: graphstore.KindAsk, method: http.MethodPatch, path: "/api/v2/asks/%s", event: "ask.edited",
			body: map[string]any{"question": "Which gate opens first?"},
			made: func(t *testing.T, rig correctionRunRig) string {
				return apitest.CreateIssueAsk(t, rig.handler, rig.issue, "Which gate opens?")
			},
		},
		{
			project: "RVC", kind: graphstore.KindComment, method: http.MethodPut, path: "/api/v2/comments/%s/body", event: "comment.edited",
			body: map[string]any{"body": "A remark alice corrected for her run."},
			made: func(t *testing.T, rig correctionRunRig) string {
				return apitest.CreateThreadComment(t, rig.handler, rig.issue, map[string]any{"body": "A remark alice corrects."}, "alice").ID
			},
		},
		{
			project: "RVM", kind: graphstore.KindMessage, method: http.MethodDelete, path: "/api/v2/messages/%s", event: "message.deleted",
			made: func(t *testing.T, rig correctionRunRig) string {
				return apitest.CreateIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "A message alice deletes."}, "alice").ID
			},
		},
	} {
		what := correction.method + " " + fmt.Sprintf(correction.path, "{id}")
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			rig := newCorrectionRunRig(t, correction.project)
			id := correction.made(t, rig)
			path := fmt.Sprintf(correction.path, id)
			request := apitest.JsonRequest(t, correction.method, path, correction.body, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			request.Header.Set(contracts.GoingRunHeader, rig.run)
			if correction.method == http.MethodPut {
				request.Header.Set("If-Match", apitest.DispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice").Header().Get("ETag"))
			}
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			if response.Code < 200 || response.Code > 299 {
				t.Fatalf("%s for run %s: status=%d body=%s", what, rig.run, response.Code, response.Body.String())
			}
			rig.requireOneChangeByRun(t, what, correction.kind, id, correction.event)
		})
	}
}

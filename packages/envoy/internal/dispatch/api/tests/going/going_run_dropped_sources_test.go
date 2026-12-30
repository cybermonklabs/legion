//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestADeletionOnALaterPageOfEventsTakesBackTheSource(t *testing.T) {
	t.Parallel()
	const pattern = "/api/v2/issues/{key}/events"
	list := &core.GoingSourceListForTest{}
	page := func(path, body string) {
		t.Helper()
		read := make(core.GoingSourcesForTest)
		_, dropped := core.GoingSourcesReadFromForTest(read, pattern, path, []byte(body))
		core.GoingSourceListRecordForTest(list, read, dropped)
	}
	page("/api/v2/issues/FERRY-1/events?limit=1&offset=0",
		`{"items":[{"type":"comment.written","payload":{"id":"c1"}}],"total":2}`)
	first, err := core.GoingSourceListTakeForTest(list)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "c1") {
		t.Fatalf("the first page saved %s, want the comment it says was written", first)
	}
	page("/api/v2/issues/FERRY-1/events?limit=1&offset=1",
		`{"items":[{"type":"comment.deleted","payload":{"id":"c1"}}],"total":2}`)
	if core.GoingSourceListAllForTest(list)[*core.NewGoingSourceForTest(core.GoingSourceFieldsForTest{Kind: core.SourceCommentForTest, Id: "c1"})] {
		t.Error("a comment the later page says was deleted is still a source of the answer")
	}
	second, err := core.GoingSourceListTakeForTest(list)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(second), `"dropped"`) || !strings.Contains(string(second), "c1") {
		t.Errorf("the second page saved %s, want the deletion in it", second)
	}
}

func TestASavedDeletionTakesBackASourceSavedBeforeIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	written := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "The winter timetable waits for the harbour."}, "")
	apitest.RequireCommandStatus(t, "comment on the issue", written, http.StatusCreated)
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, written).ID
	apitest.RequireCommandStatus(t, "delete the comment", apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""), http.StatusOK)

	c := w.Converse(t, w.Alice)
	c.Ask(t, "what is "+issue+" about", "The winter timetable is on its way.", &apitest.ScriptedDecisions{})
	run := c.Last
	if _, err := w.Db.Pool.Exec(t.Context(), `delete from going_run_steps where run_id = $1::uuid`, run); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Db.Pool.Exec(t.Context(), `insert into going_run_steps (run_id, step, kind, body, note)
		values ($1::uuid, 1, $2, jsonb_build_object('made_from', jsonb_build_object('comment', jsonb_build_array($3::text))), 'Noted what was read')`,
		run, agentwire.StepModel, comment); err != nil {
		t.Fatal(err)
	}
	reader := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredentialForTest, Proven: true}
	hidden, err := api.ServerHidesRunWordsForTest(w.Server, t.Context(), reader, run)
	if err != nil {
		t.Fatal(err)
	}
	if !hidden {
		t.Fatal("a run made from a comment that nobody may read is shown, so this test can say nothing about a deletion")
	}
	if _, err := w.Db.Pool.Exec(t.Context(), `insert into going_run_steps (run_id, step, kind, body, note)
		values ($1::uuid, 2, $2, jsonb_build_object('dropped', jsonb_build_object('comment', jsonb_build_array($3::text))), 'Noted what was read')`,
		run, agentwire.StepModel, comment); err != nil {
		t.Fatal(err)
	}
	if hidden, err = api.ServerHidesRunWordsForTest(w.Server, t.Context(), reader, run); err != nil {
		t.Fatal(err)
	}
	if hidden {
		t.Error("a run whose later page saw the comment deleted still withholds its answer")
	}
}

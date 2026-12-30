//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestIssueListStepsHoldTheHiddenViewer(t *testing.T) {
	t.Parallel()
	const seenSession, hiddenSession = "worker-of-SEEN-0002", "worker-of-HIDDEN-0002"
	hiddenRun := uuid.NewString()
	whole, reduced := map[string]model.StepRecord{}, map[string]model.StepRecord{}
	fixture := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true}), func(f *testserver.SightFixture) {
		handler, issue, daemon := f.Rig.Handler, f.Seen.Issue, apitest.DaemonSessionOf(apitest.SightSeen)
		apitest.PlaceSession(t, f.Rig.Database, seenSession, apitest.SightSeen, "")
		apitest.PlaceSession(t, f.Rig.Database, hiddenSession, apitest.SightHidden, "")
		for index, document := range []string{f.Seen.Document, f.Hidden.Document} {
			apitest.PutPlanRecordOK(t, handler, issue, uuid.NewString(), map[string]any{
				"actor": daemon, "generation": index + 1, "source": "owner", "artifact_id": document, "version": 1,
				"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}},
			})
		}
		apitest.PutStepOK(t, handler, f.Hidden.Issue, hiddenRun, apitest.StepIdentity(apitest.DaemonSessionOf(apitest.SightHidden)))
		seenReport := apitest.RecordedHandoff(t, handler, issue, "plan", `{"plan":"seen"}`).ID
		hiddenReport := apitest.RecordedHandoff(t, handler, f.Hidden.Issue, "plan", `{"plan":"hidden"}`).ID
		for index, run := range []struct {
			generation                       int
			document, agent, session, report string
			hide                             func(*model.StepRecord)
		}{
			{1, f.Seen.Document, "legion-seen-seen-1-implementer", seenSession, seenReport, func(*model.StepRecord) {}},
			{1, f.Seen.Document, "legion-seen-hidden-9-tester", seenSession, seenReport, func(step *model.StepRecord) { step.Agent = "" }},
			{2, f.Hidden.Document, "legion-seen-seen-1-implementer", hiddenSession, hiddenReport, func(step *model.StepRecord) {
				step.Session, step.Report, step.PlanDocument = "", nil, nil
			}},
		} {
			id := uuid.NewString()
			step := apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{
				"step": index + 1, "generation": run.generation, "agent": run.agent, "session": run.session, "report": run.report,
				"result": "passed", "ended_at": apitest.StepEnd,
			}))
			step.PlanDocument = &model.StepPlanDocument{ArtifactID: run.document, Version: 1}
			whole[id] = step
			run.hide(&step)
			reduced[id] = step
		}
	})

	var order []string
	for _, reader := range []struct {
		login string
		want  map[string]model.StepRecord
		sees  bool
	}{{apitest.SightControl, whole, true}, {apitest.SightOutsider, reduced, false}, {apitest.SightRestricted, reduced, false}} {
		for _, path := range []string{"/api/v2/projects/SEEN/issues?include=steps", "/api/v2/issues?project=SEEN&include=steps"} {
			row := listedRowsAs(t, fixture.Rig.Handler, path, reader.login)[fixture.Seen.Issue]
			if row.Steps == nil || row.StepCount == nil || len(*row.Steps) != len(whole) || *row.StepCount != len(whole) {
				t.Fatalf("%s gives %s the row %+v, want all %d runs and their count", path, reader.login, row, len(whole))
			}
			ids := runIDs(t, path, *row.Steps)
			if order == nil {
				order = ids
			}
			if !slices.Equal(ids, order) {
				t.Errorf("%s gives %s the runs %v, want the order every reader gets, %v", path, reader.login, ids, order)
			}
			for index, raw := range *row.Steps {
				var step model.StepRecord
				if err := json.Unmarshal(raw, &step); err != nil {
					t.Fatalf("decode a run of %s: %v (%s)", path, err, raw)
				}
				if got, want := apitest.AsJSON(t, step), apitest.AsJSON(t, reader.want[ids[index]]); got != want {
					t.Errorf("%s gives %s the run\n%s\nwant\n%s", path, reader.login, got, want)
				}
			}
		}

		for path, refused := range map[string]int{
			"/api/v2/issues?include=steps": http.StatusOK, "/api/v2/projects/HIDDEN/issues?include=steps": http.StatusNotFound,
		} {
			status := http.StatusOK
			if !reader.sees {
				status = refused
			}
			answer := apitest.WantStatus(t, path, apitest.DispatchRequest(t, fixture.Rig.Handler, http.MethodGet, path, nil, reader.login), status).Body.String()
			if strings.Contains(answer, hiddenRun) != reader.sees {
				t.Errorf("%s shows %s the run of the hidden issue=%t, want %t: %s", path, reader.login, !reader.sees, reader.sees, answer)
			}
		}

		read := func(path string) *httptest.ResponseRecorder {
			return apitest.WantStatus(t, path, apitest.DispatchRequest(t, fixture.Rig.Handler, http.MethodGet, path, nil, reader.login), http.StatusOK)
		}
		v1, v2 := "/api/v1/issues/"+fixture.Seen.Issue, "/api/v2/issues/"+fixture.Seen.Issue
		tasks := map[string][]model.StepTask{
			v1 + "/steps":      apitest.DecodeBody[model.IssueSteps](t, read(v1+"/steps")).Tasks,
			v2 + "/step-tasks": apitest.DecodeBody[core.PageForTest[model.StepTask]](t, read(v2+"/step-tasks")).Items,
			v2 + "/steps":      {{Steps: apitest.DecodeBody[core.PageForTest[model.StepRecord]](t, read(v2+"/steps")).Items}},
		}
		for path, held := range tasks {
			runs := map[string]model.StepRecord{}
			for _, task := range held {
				if path != v2+"/steps" && (task.Document != nil) != reader.sees {
					t.Errorf("%s gives %s the plan document %s of the task %s, want one=%t", path, reader.login, apitest.AsJSON(t, task.Document), task.Task, reader.sees)
				}
				for _, step := range task.Steps {
					runs[step.ID] = step
				}
			}
			if got, want := apitest.AsJSON(t, runs), apitest.AsJSON(t, reader.want); got != want {
				t.Errorf("%s gives %s the runs\n%s\nwant\n%s", path, reader.login, got, want)
			}
		}
	}
}

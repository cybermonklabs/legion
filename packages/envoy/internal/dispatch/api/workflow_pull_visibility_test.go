package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestWorkflowPullVisibilityReaderBounds(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repository = "example/concealed"
	const number = 931847
	const head = "abcdef0123456789abcdef0123456789abcdef0123"
	rig.setPlan(t, graphTask("work"))
	seedExec(t, rig.database, "record a task pull observation", `insert into pull_request_heads
		(repo, number, issue_key, head_sha, head_ref, base_ref, state, attribution_complete, pull_repository_id, pull_request_id)
		values ($1, $2, $3, $4, $5, 'main', 'open', true, 735, 736)`, repository, number, rig.issue.Key, head, "legion/"+rig.issue.Key+".work")
	seedExec(t, rig.database, "bind the pull to the selected task", `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
		values ($1, $2, $3, 'default/work', $4, 735, 736)`, repository, number, rig.issue.Key, "legion/"+rig.issue.Key+".work")
	otherDaemon := outageByItsDaemon(t, rig.routeTour, rig.project(t), nil).As
	session := rig.worker(t, "workflow-cut-session")
	for _, test := range []struct {
		name   string
		caller tourCaller
		daemon bool
	}{
		{"own daemon", rig.daemon, true}, {"same project session", session, false},
		{"person", tourPerson("alice"), false}, {"other daemon", otherDaemon, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := rig.requestFor(t, http.MethodGet, "/workflow", test.caller, nil)
			request = request.WithContext(context.WithValue(request.Context(), workflowPullVisibilityKey{}, workflowPullVisibility(func(ctx context.Context, q store.Queryer, reader model.Viewer, pulls []workflowstore.PullReference) ([]workflowstore.PullReference, error) {
				if !slices.Contains(pulls, workflowstore.PullReference{Repository: repository, Number: number}) {
					t.Fatalf("visibility batch omitted the task pull: %+v", pulls)
				}
				return []workflowstore.PullReference{{Repository: repository, Number: number}}, nil
			})))
			response := wantStatus(t, "read cut workflow", rig.serve(request), http.StatusOK)
			answer := decodeBody[issueWorkflowSnapshot](t, response)
			if test.daemon {
				if len(answer.PullRequests) != 1 || !answer.PullRequests[0].HiddenFromProject || answer.PullRequests[0].OriginalAuthor != "" || answer.PullRequests[0].HeadRepository != "" {
					t.Fatalf("daemon's bounded entry: %s", response.Body)
				}
			} else {
				for _, hidden := range []string{repository, "931847", head} {
					if strings.Contains(response.Body.String(), hidden) {
						t.Errorf("reader got %q: %s", hidden, response.Body)
					}
				}
			}
			if len(answer.Tasks) != 1 || answer.Tasks[0].ID != "work" {
				t.Fatalf("task disappeared: %s", response.Body)
			}
		})
	}
	seedExec(t, rig.database, "leave only an issue link", `delete from workflow_task_pull_requests where repo = $1 and number = $2`, repository, number)
	seedExec(t, rig.database, "use an unrelated branch", `update pull_request_heads set head_ref = 'unrelated' where repo = $1 and number = $2`, repository, number)
	request := rig.requestFor(t, http.MethodGet, "/workflow", rig.daemon, nil)
	request = request.WithContext(context.WithValue(request.Context(), workflowPullVisibilityKey{}, workflowPullVisibility(func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) ([]workflowstore.PullReference, error) {
		return []workflowstore.PullReference{{Repository: repository, Number: number}}, nil
	})))
	response := wantStatus(t, "daemon gets no merely linked pull", rig.serve(request), http.StatusOK)
	if strings.Contains(response.Body.String(), repository) {
		t.Fatalf("daemon got merely linked pull: %s", response.Body)
	}
	missing := rig.requestFor(t, http.MethodGet, "/workflow", rig.daemon, nil)
	missing.URL.Path = strings.Replace(missing.URL.Path, rig.issue.Key, "MISSING-999999", 1)
	wantStatus(t, "unknown workflow issue", rig.serve(missing), http.StatusNotFound)
}

func TestWorkflowPullVisibilityNoHiddenPullIsByteIdentical(t *testing.T) {
	workflow := &workflowstore.TaskWorkflow{TaskWorkflow: report.TaskWorkflow{Issue: "AAA-1", Project: "AAA", PullRequests: []report.TaskPull{{Repository: "example/repo", Number: 1, Head: "head"}}}}
	answer := issueWorkflowSnapshot{TaskWorkflow: workflow, Plan: &model.PlanRecord{Tasks: []model.PlanTask{{Repository: "example/repo", PullRequest: 1}}}}
	before, _ := json.Marshal(answer)
	answer.cutHiddenPulls(workflowstore.PullCut{}, nil)
	after, _ := json.Marshal(answer)
	if !bytes.Equal(before, after) {
		t.Fatalf("empty cut changes bytes: %s -> %s", before, after)
	}
}

func TestWorkflowPullVisibilityCutsWriteAnswersWithoutChangingInput(t *testing.T) {
	pull := workflowstore.PullReference{Repository: "example/concealed", Number: 931847}
	cut := workflowstore.NewPullCut([]workflowstore.PullReference{pull}, []workflowstore.PullCutObservation{{PullReference: pull, Commits: []string{"concealed-head"}, TaskBound: true}}, nil)
	receipt := report.Receipt{ID: uuid.NewString(), Facts: report.Facts{Summary: "Own words", Commit: "concealed-head", PullRequest: &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}}}
	placement := &report.Placement{Repository: pull.Repository, PullRequest: pull.Number, Revision: "concealed-head"}
	for _, answer := range []any{receipt, report.Retirement{Receipt: &receipt}, report.Confirmation{Placement: placement, ReviewBase: "concealed-base", PrecedingReview: &receipt},
		model.PlanRecord{Tasks: []model.PlanTask{{Repository: pull.Repository, PullRequest: pull.Number}}}} {
		before, _ := json.Marshal(answer)
		got := cutWorkflowWriteAnswer(cut, answer, false)
		encoded, _ := json.Marshal(got)
		for _, secret := range []string{pull.Repository, "931847", "concealed-head", "concealed-base"} {
			if strings.Contains(string(encoded), secret) {
				t.Errorf("%T retained %q: %s", answer, secret, encoded)
			}
		}
		after, _ := json.Marshal(answer)
		if !bytes.Equal(before, after) {
			t.Fatalf("%T input mutated", answer)
		}
		if uncut := cutWorkflowWriteAnswer(workflowstore.PullCut{}, answer, false); !reflect.DeepEqual(uncut, answer) {
			t.Fatalf("%T empty cut changed reply", answer)
		}
	}
}

func TestWorkflowPullVisibilityForeignDaemonLosesStoppedCustody(t *testing.T) {
	source := newTaskWorkflowRig(t)
	source.setPlan(t, graphTask("work"), graphTask("second"))
	setDefaultRepository(t, source.handler, legionProjectOf(source.issue.Key), "example/source")
	taker, team := activeTaskTeam(t, source.routeTour)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "outside team takes the task", source.call(t, http.MethodPost,
		"/tasks/work/take", taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, source.revision(t, "work"), "example/source", "implementer")), http.StatusOK))
	const repository, head = "example/concealed", "abcdef0123456789abcdef0123456789abcdef0123"
	const number = 931847
	seedExec(t, source.database, "record a hidden bound pull", `insert into pull_request_heads
		(repo, number, issue_key, head_sha, head_ref, base_ref, state, attribution_complete)
		values ($1, $2, $3, $4, $5, 'main', 'open', true)`, repository, number, source.issue.Key, head, "legion/"+source.issue.Key+".work")
	seedExec(t, source.database, "bind the hidden pull to this task", `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key) values ($1, $2, $3, 'default/work')`, repository, number, source.issue.Key)
	seedExec(t, source.database, "put the bound address in the saved definition", `update workflow_task_attempts
		set task = task || jsonb_build_object('repository', $3::text, 'pull_request', $4::int)
		where issue_key = $1 and id = $2`, source.issue.Key, grant.Attempt, repository, number)
	read := func(caller tourCaller) string {
		t.Helper()
		request := source.requestFor(t, http.MethodGet, "/workflow", caller, nil)
		request = request.WithContext(context.WithValue(request.Context(), workflowPullVisibilityKey{}, workflowPullVisibility(func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) ([]workflowstore.PullReference, error) {
			return []workflowstore.PullReference{{Repository: repository, Number: number}}, nil
		})))
		return wantStatus(t, "read outside custody view", source.serve(request), http.StatusOK).Body.String()
	}
	if body := read(taker.daemon); !strings.Contains(body, `"hidden_from_project":true`) || !strings.Contains(body, repository) {
		t.Fatalf("holding daemon lost its marked address: %s", body)
	}
	if body := read(taker.worker(t, "session-outside-cut")); strings.Contains(body, repository) || strings.Contains(body, head) {
		t.Fatalf("same-project session got the daemon exception: %s", body)
	}
	seedExec(t, source.database, "stop the executing team", `insert into events
		(issue_key, seq, type, actor, payload, notify) select $1, coalesce(max(seq), 0) + 1, 'issue.stopped',
		'{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false from events where issue_key = $1`, taker.issue.Key)
	if body := read(taker.daemon); strings.Contains(body, repository) || strings.Contains(body, head) {
		t.Fatalf("stopped team's daemon kept the hidden address: %s", body)
	}
}

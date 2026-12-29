package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	rig.served.workflowPullVisibility = func(ctx context.Context, q store.Queryer, reader model.Viewer, pulls []workflowstore.PullReference) (workflowPullSight, error) {
		if !slices.Contains(pulls, workflowstore.PullReference{Repository: repository, Number: number}) {
			t.Fatalf("visibility batch omitted the task pull: %+v", pulls)
		}
		return workflowPullSight{Hidden: []workflowstore.PullReference{{Repository: repository, Number: number}}}, nil
	}
	t.Cleanup(func() { rig.served.workflowPullVisibility = nil })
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
	rig.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		return workflowPullSight{SourceHidden: []workflowstore.PullReference{{Repository: repository, Number: number}}}, nil
	}
	denied := wantStatus(t, "repository denial also binds the own daemon", rig.call(t, http.MethodGet, "/workflow", rig.daemon, nil), http.StatusOK)
	if strings.Contains(denied.Body.String(), repository) || strings.Contains(denied.Body.String(), head) {
		t.Fatalf("source-hidden task pull escaped: %s", denied.Body)
	}
	rig.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		return workflowPullSight{Hidden: []workflowstore.PullReference{{Repository: repository, Number: number}}}, nil
	}
	seedExec(t, rig.database, "leave only an issue link", `delete from workflow_task_pull_requests where repo = $1 and number = $2`, repository, number)
	seedExec(t, rig.database, "use an unrelated branch", `update pull_request_heads set head_ref = 'unrelated' where repo = $1 and number = $2`, repository, number)
	request := rig.requestFor(t, http.MethodGet, "/workflow", rig.daemon, nil)
	response := wantStatus(t, "daemon gets no merely linked pull", rig.serve(request), http.StatusOK)
	if strings.Contains(response.Body.String(), repository) {
		t.Fatalf("daemon got merely linked pull: %s", response.Body)
	}
	missing := rig
	missing.issue.Key = legionProjectOf(rig.issue.Key) + "-999999"
	wantStatus(t, "unknown workflow issue", missing.call(t, http.MethodGet, "/workflow", rig.daemon, nil), http.StatusNotFound)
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
	s := &server{}
	record := model.PlanRecord{Issue: "AAA-1", Tasks: []model.PlanTask{{Repository: "example/repo", PullRequest: 1}}}
	got, err := s.planAnswer(t.Context(), nil, record)
	if err != nil || !reflect.DeepEqual(got, record) {
		t.Fatalf("public plan answer read its caller or database: %+v, %v", got, err)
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
		for _, daemon := range []bool{false, true} {
			got := cutWorkflowWriteAnswer(cut, answer, nil, daemon)
			if want, confirms := answer.(report.Confirmation); confirms && daemon {
				want.HiddenFromProject = true
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the daemon's own confirmation = %+v, want it whole and marked: %+v", got, want)
				}
				continue
			}
			encoded, _ := json.Marshal(got)
			for _, secret := range []string{pull.Repository, "931847", "concealed-head", "concealed-base"} {
				if strings.Contains(string(encoded), secret) {
					t.Errorf("%T for daemon=%t retained %q: %s", answer, daemon, secret, encoded)
				}
			}
		}
		after, _ := json.Marshal(answer)
		if !bytes.Equal(before, after) {
			t.Fatalf("%T input mutated", answer)
		}
		if uncut := cutWorkflowWriteAnswer(workflowstore.PullCut{}, answer, nil, false); !reflect.DeepEqual(uncut, answer) {
			t.Fatalf("%T empty cut changed reply", answer)
		}
	}
	visible := report.Confirmation{Placement: &report.Placement{Repository: pull.Repository, PullRequest: pull.Number + 1, Revision: "open-head"}}
	if got := cutWorkflowWriteAnswer(cut, visible, nil, true); !reflect.DeepEqual(got, visible) {
		t.Fatalf("with another pull hidden, the confirmation of a visible one = %+v, want %+v", got, visible)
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
		(repo, number, issue_key, head_sha, head_ref, base_ref, state, attribution_complete, merge_commit_sha)
		values ($1, $2, $3, $4, $5, 'main', 'open', true, '')`, repository, number, source.issue.Key, head, "legion/"+source.issue.Key+".work")
	seedExec(t, source.database, "bind the hidden pull to this task", `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key) values ($1, $2, $3, 'default/work')`, repository, number, source.issue.Key)
	seedExec(t, source.database, "put the bound address in the saved definition", `update workflow_task_attempts
		set task = task || jsonb_build_object('repository', $3::text, 'pull_request', $4::int)
		where issue_key = $1 and id = $2`, source.issue.Key, grant.Attempt, repository, number)
	source.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		return workflowPullSight{Hidden: []workflowstore.PullReference{{Repository: repository, Number: number}}}, nil
	}
	t.Cleanup(func() { source.served.workflowPullVisibility = nil })
	read := func(caller tourCaller) string {
		t.Helper()
		request := source.requestFor(t, http.MethodGet, "/workflow", caller, nil)
		return wantStatus(t, "read outside custody view", source.serve(request), http.StatusOK).Body.String()
	}
	if body := read(taker.daemon); !strings.Contains(body, `"hidden_from_project":true`) || !strings.Contains(body, repository) {
		t.Fatalf("holding daemon lost its marked address: %s", body)
	}
	if body := read(taker.worker(t, "session-outside-cut")); strings.Contains(body, repository) || strings.Contains(body, head) {
		t.Fatalf("same-project session got the daemon exception: %s", body)
	}
	for _, test := range []struct {
		name string
		sql  string
	}{
		{"closed", `update workflow_task_slots set closed_at = now() where issue_key = $1 and task_key = 'default/work'`},
		{"cancelled", `update workflow_task_slots set cancelled = true where issue_key = $1 and task_key = 'default/work'`},
		{"released", `update workflow_task_slots set attempt = null where issue_key = $1 and task_key = 'default/work'`},
		{"taken again", `update workflow_task_slots set attempt = $2::uuid where issue_key = $1 and task_key = 'default/work'`},
	} {
		t.Run(test.name, func(t *testing.T) {
			seedExec(t, source.database, "restore the held slot", `update workflow_task_slots set attempt = $2::uuid, closed_at = null, cancelled = false
				where issue_key = $1 and task_key = 'default/work'`, source.issue.Key, grant.Attempt)
			if test.name == "taken again" {
				replacement := uuid.NewString()
				seedExec(t, source.database, "record a replacement attempt held by another team", `insert into workflow_task_attempts
					(issue_key, id, task_key, task_id, plan_id, plan_version, team_run, team_project, task, fix_check)
					select issue_key, $3::uuid, task_key, task_id, plan_id, plan_version, $4::uuid, $5, task - 'team_issue' - 'team_plan_attempt', fix_check
					from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
					source.issue.Key, grant.Attempt, replacement, uuid.NewString(), legionProjectOf(source.issue.Key))
				seedExec(t, source.database, "retake the slot", test.sql, source.issue.Key, replacement)
			} else {
				seedExec(t, source.database, "end the original team's custody", test.sql, source.issue.Key)
			}
			if body := read(taker.daemon); strings.Contains(body, repository) || strings.Contains(body, head) {
				t.Fatalf("%s team's daemon kept the hidden address: %s", test.name, body)
			}
		})
	}
	seedExec(t, source.database, "restore custody before stopping its team", `update workflow_task_slots
		set attempt = $2::uuid, closed_at = null, cancelled = false where issue_key = $1 and task_key = 'default/work'`, source.issue.Key, grant.Attempt)
	if body := read(taker.daemon); !strings.Contains(body, repository) {
		t.Fatalf("restored custody did not restore the daemon's address: %s", body)
	}
	seedExec(t, source.database, "stop the executing team", `insert into events
		(issue_key, seq, type, actor, payload, notify) select $1, coalesce(max(seq), 0) + 1, 'issue.stopped',
		'{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false from events where issue_key = $1`, taker.issue.Key)
	if body := read(taker.daemon); strings.Contains(body, repository) || strings.Contains(body, head) {
		t.Fatalf("stopped team's daemon kept the hidden address: %s", body)
	}
}

func TestWorkflowPullVisibilityOnlyTheLaunchConfirmationKeepsTheDaemonsPull(t *testing.T) {
	f := newTaskSettlementFixture(t)
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	f.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		return workflowPullSight{Hidden: []workflowstore.PullReference{{Repository: settlementRepo, Number: settlementPull}}}, nil
	}
	t.Cleanup(func() { f.served.workflowPullVisibility = nil })
	path := "/plans/" + uuid.NewString()
	body := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{
		{"id": "work", "role": "implementer", "merges": true, "repository": settlementRepo, "pull_request": settlementPull}}}
	for _, step := range []string{"save the plan", "save the same plan again"} {
		saved := decodeBody[model.PlanRecord](t, wantStatus(t, step, f.call(t, http.MethodPut, path, f.daemon, body), http.StatusOK))
		if len(saved.Tasks) != 1 || saved.Tasks[0].PullRequest != 0 {
			t.Fatalf("%s answered the daemon with the hidden pull: %+v", step, saved.Tasks)
		}
	}
	read := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "the daemon's next read", f.serve(f.requestFor(t, http.MethodGet, "/workflow", f.daemon, nil)), http.StatusOK))
	if read.Plan == nil || len(read.Plan.Tasks) != 1 || read.Plan.Tasks[0].PullRequest != settlementPull {
		t.Fatalf("the daemon's next read lacks the pull that its plan binds: %+v", read.Plan)
	}

	attempt := f.take(t, "work", f.team)
	worker := f.worker(t, "session-hidden-confirmation")
	binding := map[string]any{"team_run": f.team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
		"repository": settlementRepo, "pull_request": settlementPull, "revision": taskWorkflowHead, "readiness_revision": f.launchRevision(t, attempt)}
	launch := "/runs/" + attempt + "/launches/1"
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the launch", f.call(t, http.MethodPut, launch+durableReportBind, f.daemon, binding), http.StatusOK))
	if place := confirmed.Placement; place == nil || place.Repository != settlementRepo || place.PullRequest != settlementPull || place.Revision != taskWorkflowHead {
		t.Fatalf("the daemon cannot start its worker from %+v", confirmed)
	}
	if !confirmed.HiddenFromProject {
		t.Fatalf("the confirmation does not say that others may not see its pull: %+v", confirmed)
	}
	repeat := func(status int) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, "repeat the confirmation", f.call(t, http.MethodPut, launch+durableReportBind, f.daemon, binding), status)
	}
	if again := decodeBody[report.Confirmation](t, repeat(http.StatusOK)); !reflect.DeepEqual(again, confirmed) {
		t.Fatalf("the repeated confirmation = %+v, want %+v", again, confirmed)
	}
	const setAttempt = `update workflow_task_slots set attempt = $2::uuid where issue_key = $1 and task_key = 'default/work'`
	seedExec(t, f.database, "end the attempt's custody", setAttempt, f.issue.Key, nil)
	repeat(http.StatusConflict)
	seedExec(t, f.database, "give the attempt its task back", setAttempt, f.issue.Key, attempt)
	f.reportFor(t, attempt, binding["binding_id"].(string), worker, report.Facts{Summary: "Own words", Commit: taskWorkflowHead, Body: "{}"})
	retired := decodeBody[report.Retirement](t, wantStatus(t, "retire the reported launch", f.call(t, http.MethodDelete, launch, f.daemon, nil), http.StatusOK))
	if retired.Receipt == nil || retired.Receipt.Summary != "Own words" || retired.Receipt.PullRequest != nil || retired.Receipt.Commit != "" {
		t.Fatalf("the retirement answered the daemon with %+v, want the report without the hidden pull", retired.Receipt)
	}
}

// hidePull hides a pull request from every reader, by its own rule or with its whole repository. The private project
// makes the daemon a reader from whom some row is withheld.
func (rig taskWorkflowRig) hidePull(t *testing.T, repository string, number int, sourceHidden bool) {
	t.Helper()
	pull := workflowstore.PullReference{Repository: repository, Number: number}
	seedExec(t, rig.database, "a private project of another person",
		`insert into projects (key, name, owner, visibility, default_assignee) values ('HIDE', 'Hidden', 'alice', 'private', 'alice')`)
	rig.served.workflowPullVisibility = func(_ context.Context, _ store.Queryer, _ model.Viewer, asked []workflowstore.PullReference) (workflowPullSight, error) {
		var sight workflowPullSight
		if slices.Contains(asked, pull) {
			sight.Hidden = []workflowstore.PullReference{pull}
			if sourceHidden {
				sight.SourceHidden = sight.Hidden
			}
		}
		return sight, nil
	}
	t.Cleanup(func() { rig.served.workflowPullVisibility = nil })
}

// tasksWithoutAPull are the kinds of task whose launch takes the number that the daemon types.
var tasksWithoutAPull = map[string]map[string]any{
	"an implementer":               {"id": "work", "role": "implementer", "merges": true},
	"an implementer in a worktree": {"id": "work", "role": "implementer", "merges": true, "workspace": "worktree"},
	"a review of no input":         {"id": "work", "role": "reviewer"},
}

func TestWorkflowPullVisibilityALaunchOnAHiddenPullIsRefusedAsOnAnUnknownOne(t *testing.T) {
	const unknown = 999999
	for name, task := range tasksWithoutAPull {
		t.Run(name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, task)
			f.hidePull(t, settlementRepo, settlementPull, false)
			attempt := f.take(t, "work", f.team)
			worker := f.worker(t, "session-refused-launch")
			confirm := func(number int, revision string) *httptest.ResponseRecorder {
				return f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
					"team_run": f.team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
					"repository": settlementRepo, "pull_request": number, "revision": revision, "readiness_revision": f.launchRevision(t, attempt)})
			}
			for _, revision := range []string{taskWorkflowHead, strings.Repeat("9", 40), ""} {
				hidden, absent := confirm(settlementPull, revision), confirm(unknown, revision)
				if hidden.Code != http.StatusConflict || hidden.Code != absent.Code || hidden.Body.String() != absent.Body.String() {
					t.Errorf("revision %q: the hidden pull answers %d %s, the unknown one %d %s", revision, hidden.Code, hidden.Body, absent.Code, absent.Body)
				}
			}
			var stored int
			if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2::uuid`, f.issue.Key, attempt).Scan(&stored); err != nil || stored != 0 {
				t.Fatalf("the refused confirmations stored %d launches: %v", stored, err)
			}
			f.served.workflowPullVisibility = nil
			visible := decodeBody[report.Confirmation](t, wantStatus(t, "the same launch once the pull is visible", confirm(settlementPull, taskWorkflowHead), http.StatusOK))
			if visible.HiddenFromProject {
				t.Fatalf("a confirmation of a visible pull is marked hidden: %+v", visible)
			}
		})
	}
}

func TestWorkflowPullVisibilityARepeatedLaunchIsRefusedOnceSomethingIsHidden(t *testing.T) {
	const unknown = 999999
	for name, task := range tasksWithoutAPull {
		t.Run(name, func(t *testing.T) {
			repeat := func(number int) (code int, body string) {
				f := newTaskSettlementFixture(t, task)
				attempt := f.take(t, "work", f.team)
				worker := f.worker(t, "session-repeated-launch")
				binding := map[string]any{"team_run": f.team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
					"repository": settlementRepo, "pull_request": number, "revision": taskWorkflowHead, "readiness_revision": f.launchRevision(t, attempt)}
				launch := "/runs/" + attempt + "/launches/1" + durableReportBind
				wantStatus(t, "launch while nothing is hidden", f.call(t, http.MethodPut, launch, f.daemon, binding), http.StatusOK)
				wantStatus(t, "repeat it while nothing is hidden", f.call(t, http.MethodPut, launch, f.daemon, binding), http.StatusOK)
				f.hidePull(t, settlementRepo, settlementPull, false)
				answer := f.call(t, http.MethodPut, launch, f.daemon, binding)
				return answer.Code, answer.Body.String()
			}
			hiddenCode, hiddenBody := repeat(settlementPull)
			absentCode, absentBody := repeat(unknown)
			if hiddenCode != http.StatusConflict || hiddenCode != absentCode || hiddenBody != absentBody {
				t.Fatalf("the hidden pull answers %d %s, the unknown one %d %s", hiddenCode, hiddenBody, absentCode, absentBody)
			}
		})
	}
}

func TestWorkflowPullVisibilityAnUnknownPullLaunchesWhileNothingIsPrivate(t *testing.T) {
	const unknown = 999999
	for name, task := range tasksWithoutAPull {
		t.Run(name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, task)
			attempt := f.take(t, "work", f.team)
			worker := f.worker(t, "session-unknown-launch")
			confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "launch on a number that Dispatch does not know", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
				"team_run": f.team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
				"repository": settlementRepo, "pull_request": unknown, "revision": taskWorkflowHead, "readiness_revision": f.launchRevision(t, attempt)}), http.StatusOK))
			if place := confirmed.Placement; place == nil || place.PullRequest != unknown || confirmed.HiddenFromProject {
				t.Fatalf("the confirmation = %+v, want the launch on the number that the daemon sent", confirmed)
			}
		})
	}
}

func TestWorkflowPullVisibilityAPreparedLaunchGoesOnBeforeItsPullIsRead(t *testing.T) {
	confirm := func(t *testing.T, f preparedPlacementFixture, launch string, binding report.Binding, status int) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, "confirm launch "+launch, f.call(t, http.MethodPut, "/runs/"+f.attempt+"/launches/"+launch, f.daemon, binding), status)
	}
	refuseAnotherDaemon := func(t *testing.T, f preparedPlacementFixture) {
		t.Helper()
		other := f
		other.daemon = outageByItsDaemon(t, f.routeTour, f.project(t), nil).As
		confirm(t, other, "1", f.binding(t), http.StatusForbidden)
		f.launchCount(t, 0)
	}
	t.Run("the pull is hidden", func(t *testing.T) {
		f := newPreparedPlacementFixture(t)
		f.hidePull(t, preparedFixtureRepo, preparedPlacementNumber, false)
		f.importWorkflow(t, 1)
		refuseAnotherDaemon(t, f)
		var saved report.Placement
		if err := json.Unmarshal(f.readAttempt(t)["prepared_placement"], &saved); err != nil || saved != f.want {
			t.Fatalf("the daemon reads its import's placement as %+v (error %v), want %+v", saved, err, f.want)
		}
		others := decodeBody[report.IssueWorkflowSnapshot](t, wantStatus(t, "read it as a person", f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
		for _, a := range others.Attempts {
			if a.PreparedPlacement != nil || a.Definition.PullRequest != 0 {
				t.Fatalf("another reader got the hidden pull: %+v", a)
			}
		}
		binding := f.binding(t)
		for _, session := range []string{"", f.worker(t, "session-prepared-hidden").Token} {
			binding.Session = session
			got := decodeBody[report.Confirmation](t, confirm(t, f, "1", binding, http.StatusOK))
			if got.Placement == nil || *got.Placement != f.want || !got.HiddenFromProject {
				t.Fatalf("the confirmation for session %q = %+v, want %+v marked hidden", session, got, f.want)
			}
			f.launchCount(t, 1)
		}
		wantStatus(t, "end the first launch", f.call(t, http.MethodDelete, "/runs/"+f.attempt+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
		confirm(t, f, "2", f.binding(t), http.StatusConflict)
		f.launchCount(t, 1)
		f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &f.issue.Key, true)
		confirm(t, f, "2", f.binding(t), http.StatusOK)
	})
	t.Run("something is hidden after the first confirmation", func(t *testing.T) {
		f := newPreparedPlacementFixture(t)
		f.importWorkflow(t, 1)
		refuseAnotherDaemon(t, f)
		binding := f.binding(t)
		if first := decodeBody[report.Confirmation](t, confirm(t, f, "1", binding, http.StatusOK)); first.HiddenFromProject {
			t.Fatalf("the confirmation is marked hidden while nothing is: %+v", first)
		}
		f.hidePull(t, preparedFixtureRepo, preparedPlacementNumber, false)
		binding.Session = f.worker(t, "session-prepared-repeat").Token
		repeated := decodeBody[report.Confirmation](t, confirm(t, f, "1", binding, http.StatusOK))
		if repeated.Placement == nil || *repeated.Placement != f.want || !repeated.HiddenFromProject {
			t.Fatalf("the repeated confirmation = %+v, want %+v marked hidden", repeated, f.want)
		}
		f.launchCount(t, 1)
	})
	for _, named := range []bool{true, false} {
		t.Run(fmt.Sprintf("the repository is hidden, report with its pull=%t", named), func(t *testing.T) {
			f := newPreparedPlacementFixture(t)
			f.hidePull(t, preparedFixtureRepo, preparedPlacementNumber, true)
			f.reportSource()
			if !named {
				delete(f.body["attempts"].([]map[string]any)[0]["report"].(map[string]any), "pull_request")
			}
			f.importWorkflow(t, 1)
			if got, read := f.readAddresses(t, f.daemon, ""); got != (importedAddresses{}) {
				t.Errorf("the daemon reads %+v in a repository hidden from it: %s", got, read.Body)
			}
			confirm(t, f, "1", f.binding(t), http.StatusConflict)
			f.launchCount(t, 0)
		})
	}
}

func TestWorkflowPullVisibilityAPlansUnknownPullWaitsWithoutAPreparedLaunch(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			f := newPreparedPlacementFixture(t)
			delete(f.queued, "prepared_placement")
			if hidden {
				f.hidePull(t, preparedFixtureRepo, preparedPlacementNumber, false)
			}
			f.importWorkflow(t, 1)
			launch := "/runs/" + f.attempt + "/launches/1"
			wantStatus(t, "refuse the plan's number before Dispatch reads it", f.call(t, http.MethodPut, launch, f.daemon, f.binding(t)), http.StatusConflict)
			f.launchCount(t, 0)
			f.observePull(t, preparedFixtureRepo, preparedFixtureHead, "open", &f.issue.Key, true)
			seedExec(t, f.database, "bind the pull to its task", `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ($1, $2, $3, $4)`,
				preparedFixtureRepo, preparedPlacementNumber, f.issue.Key, "default/"+preparedPlacementTask)
			wantStatus(t, "confirm it afterwards", f.call(t, http.MethodPut, launch, f.daemon, f.binding(t)), http.StatusOK)
			f.launchCount(t, 1)
		})
	}
}

func TestWorkflowPullVisibilityHiddenFailureReachesOnlyTheDaemonsThatRepairIt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask())
	setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	taker, team := activeTaskTeam(t, f.routeTour)
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "outside team takes the join", f.call(t, http.MethodPost,
		"/tasks/join/take", taker.daemon, outsideTaskTakeBody(taker.issue.Key, team, f.revision(t, "join"), settlementRepo, "joiner")), http.StatusOK))
	worker := taker.worker(t, "session-hidden-failure-joiner")
	binding := uuid.NewString()
	wantStatus(t, "confirm the join", f.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+durableReportBind, taker.daemon, map[string]any{
		"team_run": team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": settlementRepo, "pull_request": settlementPull, "revision": taskWorkflowHead,
		"readiness_revision": f.launchRevision(t, grant.Attempt),
	}), http.StatusOK)
	f.reportFor(t, grant.Attempt, binding, worker, report.Facts{Summary: "Joined the work", Verdict: "pass", Commit: taskWorkflowHead})
	seedExec(t, f.database, "bind the pull to the join", `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
		select repo, number, issue_key, $3, head_ref, pull_repository_id, pull_request_id
		from pull_request_heads where repo = $1 and number = $2`,
		settlementRepo, settlementPull, taskSlotIn(t, f.workflow(t), "join").Key)
	const log, job = "https://example.invalid/runs/123/job/456", "Linux / concealed-build"
	failure := failedBuild()
	failure.ciResult, failure.ciLogURL, failure.ciJobName = "provider-run-456", log, job
	f.publishAt(t, taskWorkflowHead, nil, failure)
	full := f.workflow(t)
	fix := taskSlotIn(t, full, "join").Attempt
	if len(full.CIFailures) != 1 || full.CIFailures[0].Fix != fix || fix == grant.Attempt {
		t.Fatalf("the failure opened no repair under the outside team: %+v", full.CIFailures)
	}
	want := full.CIFailures[0]
	if want.Check != "build" || want.Repository != settlementRepo || want.Head != taskWorkflowHead ||
		want.JobName == nil || *want.JobName != job || want.LogURL == nil || *want.LogURL != log {
		t.Fatalf("the stored failure lacks one of the daemon's five fields: %+v", want)
	}
	f.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		return workflowPullSight{Hidden: []workflowstore.PullReference{{Repository: settlementRepo, Number: settlementPull}}}, nil
	}
	t.Cleanup(func() { f.served.workflowPullVisibility = nil })
	uninvolved := outageByItsDaemon(t, f.routeTour, f.project(t), nil).As
	read := func(t *testing.T, caller tourCaller) (issueWorkflowSnapshot, string) {
		t.Helper()
		response := wantStatus(t, "read the workflow with the pull hidden", f.serve(f.requestFor(t, http.MethodGet, "/workflow", caller, nil)), http.StatusOK)
		body := response.Body.String()
		return decodeBody[issueWorkflowSnapshot](t, response), body
	}
	for _, test := range []struct {
		name    string
		caller  tourCaller
		repairs bool
	}{
		{"own daemon", f.daemon, true}, {"daemon that holds the repair", taker.daemon, true},
		{"its worker", worker, false}, {"own project's session", f.worker(t, "session-hidden-failure-reader"), false},
		{"person", tourPerson("alice"), false}, {"uninvolved daemon", uninvolved, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			answer, body := read(t, test.caller)
			if test.repairs {
				if !reflect.DeepEqual(answer.CIFailures, []report.TaskCIFailure{want}) {
					t.Fatalf("failures = %+v, want %+v", answer.CIFailures, want)
				}
				if len(answer.PullRequests) != 1 || !answer.PullRequests[0].HiddenFromProject || answer.PullRequests[0].Number != settlementPull ||
					!reflect.DeepEqual(answer.Checks, full.Checks) || len(full.Checks) != 1 {
					t.Fatalf("the repair's daemon lacks its marked pull or that pull's checks: pulls %+v, checks %+v, want %+v", answer.PullRequests, answer.Checks, full.Checks)
				}
				return
			}
			if len(answer.CIFailures)+len(answer.PullRequests)+len(answer.Checks) != 0 || strings.Contains(body, log) || strings.Contains(body, job) {
				t.Fatalf("reader got the hidden pull or its failure: %s", body)
			}
		})
	}
	seedExec(t, f.database, "end the outside team's custody", `update workflow_task_slots set attempt = null
		where issue_key = $1 and attempt = $2::uuid`, f.issue.Key, fix)
	if answer, body := read(t, taker.daemon); len(answer.CIFailures)+len(answer.PullRequests)+len(answer.Checks) != 0 || strings.Contains(body, log) {
		t.Fatalf("daemon kept the pull or its failure after its team lost the repair: %s", body)
	}
}

func TestWorkflowPullVisibilityOpeningPullUsesOnlyOwnDaemonUntilFirstPlan(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repository = "acme/widgets"
	const number = 73
	rig.serveRepositoryRead(repository)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repository)
	hidden := defaultDependencyIssue(t, rig.routeTour)
	makeSightProjectPrivate(t, rig.routeTour, legionProjectOf(hidden.issue.Key))
	serveOriginalPullWithBody(t, rig, http.StatusOK, repository, "Also fixes "+hidden.issue.Key)
	created := keyedRequest(t, rig.handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": legionProjectOf(rig.issue.Key), "title": "Imported work", "external": "https://github.com/acme/widgets/pull/73", "force": true,
	}, "alice", uuid.NewString())
	rig.issue.Key = decodeBody[model.Issue](t, wantStatus(t, "import a pull that also names a hidden issue", created, http.StatusCreated)).Key
	seedExec(t, rig.database, "attribute the opening pull to the hidden issue", `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete, event_at, checked_at)
		values ($1, $2, $4, 'deps/x', 'main', 'open', $3, true, now(), now())
		on conflict (repo, number) do update set issue_key = excluded.issue_key, attribution_complete = true`, repository, number, hidden.issue.Key, taskWorkflowHead)
	sourceHidden := false
	rig.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		pulls := []workflowstore.PullReference{{Repository: repository, Number: number}}
		if sourceHidden {
			return workflowPullSight{SourceHidden: pulls}, nil
		}
		return workflowPullSight{Hidden: pulls}, nil
	}
	t.Cleanup(func() { rig.served.workflowPullVisibility = nil })
	session := rig.worker(t, "session-opening-cut")
	foreign := outageByItsDaemon(t, rig.routeTour, rig.project(t), nil).As
	for _, test := range []struct {
		name   string
		caller tourCaller
		own    bool
	}{
		{"own daemon", rig.daemon, true}, {"same project session", session, false},
		{"importer", tourPerson("alice"), false}, {"foreign daemon", foreign, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := wantStatus(t, "read hidden opening pull", rig.call(t, http.MethodGet, "/workflow", test.caller, nil), http.StatusOK)
			answer := decodeBody[issueWorkflowSnapshot](t, response)
			if test.own {
				if answer.OpeningPullRequest == nil || answer.OpeningPullRequest.Repository != repository || answer.OpeningPullRequest.Number != number ||
					len(answer.PullRequests) != 1 || !answer.PullRequests[0].HiddenFromProject || answer.PullRequests[0].Head != taskWorkflowHead {
					t.Fatalf("own daemon cannot plan from the marked opening pull: %s", response.Body)
				}
				if strings.Contains(response.Body.String(), hidden.issue.Key) {
					t.Fatalf("own daemon got the hidden issue: %s", response.Body)
				}
			} else {
				assertBareOpeningPull(t, response.Body.Bytes())
			}
		})
	}
	sourceHidden = true
	assertBareOpeningPull(t, wantStatus(t, "repository denial defeats the opening exception",
		rig.call(t, http.MethodGet, "/workflow", rig.daemon, nil), http.StatusOK).Body.Bytes())
	sourceHidden = false
	rig.setPlan(t, graphTask("work"))
	assertBareOpeningPull(t, wantStatus(t, "the first non-binding plan ends the opening exception",
		rig.call(t, http.MethodGet, "/workflow", rig.daemon, nil), http.StatusOK).Body.Bytes())
}

func assertBareOpeningPull(t *testing.T, body []byte) {
	t.Helper()
	var answer struct {
		OpeningPullRequest json.RawMessage            `json:"opening_pull_request"`
		OpeningReference   map[string]json.RawMessage `json:"opening_github_reference"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	if string(answer.OpeningPullRequest) != "null" || len(answer.OpeningReference) != 1 || string(answer.OpeningReference["kind"]) != `"pull_request"` {
		t.Fatalf("hidden opening pull lost its bare reference or kept an address: %s", body)
	}
}

func TestWorkflowPullVisibilityTakeEchoKeepsSavedEvidence(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work")
	task := graphTask("work")
	task["repository"] = "example/producer"
	wantStatus(t, "select producer repository", tour.serve(producer.selection(t, uuid.NewString(), 2, task)), http.StatusOK)
	wantStatus(t, "select a visible dependency", tour.serve(consumer.selection(t, uuid.NewString(), 2, graphTask("work", producer.need("work")))), http.StatusOK)
	team := uuid.NewString()
	sourcePath := selectedDependencyTaskPath(t, producer, "work")
	grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the producer", producer.call(t, http.MethodPost, "/tasks/"+sourcePath+"/take",
		producer.daemon, takeTaskBody(team, uuid.NewString(), producer.revision(t, "work"))), http.StatusOK))
	worker := producer.worker(t, "session-cut-producer")
	binding := producer.confirm(t, grant.Attempt, team, worker)
	wantStatus(t, "report the producer result", producer.submit(t, grant.Attempt, binding, worker,
		report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	full := taskSlotIn(t, *readDependencyWorkflow(t, consumer.taskWorkflowRig).TaskWorkflow, "work").DependencyInputs
	if len(full) != 1 {
		t.Fatalf("producer left no dependency evidence: %+v", full)
	}
	seedExec(t, tour.database, "name the dependency revision's hidden pull", `insert into pull_request_heads
		(repo, number, issue_key, head_sha, head_ref, base_ref, state, merge_commit_sha)
		values ('example/producer', 931847, $1, $2, 'dependency', 'main', 'open', '')`, producer.issue.Key, taskWorkflowHead)
	hide := true
	tour.served.workflowPullVisibility = func(context.Context, store.Queryer, model.Viewer, []workflowstore.PullReference) (workflowPullSight, error) {
		if hide {
			return workflowPullSight{Hidden: []workflowstore.PullReference{{Repository: "example/producer", Number: 931847}}}, nil
		}
		return workflowPullSight{}, nil
	}
	t.Cleanup(func() { tour.served.workflowPullVisibility = nil })
	limited := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the caller's dependency list",
		consumer.call(t, http.MethodGet, "/workflow", consumer.daemon, nil), http.StatusOK))
	slot := taskSlotIn(t, *limited.TaskWorkflow, "work")
	if !slot.Ready || len(slot.DependencyInputs) != 0 {
		t.Fatalf("limited read changed readiness or kept hidden input: %+v", slot)
	}
	body := takeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
	body["dependency_inputs"] = slot.DependencyInputs
	path := "/tasks/" + selectedDependencyTaskPath(t, consumer, "work") + "/take"
	taken := decodeBody[taskTakeResult](t, wantStatus(t, "echo the limited answer unchanged",
		consumer.call(t, http.MethodPost, path, consumer.daemon, body), http.StatusOK))
	var saved []report.TaskDependencyResult
	if err := tour.database.Pool.QueryRow(t.Context(), `select task->'dependency_inputs' from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		consumer.issue.Key, taken.Attempt).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(saved, full) {
		t.Fatalf("take saved %+v, want the full evidence %+v", saved, full)
	}
	hide = false
	replay := decodeBody[taskTakeResult](t, wantStatus(t, "replay the same list after it becomes visible",
		consumer.call(t, http.MethodPost, path, consumer.daemon, body), http.StatusOK))
	if replay.Attempt != taken.Attempt {
		t.Fatalf("replay returned %s, want %s", replay.Attempt, taken.Attempt)
	}
	body["dependency_inputs"] = full
	wantStatus(t, "replay with the saved full list", consumer.call(t, http.MethodPost, path, consumer.daemon, body), http.StatusOK)
	changed := slices.Clone(full)
	changed[0].Revision = "changed"
	body["dependency_inputs"] = changed
	wantStatus(t, "refuse a changed visible entry", consumer.call(t, http.MethodPost, path, consumer.daemon, body), http.StatusConflict)
}

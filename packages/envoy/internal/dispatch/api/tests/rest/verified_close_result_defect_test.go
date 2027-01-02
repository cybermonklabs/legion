//go:build testhooks

package rest_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestVerifiedCloseRecognizesOnlyAnExactLateCheckResultAsAPlanDefect(t *testing.T) {
	for _, tc := range []struct {
		name, project string
		verified      bool
		retract       bool
		childRecords  bool
		private       string
	}{
		{name: "verified close", project: "VCRF", verified: true},
		{name: "verified close with inherited child result", project: "VCRC", verified: true, childRecords: true},
		{name: "verified close with the result of a child that the closer does not see", project: "VCRH", verified: true, childRecords: true, private: "VCRI"},
		{name: "ordinary close", project: "VCRO"},
		{name: "retracted result", project: "VCRX", verified: true, retract: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewCloseRig(t, tc.project)
			apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
			recordingIssue := rig.Issue
			if tc.childRecords {
				childProject := rig.Project
				if tc.private != "" {
					childProject = tc.private
					apitest.WantStatus(t, "create the child's project", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects",
						map[string]string{"key": tc.private, "name": "Private"}, "alice"), http.StatusCreated)
				}
				child := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the child that records on the root's check",
					apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
						map[string]any{"project": childProject, "title": "Child records the inherited check", "parent": rig.Issue}, "alice"),
					http.StatusCreated))
				recordingIssue = child.Key
				rig.PatchDone(t, recordingIssue)
			}
			verification := rig.Verification(t, apitest.CloseDocumentCheck)
			apitest.ApproveVersion(t, rig.Handler, verification, "alice", 1)
			rig.Record(t, "d1", "pass", apitest.MergeCommit)
			if tc.verified {
				testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
			} else {
				rig.PatchDone(t, rig.Issue)
			}
			late := apitest.DecodeBody[results.CheckResultRecordedForTest](t, apitest.WantStatus(t, "record the exact failure while closed",
				testserver.RecordResult(t, rig.StepHandler(t), recordingIssue, apitest.ResultBody("d1", "fail", apitest.MergeCommit, map[string]any{"observed": "The published handover was wrong."})), http.StatusCreated)).Result
			if late.ID == "" || rig.Status(t) != "done" {
				t.Fatalf("the exact failure should be stored with the root still closed: %+v", late)
			}
			if tc.childRecords {
				var recording, owner string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select issue_key, check_issue_key from check_results where id = $1`, late.ID).Scan(&recording, &owner); err != nil ||
					recording != recordingIssue || owner != rig.Issue {
					t.Fatalf("late result recorded on %q for %q, want child %s and root %s: %v", recording, owner, recordingIssue, rig.Issue, err)
				}
			}
			if tc.retract {
				apitest.WantStatus(t, "retract the exact late failure", apitest.RetractAsPerson(t, rig.Handler, late.ID, "The stand-in was pointed at the wrong document."), http.StatusCreated)
			}
			apitest.WantStatus(t, "a person reopens the same issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue,
				map[string]any{"status": "todo"}, "alice"), http.StatusOK)
			updatedCheck := strings.Replace(apitest.CloseDocumentCheck, "The trunk carries the document.", "The trunk carries the signed handover instructions.", 1)
			if updated := rig.Verification(t, updatedCheck); updated != verification {
				t.Fatalf("the newer check version was not written to Verification %s: %s", verification, updated)
			}
			apitest.ApproveVersion(t, rig.Handler, verification, "alice", 2)
			apitest.WantStatus(t, "record a new pass after reopening", testserver.RecordResult(t, rig.StepHandler(t), rig.Issue, apitest.ResultBody("d1", "pass", apitest.MergeCommit,
				map[string]any{"observed": "The approved check now passes."})), http.StatusCreated)
			rig.PassStands(t, "d1", model.PassStandsYes)

			system, requests := rig.Handler, testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/issues/{key}/close", "PUT /api/v2/issues/{key}/plans/{id}")
			daemonState := func() issues.IssueCloseStateForTest {
				t.Helper()
				state := rig.CloseState(t, rig.Daemon)
				rig.Handler = requests
				if of := rig.CloseState(t, rig.Daemon); !reflect.DeepEqual(of, state) {
					t.Fatalf("on a request pool the daemon reads the close state %+v, want the system pool's %+v", of, state)
				}
				rig.Handler = system
				return state
			}
			keys, says := []string{late.ID}, late.ID
			if tc.private != "" {
				apitest.SeedExec(t, rig.Database, "make the child's project private", `update projects set visibility = 'private' where key = $1`, tc.private)
				keys, says = []string{}, "at least one defect of another project still needs tasks"
				if state := rig.CloseState(t, testserver.TourPerson("alice")); !slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
					return blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Equal(blocker.Keys, []string{late.ID})
				}) {
					t.Fatalf("a person who sees the child reads the blockers %+v, want the late result %s", state.Blockers, late.ID)
				}
			}
			state := daemonState()
			open := slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
				return blocker.Rule == apicode.CloseDefectOpen.Name() && blocker.Count == len(keys) && slices.Equal(blocker.Keys, keys)
			})
			if open != (tc.verified && !tc.retract) {
				t.Fatalf("close basis returned %+v for late result %s, want open=%t", state.Blockers, late.ID, tc.verified && !tc.retract)
			}
			if tc.verified && !tc.retract {
				request, revision := uuid.NewString(), rig.Revision(t)
				refused := rig.Close(t, rig.Daemon, request, revision)
				testserver.WantCloseRefused(t, refused, apicode.CloseDefectOpen, says)
				if state := rig.CloseState(t, rig.Daemon); state.Request == nil || !strings.Contains(state.Request.Reason, says) ||
					strings.Contains(refused.Body.String()+state.Request.Reason, late.ID) != (tc.private == "") {
					t.Fatalf("the refused close answers %s and stays as %+v, want %q in both, and the late result %s only where the closer sees it", refused.Body, state.Request, says, late.ID)
				}
				listed := rig.Issue + " stays open: its defects " + late.ID + " still need tasks. Every task naming a defect must be delivered or cancelled with a recorded reason."
				apitest.SeedExec(t, rig.Database, "keep the refusal as an older build stored it", `update issue_close_requests set children = '[]', reason = $2 where request_id::text = $1`, request, listed)
				again, state := rig.Close(t, rig.Daemon, request, revision), daemonState()
				testserver.WantCloseRefused(t, again, apicode.CloseDefectOpen, says)
				if again.Body.String() != refused.Body.String() || state.Request == nil || state.Request.Reason != apitest.DecodeBody[struct{ Reason string }](t, refused).Reason {
					t.Errorf("the refusal of an older build repeats as %s and reads as %+v, want the refusal %s", again.Body, state.Request, refused.Body)
				}
				if state := rig.CloseState(t, testserver.TourPerson("alice")); state.Request == nil || state.Request.Reason != listed {
					t.Errorf("a person who sees the late result reads the older refusal %+v, want %q", state.Request, listed)
				}
			}
			rig.Handler = requests
			plan := rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("fix", map[string]any{"fixes_defect": late.ID})}})
			if tc.verified {
				selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select work for the exact result receipt", plan, http.StatusOK))
				if len(selected.Tasks) != 1 || selected.Tasks[0].FixesDefect != late.ID {
					t.Fatalf("selected plan lost its result-bound defect: %+v", selected.Tasks)
				}
			} else {
				testserver.WantCloseError(t, plan, apicode.PlanInput)
			}
		})
	}
}

func TestAPlanThatFixesACheckResultNamesItsUnloadableVerification(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "VCRU")
	verification := rig.Verification(t, apitest.CloseDocumentCheck)
	failed := apitest.DecodeBody[results.CheckResultRecordedForTest](t, apitest.WantStatus(t, "record the failure that the plan fixes",
		testserver.RecordResult(t, rig.StepHandler(t), rig.Issue, apitest.ResultBody("d1", "fail", apitest.MergeCommit, map[string]any{"observed": "The published handover was wrong."})), http.StatusCreated)).Result
	documents, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(rig.Served).Docs)
	if !ok {
		t.Fatalf("the rig's document service is a %T, want *docs.Service", api.ServerDepsForTest(rig.Served).Docs)
	}
	testserver.AwaitSettled(t, rig.Database, verification)
	testserver.MakeDocumentUnloadable(t, testserver.RepairFixture{Handler: rig.Handler, Database: rig.Database, Documents: documents}, verification)

	plan := rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("fix", map[string]any{"fixes_defect": failed.ID})}})
	if code, _ := testserver.RefusalOf(t, plan); plan.Code != http.StatusConflict || code != "DOCUMENT_UNLOADABLE" {
		t.Fatalf("put a plan that fixes a failed result of an unloadable verification document: status=%d body=%s, want 409 DOCUMENT_UNLOADABLE", plan.Code, plan.Body.String())
	}
}

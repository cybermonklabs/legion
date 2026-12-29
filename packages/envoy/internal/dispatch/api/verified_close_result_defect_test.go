package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestVerifiedCloseRecognizesOnlyAnExactLateCheckResultAsAPlanDefect(t *testing.T) {
	for _, tc := range []struct {
		name, project string
		verified      bool
		retract       bool
		childRecords  bool
	}{
		{name: "verified close", project: "VCRF", verified: true},
		{name: "verified close with inherited child result", project: "VCRC", verified: true, childRecords: true},
		{name: "ordinary close", project: "VCRO"},
		{name: "retracted result", project: "VCRX", verified: true, retract: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newCloseRig(t, tc.project)
			publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
			recordingIssue := rig.issue
			if tc.childRecords {
				child := decodeBody[model.Issue](t, wantStatus(t, "create the child that records on the root's check",
					dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
						map[string]any{"project": rig.project, "title": "Child records the inherited check", "parent": rig.issue}, "alice"),
					http.StatusCreated))
				recordingIssue = child.Key
				rig.patchDone(t, recordingIssue)
			}
			verification := rig.verification(t, closeDocumentCheck)
			approveVersion(t, rig.handler, verification, "alice", 1)
			rig.record(t, "d1", "pass", mergeCommit)
			if tc.verified {
				wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
			} else {
				rig.patchDone(t, rig.issue)
			}
			late := decodeBody[checkResultRecorded](t, wantStatus(t, "record the exact failure while closed",
				recordResult(t, rig.stepHandler(t), recordingIssue, resultBody("d1", "fail", mergeCommit, map[string]any{"observed": "The published handover was wrong."})), http.StatusCreated)).Result
			if late.ID == "" || rig.status(t) != "done" {
				t.Fatalf("the exact failure should be stored with the root still closed: %+v", late)
			}
			if tc.childRecords {
				var recording, owner string
				if err := rig.database.Pool.QueryRow(t.Context(), `select issue_key, check_issue_key from check_results where id = $1`, late.ID).Scan(&recording, &owner); err != nil ||
					recording != recordingIssue || owner != rig.issue {
					t.Fatalf("late result recorded on %q for %q, want child %s and root %s: %v", recording, owner, recordingIssue, rig.issue, err)
				}
			}
			if tc.retract {
				wantStatus(t, "retract the exact late failure", retractAsPerson(t, rig.handler, late.ID, "The stand-in was pointed at the wrong document."), http.StatusCreated)
			}
			wantStatus(t, "a person reopens the same issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue,
				map[string]any{"status": "todo"}, "alice"), http.StatusOK)
			updatedCheck := strings.Replace(closeDocumentCheck, "The trunk carries the document.", "The trunk carries the signed handover instructions.", 1)
			if updated := rig.verification(t, updatedCheck); updated != verification {
				t.Fatalf("the newer check version was not written to Verification %s: %s", verification, updated)
			}
			approveVersion(t, rig.handler, verification, "alice", 2)
			wantStatus(t, "record a new pass after reopening", recordResult(t, rig.stepHandler(t), rig.issue, resultBody("d1", "pass", mergeCommit,
				map[string]any{"observed": "The approved check now passes."})), http.StatusCreated)
			rig.passStands(t, "d1", model.PassStandsYes)

			state := rig.closeState(t, rig.daemon)
			open := slices.ContainsFunc(state.Blockers, func(blocker issueCloseBlocker) bool {
				return blocker.Rule == apicode.CloseDefectOpen.Name() && slices.Equal(blocker.Keys, []string{late.ID})
			})
			if open != (tc.verified && !tc.retract) {
				t.Fatalf("close basis returned %+v for late result %s, want open=%t", state.Blockers, late.ID, tc.verified && !tc.retract)
			}
			if tc.verified && !tc.retract {
				wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDefectOpen, late.ID)
			}
			plan := rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{closeTask("fix", map[string]any{"fixes_defect": late.ID})}})
			if tc.verified {
				selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select work for the exact result receipt", plan, http.StatusOK))
				if len(selected.Tasks) != 1 || selected.Tasks[0].FixesDefect != late.ID {
					t.Fatalf("selected plan lost its result-bound defect: %+v", selected.Tasks)
				}
			} else {
				wantCloseError(t, plan, apicode.PlanInput)
			}
		})
	}
}

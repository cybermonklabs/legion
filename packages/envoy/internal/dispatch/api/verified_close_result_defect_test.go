package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
				recordResult(t, rig.handler, recordingIssue, resultBody("d1", "fail", mergeCommit, map[string]any{"observed": "The published handover was wrong."})), http.StatusCreated)).Result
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
			wantStatus(t, "record a new pass after reopening", recordResult(t, rig.handler, rig.issue, resultBody("d1", "pass", mergeCommit,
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

func TestVerifiedCloseBlocksOnlyOnTheNewLateDefectAfterASecondDelivery(t *testing.T) {
	work := newTaskWorkflowRig(t)
	work.holdSettlementRepository(t)
	f := taskSettlementFixture{taskWorkflowRig: work, team: uuid.NewString()}
	rig := closeRig{routeTour: work.routeTour, project: legionProjectOf(work.issue.Key), issue: work.issue.Key, daemon: work.daemon}
	publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})

	const firstPull, secondPull = 70, 71
	const firstMerge, secondMerge = mergeCommit, afterMergeM
	repoPath := "/repos/" + closeRepo
	for _, sha := range []string{taskWorkflowHead, newHeadCommit, firstMerge, secondMerge} {
		f.github.answer(http.MethodGet, repoPath+"/commits/"+sha, func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, map[string]string{"sha": sha})
		})
	}
	serveCompare := func(base, head, status string) {
		f.github.answer(http.MethodGet, repoPath+"/compare/"+base+"..."+head, func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, map[string]string{"status": status})
		})
	}
	serveCompare(firstMerge, secondMerge, "ahead")
	serveCompare(secondMerge, firstMerge, "behind")
	serveCompare("main", taskWorkflowHead, "diverged")
	serveCompare("main", newHeadCommit, "diverged")
	serveCompare(taskWorkflowHead, firstMerge, "diverged")
	serveCompare(newHeadCommit, secondMerge, "diverged")

	observePull := func(number int, head, merge string) {
		t.Helper()
		at := databaseNow(t, rig.database.Pool)
		branch := fmt.Sprintf("legion/%s-%d", rig.issue, number)
		pull := withTestPullIDs(delivery.PullRequestHead{
			Repo: closeRepo, Number: number, HeadSHA: head, HeadRef: branch, BaseRef: "main",
			State: "open", IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true,
			Title: rig.issue + ": deliver the change", URL: fmt.Sprintf("https://github.com/%s/pull/%d", closeRepo, number),
			VerifiedHeadRepository: closeRepo, EventAt: &at, CheckedAt: &at,
		})
		answer := afterMergePull(rig.issue, number, head, branch, "main", merge, at.Format(time.RFC3339Nano))
		answer["updated_at"] = at.Format(time.RFC3339Nano)
		if merge == "" {
			answer["state"], answer["merged"] = "open", false
			delete(answer, "merged_at")
		} else {
			pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
			serveCompare("main", merge, "identical")
			if number == secondPull {
				serveCompare("main", firstMerge, "behind")
			}
			f.github.answer(http.MethodGet, repoPath+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
				WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": merge}})
			})
		}
		f.github.answer(http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath, number), func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, answer)
		})
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, pull); err != nil {
			t.Fatalf("observe pull request #%d as %s: %v", number, pull.State, err)
		}
		if merge != "" {
			var finalized delivery.PullRequestFinalizedEventPayload
			want := delivery.PullRequestFinalizedEventPayload{
				Repository: closeRepo, Number: number, Head: head, Merge: merge, State: "merged", Base: "main", Protected: true,
			}
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select payload from events where issue_key = $1 and type = $2 and payload->>'number' = $3::text`,
				rig.issue, delivery.FinalizedEventType, fmt.Sprint(number)).Scan(&finalized); err != nil || finalized != want {
				t.Fatalf("finalization of #%d = %+v, want %+v: %v", number, finalized, want, err)
			}
		}
	}
	const check = "d1"
	checkWords := func(words string) string { return checkStatesBlock(check, `when="after_merge"`, words) }
	verification := rig.verification(t, checkWords("The handover instructions are published."))
	approveVersion(t, rig.handler, verification, "alice", 1)
	passAt := func(merge string) {
		t.Helper()
		pass := recordAfterMerge(t, rig.handler, rig.issue, check, "", "pass", merge)
		standing := readAfterMerge(t, rig.handler, rig.issue)[check]
		wantBases(t, "the approved check at the current merge", standing, branchBasis("main", merge))
		wantStands(t, "the approved check at the current merge", standing.PassStands, model.PassStandsYes, "", []string{pass}, merge)
	}
	lateFailure := func(merge, observation string) string {
		t.Helper()
		result := decodeBody[checkResultRecorded](t, wantStatus(t, "record the exact failure after verified close",
			recordResult(t, rig.handler, rig.issue, resultBody(check, "fail", merge, map[string]any{
				"role": "", "failed": 1, "observed": observation,
			})), http.StatusCreated)).Result
		if result.ID == "" || rig.status(t) != "done" {
			t.Fatalf("the late failure must be stored without reopening the issue: %+v", result)
		}
		return result.ID
	}
	reopenWithPass := func(version int, words, merge string) {
		t.Helper()
		reopened := decodeBody[model.Issue](t, wantStatus(t, "a person reopens the issue",
			dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue, map[string]any{"status": "todo"}, "alice"), http.StatusOK))
		if reopened.Key != rig.issue || reopened.Status != "todo" {
			t.Fatalf("reopen returned %s at %s, want the same issue %s at todo", reopened.Key, reopened.Status, rig.issue)
		}
		if updated := rig.verification(t, checkWords(words)); updated != verification {
			t.Fatalf("updated Verification = %s, want the original artifact %s", updated, verification)
		}
		approveVersion(t, rig.handler, verification, "alice", version)
		passAt(merge)
	}
	requireOnlyDefect := func(receipt string) {
		t.Helper()
		state := rig.closeState(t, rig.daemon)
		if state.State != "open" || len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseDefectOpen.Name() ||
			state.Blockers[0].Count != 1 || !slices.Equal(state.Blockers[0].Keys, []string{receipt}) {
			t.Fatalf("close state is %s with blockers %+v, want only the open defect %s", state.State, state.Blockers, receipt)
		}
	}

	observePull(firstPull, taskWorkflowHead, firstMerge)
	passAt(firstMerge)
	firstClose := wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	firstLate := lateFailure(firstMerge, "The published handover is missing its sign-off.")
	reopenWithPass(2, "The published handover includes its sign-off.", firstMerge)
	requireOnlyDefect(firstLate)

	const fix = "fix-1"
	fixTask := closeTask(fix, map[string]any{"fixes_defect": firstLate, "merges": true})
	plan := uuid.NewString()
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select fix-1 for the first late failure",
		rig.putPlan(t, plan, map[string]any{"tasks": []any{fixTask}}), http.StatusOK))
	if selected.ID != plan || len(selected.Tasks) != 1 || selected.Tasks[0].ID != fix || selected.Tasks[0].FixesDefect != firstLate {
		t.Fatalf("selected plan = %+v, want plan %s with %s bound to %s", selected, plan, fix, firstLate)
	}
	observePull(secondPull, newHeadCommit, "")
	attempt := f.take(t, fix, f.team)
	worker := f.worker(t, "session-fix-1")
	binding := uuid.NewString()
	wantStatus(t, "confirm fix-1 on pull request #71", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+durableReportBind, f.daemon, map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": closeRepo, "pull_request": secondPull, "revision": newHeadCommit, "readiness_revision": f.launchRevision(t, attempt),
	}), http.StatusOK)
	fixReport := f.reportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Added the missing handover sign-off.", Commit: newHeadCommit, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: closeRepo, Number: secondPull},
	})
	if pending := taskAttemptIn(t, f.workflow(t), attempt); pending.Delivered {
		t.Fatalf("fix-1 was marked delivered while its pull request #71 was still open: %+v", pending)
	}
	observePull(secondPull, newHeadCommit, secondMerge)
	passAt(secondMerge)
	secondClose := wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	if secondClose.Revision <= firstClose.Revision || rig.events(t, "issue.closed") != 2 {
		t.Fatalf("want two distinct verified closes in order, got %+v and %+v", firstClose, secondClose)
	}
	secondLate := lateFailure(secondMerge, "The signed handover omits the recovery instructions.")
	if secondLate == firstLate {
		t.Fatalf("the second protected delivery's failure reused the first receipt %s", firstLate)
	}
	reopenWithPass(3, "The signed handover includes recovery instructions.", secondMerge)
	requireOnlyDefect(secondLate)
	refusal := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.CloseDefectOpen, secondLate)
	if strings.Contains(refusal.Reason, firstLate) {
		t.Fatalf("the close refusal lists the settled first defect %s: %s", firstLate, refusal.Reason)
	}

	for _, late := range []struct {
		id, merge string
		version   int
		close     int64
	}{
		{firstLate, firstMerge, 1, firstClose.Revision},
		{secondLate, secondMerge, 2, secondClose.Revision},
	} {
		var seq int64
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select event_seq from check_results where id = $1 and issue_key = $2 and check_issue_key = $2
			and check_artifact_id = $3 and check_block_id = $4 and check_version = $5 and commit_sha = $6 and verdict = 'fail'`,
			late.id, rig.issue, verification, check, late.version, late.merge).Scan(&seq); err != nil ||
			seq <= late.close || late.id == firstLate && seq >= secondClose.Revision {
			t.Fatalf("late receipt %s on check %s version %d at %s has sequence %d, want after its close %d and before any later close: %v",
				late.id, check, late.version, late.merge, seq, late.close, err)
		}
	}
	saved, savedPlan := f.workflowWithPlan(t)
	delivered := taskAttemptIn(t, saved, attempt)
	pull := saved.ReportedPull(&delivered)
	if savedPlan != plan || delivered.Definition.FixesDefect != firstLate ||
		!delivered.Delivered || delivered.Report == nil || delivered.Report.ID != fixReport.ID || delivered.Report.Commit != newHeadCommit ||
		pull == nil || pull.Number != secondPull || pull.Repository != closeRepo || pull.Head != newHeadCommit || pull.Merge != secondMerge || !pull.Protected {
		t.Fatalf("saved plan %s, fix-1 %+v, pull %+v: want the original binding to %s delivered by protected pull request #71", savedPlan, delivered, pull, firstLate)
	}
	continuation := uuid.NewString()
	both := decodeBody[model.PlanRecord](t, wantStatus(t, "keep fix-1 and select fix-2 for the separate new defect",
		rig.putPlan(t, continuation, map[string]any{"tasks": []any{fixTask, closeTask("fix-2", map[string]any{"fixes_defect": secondLate, "merges": true})}}),
		http.StatusOK))
	if both.ID != continuation || len(both.Tasks) != 2 || both.Tasks[0].ID != fix || both.Tasks[0].FixesDefect != firstLate ||
		both.Tasks[1].ID != "fix-2" || both.Tasks[1].FixesDefect != secondLate {
		t.Fatalf("continuation plan = %+v, want to keep %s bound to %s and add fix-2 bound to %s", both, fix, firstLate, secondLate)
	}
	state := rig.closeState(t, rig.daemon)
	if len(state.Blockers) != 2 || state.Blockers[0].Rule != apicode.CloseDeliveryMissing.Name() ||
		!slices.Equal(state.Blockers[0].Keys, []string{"fix-2"}) || state.Blockers[1].Rule != apicode.CloseDefectOpen.Name() ||
		!slices.Equal(state.Blockers[1].Keys, []string{secondLate}) {
		t.Fatalf("after selecting both bindings, blockers = %+v, want only fix-2's missing delivery and defect %s", state.Blockers, secondLate)
	}
}

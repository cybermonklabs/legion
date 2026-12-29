package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestDirectTaskStopRetiresOnlyItsRecordedEnd(t *testing.T) {
	for _, test := range []struct {
		name     string
		endFirst bool
	}{
		{name: "end-before-stop", endFirst: true},
		{name: "end-after-stop"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.take(t, "work", team)
			worker := rig.worker(t, "session-direct-stop")
			binding := rig.confirm(t, attempt, team, worker)
			const stopPath = "/tasks/work/release/stop"
			executionPath := "/runs/" + attempt + "/launches/1/execution"
			stop := report.TaskCloseInput{TeamRun: team, Attempt: attempt}
			end := report.LaunchExecution{TeamRun: team, BindingID: binding}
			recordEnd := func() {
				t.Helper()
				end.EndedAt = new(time.Now().UTC().Truncate(time.Microsecond))
				wantStatus(t, "record the exact process end", rig.call(t, http.MethodPut, executionPath, rig.daemon, end), http.StatusOK)
			}
			before := *readDependencyWorkflow(t, rig).TaskWorkflow
			wantStatus(t, "a person cannot declare a daemon stop", rig.call(t, http.MethodPost, stopPath, tourPerson("alice"), stop), http.StatusForbidden)
			wrongTeam := stop
			wrongTeam.TeamRun = uuid.NewString()
			wantStatus(t, "a different team cannot close the attempt", rig.call(t, http.MethodPost, stopPath, rig.daemon, wrongTeam), http.StatusConflict)
			if got := readDependencyWorkflow(t, rig).Revision; got != before.Revision {
				t.Fatalf("a refused stop advanced the issue revision from %d to %d", before.Revision, got)
			}
			if test.endFirst {
				recordEnd()
				observed := *readDependencyWorkflow(t, rig).TaskWorkflow
				launch := directStopTestLaunch(t, observed, attempt)
				if launch.Retired || launch.EndResult != "" || launch.EndedAt == nil || !launch.EndedAt.Equal(*end.EndedAt) {
					t.Fatalf("end alone gave launch %+v, want the observed end without retirement or result", launch)
				}
			}

			closed := decodeBody[report.TaskRelease](t, wantStatus(t, "stop the held attempt",
				rig.call(t, http.MethodPost, stopPath, rig.daemon, stop), http.StatusOK))
			if closed.ClosedAt == nil || closed.ReleaseID == "" {
				t.Fatalf("stop did not close the slot: %+v", closed)
			}
			if test.endFirst {
				if len(closed.Launches) != 0 {
					t.Fatalf("the already-ended launch still requires stopping: %+v", closed.Launches)
				}
			} else {
				if len(closed.Launches) != 1 || closed.Launches[0] != (report.LaunchEnd{Attempt: attempt, Number: 1}) {
					t.Fatalf("stop census = %+v, want the exact launch awaiting its end", closed.Launches)
				}
				pending := *readDependencyWorkflow(t, rig).TaskWorkflow
				launch := directStopTestLaunch(t, pending, attempt)
				if launch.Retired || launch.EndResult != "" || launch.EndedAt != nil {
					t.Fatalf("close alone gave launch %+v, want a live launch without an end or result", launch)
				}
				wrongBinding := report.LaunchExecution{TeamRun: team, BindingID: uuid.NewString(), EndedAt: new(time.Now().UTC())}
				wantStatus(t, "a mismatched binding does not prove the end",
					rig.call(t, http.MethodPut, executionPath, rig.daemon, wrongBinding), http.StatusConflict)
				if got := readDependencyWorkflow(t, rig).Revision; got != pending.Revision {
					t.Fatalf("a refused end advanced the issue revision from %d to %d", pending.Revision, got)
				}
				recordEnd()
			}

			after := *readDependencyWorkflow(t, rig).TaskWorkflow
			slot := taskSlotIn(t, after, "work")
			if slot.Attempt != attempt || slot.TeamRun != team || slot.ClosedAt == nil || !slot.ClosedAt.Equal(*closed.ClosedAt) ||
				slot.ReleaseID != closed.ReleaseID || slot.Ready || slot.LaunchReady || len(after.Attempts) != 1 {
				t.Fatalf("stop did not keep exactly one closed held attempt: slot %+v, %d attempts", slot, len(after.Attempts))
			}
			launch := directStopTestLaunch(t, after, attempt)
			if !launch.Retired || launch.EndResult != "stopped" || launch.EndedAt == nil || !launch.EndedAt.Equal(*end.EndedAt) {
				t.Fatalf("settled launch = %+v, want retired as stopped at %s", launch, end.EndedAt)
			}
			replay := decodeBody[report.TaskRelease](t, wantStatus(t, "replay the stop",
				rig.call(t, http.MethodPost, stopPath, rig.daemon, stop), http.StatusOK))
			if replay.ReleaseID != closed.ReleaseID || replay.ClosedAt == nil || !replay.ClosedAt.Equal(*closed.ClosedAt) || len(replay.Launches) != 0 {
				t.Fatalf("stop replay changed the close or recreated pending work: before %+v, replay %+v", closed, replay)
			}
			wantStatus(t, "replay the exact end", rig.call(t, http.MethodPut, executionPath, rig.daemon, end), http.StatusOK)
			if got := readDependencyWorkflow(t, rig).Revision; got != after.Revision {
				t.Fatalf("an exact replay advanced the issue revision from %d to %d", after.Revision, got)
			}
		})
	}
}

func TestDirectTaskStopDoesNotReleaseOrRetireASuccessor(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-direct-stop-old")
	binding := rig.confirm(t, attempt, team, worker)
	const stopPath, closePath, openPath = "/tasks/work/release/stop", "/tasks/work/release/close", "/tasks/work/release/open"
	stop := report.TaskCloseInput{TeamRun: team, Attempt: attempt}
	closed := decodeBody[report.TaskRelease](t, wantStatus(t, "direct stop",
		rig.call(t, http.MethodPost, stopPath, rig.daemon, stop), http.StatusOK))
	stopped := *readDependencyWorkflow(t, rig).TaskWorkflow
	if slot := taskSlotIn(t, stopped, "work"); slot.Attempt != attempt || slot.ClosedAt == nil || len(stopped.Attempts) != 1 {
		t.Fatalf("the direct stop reopened custody: slot %+v, %d attempts", slot, len(stopped.Attempts))
	}
	wantStatus(t, "separately open the original release with the native binding", rig.call(t, http.MethodPost, openPath, rig.daemon,
		report.TaskOpenInput{TeamRun: team, ReleaseID: closed.ReleaseID, Ended: []report.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}}), http.StatusOK)
	next := rig.take(t, "work", team)
	if next == attempt {
		t.Fatalf("taking after Open returned the old attempt %s", attempt)
	}
	nextBinding := rig.confirm(t, next, team, rig.worker(t, "session-direct-stop-next"))
	wantStatus(t, "the old direct stop cannot close the successor held by the same team",
		rig.call(t, http.MethodPost, stopPath, rig.daemon, stop), http.StatusConflict)
	if slot := taskSlotIn(t, *readDependencyWorkflow(t, rig).TaskWorkflow, "work"); slot.Attempt != next || slot.ClosedAt != nil {
		t.Fatalf("stale stop changed the successor's custody: %+v", slot)
	}

	release := report.TaskCloseInput{TeamRun: team, Attempt: next, ReleaseID: uuid.NewString()}
	ordinary := decodeBody[report.TaskRelease](t, wantStatus(t, "ordinarily close the successor",
		rig.call(t, http.MethodPost, closePath, rig.daemon, release), http.StatusOK))
	if ordinary.ReleaseID != release.ReleaseID || ordinary.ClosedAt == nil {
		t.Fatalf("ordinary close did not hold its release: %+v", ordinary)
	}
	wantStatus(t, "an explicit stop cannot convert an existing ordinary close", rig.call(t, http.MethodPost, stopPath, rig.daemon,
		report.TaskCloseInput{TeamRun: team, Attempt: next}), http.StatusConflict)
	ended := time.Now().UTC().Truncate(time.Microsecond)
	wantStatus(t, "record the successor's ordinary process end", rig.call(t, http.MethodPut, "/runs/"+next+"/launches/1/execution", rig.daemon,
		report.LaunchExecution{TeamRun: team, BindingID: nextBinding, EndedAt: &ended}), http.StatusOK)
	wantStatus(t, "record the old attempt's late exact process end", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1/execution", rig.daemon,
		report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &ended}), http.StatusOK)
	after := *readDependencyWorkflow(t, rig).TaskWorkflow
	oldLaunch, nextLaunch := directStopTestLaunch(t, after, attempt), directStopTestLaunch(t, after, next)
	if !oldLaunch.Retired || oldLaunch.EndResult != "" || oldLaunch.EndedAt == nil || !oldLaunch.EndedAt.Equal(ended) {
		t.Fatalf("late evidence changed the already released launch's result or lost its end: %+v", oldLaunch)
	}
	if nextLaunch.Retired || nextLaunch.EndResult != "" || nextLaunch.EndedAt == nil || !nextLaunch.EndedAt.Equal(ended) {
		t.Fatalf("the ordinary end or late evidence retired the successor or lost its end: %+v", nextLaunch)
	}
	if slot := taskSlotIn(t, after, "work"); slot.Attempt != next || slot.ClosedAt == nil || slot.ReleaseID != ordinary.ReleaseID || len(after.Attempts) != 2 {
		t.Fatalf("late or ordinary end changed successor custody: slot %+v, %d attempts", slot, len(after.Attempts))
	}
	wantStatus(t, "ordinary Open still clears the successor's custody", rig.call(t, http.MethodPost, openPath, rig.daemon,
		report.TaskOpenInput{TeamRun: team, ReleaseID: ordinary.ReleaseID, Ended: ordinary.Launches}), http.StatusOK)
	if slot := taskSlotIn(t, *readDependencyWorkflow(t, rig).TaskWorkflow, "work"); slot.Attempt != "" || slot.ClosedAt != nil {
		t.Fatalf("ordinary Open left successor custody: %+v", slot)
	}
}

func TestOutsideDirectTaskStopWaitsForScopeEnd(t *testing.T) {
	source, taker, team, take := manualOutsideTask(t)
	attempt := take()
	worker := taker.worker(t, "session-outside-direct-stop")
	binding := uuid.NewString()
	launchPath := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "confirm the outside launch", source.call(t, http.MethodPut, launchPath, taker.daemon, report.Binding{
		TeamRun: team, Session: worker.Token, BindingID: binding, ReadinessRevision: source.launchRevision(t, attempt),
	}), http.StatusOK)
	wantStatus(t, "the executing daemon stops the exact outside attempt", source.call(t, http.MethodPost, "/tasks/work/release/stop", taker.daemon,
		report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK)
	at := time.Now().UTC().Truncate(time.Microsecond)
	wantStatus(t, "record only the outside process end", source.call(t, http.MethodPut, launchPath+"/execution", taker.daemon,
		report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &at}), http.StatusOK)
	pending := directStopTestLaunch(t, *readDependencyWorkflow(t, source).TaskWorkflow, attempt)
	if pending.Retired || pending.EndResult != "" || pending.EndedAt == nil || pending.ScopeEndedAt != nil {
		t.Fatalf("the process observation settled outside custody: %+v", pending)
	}
	wantStatus(t, "record the exact outside scope end", source.call(t, http.MethodPut, launchPath+"/execution", taker.daemon,
		stoppedOutsideExecution(team, binding, worker.Token, at)), http.StatusOK)
	after := *readDependencyWorkflow(t, source).TaskWorkflow
	launch := directStopTestLaunch(t, after, attempt)
	if !launch.Retired || launch.EndResult != "stopped" || launch.EndedAt == nil || !launch.EndedAt.Equal(at) ||
		launch.ScopeEndedAt == nil || !launch.ScopeEndedAt.Equal(at) {
		t.Fatalf("the proven scope end did not retire the launch as stopped: %+v", launch)
	}
	if slot := taskSlotIn(t, after, "work"); slot.Attempt != attempt || slot.ClosedAt == nil || len(after.Attempts) != 1 {
		t.Fatalf("outside stop did not keep exactly one closed held attempt: slot %+v, %d attempts", slot, len(after.Attempts))
	}
}

func directStopTestLaunch(t *testing.T, w workflowstore.TaskWorkflow, attempt string) report.AttemptLaunch {
	t.Helper()
	launches := taskAttemptIn(t, w, attempt).Launches
	if len(launches) != 1 || launches[0].Number != 1 {
		t.Fatalf("attempt %s has launches %+v, want exactly launch 1", attempt, launches)
	}
	return launches[0]
}

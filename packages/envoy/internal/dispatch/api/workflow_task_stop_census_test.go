package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestTaskOpenAcceptsTheSameCloseCensusAfterDirectStopRetiresItsLaunch(t *testing.T) {
	for _, variant := range []string{"original-census", "original-census-with-binding", "fresh-empty-census"} {
		t.Run(variant, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.take(t, "work", team)
			binding := rig.confirm(t, attempt, team, rig.worker(t, "session-stop-census"))
			const closePath, openPath = "/tasks/work/release/close", "/tasks/work/release/open"
			closeInput := report.TaskCloseInput{TeamRun: team, Attempt: attempt}
			closed := decodeBody[report.TaskRelease](t, wantStatus(t, "directly close the live launch",
				rig.call(t, http.MethodPost, "/tasks/work/release/stop", rig.daemon, closeInput), http.StatusOK))
			joined := decodeBody[report.TaskRelease](t, wantStatus(t, "ordinary Close joins the same release",
				rig.call(t, http.MethodPost, closePath, rig.daemon, closeInput), http.StatusOK))
			if closed.ReleaseID == "" || joined.ReleaseID != closed.ReleaseID || len(joined.Launches) != 1 ||
				joined.Launches[0] != (report.LaunchEnd{Attempt: attempt, Number: 1}) {
				t.Fatalf("ordinary Close did not receive the same release and its live launch: direct %+v, ordinary %+v", closed, joined)
			}

			at := time.Now().UTC().Truncate(time.Microsecond)
			wantStatus(t, "store the exact process end", rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1/execution", rig.daemon,
				report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &at}), http.StatusOK)
			settled := *readDependencyWorkflow(t, rig).TaskWorkflow
			launch := directStopTestLaunch(t, settled, attempt)
			if !launch.Retired || launch.EndResult != "stopped" || launch.EndedAt == nil || !launch.EndedAt.Equal(at) {
				t.Fatalf("the exact direct stop was not settled: %+v", launch)
			}
			if slot := taskSlotIn(t, settled, "work"); slot.Attempt != attempt || slot.ClosedAt == nil || slot.ReleaseID != joined.ReleaseID || len(settled.Attempts) != 1 {
				t.Fatalf("retirement itself opened or replaced the grant: slot %+v, %d attempts", slot, len(settled.Attempts))
			}

			oldProof := joined.Launches[0]
			boundProof := oldProof
			boundProof.BindingID = binding
			for _, refusal := range []struct {
				name    string
				release string
				proof   []report.LaunchEnd
			}{
				{name: "different release", release: uuid.NewString(), proof: []report.LaunchEnd{boundProof}},
				{name: "different attempt", release: joined.ReleaseID, proof: []report.LaunchEnd{{Attempt: uuid.NewString(), Number: 1}}},
				{name: "different launch", release: joined.ReleaseID, proof: []report.LaunchEnd{{Attempt: attempt, Number: 2}}},
				{name: "different binding", release: joined.ReleaseID, proof: []report.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: uuid.NewString()}}},
				{name: "duplicate launch", release: joined.ReleaseID, proof: []report.LaunchEnd{oldProof, boundProof}},
			} {
				wantStatus(t, refusal.name, rig.call(t, http.MethodPost, openPath, rig.daemon,
					report.TaskOpenInput{TeamRun: team, ReleaseID: refusal.release, Ended: refusal.proof}), http.StatusConflict)
			}
			if got := readDependencyWorkflow(t, rig).Revision; got != settled.Revision {
				t.Fatalf("refused Open advanced the revision from %d to %d", settled.Revision, got)
			}

			proof := joined.Launches
			switch variant {
			case "original-census-with-binding":
				proof = []report.LaunchEnd{boundProof}
			case "fresh-empty-census":
				fresh := decodeBody[report.TaskRelease](t, wantStatus(t, "close again after retirement",
					rig.call(t, http.MethodPost, closePath, rig.daemon, closeInput), http.StatusOK))
				if fresh.ReleaseID != joined.ReleaseID || fresh.Launches == nil || len(fresh.Launches) != 0 {
					t.Fatalf("fresh census should identify the same release with an empty launch list: %+v", fresh)
				}
				proof = fresh.Launches
			}
			opened := decodeBody[report.TaskRelease](t, wantStatus(t, "explicitly open the same release using its census",
				rig.call(t, http.MethodPost, openPath, rig.daemon, report.TaskOpenInput{
					TeamRun: team, ReleaseID: joined.ReleaseID, Ended: proof,
				}), http.StatusOK))
			if opened.ClosedAt != nil || opened.ReleaseID != joined.ReleaseID || len(opened.Launches) != 1 ||
				opened.Launches[0] != (report.LaunchEnd{Attempt: attempt, Number: 1, Result: "stopped"}) {
				t.Fatalf("explicit Open did not preserve the retired launch result: %+v", opened)
			}
			after := *readDependencyWorkflow(t, rig).TaskWorkflow
			if slot := taskSlotIn(t, after, "work"); slot.Attempt != "" || slot.ClosedAt != nil || len(after.Attempts) != 1 {
				t.Fatalf("explicit Open did not clear custody without starting a successor: slot %+v, %d attempts", slot, len(after.Attempts))
			}
		})
	}
}

func TestOutsideTaskOpenAcceptsTheSameCloseCensusAfterScopeEnd(t *testing.T) {
	source, taker, team, take := manualOutsideTask(t)
	attempt := take()
	worker := taker.worker(t, "session-outside-stop-census")
	binding := uuid.NewString()
	launchPath := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "confirm outside launch", source.call(t, http.MethodPut, launchPath, taker.daemon, report.Binding{
		TeamRun: team, Session: worker.Token, BindingID: binding, ReadinessRevision: source.launchRevision(t, attempt),
	}), http.StatusOK)
	const closePath, openPath = "/tasks/work/release/close", "/tasks/work/release/open"
	wantStatus(t, "directly close the outside launch", source.call(t, http.MethodPost, "/tasks/work/release/stop", taker.daemon,
		report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK)
	joined := decodeBody[report.TaskRelease](t, wantStatus(t, "take the ordinary Close census",
		source.call(t, http.MethodPost, closePath, taker.daemon, report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK))
	if joined.ClosedAt == nil || len(joined.Launches) != 1 || joined.Launches[0] != (report.LaunchEnd{Attempt: attempt, Number: 1}) {
		t.Fatalf("ordinary Close did not return the live outside launch: %+v", joined)
	}
	proof := joined.Launches[0]
	proof.BindingID = binding
	open := report.TaskOpenInput{TeamRun: team, ReleaseID: joined.ReleaseID, Ended: []report.LaunchEnd{proof}}
	at := time.Now().UTC().Truncate(time.Microsecond)
	wantStatus(t, "record only the outside process end", source.call(t, http.MethodPut, launchPath+"/execution", taker.daemon,
		report.LaunchExecution{TeamRun: team, BindingID: binding, EndedAt: &at}), http.StatusOK)
	wantStatus(t, "the census and process end do not prove scope end",
		source.call(t, http.MethodPost, openPath, taker.daemon, open), http.StatusConflict)
	wantStatus(t, "record the exact outside scope end", source.call(t, http.MethodPut, launchPath+"/execution", taker.daemon,
		stoppedOutsideExecution(team, binding, worker.Token, at)), http.StatusOK)
	settled := *readDependencyWorkflow(t, source).TaskWorkflow
	launch := directStopTestLaunch(t, settled, attempt)
	if !launch.Retired || launch.EndResult != "stopped" || launch.ScopeEndedAt == nil || !launch.ScopeEndedAt.Equal(at) {
		t.Fatalf("scope proof did not settle the direct stop: %+v", launch)
	}
	if slot := taskSlotIn(t, settled, "work"); slot.Attempt != attempt || slot.ClosedAt == nil || slot.ReleaseID != joined.ReleaseID {
		t.Fatalf("settlement itself changed outside custody: %+v", slot)
	}
	wantStatus(t, "Open accepts the original bound outside census after scope proof",
		source.call(t, http.MethodPost, openPath, taker.daemon, open), http.StatusOK)
}

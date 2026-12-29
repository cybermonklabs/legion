package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

const exactProjectAbortPath = "/tasks/work/release/"

func exactProjectAbortBodies(t *testing.T, f taskSettlementFixture, attempt, binding, session string, operation int64) (report.TaskExactCloseInput, report.ProjectTaskAbortInput) {
	t.Helper()
	snapshot := f.workflow(t)
	key := taskSlotIn(t, snapshot, "work").Key
	id := report.ProjectTaskReleaseIdentity{Operation: operation, TeamRun: f.team, Attempt: attempt}
	name := fmt.Sprintf("legion-task-release/project/%d/%s/%s/%s/%s/%s", operation, snapshot.Issue, snapshot.Issue, key, f.team, attempt)
	release := uuid.NewSHA1(uuid.NameSpaceOID, []byte(name)).String()
	return report.TaskExactCloseInput{TeamRun: f.team, Attempt: attempt, ReleaseID: release,
			ExpectedLaunches: []report.TaskExactReleaseLaunch{{Attempt: attempt, Number: 1, BindingID: binding}}},
		report.ProjectTaskAbortInput{ProjectTaskReleaseIdentity: id, ReleaseID: release,
			Launches: []report.ProjectTaskReleaseLaunch{{Attempt: attempt, Number: 1, BindingID: binding, Session: session}}}
}

func TestExactProjectAbortRestoresOriginalGrantAndFencesCloseReplay(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	attempt := f.take(t, "work", f.team)
	worker := f.worker(t, "session-exact-project-abort")
	binding := f.confirm(t, attempt, f.team, worker)
	key := taskSlotIn(t, f.workflow(t), "work").Key
	closeInput, abortInput := exactProjectAbortBodies(t, f, attempt, binding, worker.Token, 43)
	closeGrant := func(input report.TaskExactCloseInput) {
		t.Helper()
		closed := decodeBody[report.TaskRelease](t, wantStatus(t, "freeze the exact original grant",
			f.call(t, http.MethodPost, exactProjectAbortPath+"close-exact", f.daemon, input), http.StatusOK))
		if closed.ClosedAt == nil || closed.ReleaseID != input.ReleaseID || len(closed.Launches) != 1 {
			t.Fatalf("Close did not retain the original census: %+v", closed)
		}
	}
	abort := func(input report.ProjectTaskAbortInput) {
		t.Helper()
		reply := decodeBody[report.ProjectTaskAbortReceipt](t, wantStatus(t, "restore the exact original launch",
			f.call(t, http.MethodPost, exactProjectAbortPath+"abort", f.daemon, input), http.StatusOK))
		if reply != (report.ProjectTaskAbortReceipt{Task: key, ReleaseID: input.ReleaseID, RestoredAttempt: attempt}) {
			t.Fatalf("Abort replied for a different held grant: %+v", reply)
		}
	}
	launchPath := "/runs/" + attempt + "/launches/1?task=work"
	daemonLaunch := func(label, proof string, status int) {
		t.Helper()
		req := f.requestFor(t, http.MethodGet, launchPath, f.daemon, nil)
		req.Header.Set("X-Dispatch-Task-Session", worker.Token)
		req.Header.Set("X-Dispatch-Task-Team", f.team)
		req.Header.Set("X-Dispatch-Task-Binding", proof)
		answer := wantStatus(t, label, f.serve(req), status)
		if status == http.StatusOK && !decodeBody[report.TaskLaunchEligibility](t, answer).Eligible {
			t.Fatal("Dispatch accepted the exact launch request without declaring it eligible")
		}
	}
	wrongBinding := uuid.NewString()
	daemonLaunch("the daemon cannot use a different binding for the launch", wrongBinding, http.StatusForbidden)
	daemonLaunch("the daemon can use the original binding before Close", binding, http.StatusOK)
	closeGrant(closeInput)
	wantStatus(t, "the exact Close blocks the worker", f.call(t, http.MethodGet, launchPath, worker, nil), http.StatusConflict)
	daemonLaunch("the exact Close blocks the original binding", binding, http.StatusConflict)
	closed := f.workflow(t)
	abort(abortInput)
	after := f.workflow(t)
	kept := taskAttemptIn(t, after, attempt)
	slot := taskSlotIn(t, after, "work")
	if after.Revision != closed.Revision+1 || slot.ClosedAt != nil || slot.Attempt != attempt || slot.TeamRun != f.team || slot.ReleaseID != closeInput.ReleaseID ||
		!kept.Current || len(kept.Launches) != 1 || kept.Launches[0].Number != 1 || kept.Launches[0].Retired ||
		kept.Launches[0].EndedAt != nil || kept.Launches[0].ScopeEndedAt != nil || kept.Launches[0].Session != worker.Token {
		t.Fatalf("Abort did not preserve the original grant and launch: slot %+v, attempt %+v", slot, kept)
	}
	if kept.Launches[0].BindingID != "" {
		t.Fatal("an ordinary workflow reader received the private launch binding")
	}
	daemonLaunch("a different binding cannot use the restored launch", wrongBinding, http.StatusForbidden)
	daemonLaunch("the original binding can use the restored launch", binding, http.StatusOK)
	abort(abortInput)
	wantStatus(t, "reject a delayed Close for the completed Abort",
		f.call(t, http.MethodPost, exactProjectAbortPath+"close-exact", f.daemon, closeInput), http.StatusConflict)
	wantStatus(t, "the original worker can receive work again", f.call(t, http.MethodGet, launchPath, worker, nil), http.StatusOK)
	daemonLaunch("the original binding remains eligible after Abort and Close replays", binding, http.StatusOK)
	if got := f.workflow(t).Revision; got != after.Revision {
		t.Fatalf("an exact retry changed revision from %d to %d", after.Revision, got)
	}
	laterClose, laterAbort := exactProjectAbortBodies(t, f, attempt, binding, worker.Token, 44)
	closeGrant(laterClose)
	wantStatus(t, "an earlier Abort cannot change a newer Close",
		f.call(t, http.MethodPost, exactProjectAbortPath+"abort", f.daemon, abortInput), http.StatusConflict)
	abort(laterAbort)
	wantStatus(t, "an older Close remains fenced after another release",
		f.call(t, http.MethodPost, exactProjectAbortPath+"close-exact", f.daemon, closeInput), http.StatusConflict)
}

func TestExactProjectAbortRefusesWrongOriginalScopeAndEndedProcess(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	attempt := f.take(t, "work", f.team)
	worker := f.worker(t, "session-exact-project-abort-controls")
	binding := f.confirm(t, attempt, f.team, worker)
	closeInput, original := exactProjectAbortBodies(t, f, attempt, binding, worker.Token, 43)
	wantStatus(t, "only exact Close creates the original receipt",
		f.call(t, http.MethodPost, exactProjectAbortPath+"close-exact", f.daemon, closeInput), http.StatusOK)
	closed := f.workflow(t)
	for _, control := range []struct {
		name   string
		change func(*report.ProjectTaskAbortInput)
	}{
		{"operation", func(in *report.ProjectTaskAbortInput) { in.Operation++ }},
		{"team", func(in *report.ProjectTaskAbortInput) { in.TeamRun = uuid.NewString() }},
		{"attempt", func(in *report.ProjectTaskAbortInput) { in.Attempt = uuid.NewString() }},
		{"release", func(in *report.ProjectTaskAbortInput) { in.ReleaseID = uuid.NewString() }},
		{"binding", func(in *report.ProjectTaskAbortInput) { in.Launches[0].BindingID = uuid.NewString() }},
		{"session", func(in *report.ProjectTaskAbortInput) { in.Launches[0].Session = "different-session" }},
		{"census", func(in *report.ProjectTaskAbortInput) { in.Launches = in.Launches[:0] }},
	} {
		t.Run(control.name, func(t *testing.T) {
			wrong := original
			wrong.Launches = append([]report.ProjectTaskReleaseLaunch(nil), original.Launches...)
			control.change(&wrong)
			wantStatus(t, "refuse the mismatched original scope", f.call(t, http.MethodPost, exactProjectAbortPath+"abort", f.daemon, wrong), http.StatusConflict)
		})
	}
	wantStatus(t, "a person cannot attest a daemon's no-frame proof",
		f.call(t, http.MethodPost, exactProjectAbortPath+"abort", tourPerson("alice"), original), http.StatusForbidden)
	if after := f.workflow(t); after.Revision != closed.Revision || taskSlotIn(t, after, "work").ClosedAt == nil {
		t.Fatalf("a refused Abort changed the exact Close: revision %d to %d", closed.Revision, after.Revision)
	}
	execution := "/runs/" + attempt + "/launches/1/execution"
	wantStatus(t, "record the original execution ending", f.call(t, http.MethodPut, execution, f.daemon,
		report.LaunchExecution{BindingID: binding, TeamRun: f.team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
	wantStatus(t, "an ended original execution cannot be restored",
		f.call(t, http.MethodPost, exactProjectAbortPath+"abort", f.daemon, original), http.StatusConflict)
	wantStatus(t, "ordinary Open still requires the exact recorded end", f.call(t, http.MethodPost, exactProjectAbortPath+"open", f.daemon,
		map[string]any{"team_run": f.team, "release_id": original.ReleaseID,
			"ended": []report.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}}), http.StatusOK)
	if slot, ended := taskSlotIn(t, f.workflow(t), "work"), taskAttemptIn(t, f.workflow(t), attempt); slot.ClosedAt != nil || slot.Attempt != "" ||
		len(ended.Launches) != 1 || !ended.Launches[0].Retired || ended.Launches[0].EndedAt == nil {
		t.Fatalf("ordinary Open did not retire the ended original: slot %+v, attempt %+v", slot, ended)
	}
}

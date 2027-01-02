//go:build vsessionparktrial

package daemon

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// TestVSessionParkTrialControllerUndo lets the project's controller park the active child of a live
// tree, then has the child's managing parent, the root's architect, try to move it back to todo.
func TestVSessionParkTrialControllerUndo(t *testing.T) {
	if !vspParts()("controller-stop-undo-refused") {
		t.Skip("controller-stop-undo-refused is not asked for")
	}
	ev := newVSPEvidence(t)
	tr := newVSPTracer()
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: tr.before, Applied: tr.applied})
	t.Cleanup(restore)
	t.Cleanup(tr.releaseAll)
	t.Cleanup(func() { ev.write("controller-undo-trace.json", tr.snapshot()) })
	c := newVSPCopy(t, ev, tr, "controller-undo")
	p2 := c.project("GU", "Grandchild project of the controller-undo copy")
	tree := vspBuildTree(c, ev, c.r.cfg.Project, p2)
	protected := vspProtect(c, c.r.cfg.Project, p2)
	project, child, parent := c.r.cfg.Project, tree.child, tree.rootArchitect.session
	b := vspBoard{t: t, base: c.dispatch}
	shown := b.person(http.MethodGet, "/api/v2/projects/"+project+"/controller", nil)
	var current struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(shown.Body, &current)
	controller := "ses_controller_" + randomSuffix(t)[:6]
	daemonSession := dispatch.DaemonSessionPrefix + project
	prefix := cmp.Or(os.Getenv("PARK_TRIAL_CONTROLLER_PREFIX"), "/api/internal/projects/")
	published := b.proven(daemonSession, project, true, http.MethodPut, prefix+project+"/controller", map[string]any{
		"session": controller, "status_session": controller, "revision": current.Revision + 1, "actor": map[string]any{"kind": "session", "id": daemonSession}})
	bound := b.person(http.MethodGet, "/api/v2/projects/"+project+"/controller", nil)
	before := c.issue(child)
	launches := len(vspChildLaunches(c, child, tree.childRole))
	park := b.proven(controller, project, false, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "backlog", "expected_sequence": before.LastSeq})
	parked := c.issue(child)
	var stop vspEvent
	for _, event := range c.events(child, before.LastSeq) {
		if event.Type == "issue.updated" || event.Type == "issue.status_changed" {
			stop = event
		}
	}
	time.Sleep(2 * time.Second)
	signed := &provenSessionsRun{stepRecordsRig: c.r.stepRecordsRig, say: t.Logf}
	beforeUndo := c.issue(child)
	undo, undoAnswer := signed.provenAs(parent, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"})
	time.Sleep(3 * time.Second)
	after := c.issue(child)
	written := vspWritesBy(c, child, beforeUndo.LastSeq, parent)
	launchesAfter := len(vspChildLaunches(c, child, tree.childRole))
	evidence := map[string]any{"protected": protected, "controller_before": shown, "publish": published, "controller_bound": bound, "controller_park": park, "stop_event": stop,
		"child_before": before, "child_parked": parked, "undo": map[string]any{"session": parent, "status": undo, "answer": string(undoAnswer)},
		"child_before_try": beforeUndo, "events_after_try": c.events(child, beforeUndo.LastSeq), "child_after": after, "child_architect_launches": map[string]int{"before": launches, "after": launchesAfter}, "daemon_record": c.stopRow(child)}
	switch {
	case published.Status != http.StatusOK || park.Status != http.StatusOK || parked.Status != "backlog":
		ev.part("controller-stop-undo-refused", vspVerdictError, fmt.Sprintf("the controller could not park %s: publish %s = %d %s; controller park = %d %s; %s is %s",
			child, controller, published.Status, published.Body, park.Status, park.Body, child, parked.Status), evidence)
	case undo != http.StatusForbidden || after.Status != "backlog" || len(written) != 0 || launchesAfter != launches:
		ev.part("controller-stop-undo-refused", vspVerdictFault, fmt.Sprintf("the managing parent %s undid the controller %s's stop of %s: move to todo = %d %s; %s is %s at %d (backlog at %d before the try; events written by %s after the try: %d); child %s launches %d before, %d after",
			parent, controller, child, undo, refusalCode(undoAnswer), child, after.Status, after.LastSeq, beforeUndo.LastSeq, parent, len(written), tree.childRole, launches, launchesAfter), evidence)
	default:
		ev.part("controller-stop-undo-refused", vspVerdictOK, fmt.Sprintf("the project's controller %s (published at revision %d) parked %s = 200 at %d (event %s by %s:%s); the managing parent %s's move to todo = 403 %s; %s stays backlog at %d; child architect launches %d before, %d after",
			controller, current.Revision+1, child, parked.LastSeq, stop.Type, stop.Actor.Kind, stop.Actor.ID, parent, refusalCode(undoAnswer), child, after.LastSeq, launches, launchesAfter), evidence)
	}
}

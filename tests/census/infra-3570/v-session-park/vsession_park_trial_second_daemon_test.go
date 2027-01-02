//go:build vsessionparktrial

package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// TestVSessionParkTrialSecondDaemon puts the open grandchild in a second project that its own daemon
// serves, parks the root as a proven session with no authority, and traces the second daemon's stop
// record and the exit of the grandchild's architect there.
func TestVSessionParkTrialSecondDaemon(t *testing.T) {
	if !vspParts()("second-daemon-grandchild") {
		t.Skip("second-daemon-grandchild is not asked for")
	}
	ev := newVSPEvidence(t)
	tr := newVSPTracer()
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: tr.before, Applied: tr.applied})
	t.Cleanup(restore)
	t.Cleanup(tr.releaseAll)
	t.Cleanup(func() { ev.write("second-daemon-trace.json", tr.snapshot()) })
	c := newVSPCopy(t, ev, tr, "two-daemons")
	// The second daemon reads the same NATS server and stream as the first, which the first copy made.
	other := newOwnerStepsRig(t, newLiveProofWith(t, c.r.cfg.NatsURLs[0], false, true), c.r.dispatch, 1, config.Project{})
	oc := &vspCopy{t: t, name: "two-daemons-other", tr: tr, dispatch: c.dispatch, r: other}
	oc.setRuntime(other.rt)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.watchRuntime(ctx, oc.name, func() *fake.Runtime { return oc.runtime() })
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := os.WriteFile(filepath.Join(ev.dir, "copies", oc.name+"-daemon.log"), []byte(other.logs.String()), 0o644); err != nil {
			t.Errorf("write the second daemon's log: %v", err)
		}
	})
	tree := vspBuildTree(c, ev, c.r.cfg.Project, other.cfg.Project)
	grand := other.workerOf(tree.grandchild, claim.RoleArchitect)
	before := c.issue(tree.grandchild)
	signed := &provenSessionsRun{stepRecordsRig: c.r.stepRecordsRig, say: t.Logf}
	session := c.r.newSession("parker")
	expected := c.issue(tree.root).LastSeq
	status, answer := signed.provenAs(session, http.MethodPatch, "/api/v1/issues/"+tree.root, map[string]any{"status": "backlog", "expected_sequence": expected})
	committed := time.Now()
	since := func() time.Duration { return time.Since(committed) }
	var notice *vspEvent
	_, noticed := vspWait(30*time.Second, func() bool {
		for _, event := range c.events(tree.grandchild, before.LastSeq) {
			if event.Type == "issue.stopped" {
				notice = &event
				return true
			}
		}
		return false
	})
	noticeAfter := since()
	_, recorded := vspWait(30*time.Second, func() bool { return oc.stopRow(tree.grandchild).StoppedBy != "" })
	recordAfter := since()
	_, exited := vspWait(30*time.Second, func() bool { return vspEnded(oc, grand.token) })
	exitAfter := since()
	_, localEnded := vspWait(30*time.Second, func() bool {
		for _, agent := range tree.agents {
			if !vspEnded(c, agent.Token) {
				return false
			}
		}
		return true
	})
	localAfter := since()
	row := oc.stopRow(tree.grandchild)
	evidence := map[string]any{"park": map[string]any{"session": session, "status": status, "answer": string(answer), "expected_sequence": expected},
		"committed_at": committed.UTC().Format(time.RFC3339Nano), "root_project": c.r.cfg.Project, "grandchild_project": other.cfg.Project,
		"grandchild": tree.grandchild, "grandchild_architect": grand.token, "grandchild_before": before, "grandchild_notice": notice,
		"second_daemon_record": row, "notice_after_ms": noticeAfter.Milliseconds(), "record_after_ms": recordAfter.Milliseconds(),
		"grandchild_architect_exit_after_ms": exitAfter.Milliseconds(), "local_agents_exit_after_ms": localAfter.Milliseconds()}
	switch {
	case status != http.StatusOK || !noticed:
		ev.part("second-daemon-grandchild", vspVerdictError, fmt.Sprintf("park of %s = %d %s; grandchild notice seen %t", tree.root, status, answer, noticed), evidence)
	case !recorded || !exited:
		ev.part("second-daemon-grandchild", vspVerdictFault, fmt.Sprintf("the second daemon (project %s) did not end the grandchild's work: stop recorded %t (%+v), its architect %s ended %t within 30s of the park of %s",
			other.cfg.Project, recorded, row, grand.token, exited, tree.root), evidence)
	default:
		ev.part("second-daemon-grandchild", vspVerdictOK, fmt.Sprintf("the proven session %s parked %s = 200 at %s; the grandchild %s in project %s, served by a second daemon, got issue.stopped at its own sequence %d (payload %s, seen by %dms); that daemon recorded the stop by %q at %d (by %dms) and ended the grandchild's architect %s by %dms after the commit; the root daemon's local agents ended %t (by %dms)",
			session, tree.root, committed.UTC().Format(time.RFC3339Nano), tree.grandchild, other.cfg.Project, notice.Seq, notice.Payload, noticeAfter.Milliseconds(),
			row.StoppedBy, row.StopSeq, recordAfter.Milliseconds(), grand.token, exitAfter.Milliseconds(), localEnded, localAfter.Milliseconds()), evidence)
	}
}

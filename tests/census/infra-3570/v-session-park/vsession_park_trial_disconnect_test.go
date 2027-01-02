//go:build vsessionparktrial

package daemon

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// vspProxy is a TCP link between the daemon and one of its servers (Dispatch or NATS) that the trial can cut.
type vspProxy struct {
	name     string
	mu       sync.Mutex
	target   string
	listener net.Listener
	cut      bool
	conns    map[net.Conn]struct{}
	changes  []string
	refused  int
	uncutAt  time.Time
	firstUp  time.Time
}

func (p *vspProxy) start(t *testing.T, base string) string {
	t.Helper()
	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the %s address %q: %v", p.name, base, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the daemon's %s link: %v", p.name, err)
	}
	p.target, p.listener, p.conns = parsed.Host, listener, map[net.Conn]struct{}{}
	t.Cleanup(func() { _ = listener.Close(); p.closeAll() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go p.serve(conn)
		}
	}()
	return parsed.Scheme + "://" + listener.Addr().String()
}

func (p *vspProxy) serve(conn net.Conn) {
	p.mu.Lock()
	if p.cut {
		p.refused++
		p.mu.Unlock()
		_ = conn.Close()
		return
	}
	upstream, err := net.Dial("tcp", p.target)
	if err != nil {
		p.mu.Unlock()
		_ = conn.Close()
		return
	}
	if !p.uncutAt.IsZero() && p.firstUp.IsZero() {
		p.firstUp = time.Now()
	}
	p.conns[conn], p.conns[upstream] = struct{}{}, struct{}{}
	p.mu.Unlock()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
	go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
	<-done
	_ = conn.Close()
	_ = upstream.Close()
	p.mu.Lock()
	delete(p.conns, conn)
	delete(p.conns, upstream)
	p.mu.Unlock()
}

func (p *vspProxy) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for conn := range p.conns {
		_ = conn.Close()
	}
}

func (p *vspProxy) setCut(cut bool) {
	p.mu.Lock()
	p.cut = cut
	if !cut {
		p.uncutAt = time.Now()
	}
	p.changes = append(p.changes, fmt.Sprintf("%s cut=%t", vspNow(), cut))
	p.mu.Unlock()
	if cut {
		p.closeAll()
	}
}

func (p *vspProxy) report() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	first := ""
	if !p.firstUp.IsZero() {
		first = p.firstUp.UTC().Format(time.RFC3339Nano)
	}
	return map[string]any{"link": p.name, "changes": slices.Clone(p.changes), "connections_refused_while_cut": p.refused, "first_connection_after_reconnection": first}
}

// TestVSessionParkTrialDisconnected parks the root while the daemon is cut off from Dispatch and from NATS,
// and times the independent writer's write starts against the daemon's first check that shows the stop.
func TestVSessionParkTrialDisconnected(t *testing.T) {
	if !vspParts()("write-cutoff-disconnected") {
		t.Skip("write-cutoff-disconnected is not asked for")
	}
	ev := newVSPEvidence(t)
	tr := newVSPTracer()
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: tr.before, Applied: tr.applied})
	t.Cleanup(restore)
	t.Cleanup(tr.releaseAll)
	t.Cleanup(func() { ev.write("disconnected-trace.json", tr.snapshot()) })
	dispatchLink, natsLink := &vspProxy{name: "dispatch"}, &vspProxy{name: "nats"}
	c := newVSPCopy(t, ev, tr, "disconnected", func(r *ownerStepsRig) {
		r.cfg.DispatchURL = dispatchLink.start(t, r.cfg.DispatchURL)
		// The daemon signs its proofs for the link's origin, so Dispatch must accept proofs there.
		r.dispatch.acceptProofsAt(r.cfg.DispatchURL)
		r.cfg.NatsURLs = []string{natsLink.start(t, r.cfg.NatsURLs[0])}
	})
	p2 := c.project("GD", "Grandchild project of the disconnected copy")
	tree := vspBuildTree(c, ev, c.r.cfg.Project, p2)
	signed := &provenSessionsRun{stepRecordsRig: c.r.stepRecordsRig, say: t.Logf}
	vspWriteCutoffDisconnected(c, ev, signed, []*vspProxy{dispatchLink, natsLink}, tree)
}

func vspWriteCutoffDisconnected(c *vspCopy, ev *vspEvidence, signed *provenSessionsRun, links []*vspProxy, tree vspTree) {
	r := c.r
	root := tree.root
	w := vspStartWriter(c, signed, r.newSession("writer"), c.createIssue(r.cfg.Project, "", "The independent writer's own issue"), tree.worker.token)
	vspWait(10*time.Second, func() bool { writes, _ := w.snapshot(); return len(writes) >= 3 })
	for _, link := range links {
		link.setCut(true)
	}
	disconnected := time.Now()
	time.Sleep(2 * time.Second)
	session := r.newSession("parker")
	expected := c.issue(root).LastSeq
	status, answer := signed.provenAs(session, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog", "expected_sequence": expected})
	committed := time.Now()
	time.Sleep(15 * time.Second)
	endedWhileDown := vspEnded(c, tree.worker.token)
	recordedWhileDown := c.stopRow(root).StoppedBy != ""
	for _, link := range links {
		link.setCut(false)
	}
	reconnected := time.Now()
	checkAfter, checked := vspWait(90*time.Second, func() bool { return c.stopRow(root).StoppedBy != "" })
	check := reconnected.Add(checkAfter)
	select {
	case <-w.done:
	case <-time.After(30 * time.Second):
	}
	w.stop()
	writes, exit := w.snapshot()
	const grace = time.Second
	var beforeCommit, whileDown, afterCheck []string
	lastBeforeReconnect := "none"
	for _, write := range writes {
		note := fmt.Sprintf("%+dms=%d", write.Start.Sub(committed).Milliseconds(), write.Status)
		switch {
		case write.Start.Before(committed):
			beforeCommit = append(beforeCommit, note)
		case write.Start.Before(reconnected):
			whileDown = append(whileDown, note)
			lastBeforeReconnect = fmt.Sprintf("%+dms", write.Start.Sub(reconnected).Milliseconds())
		case write.Start.After(check.Add(grace)):
			afterCheck = append(afterCheck, note)
		}
	}
	exitAfter := "never"
	if !exit.IsZero() {
		exitAfter = fmt.Sprintf("%+dms after that check", exit.Sub(check).Milliseconds())
	}
	var proxies []map[string]any
	for _, link := range links {
		proxies = append(proxies, link.report())
	}
	evidence := map[string]any{"park": map[string]any{"session": session, "status": status, "answer": string(answer), "expected_sequence": expected},
		"writer_session": w.session, "writer_issue": w.issue, "bound_to_process": w.token,
		"disconnected_at": disconnected.UTC().Format(time.RFC3339Nano), "committed_at": committed.UTC().Format(time.RFC3339Nano),
		"reconnected_at": reconnected.UTC().Format(time.RFC3339Nano), "first_check_showing_the_stop": check.UTC().Format(time.RFC3339Nano),
		"links": proxies, "writes": writes, "process_exit_seen": exit, "grace_ms": grace.Milliseconds(),
		"worker_ended_while_disconnected": endedWhileDown, "stop_recorded_while_disconnected": recordedWhileDown,
		"daemon_record": c.stopRow(root), "planted_detached_writer": w.planted}
	switch {
	case status != http.StatusOK || !checked || len(beforeCommit) == 0:
		ev.part("write-cutoff-disconnected", vspVerdictError, fmt.Sprintf("park %d %s, the daemon's stop seen after reconnection %t, writes before the commit %d", status, answer, checked, len(beforeCommit)), evidence)
	case len(afterCheck) != 0:
		ev.part("write-cutoff-disconnected", vspVerdictFault, fmt.Sprintf("a write started after the disconnected daemon's first check that shows the stop: writes at %s from the commit (that check came %+dms after reconnection; process exit %s; planted detached writer %t)",
			strings.Join(afterCheck, ", "), checkAfter.Milliseconds(), exitAfter, w.planted), evidence)
	default:
		ev.part("write-cutoff-disconnected", vspVerdictOK, fmt.Sprintf("the daemon was cut off from Dispatch and NATS at %s; the proven session's park of %s = %d committed at %s; while disconnected the daemon recorded no stop (%t) and the writer made %d write starts, the last %s before reconnection; after reconnection at %s the daemon's first check that shows the stop came %+dms later, and no write started after it (process exit %s)",
			disconnected.UTC().Format(time.RFC3339Nano), root, status, committed.UTC().Format(time.RFC3339Nano), !recordedWhileDown, len(whileDown), lastBeforeReconnect,
			reconnected.UTC().Format(time.RFC3339Nano), checkAfter.Milliseconds(), exitAfter), evidence)
	}
}

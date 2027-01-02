//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

// INFRA-3663 row check-states-held, tester 5: the D1 probe ("Limit, later decision"), scratch
// only, do not merge. The same file runs on the head and on main's overlay (main17). Each path
// logs one CSHD1 line with the virtual time of its decision, its branch-head reads, its settles
// and its request counts; nothing asserts, so compare the two runs' lines.

type cshD1Requests struct {
	next  http.RoundTripper
	clock func() time.Duration
	mu    sync.Mutex
	seen  []string
}

func (p *cshD1Requests) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := p.next.RoundTrip(request)
	status := 0
	if response != nil {
		status = response.StatusCode
	}
	p.mu.Lock()
	p.seen = append(p.seen, fmt.Sprintf("%v %s %s %d", p.clock().Round(time.Millisecond), request.Method, request.URL.Path, status))
	p.mu.Unlock()
	return response, err
}

func (p *cshD1Requests) list() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

// cshD1Path is one path of the probe. The return is held from the start (case 9b); owe owes the
// issue again at 2 min; change comes at 16 min. noBasisOwe disables check_states_owe_merge_basis,
// which stands for an issue with no stored task input (its one issue condition past the open
// attributed pull request on the moved base is a row in workflow_task_attempt_inputs).
type cshD1Path struct {
	name       string
	owe        bool
	ownCommit  bool
	release    bool
	noBasisOwe bool
	change     func(t *testing.T, run *heldRun)
}

type cshD1Probe struct {
	run       *heldRun
	requests  *cshD1Requests
	decidedAt time.Duration
	settles   []time.Duration
}

func newCshD1Probe(t *testing.T, path cshD1Path) *cshD1Probe {
	t.Helper()
	var events []heldEvent
	if path.owe {
		events = append(events, heldEvent{2 * time.Minute, heldOwe})
	}
	events = append(events, heldEvent{16 * time.Minute, path.change})
	run := newHeldRun(t, heldPath{name: path.name, ownCommit: path.ownCommit, events: events})
	if path.noBasisOwe {
		run.r.h.Exec(`alter table merge_window_repositories disable trigger check_states_owe_merge_basis`)
	}
	if path.release {
		heldServeRelease(run)
	}
	probe := &cshD1Probe{run: run, decidedAt: -1}
	probe.requests = &cshD1Requests{next: run.github.next, clock: run.clock}
	run.github.next = probe.requests
	hooks := delivery.CheckStatesSettlerHooksForTest(run.settler)
	before := *core.CheckStatesHooksAfterComputeForTest(hooks)
	*core.CheckStatesHooksAfterComputeForTest(hooks) = func(issue string) {
		if before != nil {
			before(issue)
		}
		now := run.clock()
		probe.settles = append(probe.settles, now)
		if probe.decidedAt < 0 && run.r.Decision(t) != "pass" {
			probe.decidedAt = now
		}
	}
	return probe
}

func (p *cshD1Probe) log(t *testing.T, name string) {
	t.Helper()
	charged, total := p.run.github.counts()
	issue := p.run.r.f.Issue.Key
	inputs := apitest.CountRows(t, p.run.r.f.Database, `select count(*) from workflow_task_attempt_inputs where issue_key = $1`, issue)
	attesting := apitest.CountRows(t, p.run.r.f.Database, `select count(*) from workflow_task_attempt_inputs where issue_key = $1 and attests`, issue)
	t.Logf("CSHD1 %s: decided at %v as %s; branch reads at %v; settles at %v; charged %d, total %d, worker %d; stored task inputs %d (attesting %d)",
		name, p.decidedAt, p.run.r.Decision(t), p.run.github.branchReads(), p.settles, charged, total, p.run.worker.count(), inputs, attesting)
	t.Logf("CSHD1 %s: other requests: %s", name, strings.Join(p.requests.list(), "; "))
}

// TestCshProbeD1OweDuringHold measures D1 on the current harness. Each change comes at 16 min, with
// and without an owe of the issue at 2 min:
//
//   - a: a base push that moves base_sha to main 1, with check_states_owe_merge_basis live.
//   - b: GitHub's head of main goes back to the recorded base, and a write of that same base
//     follows at once (a reconcile pass); the write owes the issue nothing.
//   - c: the pull request's base branch changes to release, with no new head (owes nothing).
//   - d: as a, with check_states_owe_merge_basis disabled (an issue with no stored task input).
//
// Main restarts its backoff at the owe; the head's chain does not.
func TestCshProbeD1OweDuringHold(t *testing.T) {
	t.Parallel()
	push := heldBasePush(1)
	revertAndWrite := func(t *testing.T, run *heldRun) {
		heldTip(0)(t, run)
		heldReconcile(t, run)
	}
	move := func(t *testing.T, run *heldRun) { heldMoveToRelease(t, run, false) }
	for _, path := range []cshD1Path{
		{name: "a_push_16m", ownCommit: true, change: push},
		{name: "a_owe_2m_push_16m", owe: true, ownCommit: true, change: push},
		{name: "b_revert_write_16m", change: revertAndWrite},
		{name: "b_owe_2m_revert_write_16m", owe: true, change: revertAndWrite},
		{name: "c_move_16m", ownCommit: true, release: true, change: move},
		{name: "c_owe_2m_move_16m", owe: true, ownCommit: true, release: true, change: move},
		{name: "d_push_16m_no_basis_owe", ownCommit: true, noBasisOwe: true, change: push},
		{name: "d_owe_2m_push_16m_no_basis_owe", owe: true, ownCommit: true, noBasisOwe: true, change: push},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			probe := newCshD1Probe(t, path)
			probe.run.until(t, 40*time.Minute)
			probe.log(t, path.name)
		})
	}
}

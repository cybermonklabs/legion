//go:build unix

package reads_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rig is a test's reads with no listener: envoy_ci_state and envoy_intake_state on a JetStream
// account of the test's own, the requests the test writes into the CI bucket as a listener writes
// them, the fake GitHub, and the reads on a fake clock.
type rig struct {
	t      *testing.T
	ctx    context.Context
	clock  *clocktest.Fake
	github *proctest.FakeGitHub
	conn   *nats.Conn
	js     nats.JetStreamContext
	ci     bus.KeyValue
	state  bus.KeyValue
	logs   *logtest.Buffer
	open   func() (reads.Writer, error)
	pulls  *reads.Pulls
	budget *reads.Budget
	reads  *reads.Reads
}

// rigOwner is the account of the repositories a rig's requests name, and rigInstallation its
// installation; rigInstallations adds the account of the captured heads of cybermonklabs/legion.
const (
	rigOwner        = "acme"
	rigInstallation = "11"
	legionOwner     = "cybermonklabs"
)

var rigInstallations = map[string]string{rigOwner: rigInstallation, legionOwner: "12"}

// newRig is a rig whose reads send at most perSecond requests a second, the reads' own bound where
// zero.
func newRig(t *testing.T, perSecond int) *rig {
	t.Helper()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, ctx: t.Context(), clock: clocktest.New(harnessStart), conn: conn, js: js, logs: &logtest.Buffer{}}
	r.github = proctest.NewFakeGitHub(t, r.clock.Now)
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.CIStateBucket, Storage: nats.FileStorage, Replicas: 1, TTL: 7 * 24 * time.Hour})
	testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage, Replicas: 1})
	giveUp := testwait.Context(t)
	if r.ci, err = bus.OpenKeyValue(giveUp, conn, js, bus.CIStateBucket); err != nil {
		t.Fatal(err)
	}
	if r.state, err = bus.OpenKeyValue(giveUp, conn, js, bus.IntakeStateBucket); err != nil {
		t.Fatal(err)
	}
	watch := cistore.NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() { watch.End(testnats.Context(t)) })
	r.open = func() (reads.Writer, error) {
		return cistore.OpenWriter(conn, js, logging.New("writer"), watch, cistore.WithWriterClock(r.clock))
	}
	r.pulls = reads.NewPulls()
	r.budget = r.newBudget()
	r.reads = r.newReads(r.budget, r.github, perSecond)
	return r
}

// slogger is the JSON logger of the rig's reads, into logs.
func (r *rig) slogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// newBudget is a budget of this rig's state, as a process holds it.
func (r *rig) newBudget() *reads.Budget {
	r.t.Helper()
	budget, err := reads.NewBudget(reads.BudgetConfig{State: r.state, Installations: rigInstallations, Clock: r.clock, Logger: r.slogger()})
	if err != nil {
		r.t.Fatal(err)
	}
	return budget
}

// newCaller is a caller of loop over budget, reaching fake.
func (r *rig) newCaller(loop reads.Loop, budget *reads.Budget, fake *proctest.FakeGitHub, perSecond int) *reads.Caller {
	r.t.Helper()
	call := github.CallRead
	if loop == reads.LoopReconcile {
		call = github.CallReconcile
	}
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: rigInstallations, Clock: r.clock, Logger: r.slogger()})
	caller, err := reads.NewCaller(reads.CallerConfig{
		Loop: loop, Call: call, Grants: func(string) (http.RoundTripper, bool) { return fake.Transport(), true },
		Recorder: recorder, Budget: budget, Installations: rigInstallations,
		APIBase: fake.URL, Clock: r.clock, PerSecond: perSecond,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return caller
}

// newReads is a process's reads over budget, reaching fake.
func (r *rig) newReads(budget *reads.Budget, fake *proctest.FakeGitHub, perSecond int) *reads.Reads {
	r.t.Helper()
	answers, err := reads.New(reads.Config{Open: func() (reads.Writer, error) { return r.open() }, GitHub: r.newCaller(reads.LoopReads, budget, fake, perSecond), Pulls: r.pulls,
		Budget: budget, Clock: r.clock, Logger: r.slogger()})
	if err != nil {
		r.t.Fatal(err)
	}
	return answers
}

// head is the rig's head of pull request number of repo, at a commit of its own.
func rigHead(repo string, number int) contracts.CIHead {
	return contracts.CIHead{Owner: rigOwner, Repo: repo, Number: strconv.Itoa(number), SHA: fmt.Sprintf("%040x", number)}
}

// writeRead writes head's read request as the listener's summary loop writes one, and answers its
// revision.
func (r *rig) writeRead(head contracts.CIHead) uint64 {
	r.t.Helper()
	value, err := json.Marshal(map[string]string{"kind": "read", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA})
	if err != nil {
		r.t.Fatal(err)
	}
	revision, err := r.ci.Create("read."+cistore.Key(head.Owner, head.Repo, head.Number, head.SHA), value)
	if err != nil {
		r.t.Fatalf("write the read request of %+v: %v", head, err)
	}
	return revision
}

// writeVerify writes head's verify request for episode, as a listener that names no claim writes
// one, and answers its revision.
func (r *rig) writeVerify(head contracts.CIHead) uint64 {
	r.t.Helper()
	value, err := json.Marshal(map[string]any{"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": 1})
	if err != nil {
		r.t.Fatal(err)
	}
	revision, err := r.ci.Put(verifyRequestKey(head), value)
	if err != nil {
		r.t.Fatalf("write the verify request of %+v: %v", head, err)
	}
	return revision
}

// readPending reports whether head's read request is still in the bucket.
func (r *rig) readPending(head contracts.CIHead) bool {
	r.t.Helper()
	_, err := r.ci.Get("read." + cistore.Key(head.Owner, head.Repo, head.Number, head.SHA))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatalf("readPending(%+v): %v", head, err)
	}
	return true
}

// verifyPending reports whether head's verify request is still in the bucket.
func (r *rig) verifyPending(head contracts.CIHead) bool {
	r.t.Helper()
	_, err := r.ci.Get(verifyRequestKey(head))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatalf("verifyPending(%+v): %v", head, err)
	}
	return true
}

// awaitListed waits until the reads' watch of the verify requests lists each of heads.
func (r *rig) awaitListed(heads ...contracts.CIHead) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("a listing of %d verify requests", len(heads)), func() (int, bool) {
		writer, err := r.open()
		if err != nil {
			return 0, false
		}
		requests, err := writer.VerifyRequests(r.ctx)
		if err != nil {
			return 0, false
		}
		listed := 0
		for _, head := range heads {
			for _, request := range requests {
				if request.Head == head {
					listed++
					break
				}
			}
		}
		return listed, listed == len(heads)
	})
}

// readStarts is the order of the heads whose read reached GitHub, by each head's first request.
func (r *rig) readStarts(heads ...contracts.CIHead) []string {
	var order []string
	seen := map[string]bool{}
	for _, request := range r.github.Received() {
		for _, head := range heads {
			prefix := "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA + "/"
			if len(request.Path) > len(prefix) && request.Path[:len(prefix)] == prefix && !seen[head.Number] {
				seen[head.Number] = true
				order = append(order, head.Number)
			}
		}
	}
	return order
}

// runPathOf is the path of head's check runs.
func runPathOf(head contracts.CIHead) string {
	return "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA + "/check-runs"
}

func suitePathOf(head contracts.CIHead) string {
	return "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA + "/check-suites"
}

func statusPathOf(head contracts.CIHead) string {
	return "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA + "/statuses"
}

// holder holds the GitHub requests of the paths a test names until it lets each go, and counts
// those it holds now.
type holder struct {
	mu      sync.Mutex
	paths   map[string]chan struct{}
	holding int
	most    int
	changed chan struct{}
}

func newHolder() *holder {
	return &holder{paths: map[string]chan struct{}{}, changed: make(chan struct{})}
}

// hold holds each request of path until release.
func (h *holder) hold(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.paths[path] = make(chan struct{})
}

// release lets path's requests go.
func (h *holder) release(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if gate, ok := h.paths[path]; ok {
		close(gate)
		delete(h.paths, path)
	}
}

// releaseAll lets every held path go.
func (h *holder) releaseAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for path, gate := range h.paths {
		close(gate)
		delete(h.paths, path)
	}
}

// before is the fake GitHub's hook.
func (h *holder) before(request *http.Request) {
	h.mu.Lock()
	gate, held := h.paths[request.URL.Path]
	if held {
		h.holding++
		h.most = max(h.most, h.holding)
		close(h.changed)
		h.changed = make(chan struct{})
	}
	h.mu.Unlock()
	if !held {
		return
	}
	select {
	case <-gate:
	case <-request.Context().Done():
	}
	h.mu.Lock()
	h.holding--
	close(h.changed)
	h.changed = make(chan struct{})
	h.mu.Unlock()
}

// counts is how many requests are held now, and the most held at once.
func (h *holder) counts() (holding, most int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.holding, h.most
}

// awaitHolding waits until n requests are held at once.
func (h *holder) awaitHolding(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d GitHub requests held at once", n), func() (int, bool) {
		holding, _ := h.counts()
		return holding, holding >= n
	})
}

// drive moves clk to each moment armed on it, as long as done is open: the timers of a test that
// runs a loop on a fake clock and proves nothing of the wall clock.
func drive(t *testing.T, clk *clocktest.Fake, done <-chan struct{}) {
	t.Helper()
	go func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			clk.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 {
					return now, false
				}
				return armed[0], true
			})
			testwait.Pause(time.Millisecond)
		}
	}()
}

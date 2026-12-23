package fencemodel

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/modelreplay"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

// modelFile is fence.qnt, as modelreplay.RunOptions.Main names it from the repository's root.
const modelFile = "packages/envoy/internal/dispatch/legion/fencemodel/fence.qnt"

// epochs matches EPOCHS in fence.qnt: one daemon write and one raise at each epoch.
var epochs = []int64{1, 2, 3}

// The seeds and the count of traces each seed gives when the models command does not name them
// (LEGION_MODEL_SEEDS, LEGION_MODEL_CASES): a run of this test by name with go test.
const (
	defaultSeed   = "0x7307"
	defaultTraces = 24
	traceSteps    = 32
)

// TestTheFenceCodeAgreesWithItsModel generates traces of fence.qnt with the pinned Quint and
// replays each against the fence's code on PostgreSQL: a write's transaction that takes
// legion.TransactionStep before its COMMIT through the store pool's fence slot
// (store.WithFenceStep), and legion.RaiseFence, its answer at once and its gate, as the raise route
// calls it. After each step it compares the model's state with what the database and the code answer.
// A trace holds only the steps the model took, so wherever the model refuses a raise the gate, it
// probes that the code also waits for it, and before each raise commits, it queues probes behind
// it that must read what it wrote.
func TestTheFenceCodeAgreesWithItsModel(t *testing.T) {
	t.Parallel()
	seeds, traces := modelBounds(t)
	database := replayDatabase(t)
	quint := modelreplay.Quint(t)
	var seen coverage
	n := 0
	for _, seed := range seeds {
		opts := modelreplay.RunOptions{Main: modelFile, Seed: seed, Traces: traces, Samples: traces, Steps: traceSteps}
		t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
		for _, trace := range quint.Run(t, opts) {
			n++
			project := fmt.Sprintf("FM%04d", n)
			if !t.Run(seed+"/"+trace.Name, func(t *testing.T) {
				r := newReplay(t, database, project)
				defer r.close()
				modelreplay.Replay(t, trace, r.step)
				seen.add(r.covered)
			}) {
				return
			}
		}
	}
	if missing := seen.missing(); len(missing) > 0 {
		t.Fatalf("model replay unavailable: the traces replayed no %s, so a code that differs there from the model would pass: give the replay more traces or another seed",
			strings.Join(missing, ", no "))
	}
}

func replayDatabase(t *testing.T) *store.Store {
	t.Helper()
	ready := false
	// storetest.Open ends the test itself, so its setup failures need a marker before the test exits.
	defer func() {
		if !ready {
			t.Log("model replay unavailable: prepare the replay database")
		}
	}()
	database := storetest.Open(t)
	for _, table := range []string{
		`create table fence_model_writes (project_key text not null, epoch bigint not null, primary key (project_key, epoch))`,
		`create table fence_model_probes (project_key text not null, epoch bigint not null)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), table); err != nil {
			t.Fatalf("create the tables the transactions write: %v", err)
		}
	}
	ready = true
	return database
}

// unavailable is the error of a statement the replay itself sends PostgreSQL (a begin, a read of
// its state, a row of its own tables, a cancel), formatted as fmt.Errorf formats it and marked so
// that the models command reads the run as no result: no fault of the fence's code makes such a
// statement fail, and a run it ends compared nothing at that state.
func unavailable(format string, args ...any) error {
	return fmt.Errorf("model replay unavailable: "+format, args...)
}

// modelBounds is the replay's seeds and traces per seed: the depth's that the models command
// passes, else defaultSeed and defaultTraces.
func modelBounds(t *testing.T) ([]string, int) {
	t.Helper()
	seeds := []string{defaultSeed}
	if named := os.Getenv("LEGION_MODEL_SEEDS"); named != "" {
		seeds = strings.Split(named, ",")
	}
	traces := defaultTraces
	if named := os.Getenv("LEGION_MODEL_CASES"); named != "" {
		count, err := strconv.Atoi(named)
		if err != nil || count < 1 {
			t.Fatalf("model replay unavailable: LEGION_MODEL_CASES %q is no positive count of traces", named)
		}
		traces = count
	}
	return seeds, traces
}

// coverage is which of the steps that tell a code that differs from the model apart the traces
// reached.
type coverage struct {
	committed, rolledBack, answeredBelow, answeredAtFence, raised, reread, raiseProbed, writeQueued, raiseQueued bool
}

func (c *coverage) add(o coverage) {
	c.committed = c.committed || o.committed
	c.rolledBack = c.rolledBack || o.rolledBack
	c.answeredBelow = c.answeredBelow || o.answeredBelow
	c.answeredAtFence = c.answeredAtFence || o.answeredAtFence
	c.raised = c.raised || o.raised
	c.reread = c.reread || o.reread
	c.raiseProbed = c.raiseProbed || o.raiseProbed
	c.writeQueued = c.writeQueued || o.writeQueued
	c.raiseQueued = c.raiseQueued || o.raiseQueued
}

func (c coverage) missing() []string {
	var missing []string
	for _, step := range []struct {
		reached bool
		name    string
	}{
		{c.committed, "write that committed"},
		{c.rolledBack, "write the step refused"},
		{c.answeredBelow, "raise answered at once below the fence"},
		{c.answeredAtFence, "raise answered at once at the fence's own epoch"},
		{c.raised, "raise that moved the fence"},
		{c.reread, "raise that read the fence again under the gate and changed nothing"},
		{c.raiseProbed, "raise held back from the gate"},
		{c.writeQueued, "write queued behind a raise that moved the fence"},
		{c.raiseQueued, "raise queued behind a raise that moved the fence"},
	} {
		if !step.reached {
			missing = append(missing, step.name)
		}
	}
	return missing
}

// write is a daemon write's transaction as the code ran it: the step's verdict once its commit
// took the gate, and the hook (TransactionStep's testAfterGate) that holds a passed step between
// the gate and its COMMIT until the model finishes the write. release is nil once closed.
type write struct {
	phase      string
	tx         pgx.Tx
	committing bool
	gated      bool
	passed     bool
	fence      int64
	read       bool
	stale      *legion.StaleEpochError
	outcomes   []string
	reached    chan struct{}
	release    chan struct{}
	done       chan error
}

// raise is a raise as the code ran it: RaiseFence started at the model's ask, held by its hooks
// before its first lock (queued, proceed) until the model's gateRaise, and between the gate and
// its commit (reached, release) until the model's commitRaise. cancel ends a raise the trace left
// before its first lock. proceed and release are nil once closed, or once the raise answered at
// once and holds no hook.
type raise struct {
	state   string
	queued  chan struct{}
	proceed chan struct{}
	reached chan struct{}
	release chan struct{}
	cancel  context.CancelFunc
	done    chan raised
}

// raised is RaiseFence's answer.
type raised struct {
	result legion.RaiseResult
	err    error
}

// queuedWrite is a daemon write's transaction at epoch, outside the model, that waits behind a
// raise holding the gate (queueBehind): its backend is pid, and once the raise commits, its
// commit's answer comes on done.
type queuedWrite struct {
	epoch int64
	pid   int32
	done  chan error
}

type replay struct {
	t        testing.TB
	ctx      context.Context
	database *store.Store
	project  string
	writes   map[int64]*write
	raises   map[int64]*raise
	// returned is the highest epoch of the raises the code has answered, 0 where none has: what
	// the model's returnedEpoch is.
	returned int64
	// at names the trace's state the replay is in, as modelreplay.Replay names a failed step's.
	at string
	// probed names each probe this trace ran, so a state that lasts several steps is probed once.
	probed  map[string]bool
	covered coverage
	// queuedWrites and queuedRaise are the probes waiting behind the raise the model commits now:
	// queuedRaise carries the answer of a RaiseFence to that raise's own epoch, nil where none waits.
	queuedWrites []*queuedWrite
	queuedRaise  chan raised
}

func newReplay(t *testing.T, database *store.Store, project string) *replay {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(),
		`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatalf("model replay unavailable: seed the project %s: %v", project, err)
	}
	r := &replay{
		t: t, ctx: t.Context(), database: database, project: project,
		writes: map[int64]*write{}, raises: map[int64]*raise{}, probed: map[string]bool{},
	}
	for _, epoch := range epochs {
		r.writes[epoch] = &write{phase: "idle"}
		r.raises[epoch] = &raise{state: "idle"}
	}
	return r
}

// close ends what the trace left open: each passed write held at its hook, each write whose
// commit never started, each raise held at its hook, and then the probes queued behind it.
func (r *replay) close() {
	r.t.Helper()
	ctx := context.WithoutCancel(r.ctx)
	for epoch, w := range r.writes {
		switch {
		case w.phase != "open":
		case w.passed:
			if w.release == nil {
				continue
			}
			close(w.release)
			w.release = nil
			if err := testwait.Receive(r.t, fmt.Sprintf("the commit of the write at epoch %d after the trace", epoch), w.done); err != nil {
				r.t.Errorf("the write at epoch %d, passed and held at its hook when the trace ended, did not commit: %v", epoch, err)
			}
		case !w.committing:
			_ = w.tx.Rollback(ctx)
		}
	}
	for epoch, rs := range r.raises {
		if rs.state == "holding" && rs.release != nil {
			close(rs.release)
			rs.release = nil
			if out := testwait.Receive(r.t, fmt.Sprintf("the commit of the raise to %d after the trace", epoch), rs.done); out.err != nil {
				r.t.Errorf("the raise to %d, held at its hook when the trace ended, did not commit: %v", epoch, out.err)
			}
		}
	}
	for epoch, rs := range r.raises {
		if rs.state == "waiting" {
			rs.cancel()
			if out := testwait.Receive(r.t, fmt.Sprintf("the raise to %d to end once cancelled after the trace", epoch), rs.done); out.err == nil {
				r.t.Errorf("the raise to %d, held before its first lock when the trace ended, answered %+v once cancelled", epoch, out.result)
			}
		}
	}
	for _, q := range r.queuedWrites {
		_ = testwait.Receive(r.t, fmt.Sprintf("the probe's write at epoch %d after the trace", q.epoch), q.done)
	}
	if r.queuedRaise != nil {
		testwait.Receive(r.t, "the probe's raise after the trace", r.queuedRaise)
	}
}

func (r *replay) step(state modelreplay.State) error {
	r.at = fmt.Sprintf("state %d (%s)", state.Index, state.Action)
	var err error
	switch state.Action {
	case "init":
	case "check", "takeGate", "readFence", "finish":
		var w int64
		if w, err = pick(state, "w"); err == nil {
			err = r.writeStep(state, w)
		}
	case "ask", "gateRaise", "commitRaise":
		var epoch int64
		if epoch, err = pick(state, "r"); err == nil {
			err = r.raiseStep(state, epoch)
		}
	default:
		err = fmt.Errorf("unrecognized action %q of fence.qnt", state.Action)
	}
	if err != nil {
		return err
	}
	if err := r.compare(state); err != nil {
		return err
	}
	return r.probe()
}

func (r *replay) writeStep(state modelreplay.State, epoch int64) error {
	w := r.writes[epoch]
	model, err := modelWrite(state, epoch)
	if err != nil {
		return err
	}
	switch state.Action {
	case "check":
		// The first check is the API's request check (judgeLegionEpoch), which the model's guard
		// follows; the replay opens the write the model's check passed.
		return r.open(epoch, w)
	case "takeGate":
		return r.takeGate(epoch, w)
	case "readFence":
		if !w.gated {
			return fmt.Errorf("the model reads the fence for the write at epoch %d, whose step the code never ran", epoch)
		}
		if w.fence != model.seen {
			return fmt.Errorf("the write at epoch %d read the fence %d in the model and %d in the code", epoch, model.seen, w.fence)
		}
		w.read = true
		return nil
	case "finish":
		return r.finish(epoch, w, model)
	}
	return nil
}

// open begins the write's transaction, which writes its row, under the fence's step at the write's
// epoch.
func (r *replay) open(epoch int64, w *write) error {
	w.reached, w.release, w.done = make(chan struct{}), make(chan struct{}), make(chan error, 1)
	reached, release := w.reached, w.release
	step := legion.TransactionStep(r.project, epoch,
		func(outcome string, _ *legion.StaleEpochError) { w.outcomes = append(w.outcomes, outcome) },
		func() {
			close(reached)
			<-release
		})
	tx, err := r.database.Pool.BeginTx(store.WithFenceStep(r.ctx, step), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return unavailable("begin the write at epoch %d: %w", epoch, err)
	}
	if _, err := tx.Exec(r.ctx, `insert into fence_model_writes (project_key, epoch) values ($1, $2)`, r.project, epoch); err != nil {
		_ = tx.Rollback(r.ctx)
		return unavailable("the write at epoch %d writes its row: %w", epoch, err)
	}
	w.tx, w.phase = tx, "open"
	return nil
}

// takeGate commits the write's transaction, whose step takes the gate shared, reads the fence and
// compares: a passed step stops at its hook with the gate held; a refused one has rolled back.
func (r *replay) takeGate(epoch int64, w *write) error {
	w.committing = true
	go func() { w.done <- w.tx.Commit(r.ctx) }()
	passed, err := reachedOrDone(r.t, fmt.Sprintf("the step of the write at epoch %d to pass or refuse it", epoch), w.reached, w.done)
	if passed {
		// The write holds the gate at its hook from here, so close releases its commit even when
		// the read below fails.
		w.gated, w.passed = true, true
		fence, err := r.fence()
		if err != nil {
			return err
		}
		w.fence = fence
		return nil
	}
	if !errors.As(err, &w.stale) {
		return fmt.Errorf("the model grants the write at epoch %d the gate, and its commit answered %v before its step passed: want its step's StaleEpochError or its hook", epoch, err)
	}
	w.gated, w.fence = true, w.stale.Fence
	return nil
}

// reachedOrDone waits until a hook closes reached or the call it holds delivers on done, and
// reports which, with done's value: a step the model grants ends one way or the other once
// PostgreSQL grants its lock, and one the code holds back fails the wait.
func reachedOrDone[T any](t testing.TB, what string, reached <-chan struct{}, done <-chan T) (bool, T) {
	t.Helper()
	type outcome struct {
		reached bool
		value   T
	}
	o := testwait.Until(t, what, func() (outcome, bool) {
		select {
		case <-reached:
			return outcome{reached: true}, true
		case value := <-done:
			return outcome{value: value}, true
		default:
			return outcome{}, false
		}
	})
	return o.reached, o.value
}

func (r *replay) finish(epoch int64, w *write, model modelWriteState) error {
	switch model.phase {
	case "committed":
		if !w.passed {
			return fmt.Errorf("the model commits the write at epoch %d, which read the fence %d, and the code's step refused it: %v", epoch, model.seen, w.stale)
		}
		close(w.release)
		w.release = nil
		if err := testwait.Receive(r.t, fmt.Sprintf("the commit of the write at epoch %d", epoch), w.done); err != nil {
			return fmt.Errorf("the model commits the write at epoch %d, and its commit answered %w", epoch, err)
		}
		if model.raisedBefore != r.returned {
			return fmt.Errorf("the write at epoch %d committed after raises to %d had returned in the model and to %d in the code", epoch, model.raisedBefore, r.returned)
		}
		w.phase = "committed"
		r.covered.committed = true
	case "rolledBack":
		if w.passed {
			return fmt.Errorf("the model rolls back the write at epoch %d, which read the fence %d, and the code's step passed it", epoch, model.seen)
		}
		if w.stale.Epoch != epoch || w.stale.Fence != model.seen {
			return fmt.Errorf("the code refused the write at epoch %d with %v, want its epoch and the fence %d the model read", epoch, w.stale, model.seen)
		}
		w.phase = "rolledBack"
		r.covered.rolledBack = true
	default:
		return fmt.Errorf("the model finishes the write at epoch %d in the phase %q", epoch, model.phase)
	}
	want := map[string]string{"committed": legion.OutcomePassed, "rolledBack": legion.OutcomeStaleEpoch}[w.phase]
	if !slices.Equal(w.outcomes, []string{want}) {
		return fmt.Errorf("the step counted the write at epoch %d as %v, want [%s]", epoch, w.outcomes, want)
	}
	return nil
}

func (r *replay) raiseStep(state modelreplay.State, epoch int64) error {
	rs := r.raises[epoch]
	switch state.Action {
	case "ask":
		// The raise route hands every raise to RaiseFence, which answers one at or below the fence
		// it reads at once; the replay holds any other at its hook before its first lock, where the
		// model's raise waits.
		ctx, cancel := context.WithCancel(r.ctx)
		rs.queued, rs.proceed, rs.reached, rs.release = make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		rs.cancel, rs.done = cancel, make(chan raised, 1)
		queued, proceed, reached, release, done := rs.queued, rs.proceed, rs.reached, rs.release, rs.done
		go func() {
			defer cancel()
			result, err := legion.RaiseFence(ctx, r.database.Pool, r.project, epoch, "legion-daemon:"+r.project, legion.RaiseHooks{
				BeforeLocks: func() {
					close(queued)
					select {
					case <-proceed:
					case <-ctx.Done():
					}
				},
				AfterGate: func() {
					close(reached)
					<-release
				},
			})
			done <- raised{result, err}
		}()
		held, out := reachedOrDone(r.t, fmt.Sprintf("the raise to %d to answer at once or stop before its first lock", epoch), queued, done)
		if held {
			rs.state = "waiting"
			return nil
		}
		committed, err := r.fence()
		if err != nil {
			return err
		}
		fence := out.result.Fence.Epoch
		if out.err != nil || out.result.Raised || fence < epoch || fence != committed {
			return fmt.Errorf("RaiseFence to %d answered %+v, %v at once over the committed fence %d: want that fence, at or above its epoch, and nothing raised", epoch, out.result, out.err, committed)
		}
		rs.state, rs.proceed, rs.release = "returned", nil, nil
		r.returned = max(r.returned, epoch)
		r.covered.answeredBelow = r.covered.answeredBelow || epoch < fence
		r.covered.answeredAtFence = r.covered.answeredAtFence || epoch == fence
	case "gateRaise":
		if rs.state != "waiting" {
			return fmt.Errorf("the model grants the raise to %d the gate, which the code does not hold before its first lock", epoch)
		}
		close(rs.proceed)
		rs.proceed = nil
		held, out := reachedOrDone(r.t, fmt.Sprintf("the raise to %d to hold the gate", epoch), rs.reached, rs.done)
		if !held {
			rs.state = "answered"
			return fmt.Errorf("the model grants the raise to %d the gate, and RaiseFence answered %+v, %v before it held it", epoch, out.result, out.err)
		}
		rs.state = "holding"
	case "commitRaise":
		if rs.state != "holding" {
			return fmt.Errorf("the model commits the raise to %d, which the code does not hold at its gate", epoch)
		}
		// The raise holds the gate and has not committed, so the committed fence is the one it
		// reads under the gate.
		before, err := r.fence()
		if err != nil {
			return err
		}
		want, err := modelFence(state)
		if err != nil {
			return err
		}
		moved := want != before
		if err := r.queueBehind(epoch, moved); err != nil {
			return err
		}
		close(rs.release)
		rs.release = nil
		out := testwait.Receive(r.t, fmt.Sprintf("the commit of the raise to %d", epoch), rs.done)
		if out.err != nil {
			return fmt.Errorf("the model commits the raise to %d, and RaiseFence answered %w", epoch, out.err)
		}
		if out.result.Fence.Epoch != want || out.result.Raised != moved {
			return fmt.Errorf("RaiseFence to %d over the fence %d answered %+v, want the fence %d, raised %t", epoch, before, out.result, want, moved)
		}
		rs.state = "returned"
		r.returned = max(r.returned, epoch)
		if moved {
			r.covered.raised = true
		} else {
			r.covered.reread = true
		}
		return r.settleQueued(epoch, want, moved)
	}
	return nil
}

// compare holds the code's state to the model's after a step: the fence, each write and raise, and
// the gate as PostgreSQL grants it. A write the step refused rolled back at once in the code, where
// the model releases its gate only at its finish, so the gate's shared holders are the passed
// writes still open.
func (r *replay) compare(state modelreplay.State) error {
	want, err := modelFence(state)
	if err != nil {
		return err
	}
	fence, err := r.fence()
	if err != nil {
		return err
	}
	if fence != want {
		return fmt.Errorf("the fence is %d in the model and %d in the code", want, fence)
	}
	shared, raiseHolds := 0, false
	for _, epoch := range epochs {
		model, err := modelWrite(state, epoch)
		if err != nil {
			return err
		}
		w := r.writes[epoch]
		seen := int64(-1)
		if w.read {
			seen = w.fence
		}
		if model.phase != w.phase || model.gated != w.gated || model.seen != seen {
			return fmt.Errorf("the write at epoch %d is %+v in the model and {phase:%s gated:%t seen:%d} in the code", epoch, model, w.phase, w.gated, seen)
		}
		if w.passed && w.phase == "open" {
			shared++
		}
		var stored bool
		if err := r.database.Pool.QueryRow(r.ctx,
			`select exists (select from fence_model_writes where project_key = $1 and epoch = $2)`, r.project, epoch).Scan(&stored); err != nil {
			return unavailable("read whether the write at epoch %d stored its row: %w", epoch, err)
		}
		if stored != (w.phase == "committed") {
			return fmt.Errorf("the write at epoch %d is %s, and its row stored is %t", epoch, w.phase, stored)
		}
		modelRaise, err := modelRaise(state, epoch)
		if err != nil {
			return err
		}
		if modelRaise != r.raises[epoch].state {
			return fmt.Errorf("the raise to %d is %s in the model and %s in the code", epoch, modelRaise, r.raises[epoch].state)
		}
		raiseHolds = raiseHolds || modelRaise == "holding"
	}
	holders, exclusive, err := r.gate()
	if err != nil {
		return err
	}
	if holders != shared || exclusive != raiseHolds {
		return fmt.Errorf("the gate has %d shared holders and an exclusive one %t in PostgreSQL, want %d shared and %t exclusive", holders, exclusive, shared, raiseHolds)
	}
	return nil
}

// probe tries each raise the model refuses the gate because a passed write or another raise holds
// it, where the code holds the gate too: it must queue for the gate in PostgreSQL rather than take
// it. A write the model holds back from a raise's gate is probed by queueBehind. The probe is a
// RaiseFence of its own, which answers at once where the committed fence has reached its epoch, as
// a raise the model asks then does, so only a raise above the committed fence is probed.
func (r *replay) probe() error {
	var holder string
	for _, epoch := range epochs {
		if w := r.writes[epoch]; w.passed && w.phase == "open" {
			holder = fmt.Sprintf("the write at epoch %d", epoch)
		}
		if r.raises[epoch].state == "holding" {
			holder = fmt.Sprintf("the raise to %d", epoch)
		}
	}
	if holder == "" {
		return nil
	}
	fence, err := r.fence()
	if err != nil {
		return err
	}
	for _, epoch := range epochs {
		if key := fmt.Sprintf("raise %d behind %s", epoch, holder); r.raises[epoch].state == "waiting" && epoch > fence && !r.probed[key] {
			r.probed[key] = true
			if err := r.probeRaise(epoch, holder); err != nil {
				return err
			}
			r.covered.raiseProbed = true
		}
	}
	return nil
}

// probeRaise starts RaiseFence to epoch and waits until its request for the gate shows in
// pg_locks, exclusive and not granted, behind holder's: the code holding the raise back where the
// model does. Its hook, which runs once the raise holds the gate, or its answer coming first fails
// the probe. It then cancels the queued statement, so the probe's raise ends with nothing written,
// and waits until its backend has left the lock queue, where it would queue the next step's
// request for the gate behind its own.
func (r *replay) probeRaise(epoch int64, holder string) error {
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	reached, done := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := legion.RaiseFence(ctx, r.database.Pool, r.project, epoch, "legion-daemon:"+r.project, legion.RaiseHooks{AfterGate: func() {
			close(reached)
			<-ctx.Done()
		}})
		done <- err
	}()
	var tookGate, answered bool
	var answer error
	waiters := r.untilWaiters(fmt.Sprintf("the probe's RaiseFence to %d to queue for the gate %s holds", epoch, holder), func(waiters []gateWaiter) bool {
		select {
		case <-reached:
			tookGate = true
		case answer = <-done:
			answered = true
		default:
			return len(waiters) > 0
		}
		return true
	})
	switch {
	case tookGate:
		cancel()
		err := testwait.Receive(r.t, fmt.Sprintf("the probe's RaiseFence to %d to end", epoch), done)
		return fmt.Errorf("the model holds the raise to %d back from the gate %s holds, and RaiseFence took it (and then answered %v)", epoch, holder, err)
	case answered:
		return fmt.Errorf("the model holds the raise to %d back from the gate %s holds, and RaiseFence answered %v without waiting for it", epoch, holder, answer)
	case len(waiters) != 1 || waiters[0].mode != "ExclusiveLock":
		return fmt.Errorf("the probe's RaiseFence to %d behind %s left %+v waiting for the gate, want its one exclusive request", epoch, holder, waiters)
	}
	if _, err := r.database.Pool.Exec(r.ctx, `select pg_cancel_backend($1)`, waiters[0].pid); err != nil {
		return unavailable("cancel the probe's RaiseFence to %d: %w", epoch, err)
	}
	if err := testwait.Receive(r.t, fmt.Sprintf("the probe's RaiseFence to %d to end once cancelled", epoch), done); err == nil {
		return fmt.Errorf("the probe's RaiseFence to %d behind %s answered no error once cancelled", epoch, holder)
	}
	r.untilWaiters(fmt.Sprintf("no backend to wait for the gate of %s after the probe", r.project), func(waiters []gateWaiter) bool {
		return len(waiters) == 0
	})
	return nil
}

// queueBehind starts calls that wait behind the raise to epoch, which holds the gate: a probe
// write at the epoch of each write the model holds back from the gate, with no bound on its lock
// wait, and, where the model's commit of the raise moves the fence, a probe RaiseFence to epoch.
// Each must show in pg_locks waiting for the gate before the raise commits; one that ends first
// took the gate the raise holds, or did not wait for it, and leaves the probes. The model's own
// calls stay out of the queue, since PostgreSQL grants a released lock in queue order and the
// model in any order.
func (r *replay) queueBehind(epoch int64, moves bool) error {
	for _, e := range epochs {
		if w := r.writes[e]; w.phase == "open" && !w.gated {
			if err := r.queueWrite(e); err != nil {
				return err
			}
		}
	}
	if moves {
		done := make(chan raised, 1)
		r.queuedRaise = done
		go func() {
			result, err := legion.RaiseFence(r.ctx, r.database.Pool, r.project, epoch, "legion-daemon:"+r.project, legion.RaiseHooks{})
			done <- raised{result, err}
		}()
	}
	if len(r.queuedWrites) == 0 && r.queuedRaise == nil {
		return nil
	}
	var early error
	r.untilWaiters(fmt.Sprintf("the probes behind the raise to %d to queue for its gate", epoch), func(waiters []gateWaiter) bool {
		for i, q := range r.queuedWrites {
			select {
			case err := <-q.done:
				r.queuedWrites = slices.Delete(r.queuedWrites, i, i+1)
				early = fmt.Errorf("the model holds the write at epoch %d back from the gate the raise to %d holds, and the code's step ended with %v instead of waiting for it", q.epoch, epoch, err)
				return true
			default:
			}
		}
		if r.queuedRaise != nil {
			select {
			case out := <-r.queuedRaise:
				r.queuedRaise = nil
				early = fmt.Errorf("the probe's RaiseFence answered %+v, %v while the raise to %d held the gate, instead of waiting for it", out.result, out.err, epoch)
				return true
			default:
			}
		}
		return r.allQueued(waiters)
	})
	return early
}

// queueWrite begins a daemon write's transaction at epoch under the fence's step, writes a row of
// the probes' table, which no other transaction's key can hold, and starts its commit.
func (r *replay) queueWrite(epoch int64) error {
	tx, err := r.database.Pool.BeginTx(store.WithFenceStep(r.ctx, legion.TransactionStep(r.project, epoch, nil, nil)),
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return unavailable("begin the probe's write at epoch %d: %w", epoch, err)
	}
	q := &queuedWrite{epoch: epoch, done: make(chan error, 1)}
	if err := tx.QueryRow(r.ctx, `select pg_backend_pid()`).Scan(&q.pid); err != nil {
		_ = tx.Rollback(r.ctx)
		return unavailable("read the backend of the probe's write at epoch %d: %w", epoch, err)
	}
	if _, err := tx.Exec(r.ctx, `insert into fence_model_probes (project_key, epoch) values ($1, $2)`, r.project, epoch); err != nil {
		_ = tx.Rollback(r.ctx)
		return unavailable("the probe's write at epoch %d writes its row: %w", epoch, err)
	}
	r.queuedWrites = append(r.queuedWrites, q)
	go func() { q.done <- tx.Commit(r.ctx) }()
	return nil
}

// allQueued reports whether the backends waiting for the gate are the queued probes alone: each
// probe write's backend asking for it shared, and one more asking for it exclusively where a probe
// raise is queued.
func (r *replay) allQueued(waiters []gateWaiter) bool {
	want := len(r.queuedWrites)
	for _, q := range r.queuedWrites {
		if !slices.Contains(waiters, gateWaiter{pid: q.pid, mode: "ShareLock"}) {
			return false
		}
	}
	if r.queuedRaise != nil {
		want++
		if !slices.ContainsFunc(waiters, func(w gateWaiter) bool { return w.mode == "ExclusiveLock" }) {
			return false
		}
	}
	return len(waiters) == want
}

// settleQueued judges the probes once the raise to epoch has committed and left the fence at
// fence, moved where it raised it: a probe write the step refused names that fence, one it passed
// is at or above every raise returned by then (noOlderCommitAfterRaise), and the probe raise
// changed nothing and answers that fence.
func (r *replay) settleQueued(epoch, fence int64, moved bool) error {
	writes, queuedRaise := r.queuedWrites, r.queuedRaise
	r.queuedWrites, r.queuedRaise = nil, nil
	var failure error
	for _, q := range writes {
		err := testwait.Receive(r.t, fmt.Sprintf("the probe's write at epoch %d behind the raise to %d to end", q.epoch, epoch), q.done)
		var stale *legion.StaleEpochError
		switch {
		case failure != nil:
		case err == nil && q.epoch < r.returned:
			failure = fmt.Errorf("the probe's write at epoch %d, queued behind the raise to %d, committed after raises to %d had returned", q.epoch, epoch, r.returned)
		case err == nil:
		case errors.As(err, &stale):
			if stale.Epoch != q.epoch || stale.Fence != fence {
				failure = fmt.Errorf("the probe's write at epoch %d, queued behind the raise to %d, was refused with %v: want the fence %d the raise left", q.epoch, epoch, stale, fence)
			}
		default:
			failure = fmt.Errorf("the probe's write at epoch %d, queued behind the raise to %d, answered %w", q.epoch, epoch, err)
		}
		r.covered.writeQueued = r.covered.writeQueued || moved
	}
	if queuedRaise != nil {
		out := testwait.Receive(r.t, fmt.Sprintf("the probe's RaiseFence behind the raise to %d to end", epoch), queuedRaise)
		if failure == nil && (out.err != nil || out.result.Raised || out.result.Fence.Epoch != fence) {
			failure = fmt.Errorf("the probe's RaiseFence to %d, queued behind the raise to that epoch, answered %+v, %v: want the fence %d, raised false", epoch, out.result, out.err, fence)
		}
		r.covered.raiseQueued = true
	}
	return failure
}

// gateWaiter is a backend that waits for the project's gate, and the mode it asks for.
type gateWaiter struct {
	pid  int32
	mode string
}

// untilWaiters reads the backends that wait for the project's gate until holds reports true of a
// reading, and returns that reading; a read that fails fails the test, naming the trace's state.
func (r *replay) untilWaiters(what string, holds func([]gateWaiter) bool) []gateWaiter {
	r.t.Helper()
	return testwait.Until(r.t, what, func() ([]gateWaiter, bool) {
		rows, err := r.database.Pool.Query(r.ctx, `
			select pid, mode from pg_locks
			where locktype = 'advisory' and objsubid = 2 and not granted
				and database = (select oid from pg_database where datname = current_database())
				and classid::bigint = $1 and objid::bigint = (hashtext($2)::bigint & 4294967295)`,
			legion.FenceGateNamespace, r.project)
		if err != nil {
			r.t.Fatal(unavailable("%s: read who waits for the gate of %s, for %s: %w", r.at, r.project, what, err))
		}
		waiters, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (gateWaiter, error) {
			var w gateWaiter
			return w, row.Scan(&w.pid, &w.mode)
		})
		if err != nil {
			r.t.Fatal(unavailable("%s: read who waits for the gate of %s, for %s: %w", r.at, r.project, what, err))
		}
		return waiters, holds(waiters)
	})
}

// gate is how many backends hold the project's gate shared, and whether one holds it exclusively.
func (r *replay) gate() (int, bool, error) {
	var shared int
	var exclusive bool
	if err := r.database.Pool.QueryRow(r.ctx, `
		select count(*) filter (where mode = 'ShareLock'), bool_or(mode = 'ExclusiveLock') is true
		from pg_locks
		where locktype = 'advisory' and objsubid = 2 and granted
			and database = (select oid from pg_database where datname = current_database())
			and classid::bigint = $1 and objid::bigint = (hashtext($2)::bigint & 4294967295)`,
		legion.FenceGateNamespace, r.project).Scan(&shared, &exclusive); err != nil {
		return 0, false, unavailable("read the gate of %s: %w", r.project, err)
	}
	return shared, exclusive, nil
}

// fence is the project's fence as the replay reads it itself, as gate reads the gate, so that a
// failed read is the replay's own and no fence code stands between: no row is a fence of 0.
func (r *replay) fence() (int64, error) {
	var epoch int64
	if err := r.database.Pool.QueryRow(r.ctx,
		`select coalesce(max(epoch), 0) from legion_fences where project_key = $1`, r.project).Scan(&epoch); err != nil {
		return 0, unavailable("read the fence of %s: %w", r.project, err)
	}
	return epoch, nil
}

// pick is the epoch the model's nondeterministic pick name chose for this step.
func pick(state modelreplay.State, name string) (int64, error) {
	chosen, ok := state.NondetPicks[name].(modelreplay.Variant)
	if !ok || chosen.Tag != "Some" {
		return 0, fmt.Errorf("expected an epoch in the nondeterministic pick %s, got %v", name, state.NondetPicks[name])
	}
	epoch, err := integer(chosen.Value)
	if err != nil || !slices.Contains(epochs, epoch) {
		return 0, fmt.Errorf("expected an epoch of %v in the pick %s, got %v", epochs, name, chosen.Value)
	}
	return epoch, nil
}

// modelWriteState is fence.qnt's Write record.
type modelWriteState struct {
	phase              string
	gated              bool
	seen, raisedBefore int64
}

func modelFence(state modelreplay.State) (int64, error) {
	fence, err := integer(state.Vars["fence"])
	if err != nil {
		return 0, fmt.Errorf("the model's fence: %w", err)
	}
	return fence, nil
}

func modelWrite(state modelreplay.State, epoch int64) (modelWriteState, error) {
	value, err := entry(state.Vars["writes"], epoch)
	if err != nil {
		return modelWriteState{}, fmt.Errorf("the model's write at epoch %d: %w", epoch, err)
	}
	record, ok := value.(modelreplay.Record)
	phase, phaseOK := record["phase"].(string)
	gated, gatedOK := record["gated"].(bool)
	seen, seenErr := integer(record["seen"])
	raisedBefore, raisedErr := integer(record["raisedBefore"])
	if !ok || !phaseOK || !gatedOK || seenErr != nil || raisedErr != nil {
		return modelWriteState{}, fmt.Errorf("the model's write at epoch %d is %v, want a Write record", epoch, value)
	}
	return modelWriteState{phase: phase, gated: gated, seen: seen, raisedBefore: raisedBefore}, nil
}

func modelRaise(state modelreplay.State, epoch int64) (string, error) {
	value, err := entry(state.Vars["raises"], epoch)
	if err != nil {
		return "", fmt.Errorf("the model's raise to %d: %w", epoch, err)
	}
	raise, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("the model's raise to %d is %v, want a string", epoch, value)
	}
	return raise, nil
}

// entry is the value of an ITF map keyed by epochs at epoch.
func entry(value modelreplay.Value, epoch int64) (modelreplay.Value, error) {
	entries, ok := value.(modelreplay.Map)
	if !ok {
		return nil, fmt.Errorf("expected an ITF map, got %v", value)
	}
	for _, e := range entries {
		if key, err := integer(e.Key); err == nil && key == epoch {
			return e.Value, nil
		}
	}
	return nil, fmt.Errorf("the map %v has no entry %d", value, epoch)
}

func integer(value modelreplay.Value) (int64, error) {
	n, ok := value.(*big.Int)
	if !ok || !n.IsInt64() {
		return 0, fmt.Errorf("expected an int64 ITF integer, got %v", value)
	}
	return n.Int64(), nil
}

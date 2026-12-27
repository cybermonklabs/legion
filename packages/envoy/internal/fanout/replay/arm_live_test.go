//go:build natslive

package replay_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The arms' settings for a replay.
const (
	// freshnessWindow stands for one epoch of the model's clock in the authority profile: each
	// epoch's records are stored within it of each other, and a tick waits past it on the wall
	// clock, so a record stored after the tick is outside the window of every record before it.
	// A restore that meets a pass in flight stops the owner only once the pass's write has waited
	// out the bus's request wait, with no tick, so the window holds that wait and the epoch's
	// other steps.
	freshnessWindow = bus.RequestTimeout + 10*time.Second
	// stepWait bounds one arm operation of a replay step on the wall clock.
	stepWait = 30 * time.Second
	// receiveWait is how long a step's pull waits for its source (scan.Config.CheckpointEvery,
	// which bounds a pull): every source a replay step takes is stored before the step.
	receiveWait = 2 * time.Second
	// beyondTheTrace is past the fake clock's span in any trace. The model leaves out fence refresh
	// and liveness, so an owner's FenceRefreshEvery and LivenessEvery are set past it, and no
	// refresh or renewal writes in a replay; the fence and liveness tests cover both.
	beyondTheTrace = 100000 * time.Hour
	// tickJump is how far the model's tick moves the fake clock in the absence profile: past
	// protocol.AbsenceLimit, so the next check of absence weighs the absent context's limit.
	tickJump = 73 * time.Hour
	// absenceEvery is a routed owner's checkpoint interval, at which its run checks absence (Run of
	// router.Owner): longer than tickJump, so only an absence retirement's move of the clock reaches
	// a check, and no tick does.
	absenceEvery = 80 * time.Hour
	// passEvery is the authority writer's interval: a routed owner passes at its first turn and
	// at each move of its clock past it, which is how a replay takes the model's writerPass on the
	// router arm.
	passEvery = time.Hour
	// retryEvery is an owner's retry interval (scan.Config.RetryEvery): a routed owner's turn, and
	// the wait after which an owner reads again where a read decided nothing.
	retryEvery = 100 * time.Millisecond
)

// arm is one prototype as a replay drives it. Model term t's process is the arm's owner of the
// replay's acquisition for t, on a connection of its own; each operation is one the arm's code
// exposes, run with nothing turned off.
type arm interface {
	// contend begins term's acquisition and takes its first step, the owner key.
	contend(term int) error
	installCopyFence(term int) error
	installMailboxFence(term int) error
	// activate is the acquisition's last step.
	activate(term int) error
	// rebuildStep takes one step of term's rebuild, and reports whether it has ended.
	rebuildStep(term int) (bool, error)
	// start ends term's activation once its rebuild has ended.
	start(term int) error
	// stop stops term's owner as its process ends: it commits nothing more and writes nothing.
	stop(term int)
	// resumedThrough reads the owner's source position after activation, before it receives any
	// source from the replay. A restart must resume at the model's position, not just keep its role.
	resumedThrough(term int) (position, error)
	// copyThrough takes term's copy steps until the arm has decided its source at seq.
	copyThrough(term int, seq uint64) error
	// commit takes term's commit step.
	commit(term int) error
	// startPass begins term's authority pass, as the model's writerCopy does: it returns once the
	// pass's copy is stored in ENVOY_CONTROL, with its sequence there, and the write of its pass
	// record is held in flight, or once the owner stopped, with 0.
	startPass(term int) (uint64, error)
	// landPass lets term's pass in flight go on, as the model's writerPass does, and returns once
	// it has ended: its pass record stored, or the owner stopped. After a hold, the write it held
	// was cut, and the pass ends as the arm ends a write the hold left unanswered.
	landPass(term int) error
	// checkAbsence has term's owner check absence at the fake clock's time.
	checkAbsence(term int) error
	// hold breaks every storage connection of the arm until heal, as a restore holds its writers.
	hold()
	heal()
	// tick moves the fake clocks by d.
	tick(d time.Duration)
	// stopped is term's owner's stop, nil while it runs.
	stopped(term int) error
	// role is term's process as the model names it: idle, acquiring, active or stopped.
	role(term int) string
	// settled is the last source term's owner has settled every write through, false where the arm
	// does not read it from outside its owner's goroutine.
	settled(term int) (uint64, bool)
	// armTerm is the arm's term of model term, 0 before the replay acquired it.
	armTerm(term int) uint64
	// connections are the arm's storage connections, each through a proxy that records what it sent.
	connections() []connection
}

// holder names model term's replica.
func holder(term int) string { return "replica-" + strconv.Itoa(term) }

// connect is a storage connection for model term's owner, through a proxy a hold cuts, which
// reconnects once the hold ends, as the storage connection of a replica a restore holds does.
func connect(w *world, term int) (*natsgo.Conn, *testnats.Proxy) {
	allowReconnect := func(o *natsgo.Options) error {
		o.AllowReconnect = true
		return nil
	}
	conn, proxy := w.rig.ConnectFanout(w.t, (term-1)%3, allowReconnect, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	if w.retained != nil {
		w.retained.observeConnection(term, conn, proxy)
	}
	return conn, proxy
}

// scanConfig is model term's scan arm configuration on w, on clk.
func scanConfig(w *world, term int, clk *clocktest.Fake) scan.Config {
	return scan.Config{
		Partitions: 1, Holder: holder(term), ContextCap: 8,
		ScopePermits: native.ScopePermits, FreshnessWindow: freshnessWindow,
		Authority: store.AuthorityConfig{
			Projects: []string{projectP}, CipherURL: w.cipher.url, CipherAccount: bearer("fanout"), Visibility: privateProjects{}, PassEvery: passEvery,
		},
		CheckpointEvery: receiveWait, LivenessEvery: beyondTheTrace, FenceRefreshEvery: beyondTheTrace,
		RetryEvery: retryEvery, Clock: clk, Logger: slog.New(slog.NewMultiHandler(&w.logs, slog.Default().Handler())),
	}
}

// stepContext bounds one arm operation.
func stepContext(t testing.TB) (context.Context, context.CancelFunc) {
	return context.WithTimeout(testnats.Context(t), stepWait)
}

// retrying runs step and meanwhile moves clk to each retry wait armed on it: the earliest pending
// timer, where it is due exactly one of retries from clk's present and no timer pending at clk's
// last move shares its moment. A read that decides nothing yet (store.ErrUndecided), as a direct
// get a follower answers before it applied the witness, or a write a reconnecting client refused,
// is made again after such a wait: production waits it on the wall clock and the model's step
// takes no time for it, while a fake nothing else moves would hold the step until stepWait.
func retrying(clk *clocktest.Fake, retries []time.Duration, step func() error) error {
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		poll := time.NewTicker(5 * time.Millisecond)
		defer poll.Stop()
		var carried []time.Time
		for {
			select {
			case <-done:
				return
			case <-poll.C:
			}
			clk.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				if len(armed) == 0 || slices.ContainsFunc(carried, armed[0].Equal) {
					return now, false
				}
				due := armed[0]
				if !slices.ContainsFunc(retries, func(d time.Duration) bool { return due.Equal(now.Add(d)) }) {
					return now, false
				}
				carried = slices.DeleteFunc(armed, func(at time.Time) bool { return !at.After(due) })
				return due, true
			})
		}
	}()
	defer func() {
		close(done)
		<-finished
	}()
	return step()
}

// acquisitionStep runs step, a step of the acquisition whose term's own fake clock is clk,
// retrying its waits of retryEvery and of scan.DefaultRetryEvery, which store's retries wait.
// Until its activation returns, a term's clock carries only its acquisition's waits and the
// intervals of the owner the activation starts, each due a checkpoint interval or more after its
// arm, so no move fires a timer the model's steps move: a running owner's turn, or a checkpoint,
// liveness or pass interval.
func acquisitionStep(clk *clocktest.Fake, step func() error) error {
	return retrying(clk, []time.Duration{retryEvery, scan.DefaultRetryEvery}, step)
}

// passInFlight is a term's authority pass between its copy and its pass record: held is the
// write of its pass record that term's proxy holds back. On the scan arm, the pass runs on a
// goroutine of its own, which cancel ends and which closes ended with its error err.
type passInFlight struct {
	held   *testnats.Withheld
	cancel context.CancelFunc
	ended  chan struct{}
	err    error
}

// holdPassRecord holds back, on proxy, each write of a pass record to ENVOY_NOTIFICATIONS: a
// message on the pass subject that carries control_stream_id, which a validation record there
// does not.
func holdPassRecord(proxy *testnats.Proxy) *testnats.Withheld {
	return proxy.Withhold(native.AuthorityPassSubject, `"control_stream_id"`)
}

// awaitCopy waits until ENVOY_CONTROL holds a pass copy past after and held has held back the
// write of its pass record, and answers the copy's sequence; or until ended reports that the pass
// or its owner ended first, and answers 0.
func (w *world) awaitCopy(what string, after uint64, held *testnats.Withheld, ended func() bool) uint64 {
	w.t.Helper()
	return testwait.Until(w.t, what, func() (uint64, bool) {
		select {
		case <-held.Held():
			if c, ok := w.copyAfter(after); ok {
				return c.Sequence, true
			}
		default:
		}
		return 0, ended()
	})
}

// connection is one owner's storage connection, the proxy a hold cuts, and the replica's pinned
// connection, which goes through the same proxy; the router's own connection has no pinned one.
type connection struct {
	conn   *natsgo.Conn
	proxy  *testnats.Proxy
	pinned *store.PinnedClient
}

// restore ends c's hold and returns once the replica has both its connections back: the storage
// connection reconnected in place, and the pinned connection dialled anew. The hold ends the
// pinned connection too, and a replica confirms a registration only on the replacement, once it
// has dialled it, so the model's step after the restore needs it.
func (c connection) restore(t *testing.T) {
	before := c.conn.Stats().Reconnects
	var ended *bus.Client
	if c.pinned != nil {
		ended = c.pinned.Client()
	}
	c.proxy.Restore()
	testwait.Until(t, "a held storage connection to reconnect", func() (uint64, bool) {
		n := c.conn.Stats().Reconnects
		return n, n > before && c.conn.IsConnected()
	})
	if c.pinned == nil {
		return
	}
	testwait.Until(t, "the replica to dial its pinned connection again", func() (bool, bool) {
		client := c.pinned.Client()
		dialled := client != ended && client.Connected()
		return dialled, dialled
	})
}

// scanArm drives the scan arm: each model term's owner is a scan.Partition the replay steps
// itself (CopyStep, CommitStep, RebuildStep, Pass, CheckAbsence, RecoverAfterHold).
type scanArm struct {
	w *world
	// clocks are each model term's own fake clock (acquisitionStep), and at is the model's moment
	// on them: where tick has taken them all, and where a new term's clock starts.
	clocks map[int]*clocktest.Fake
	at     time.Time
	acq    map[int]*scan.Acquisition
	parts  map[int]*scan.Partition
	conns  map[int]connection
	passes map[int]*passInFlight
}

func newScanArm(w *world) *scanArm {
	return &scanArm{
		w: w, clocks: map[int]*clocktest.Fake{}, at: time.Now(),
		acq: map[int]*scan.Acquisition{}, parts: map[int]*scan.Partition{}, conns: map[int]connection{},
		passes: map[int]*passInFlight{},
	}
}

func (a *scanArm) contend(term int) error {
	conn, proxy := connect(a.w, term)
	if a.w.fault != nil {
		a.w.fault(term, proxy)
	}
	at := a.at
	if !a.w.clockFloor.IsZero() {
		at = maxTime(at, a.w.clockFloor)
		for _, previous := range a.clocks {
			at = maxTime(at, previous.Now())
		}
	}
	clk := clocktest.New(at)
	a.clocks[term] = clk
	cfg := scanConfig(a.w, term, clk)
	cfg.Pinned = a.w.rig.KeepPinned(a.w.t, proxy.URL())
	a.conns[term] = connection{conn: conn, proxy: proxy, pinned: cfg.Pinned}
	return acquisitionStep(clk, func() error {
		ctx, cancel := stepContext(a.w.t)
		defer cancel()
		acq, err := scan.Contend(ctx, conn, cfg, 0)
		if err != nil {
			return err
		}
		a.acq[term] = acq
		a.w.t.Cleanup(acq.Close)
		return acq.TakeOwnerKey(acquisitionContext(a.w))
	})
}

// acquisitionContext is the context of an acquisition's first step, the owner key: the read of the
// partition's state that step starts goes on after it returns, until the activation joins it
// (store.Contender.Activate), so it ends with the test or the acquisition's Close, not the step.
func acquisitionContext(w *world) context.Context { return testnats.Context(w.t) }

func (a *scanArm) step(term int, f func(context.Context, *scan.Acquisition) error) error {
	acq, ok := a.acq[term]
	if !ok {
		return fmt.Errorf("term %d has no acquisition", term)
	}
	return acquisitionStep(a.clocks[term], func() error {
		ctx, cancel := stepContext(a.w.t)
		defer cancel()
		return f(ctx, acq)
	})
}

func (a *scanArm) installCopyFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *scan.Acquisition) error { return acq.InstallCopyFence(ctx) })
}

// installMailboxFence installs the mailbox fence and, for partition 0, the control fence, which
// the model takes as one step.
func (a *scanArm) installMailboxFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *scan.Acquisition) error {
		if err := acq.InstallMailboxFence(ctx); err != nil {
			return err
		}
		return acq.InstallControlFence(ctx)
	})
}

func (a *scanArm) activate(term int) error {
	return a.step(term, func(ctx context.Context, acq *scan.Acquisition) error {
		p, err := acq.Activate(ctx)
		if err == nil {
			a.parts[term] = p
		}
		return err
	})
}

func (a *scanArm) owner(term int) (*scan.Partition, error) {
	p, ok := a.parts[term]
	if !ok {
		return nil, fmt.Errorf("term %d has no owner", term)
	}
	return p, nil
}

func (a *scanArm) rebuildStep(term int) (bool, error) {
	p, err := a.owner(term)
	if err != nil {
		return false, err
	}
	return decidedRebuildStep(a.w, a.clocks[term], p.RebuildStep)
}

// decidedRebuildStep takes one step of an owner's rebuild through step, and takes it again while
// it answers that its read decides nothing yet (store.ErrUndecided), as FinishRebuild does after
// each retry interval: the rebuild reads its restore boundary beside its steps, putting its sync
// record and polling its landing every store.HeadLandingPoll on clk, so a step at the stream's
// tail can come before that read has handed the boundary over.
func decidedRebuildStep(w *world, clk *clocktest.Fake, step func(context.Context) (bool, error)) (bool, error) {
	var done bool
	err := retrying(clk, []time.Duration{store.HeadLandingPoll}, func() error {
		var stepErr error
		done = testwait.Until(w.t, "a rebuild step that decides", func() (bool, bool) {
			ctx, cancel := stepContext(w.t)
			defer cancel()
			var d bool
			d, stepErr = step(ctx)
			return d, !errors.Is(stepErr, store.ErrUndecided)
		})
		return stepErr
	})
	return done, err
}

// rebuildThrough takes term's rebuild steps until the rebuild has handed its owner the source at
// seq, after every one before it, or until the rebuild has ended, and reports whether it has: at
// most one step for each source up to seq and one more for its rebuild_complete markers.
func (a *scanArm) rebuildThrough(term int, seq uint64) (bool, error) {
	p, err := a.owner(term)
	if err != nil {
		return false, err
	}
	last := a.w.streamLast(bus.Stream)
	limit := int(min(seq, last)-min(seq, last, p.Seen())) + 1
	for steps := 0; p.Seen() < seq; steps++ {
		if steps > limit {
			return false, fmt.Errorf("term %d's rebuild did not hand its owner source %d in %d steps: it handed %d", term, seq, steps, p.Seen())
		}
		done, err := a.rebuildStep(term)
		if err != nil || done {
			return done, err
		}
	}
	return false, nil
}

func (a *scanArm) start(term int) error {
	p, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.Start(ctx)
}

// stop ends term's owner. A pass it holds in flight is cut before its record's held write reaches
// the server, so the retired process stores no pass, as the model's restart discards it.
func (a *scanArm) stop(term int) {
	if pf, ok := a.passes[term]; ok {
		delete(a.passes, term)
		a.conns[term].proxy.Cut()
		pf.held.Release()
		pf.cancel()
		<-pf.ended
	}
	if acq, ok := a.acq[term]; ok {
		acq.Close()
	}
}

func (a *scanArm) resumedThrough(term int) (position, error) {
	p, err := a.owner(term)
	if err != nil {
		return position{}, err
	}
	return position{identity: p.Identity(), seq: p.Seen()}, nil
}

// copyThrough takes term's copy steps until its owner has settled seq, at most one for each
// source up to seq and one more for a source held for a read.
func (a *scanArm) copyThrough(term int, seq uint64) error {
	p, err := a.owner(term)
	if err != nil {
		return err
	}
	limit := int(seq-min(seq, p.Settled())) + 1
	for steps := 0; p.Settled() < seq; steps++ {
		if steps > limit {
			return fmt.Errorf("term %d's owner did not settle source %d in %d copy steps: it settled %d", term, seq, steps, p.Settled())
		}
		ctx, cancel := stepContext(a.w.t)
		err := p.CopyStep(ctx)
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *scanArm) commit(term int) error {
	p, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.CommitStep(ctx)
}

// pass runs term's whole authority pass, as the setup's pass that puts the set in force does.
func (a *scanArm) pass(term int) error {
	p, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.Pass(ctx)
}

// startPass runs term's pass on a goroutine of its own, since it stays in flight across the
// model's steps until writerPass, with its pass record's write held back. Its context carries no
// deadline, as the one the owner's run passes on (scan.Partition.runPass), so a write of the pass
// waits for its answer as long as the bus's own request wait, after which a write the hold left
// unanswered stops the owner.
func (a *scanArm) startPass(term int) (uint64, error) {
	p, err := a.owner(term)
	if err != nil {
		return 0, err
	}
	after := a.w.streamLast(topology.ControlStream)
	ctx, cancel := context.WithCancel(context.WithoutCancel(testnats.Context(a.w.t)))
	a.w.t.Cleanup(cancel)
	pf := &passInFlight{held: holdPassRecord(a.conns[term].proxy), cancel: cancel, ended: make(chan struct{})}
	a.passes[term] = pf
	go func() {
		defer close(pf.ended)
		pf.err = p.Pass(ctx)
	}()
	seq := a.w.awaitCopy(fmt.Sprintf("term %d's pass copy", term), after, pf.held, func() bool {
		select {
		case <-pf.ended:
			return true
		default:
			return p.Err() != nil
		}
	})
	if seq == 0 {
		return 0, a.landPass(term)
	}
	return seq, nil
}

// landPass sends term's held pass record on and waits for its pass to end, retrying, on term's
// clock, the waits of store's retries (scan.DefaultRetryEvery) its write makes.
func (a *scanArm) landPass(term int) error {
	pf, ok := a.passes[term]
	if !ok {
		return fmt.Errorf("term %d holds no pass in flight", term)
	}
	delete(a.passes, term)
	pf.held.Release()
	return retrying(a.clocks[term], []time.Duration{scan.DefaultRetryEvery}, func() error {
		ctx, cancel := stepContext(a.w.t)
		defer cancel()
		select {
		case <-pf.ended:
			return pf.err
		case <-ctx.Done():
			return fmt.Errorf("term %d's pass did not end once its pass record was sent on: %w", term, ctx.Err())
		}
	})
}

func (a *scanArm) checkAbsence(term int) error {
	p, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.CheckAbsence(ctx, a.clocks[term].Now())
}

func (a *scanArm) recoverAfterHold(term int) (bool, error) {
	p, err := a.owner(term)
	if err != nil {
		return false, err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.RecoverAfterHold(ctx)
}

func (a *scanArm) hold() {
	for _, c := range a.conns {
		c.proxy.Cut()
	}
}

func (a *scanArm) heal() {
	for _, c := range a.conns {
		c.restore(a.w.t)
	}
}

func (a *scanArm) tick(d time.Duration) {
	a.at = a.at.Add(d)
	for _, clk := range a.clocks {
		clk.Advance(d)
	}
}

func (a *scanArm) stopped(term int) error {
	p, ok := a.parts[term]
	if !ok {
		return nil
	}
	return p.Err()
}

func (a *scanArm) role(term int) string {
	switch p, ok := a.parts[term]; {
	case ok && p.Err() != nil:
		return "stopped"
	case ok:
		return "active"
	case a.acq[term] != nil:
		return "acquiring"
	}
	return "idle"
}

func (a *scanArm) settled(term int) (uint64, bool) {
	p, ok := a.parts[term]
	if !ok {
		return 0, true
	}
	return p.Settled(), true
}

func (a *scanArm) armTerm(term int) uint64 {
	if acq, ok := a.acq[term]; ok {
		return acq.Term()
	}
	return 0
}

func (a *scanArm) connections() []connection { return values(a.conns) }

// routerArm drives the read-once router arm: one router, activated in setup, routes every source
// to the owner of partition 0, a router.Owner each model term's acquisition makes, whose Run serves
// its routes. A model copy step completes when the owner has confirmed the router's route, and a
// commit step when the owner has committed and the router acknowledged (decision 6).
type routerArm struct {
	w      *world
	router *router.Router
	rconn  connection
	// routed is the last source of ENVOY_NOTIFICATIONS the router has routed, clamped by heal to a
	// restore's last kept sequence, past which the router routes the sources that reuse them, and
	// to the router's checkpoint where a restore of envoy_fanout took it below committed, the
	// router's last committed checkpoint, after which the router routes each source again
	// (router.Router.CopyStep).
	routed, committed uint64
	clocks            map[int]*clocktest.Fake
	acq               map[int]*router.OwnerAcquisition
	owners            map[int]*router.Owner
	passes            map[int]*passInFlight
	stops             map[int]func()
	conns             map[int]connection
	// watch is a storage connection no hold cuts, on which resumedThrough asks an owner its
	// position.
	watch *natsgo.Conn
	// held is the newest source the router routed before an event that may leave the owner it
	// routes to behind it: a restore of ENVOY_MAILBOXES, as the last heal left it, which may have
	// taken the copies its owners confirmed, or a restart, whose owner resumes from its checkpoint
	// (restarted).
	held uint64
	// window is each source the router routed to partition 0's owner, in order, those past routed
	// aside: the sources the router's re-route sends again (reroute).
	window []uint64
	// turnPasses are, by model term, how many passes the routed owner's run may store at turns no
	// writerCopy brought (turnPassLinks): one at its first turn (start), and one at the first turn
	// after each move of its clock past its pass interval other than writerCopy's (advance).
	turnPasses map[int]int
}

func newRouterArm(w *world) *routerArm {
	return &routerArm{
		w: w, clocks: map[int]*clocktest.Fake{}, acq: map[int]*router.OwnerAcquisition{},
		owners: map[int]*router.Owner{}, passes: map[int]*passInFlight{}, stops: map[int]func(){}, conns: map[int]connection{},
		turnPasses: map[int]int{},
	}
}

// routerConfig is model term's configuration of the router arm on clk; term 0 is the router's,
// which runs on the wall clock, since its routes wait on it for an owner's answer.
func routerConfig(w *world, term int, clk *clocktest.Fake) router.Config {
	cfg := router.Config{Config: scanConfig(w, term, clk), RouteWait: time.Second}
	if term == 0 {
		cfg.Holder, cfg.Clock = "router", nil
	} else {
		cfg.CheckpointEvery = absenceEvery
	}
	return cfg
}

// activateRouter activates the router in setup, and opens the connection resumedThrough asks an
// owner its position on.
func (a *routerArm) activateRouter() error {
	conn, proxy := connect(a.w, 1)
	a.rconn = connection{conn: conn, proxy: proxy}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	r, err := fanouttest.Activate(ctx, func(ctx context.Context) (*router.Router, error) {
		return router.ActivateRouter(ctx, conn, routerConfig(a.w, 0, nil))
	})
	if err != nil {
		return err
	}
	a.router = r
	a.committed, _ = a.storedCheckpoint()
	a.w.t.Cleanup(r.Close)
	a.watch, _ = a.w.rig.ConnectFanout(a.w.t, 2)
	return nil
}

// resumedThrough asks the owner's running goroutine for its position through a commit route whose
// After is unreachable. The owner reports StatusBehind with Seen and commits nothing.
func (a *routerArm) resumedThrough(term int) (position, error) {
	identity := a.w.identity(bus.Stream)
	probe, err := json.Marshal(router.Route{Step: router.StepCommit, Term: a.router.Term(), StreamID: identity, After: math.MaxUint64})
	if err != nil {
		return position{}, err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	msg, err := a.watch.RequestWithContext(ctx, router.RouteSubject(0), probe)
	if err != nil {
		return position{}, fmt.Errorf("ask term %d's owner a commit step it is behind: %w", term, err)
	}
	var answer router.Confirmation
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Status != router.StatusBehind {
		return position{}, fmt.Errorf("term %d's owner answered a commit step it is behind with %s, %v", term, msg.Data, err)
	}
	return position{identity: identity, seq: answer.Seq}, nil
}

func (a *routerArm) contend(term int) error {
	conn, proxy := connect(a.w, term)
	if a.w.fault != nil {
		a.w.fault(term, proxy)
	}
	at := time.Now()
	if !a.w.clockFloor.IsZero() {
		at = maxTime(at, a.w.clockFloor)
		for _, previous := range a.clocks {
			at = maxTime(at, previous.Now())
		}
	}
	clk := clocktest.New(at)
	a.clocks[term] = clk
	cfg := routerConfig(a.w, term, clk)
	cfg.Pinned = a.w.rig.KeepPinned(a.w.t, proxy.URL())
	a.conns[term] = connection{conn: conn, proxy: proxy, pinned: cfg.Pinned}
	return acquisitionStep(clk, func() error {
		ctx, cancel := stepContext(a.w.t)
		defer cancel()
		acq, err := router.ContendOwner(ctx, conn, cfg, 0)
		if err != nil {
			return err
		}
		a.acq[term] = acq
		a.w.t.Cleanup(acq.Close)
		return acq.TakeOwnerKey(acquisitionContext(a.w))
	})
}

func (a *routerArm) step(term int, f func(context.Context, *router.OwnerAcquisition) error) error {
	acq, ok := a.acq[term]
	if !ok {
		return fmt.Errorf("term %d has no acquisition", term)
	}
	return acquisitionStep(a.clocks[term], func() error {
		ctx, cancel := stepContext(a.w.t)
		defer cancel()
		return f(ctx, acq)
	})
}

func (a *routerArm) installCopyFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *router.OwnerAcquisition) error { return acq.InstallCopyFence(ctx) })
}

// installMailboxFence installs the mailbox fence and, for partition 0, the control fence, which
// the model takes as one step.
func (a *routerArm) installMailboxFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *router.OwnerAcquisition) error {
		if err := acq.InstallMailboxFence(ctx); err != nil {
			return err
		}
		return acq.InstallControlFence(ctx)
	})
}

func (a *routerArm) activate(term int) error {
	return a.step(term, func(ctx context.Context, acq *router.OwnerAcquisition) error {
		o, err := acq.Activate(ctx)
		if err == nil {
			a.owners[term] = o
		}
		return err
	})
}

func (a *routerArm) owner(term int) (*router.Owner, error) {
	o, ok := a.owners[term]
	if !ok {
		return nil, fmt.Errorf("term %d has no owner", term)
	}
	return o, nil
}

func (a *routerArm) rebuildStep(term int) (bool, error) {
	o, err := a.owner(term)
	if err != nil {
		return false, err
	}
	return decidedRebuildStep(a.w, a.clocks[term], o.RebuildStep)
}

// start starts term's owner and its Run, which serves its routes until the test ends.
func (a *routerArm) start(term int) error {
	o, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	if err := o.Start(ctx); err != nil {
		return err
	}
	run, cancelRun := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = o.Run(run)
	}()
	var once sync.Once
	halt := func() {
		once.Do(func() {
			cancelRun()
			<-done
			o.Close()
		})
	}
	a.stops[term] = halt
	a.w.t.Cleanup(halt)
	a.turnPasses[term]++
	return nil
}

// stop ends term's owner. A pass it holds in flight is cut before its record's held write reaches
// the server, so the retired process stores no pass, as the model's restart discards it.
func (a *routerArm) stop(term int) {
	if pf, ok := a.passes[term]; ok {
		delete(a.passes, term)
		a.conns[term].proxy.Cut()
		pf.held.Release()
	}
	if halt, ok := a.stops[term]; ok {
		halt()
		delete(a.stops, term)
	} else if acq, ok := a.acq[term]; ok {
		acq.Close()
	}
}

// advance waits for a routed owner's turn both before and after moving its clock. Otherwise the
// next timer may be armed only after the move, or later model ticks may coalesce into the first
// absence check before that check starts the absence clocks.
func (a *routerArm) advance(term int, d time.Duration) {
	a.awaitTurn(term)
	a.clocks[term].Advance(d)
	if d >= passEvery {
		a.turnPasses[term]++
	}
	a.awaitTurn(term)
}

// firstTurn gives term's owner, just started, the first turn of its run, a retry interval after
// its start as production's run takes it, and returns once that turn has ended, retrying, on
// term's clock, the waits of store's retries (scan.DefaultRetryEvery) its pass makes. That turn
// passes, a pass no step of the model takes, and a hold that cut a write of it would stop the
// owner where the model's next step meets no pass in flight. A question (resumedThrough) brings a
// turn too, but the owner answers it before the turn, so the step that asked would end with the
// pass in flight.
func (a *routerArm) firstTurn(term int) {
	a.awaitTurn(term)
	a.clocks[term].Advance(retryEvery)
	_ = retrying(a.clocks[term], []time.Duration{scan.DefaultRetryEvery}, func() error {
		a.awaitTurn(term)
		return nil
	})
}

// awaitTurn waits until term's running owner has armed its next turn, a retry interval from its
// clock's present, or has stopped. An owner whose pass is in flight is inside its turn, which arms
// no next one until the pass ends, so the wait is none.
func (a *routerArm) awaitTurn(term int) {
	if a.w.retained != nil {
		defer a.w.retained.captureTurn(a, term)
	}
	o, running := a.owners[term]
	if _, passing := a.passes[term]; !running || passing || a.stops[term] == nil || o.Err() != nil {
		return
	}
	clk := a.clocks[term]
	clk.AwaitArmedWhere(a.w.t, fmt.Sprintf("term %d's owner's next turn", term), func(armed []time.Time) bool {
		return o.Err() != nil || slices.ContainsFunc(armed, clk.Now().Add(retryEvery).Equal)
	})
}

// copyThrough has the router route each source up to seq, one copy step each: the owner it
// routes to decides each and confirms it.
//
// A source the router routed before a restore of ENVOY_MAILBOXES or a restart (held) is taken
// again by term's owner where that owner has not taken it. A restart's owner, as a forced
// restart's, resumes from the checkpoint, below sources the router routed to the owner before it,
// and the model's copy step has the new process decide them again: a registration among them
// registers its context in the new owner's core, and the owner's recovery in place from a later
// restore marks only the contexts its core registers. A restore may also have taken the copies the
// earlier owner stored, which the model's copy step stores again. The router routes such a source
// again only once an owner it asks answers that it is behind, at its next copy or commit step of a
// source that concerns the partition, which may not come within the model's copy step; its commit
// step would also commit and acknowledge past it. So the arm asks the owner its position
// (resumedThrough) and sends it the router's re-route itself (reroute). The question is a route,
// after which the owner's run takes a turn the model does not. After a restart that turn stores no
// pass: restartOwner gave the owner its first turn, at which it passed, before its question; each
// later move of its clock past its pass interval comes with a turn of its own (advance, startPass);
// and the question moves no clock. A takeover's owner gets no such re-route: the deposed owner may
// still run beside it and answer partition 0's routes, so the question could reach either; the
// router routes it what it missed at the router's next step that concerns the partition.
func (a *routerArm) copyThrough(term int, seq uint64) error {
	for a.routed < seq {
		if err := a.routeNext(); err != nil {
			return err
		}
	}
	if seq > a.held {
		return nil
	}
	// A stopped owner answers no route, so no question would come back.
	if o, ok := a.owners[term]; ok && o.Err() != nil {
		return nil
	}
	at, err := a.resumedThrough(term)
	if err != nil || at.seq >= seq {
		return err
	}
	return a.reroute(term, at.seq, seq)
}

// restarted records a restart of the owner the router routes to, once resumedThrough has asked the
// restarted owner its position: the owner resumed from its checkpoint, below each source the router
// routed to the owner it replaced, which copyThrough re-routes to it.
func (a *routerArm) restarted() {
	a.held = max(a.held, a.routed)
}

// reroute routes term's owner, which has taken the sources through seen, each source of the
// router's window past seen through seq again, in order, each naming the one before it, and sends
// each again until the owner confirms its copy step, as router.Router.reroute does.
func (a *routerArm) reroute(term int, seen, seq uint64) error {
	o, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	after := seen
	for _, s := range a.window {
		if s <= seen || s > seq {
			continue
		}
		route, err := json.Marshal(router.Route{Step: router.StepCopy, Term: a.router.Term(), StreamID: a.w.identity(bus.Stream), Seq: s, After: after})
		if err != nil {
			return err
		}
		for {
			ask, done := context.WithTimeout(ctx, time.Second)
			msg, err := a.watch.RequestWithContext(ask, router.RouteSubject(0), route)
			done()
			if o.Err() != nil {
				return nil
			}
			if err != nil {
				if ctx.Err() != nil {
					return fmt.Errorf("term %d's owner did not confirm the route of %d again after %d: %w", term, s, after, err)
				}
				continue
			}
			var answer router.Confirmation
			if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Status != router.StatusCopied {
				return fmt.Errorf("term %d's owner answered the route of %d again after %d with %s, %v", term, s, after, msg.Data, err)
			}
			break
		}
		after = s
	}
	return nil
}

// settleThrough gives term's owner its turns until it has settled seq, a repository source the
// model's copy step decides at once. The owner holds such a source for a read of the passes after
// it, one pass at each turn of its run (scan.Partition.resolve), and confirms the router's copy
// step once it holds it (router.Owner.answer), before its decision, so further turns must come
// within the step. Each turn is a copy step's route of seq again: the owner, which has taken seq,
// runs a turn and answers it with the last source it settled.
func (a *routerArm) settleThrough(term int, seq uint64) error {
	o, err := a.owner(term)
	if err != nil {
		return err
	}
	route, err := json.Marshal(router.Route{Step: router.StepCopy, Term: a.router.Term(), StreamID: a.w.identity(bus.Stream), Seq: seq, After: seq - 1})
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	for {
		msg, err := a.watch.RequestWithContext(ctx, router.RouteSubject(0), route)
		switch {
		case o.Err() != nil:
			return nil
		case err != nil:
			return fmt.Errorf("term %d's owner did not settle the repository source at %d: %w", term, seq, err)
		}
		var answer router.Confirmation
		if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Status != router.StatusCopied {
			return fmt.Errorf("term %d's owner answered a copy step of %d it has taken with %s, %v", term, seq, msg.Data, err)
		}
		if answer.Seq >= seq {
			return nil
		}
	}
}

// routeNext has the router take its next copy step, which routes the next stored source, and
// keeps it in window where the router sent partition 0's owner a route: only a source that
// concerns no partition, as fan-out's own records, takes none.
func (a *routerArm) routeNext() error {
	next, err := a.w.ops.Leader(bus.Stream).NextBySubject(testnats.Context(a.w.t), bus.Stream, ">", a.routed+1)
	if err != nil {
		return fmt.Errorf("read the router's next source after %d: %w", a.routed, err)
	}
	routes := a.router.Counts().Routes
	ctx, cancel := stepContext(a.w.t)
	err = a.router.CopyStep(ctx)
	cancel()
	if err != nil {
		return err
	}
	a.routed = next.Sequence
	if a.router.Counts().Routes > routes {
		a.window = append(a.window, next.Sequence)
	}
	return nil
}

func (a *routerArm) commit(int) error {
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	if err := a.router.CommitStep(ctx); err != nil {
		return err
	}
	a.committed, _ = a.storedCheckpoint()
	return nil
}

// storedCheckpoint is the router's checkpoint as envoy_fanout's leader holds it, and the identity
// of ENVOY_NOTIFICATIONS it names; 0 and "" with none.
func (a *routerArm) storedCheckpoint() (uint64, string) {
	data, _, ok := a.w.stateKey(listenerwire.CheckpointKey(listenerwire.RouterSlot))
	if !ok {
		return 0, ""
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](data)
	if err != nil {
		a.w.t.Fatalf("decode the router's checkpoint: %v", err)
	}
	return checkpoint.SourceSeq, checkpoint.SourceStreamID
}

// startPass moves term's owner's clock past its authority interval, so its run's next turn passes
// with its pass record's write held back: that turn stays inside the pass until landPass.
func (a *routerArm) startPass(term int) (uint64, error) {
	o, err := a.owner(term)
	if err != nil {
		return 0, err
	}
	after := a.w.streamLast(topology.ControlStream)
	a.awaitTurn(term)
	pf := &passInFlight{held: holdPassRecord(a.conns[term].proxy)}
	a.passes[term] = pf
	a.clocks[term].Advance(passEvery)
	seq := a.w.awaitCopy(fmt.Sprintf("term %d's pass copy", term), after, pf.held, func() bool { return o.Err() != nil })
	if seq == 0 {
		return 0, a.landPass(term)
	}
	return seq, nil
}

// landPass sends term's held pass record on and waits until the turn that holds the pass has
// ended, its owner having armed its next turn, or until the owner stopped, retrying, on term's
// clock, the waits of store's retries (scan.DefaultRetryEvery) its write makes.
func (a *routerArm) landPass(term int) error {
	pf, ok := a.passes[term]
	if !ok {
		return fmt.Errorf("term %d holds no pass in flight", term)
	}
	delete(a.passes, term)
	pf.held.Release()
	return retrying(a.clocks[term], []time.Duration{scan.DefaultRetryEvery}, func() error {
		a.awaitTurn(term)
		return nil
	})
}

// checkAbsence moves term's owner's clock to its next checkpoint interval, at which its run checks
// absence, once its presence reader has read envoy_presence to its tail
// (scan.Partition.CheckAbsence).
func (a *routerArm) checkAbsence(term int) error {
	if _, err := a.owner(term); err != nil {
		return err
	}
	a.advance(term, absenceEvery)
	return nil
}

func (a *routerArm) hold() {
	for _, c := range a.connections() {
		c.proxy.Cut()
	}
}

// heal reconnects the held connections. While they were held nothing wrote ENVOY_NOTIFICATIONS
// but a restore, so its last sequence now is the restore's last kept one, to which the router
// maps its own position, and a restore of envoy_fanout that took the router's checkpoint below
// the last it committed takes the router back to it (router.Router.CopyStep).
func (a *routerArm) heal() {
	info, err := a.w.ops.JetStream(bus.Stream).Stream(testnats.Context(a.w.t), bus.Stream)
	if err != nil {
		a.w.t.Fatalf("read %s before the held connections reconnect: %v", bus.Stream, err)
	}
	a.routed = min(a.routed, info.CachedInfo().State.LastSeq)
	if checkpoint, identity := a.storedCheckpoint(); identity == info.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey] && checkpoint < a.committed {
		a.routed, a.committed = checkpoint, checkpoint
	}
	a.held = a.routed
	a.window = slices.DeleteFunc(a.window, func(seq uint64) bool { return seq > a.routed })
	for _, c := range a.connections() {
		c.restore(a.w.t)
	}
}

func values(m map[int]connection) []connection {
	var out []connection
	for _, c := range m {
		out = append(out, c)
	}
	return out
}

func (a *routerArm) tick(d time.Duration) {
	for term := range a.clocks {
		a.advance(term, d)
	}
}

func (a *routerArm) stopped(term int) error {
	o, ok := a.owners[term]
	if !ok {
		return nil
	}
	return o.Err()
}

func (a *routerArm) role(term int) string {
	switch o, ok := a.owners[term]; {
	case ok && o.Err() != nil:
		return "stopped"
	case ok:
		return "active"
	case a.acq[term] != nil:
		return "acquiring"
	}
	return "idle"
}

func (a *routerArm) settled(int) (uint64, bool) { return 0, false }

func (a *routerArm) armTerm(term int) uint64 {
	if acq, ok := a.acq[term]; ok {
		return acq.Term()
	}
	return 0
}

func (a *routerArm) connections() []connection {
	return append([]connection{a.rconn}, values(a.conns)...)
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

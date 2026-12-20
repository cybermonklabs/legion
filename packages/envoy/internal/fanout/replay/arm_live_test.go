//go:build natslive

package replay_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The arms' settings for a replay.
const (
	// freshnessWindow stands for one epoch of the model's clock in the authority profile: each
	// epoch's records are stored within it of each other, and a tick waits past it on the wall
	// clock, so a record stored after the tick is outside the window of every record before it.
	freshnessWindow = 10 * time.Second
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
)

// unbounded are admission bounds no replay reaches.
var unbounded = softlimit.Settings{SoftLimit: 1 << 50, ReadingAge: time.Hour, WriterBytes: 1 << 50}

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
	// pass runs term's authority pass.
	pass(term int) error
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
	return w.rig.ConnectFanout(w.t, (term-1)%3, allowReconnect, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
}

// scanConfig is model term's scan arm configuration on w, on clk.
func scanConfig(w *world, term int, clk *clocktest.Fake) scan.Config {
	return scan.Config{
		Partitions: 1, Holder: holder(term), Mailboxes: unbounded, Notifications: unbounded, ContextCap: 8,
		ScopePermits: native.ScopePermits, Visibility: privateProjects{}, FreshnessWindow: freshnessWindow,
		Authority: store.AuthorityConfig{
			Projects: []string{projectP}, CipherURL: w.cipher.url, CipherAccount: bearer("fanout"), PassEvery: passEvery,
		},
		CheckpointEvery: receiveWait, LivenessEvery: beyondTheTrace, FenceRefreshEvery: beyondTheTrace,
		RetryEvery: 100 * time.Millisecond, Clock: clk,
	}
}

// stepContext bounds one arm operation.
func stepContext(t testing.TB) (context.Context, context.CancelFunc) {
	return context.WithTimeout(testnats.Context(t), stepWait)
}

// connection is one owner's storage connection and the proxy a hold cuts.
type connection struct {
	conn  *natsgo.Conn
	proxy *testnats.Proxy
}

// scanArm drives the scan arm: each model term's owner is a scan.Partition the replay steps
// itself (CopyStep, CommitStep, RebuildStep, Pass, CheckAbsence, RecoverAfterHold).
type scanArm struct {
	w     *world
	clock *clocktest.Fake
	acq   map[int]*scan.Acquisition
	parts map[int]*scan.Partition
	conns map[int]connection
}

func newScanArm(w *world) *scanArm {
	return &scanArm{w: w, clock: clocktest.New(time.Now()), acq: map[int]*scan.Acquisition{}, parts: map[int]*scan.Partition{}, conns: map[int]connection{}}
}

func (a *scanArm) contend(term int) error {
	conn, proxy := connect(a.w, term)
	a.conns[term] = connection{conn, proxy}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	acq, err := scan.Contend(ctx, conn, scanConfig(a.w, term, a.clock), 0)
	if err != nil {
		return err
	}
	a.acq[term] = acq
	a.w.t.Cleanup(acq.Close)
	return acq.TakeOwnerKey(ctx)
}

func (a *scanArm) step(term int, f func(context.Context, *scan.Acquisition) error) error {
	acq, ok := a.acq[term]
	if !ok {
		return fmt.Errorf("term %d has no acquisition", term)
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return f(ctx, acq)
}

func (a *scanArm) installCopyFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *scan.Acquisition) error { return acq.InstallCopyFence(ctx) })
}

func (a *scanArm) installMailboxFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *scan.Acquisition) error { return acq.InstallMailboxFence(ctx) })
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
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.RebuildStep(ctx)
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

func (a *scanArm) stop(term int) {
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

func (a *scanArm) pass(term int) error {
	p, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.Pass(ctx)
}

func (a *scanArm) checkAbsence(term int) error {
	p, err := a.owner(term)
	if err != nil {
		return err
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return p.CheckAbsence(ctx, a.clock.Now())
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
		before := c.conn.Stats().Reconnects
		c.proxy.Restore()
		testwait.Until(a.w.t, "a held storage connection to reconnect", func() (uint64, bool) {
			n := c.conn.Stats().Reconnects
			return n, n > before && c.conn.IsConnected()
		})
	}
}

func (a *scanArm) tick(d time.Duration) { a.clock.Advance(d) }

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
	stops             map[int]func()
	conns             map[int]connection
	// watch is a storage connection no hold cuts, on which marks takes each mark of the router's
	// tail of envoy_presence routed to partition 0; tailed is each model term whose owner holds it.
	watch  *natsgo.Conn
	marks  chan struct{}
	tailed map[int]bool
}

func newRouterArm(w *world) *routerArm {
	return &routerArm{
		w: w, clocks: map[int]*clocktest.Fake{}, acq: map[int]*router.OwnerAcquisition{},
		owners: map[int]*router.Owner{}, stops: map[int]func(){}, conns: map[int]connection{},
		marks: make(chan struct{}, 16), tailed: map[int]bool{},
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

// activateRouter activates the router in setup, and watches the routes to partition 0 for the
// marks of the router's tail of envoy_presence (awaitTail).
func (a *routerArm) activateRouter() error {
	conn, proxy := connect(a.w, 1)
	a.rconn = connection{conn, proxy}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	r, err := router.ActivateRouter(ctx, conn, routerConfig(a.w, 0, nil))
	if err != nil {
		return err
	}
	a.router = r
	a.committed, _ = a.storedCheckpoint()
	a.w.t.Cleanup(r.Close)
	a.watch, _ = a.w.rig.ConnectFanout(a.w.t, 2)
	if _, err := a.watch.Subscribe(router.RouteSubject(0), func(msg *natsgo.Msg) {
		var route router.Route
		if json.Unmarshal(msg.Data, &route) == nil && route.Step == router.StepPresence && route.Write != nil && route.Write.ReachesTail {
			select {
			case a.marks <- struct{}{}:
			default:
			}
		}
	}); err != nil {
		return fmt.Errorf("watch the routes to partition 0: %w", err)
	}
	return a.watch.Flush()
}

// awaitTail waits until term's owner holds the router's tail of envoy_presence, before which a
// routed owner weighs no absence (scan.Partition.CheckAbsence). The owner asks the router for its
// tail at its run's turns, and asks again only once its own clock passes its route bound, so while
// no mark of the tail comes the owner's clock moves by that bound. A commit step the owner answers
// behind, sent once the mark came, is answered only after the owner took every route before it.
func (a *routerArm) awaitTail(term int) error {
	if a.tailed[term] {
		return nil
	}
	o, err := a.owner(term)
	if err != nil {
		return err
	}
	routeWait := routerConfig(a.w, term, nil).RouteWait
	testwait.Until(a.w.t, fmt.Sprintf("the router's tail of envoy_presence routed to term %d's owner", term), func() (bool, bool) {
		select {
		case <-a.marks:
			return true, true
		case <-time.After(routeWait):
			a.advance(term, routeWait)
			return false, o.Err() != nil
		}
	})
	if o.Err() != nil {
		return nil
	}
	if _, err := a.resumedThrough(term); err != nil {
		return err
	}
	a.tailed[term] = true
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
	a.conns[term] = connection{conn, proxy}
	a.clocks[term] = clocktest.New(time.Now())
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	acq, err := router.ContendOwner(ctx, conn, routerConfig(a.w, term, a.clocks[term]), 0)
	if err != nil {
		return err
	}
	a.acq[term] = acq
	a.w.t.Cleanup(acq.Close)
	return acq.TakeOwnerKey(ctx)
}

func (a *routerArm) step(term int, f func(context.Context, *router.OwnerAcquisition) error) error {
	acq, ok := a.acq[term]
	if !ok {
		return fmt.Errorf("term %d has no acquisition", term)
	}
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return f(ctx, acq)
}

func (a *routerArm) installCopyFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *router.OwnerAcquisition) error { return acq.InstallCopyFence(ctx) })
}

func (a *routerArm) installMailboxFence(term int) error {
	return a.step(term, func(ctx context.Context, acq *router.OwnerAcquisition) error { return acq.InstallMailboxFence(ctx) })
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
	ctx, cancel := stepContext(a.w.t)
	defer cancel()
	return o.RebuildStep(ctx)
}

// start starts term's owner and its Run, which serves its routes until the test ends. A mark of
// the router's tail routed before it is no answer to this owner's tail request.
func (a *routerArm) start(term int) error {
	o, err := a.owner(term)
	if err != nil {
		return err
	}
	for len(a.marks) > 0 {
		<-a.marks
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
	return nil
}

func (a *routerArm) stop(term int) {
	if halt, ok := a.stops[term]; ok {
		halt()
		delete(a.stops, term)
	} else if acq, ok := a.acq[term]; ok {
		acq.Close()
	}
	a.tailed[term] = false
}

// advance waits for a routed owner's turn both before and after moving its clock. Otherwise the
// next timer may be armed only after the move, or later model ticks may coalesce into the first
// absence check before that check starts the absence clocks.
func (a *routerArm) advance(term int, d time.Duration) {
	clk := a.clocks[term]
	wait := func() {
		if o, running := a.owners[term]; running && a.stops[term] != nil && o.Err() == nil {
			at := clk.Now().Add(scanConfig(a.w, term, clk).RetryEvery)
			clk.AwaitArmedWhere(a.w.t, fmt.Sprintf("term %d's owner's next turn", term), func(armed []time.Time) bool {
				return o.Err() != nil || slices.ContainsFunc(armed, at.Equal)
			})
		}
	}
	wait()
	clk.Advance(d)
	wait()
}

// copyThrough has the router route each source up to seq, one copy step each: the owner it
// routes to decides each and confirms it.
func (a *routerArm) copyThrough(_ int, seq uint64) error {
	for a.routed < seq {
		next, err := a.w.ops.Leader(bus.Stream).NextBySubject(testnats.Context(a.w.t), bus.Stream, ">", a.routed+1)
		if err != nil {
			return fmt.Errorf("read the router's next source after %d: %w", a.routed, err)
		}
		ctx, cancel := stepContext(a.w.t)
		err = a.router.CopyStep(ctx)
		cancel()
		if err != nil {
			return err
		}
		a.routed = next.Sequence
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
	data, _, ok := a.w.stateKey(store.CheckpointKey(store.RouterSlot))
	if !ok {
		return 0, ""
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](data)
	if err != nil {
		a.w.t.Fatalf("decode the router's checkpoint: %v", err)
	}
	return checkpoint.SourceSeq, checkpoint.SourceStreamID
}

// pass moves term's owner's clock past its authority interval, so its run's next turn passes, and
// waits until the pass record or the owner's stop.
func (a *routerArm) pass(term int) error {
	o, err := a.owner(term)
	if err != nil {
		return err
	}
	after := a.w.streamLast(bus.Stream)
	a.advance(term, passEvery)
	testwait.Until(a.w.t, fmt.Sprintf("term %d's owner's pass", term), func() (bool, bool) {
		for _, msg := range a.w.messagesOn(bus.Stream, native.AuthorityPassSubject) {
			if msg.Sequence > after {
				return true, true
			}
		}
		return false, o.Err() != nil
	})
	return nil
}

// checkAbsence moves term's owner's clock to its next checkpoint interval, at which its run checks
// absence, once the owner holds the router's tail of envoy_presence.
func (a *routerArm) checkAbsence(term int) error {
	if err := a.awaitTail(term); err != nil {
		return err
	}
	a.advance(term, absenceEvery)
	return nil
}

func (a *routerArm) hold() {
	a.rconn.proxy.Cut()
	for _, c := range a.conns {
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
	for _, c := range append([]connection{a.rconn}, values(a.conns)...) {
		before := c.conn.Stats().Reconnects
		c.proxy.Restore()
		testwait.Until(a.w.t, "a held storage connection to reconnect", func() (uint64, bool) {
			n := c.conn.Stats().Reconnects
			return n, n > before && c.conn.IsConnected()
		})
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

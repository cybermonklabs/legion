// Package owner keeps one process's liveness key and its claims on fan-out's slices.
package owner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// DefaultBeat is the time between two writes of the liveness key.
const DefaultBeat = 2 * time.Second

// DefaultLook is the time between two looks at the liveness and owner keys. It is a quarter of that while
// another process leaves or this one holds less than its share.
const DefaultLook = time.Second

// DefaultIdle is how long a slice may stand free for this process to take before the process says so.
const DefaultIdle = 15 * time.Second

// ErrNotHeld means that this process holds no claim on the slice.
var ErrNotHeld = errors.New("owner: this process holds no claim on the slice")

var errReleased = errors.New("owner: the slice was released")

// Reason says why a claim was lost. It is also the cause of the end of the context that Taken got.
type Reason string

func (r Reason) Error() string { return "owner: the claim was lost: " + string(r) }

const (
	// AnotherProcess means that the owner key names another process.
	AnotherProcess Reason = "another_process"
	// AnotherRevision means that the owner key names this process at a revision that is not the claim's.
	AnotherRevision Reason = "another_revision"
	// NoOwner means that the owner key holds no value.
	NoOwner Reason = "no_owner"
	// LivenessUnproven means that no liveness write was answered for the bucket's age less one beat.
	LivenessUnproven Reason = "liveness_unproven"
	// LivenessGone means that the leader answered this process's liveness key as gone.
	LivenessGone Reason = "liveness_gone"
	// ProcessIdle means that this process took no slice for Config.Idle that it had to take, and ends.
	ProcessIdle Reason = "process_idle"
	// NumberLowered is the caller's reason for Drop after state.ErrOwnerNumberLowered.
	NumberLowered Reason = "number_lowered"
)

// Owners reads and writes the owner keys; *state.State has these methods. ReadOwner answers a key
// without a value as nats.ErrKeyNotFound beside the revision on which TakeOwner can write it.
type Owners interface {
	ReadOwner(ctx context.Context, slice int) (state.Owner, error)
	TakeOwner(ctx context.Context, slice int, process string, revision uint64) (state.Owner, state.Answer, error)
	RenewOwner(ctx context.Context, slice int, owner state.Owner) (state.Owner, state.Answer, error)
	ReleaseOwner(ctx context.Context, slice int, owner state.Owner) (state.Answer, error)
}

// Work is the caller's work on the slices that this process owns. Its methods run outside this
// package's locks, one at a time for a slice. Taken starts the slice and returns; ctx ends with the
// claim. StorePlace stops the slice and stores its place: nil lets the owner key be deleted, and an
// error keeps the claim, so the slice goes on. Lost follows the end of a claim that was not released.
//
// Untaken is an alarm on a slice that no process can take for a cause outside this one: the bucket refused
// the try, or the owner key cannot be read. It comes once with the cause, and once with nil when that is over.
// Idle says that this process must end: it had to take the slice and got no answer to a try, though the
// looks were answered. It holds no claim and no liveness key any more, and takes no slice again.
type Work interface {
	Taken(ctx context.Context, slice int, claim state.Owner)
	StorePlace(ctx context.Context, slice int) error
	Lost(slice int, reason Reason)
	Untaken(slice int, cause error)
	Idle(slice int)
}

// Config sets the time between two beats and between two looks, and how long a slice may stand free before
// Work hears of it. Zero means the default.
type Config struct{ Beat, Look, Idle time.Duration }

type claim struct {
	slice    int
	owner    state.Owner
	renewing bool
	yielding bool
	ctx      context.Context
	end      context.CancelCauseFunc
	asks     chan ask
}

type ask struct {
	ctx    context.Context
	answer chan error
}

// Process is one start of a program that owns slices: its id is never used again.
type Process struct {
	id                     string
	liveness               Liveness
	owners                 Owners
	work                   Work
	beat, look, idle, hold time.Duration

	looks     context.Context
	stopLooks context.CancelFunc
	looksDone chan struct{}
	quitBeats chan struct{}
	quitOnce  sync.Once
	beatsDone chan struct{}
	beatNow   chan struct{}
	told      context.Context
	tell      context.CancelFunc
	running   sync.WaitGroup

	leavers      []string
	quick        bool
	turn, waited int

	mu          sync.Mutex
	leaving     bool
	claims      [native.FanoutSlices]*claim
	deleting    [native.FanoutSlices]bool
	revision    uint64
	provenUntil time.Time
	ended       uint64
}

// Open draws a process id and reads the liveness bucket's age at its leader. It writes nothing. The
// age must hold three beats, so that one unanswered beat ends no claim.
func Open(ctx context.Context, liveness Liveness, owners Owners, work Work, cfg Config) (*Process, error) {
	if cfg.Beat == 0 {
		cfg.Beat = DefaultBeat
	}
	if cfg.Look == 0 {
		cfg.Look = DefaultLook
	}
	if cfg.Idle == 0 {
		cfg.Idle = DefaultIdle
	}
	stream, err := liveness.ReadStreamState(ctx)
	if err != nil {
		return nil, err
	}
	if !stream.FromLeader {
		return nil, bus.ErrNotFromLeader
	}
	if stream.MaxAge < 3*cfg.Beat {
		return nil, fmt.Errorf("owner: bucket %s ages a key after %s, which does not hold three beats of %s", liveness.Bucket(), stream.MaxAge, cfg.Beat)
	}
	p := &Process{
		id: rand.Text(), liveness: liveness, owners: owners, work: work,
		beat: cfg.Beat, look: cfg.Look, idle: cfg.Idle, hold: stream.MaxAge - cfg.Beat,
		looksDone: make(chan struct{}), quitBeats: make(chan struct{}),
		beatsDone: make(chan struct{}), beatNow: make(chan struct{}, 1),
	}
	p.looks, p.stopLooks = context.WithCancel(context.Background())
	p.told, p.tell = context.WithCancel(context.Background())
	return p, nil
}

// ID is the process id that this process's owner keys name.
func (p *Process) ID() string { return p.id }

// Run beats, looks and balances until ctx ends, and returns once each of its goroutines has ended.
// It runs once. Its end releases nothing: call Release before.
func (p *Process) Run(ctx context.Context) {
	defer context.AfterFunc(ctx, p.stopLooks)()
	p.running.Go(func() { p.beats(ctx) })
	p.running.Go(func() { p.expiries(ctx) })
	p.running.Go(func() {
		if slice, idle := p.rounds(ctx); idle {
			p.leave(ctx, slice)
		}
	})
	p.running.Wait()
}

// IsProven reports whether this process's liveness key stands for the others. Without it the process can own no slice.
func (p *Process) IsProven() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().Before(p.provenUntil)
}

// Claim is the present claim on the slice. A writer asks for it before each write: it answers false
// from the moment at which another process could soon find this one gone.
func (p *Process) Claim(slice int) (state.Owner, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.active(slice)
	if c == nil {
		return state.Owner{}, false
	}
	return c.owner, true
}

// Verify reads the owner key at its leader and reports whether the present claim stands there. A
// claim that another value replaced ends as lost.
func (p *Process) Verify(ctx context.Context, slice int) (bool, error) {
	for {
		p.mu.Lock()
		c := p.active(slice)
		if c == nil {
			p.mu.Unlock()
			return false, nil
		}
		was := c.owner
		p.mu.Unlock()
		read, err := p.readOwner(ctx, slice)
		if err != nil {
			return false, err
		}
		p.judge(c, was, read)
		if now, held := p.Claim(slice); !held || now == was {
			return held && read == was, nil
		}
	}
}

// Renew writes the owner key again under the present claim, which then has the new revision, so that
// a delayed write under the old one is refused. After an error the claim keeps its old revision and
// the caller renews again before it writes.
func (p *Process) Renew(ctx context.Context, slice int) (state.Owner, error) {
	p.mu.Lock()
	c := p.active(slice)
	if c == nil {
		p.mu.Unlock()
		return state.Owner{}, ErrNotHeld
	}
	c.renewing = true
	was := c.owner
	p.mu.Unlock()
	owner, answer, err := p.owners.RenewOwner(ctx, slice, was)
	if err != nil {
		return state.Owner{}, err
	}
	if answer.Outcome == state.Stored {
		p.mu.Lock()
		defer p.mu.Unlock()
		c.owner, c.renewing = owner, false
		if p.active(slice) != c {
			return state.Owner{}, ErrNotHeld
		}
		return owner, nil
	}
	if _, err := p.Verify(ctx, slice); err != nil {
		return state.Owner{}, err
	}
	return state.Owner{}, fmt.Errorf("owner: the renewal of slice %d at revision %d was refused at %d", slice, was.Revision, answer.Seq)
}

// Drop ends the present claim as lost for the caller's reason. The next look claims the slice again
// with a new write where the share still holds it.
func (p *Process) Drop(slice int, reason Reason) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.active(slice); c != nil {
		c.end(reason)
	}
}

// Release gives every slice back for a clean stop, while Run runs, and then deletes the liveness key. It tells
// the others that this process leaves, and gives the slices back one after another, each once the one before
// has an owner, so that the next owner begins them in turn. The rest goes at once where nobody is left to take
// it, where a slice has no new owner after three looks, and after half of the time up to ctx's deadline. A slice
// whose place was not stored keeps its owner key, which is then a dead owner's.
func (p *Process) Release(ctx context.Context) error {
	p.releaseInTurn(ctx)
	p.stopLooks()
	if err := ended(ctx, p.looksDone); err != nil {
		return err
	}
	var held []*claim
	p.mu.Lock()
	for slice := range p.claims {
		if c := p.active(slice); c != nil {
			held = append(held, c)
		}
	}
	p.mu.Unlock()
	storing := ctx
	if end, limited := ctx.Deadline(); limited {
		var cancel context.CancelFunc
		storing, cancel = context.WithDeadline(ctx, end.Add(-p.look/2))
		defer cancel()
	}
	errs := make([]error, len(held), len(held)+1)
	each(len(held), func(i int) { errs[i] = p.storePlace(storing, held[i]) })
	each(len(held), func(i int) {
		if errs[i] == nil {
			errs[i] = p.deleteOwner(ctx, held[i])
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		held[i].end(errReleased)
	})
	p.quitOnce.Do(func() { close(p.quitBeats) })
	if err := ended(ctx, p.beatsDone); err != nil {
		return errors.Join(append(errs, err)...)
	}
	return errors.Join(append(errs, p.deleteLiveness(ctx))...)
}

func (p *Process) releaseInTurn(ctx context.Context) {
	if end, limited := ctx.Deadline(); limited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Until(end)/2)
		defer cancel()
	}
	p.mu.Lock()
	p.leaving = true
	p.mu.Unlock()
	p.beatSoon()
	select {
	case <-p.told.Done():
		_ = ended(ctx, p.looksDone)
	case <-p.looksDone:
	case <-time.After(p.beat):
	case <-ctx.Done():
	}
}

func ended(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func each(n int, do func(i int)) {
	var all sync.WaitGroup
	for i := range n {
		all.Go(func() { do(i) })
	}
	all.Wait()
}

func (p *Process) active(slice int) *claim {
	c := p.claims[slice]
	if c == nil || c.ctx.Err() != nil || !time.Now().Before(p.provenUntil) {
		return nil
	}
	return c
}

func (p *Process) endAll(reason Reason) {
	p.ended++
	for _, c := range p.claims {
		if c != nil {
			c.end(reason)
		}
	}
}

func (p *Process) begin(run context.Context, slice int, owner state.Owner, ended uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.claims[slice] != nil || p.ended != ended || !time.Now().Before(p.provenUntil) {
		return
	}
	c := &claim{slice: slice, owner: owner, asks: make(chan ask)}
	c.ctx, c.end = context.WithCancelCause(run)
	p.claims[slice] = c
	p.running.Go(func() { p.attend(c, owner) })
}

func (p *Process) attend(c *claim, owner state.Owner) {
	p.work.Taken(c.ctx, c.slice, owner)
	placed := false
	for c.ctx.Err() == nil {
		select {
		case <-c.ctx.Done():
		case ask := <-c.asks:
			var err error
			if !placed {
				err = p.callStorePlace(ask.ctx, c)
				placed = err == nil
			}
			ask.answer <- err
		}
	}
	if reason, lost := errors.AsType[Reason](context.Cause(c.ctx)); lost && !placed {
		p.work.Lost(c.slice, reason)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.claims[c.slice] = nil
}

func (p *Process) callStorePlace(asked context.Context, c *claim) error {
	ctx, cancel := context.WithCancelCause(c.ctx)
	defer cancel(nil)
	defer context.AfterFunc(asked, func() { cancel(context.Cause(asked)) })()
	return p.work.StorePlace(ctx, c.slice)
}

func (p *Process) storePlace(ctx context.Context, c *claim) error {
	asked := ask{ctx: ctx, answer: make(chan error, 1)}
	select {
	case c.asks <- asked:
	case <-c.ctx.Done():
		if cause := context.Cause(c.ctx); !errors.Is(cause, errReleased) {
			return cause
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-asked.answer:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Process) deleteOwner(ctx context.Context, c *claim) error {
	p.mu.Lock()
	if c.ctx.Err() != nil {
		p.mu.Unlock()
		return nil
	}
	c.end(errReleased)
	p.deleting[c.slice] = true
	owner := c.owner
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.deleting[c.slice] = false
	}()
	return p.releaseKey(ctx, c.slice, owner)
}

func (p *Process) releaseKey(ctx context.Context, slice int, owner state.Owner) error {
	answer, err := p.owners.ReleaseOwner(ctx, slice, owner)
	if err == nil && answer.Outcome != state.Stored {
		return fmt.Errorf("owner: the release of slice %d at revision %d was refused at %d", slice, owner.Revision, answer.Seq)
	}
	return err
}

func (p *Process) readOwner(ctx context.Context, slice int) (state.Owner, error) {
	owner, err := p.owners.ReadOwner(ctx, slice)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return state.Owner{Revision: owner.Revision}, nil
	}
	return owner, err
}

func (p *Process) judge(c *claim, was, read state.Owner) {
	reason := AnotherRevision
	switch read.Process {
	case "":
		reason = NoOwner
	case p.id:
		if read == was {
			return
		}
	default:
		reason = AnotherProcess
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.owner == was && (reason != AnotherRevision || !c.renewing) {
		c.end(reason)
	}
}

func (p *Process) beats(run context.Context) {
	defer close(p.beatsDone)
	failing := false
	for {
		sent := time.Now()
		next := p.beat
		err := p.writeLiveness(run, sent)
		if err != nil {
			next = p.look
		}
		failing = changed(run, "fanout: the liveness key was not written", failing, err)
		timer := time.NewTimer(time.Until(sent.Add(next)))
		select {
		case <-run.Done():
		case <-p.quitBeats:
		case <-p.beatNow:
		case <-timer.C:
		}
		timer.Stop()
		select {
		case <-run.Done():
			return
		case <-p.quitBeats:
			return
		default:
		}
	}
}

func (p *Process) beatSoon() {
	select {
	case p.beatNow <- struct{}{}:
	default:
	}
}

func changed(ctx context.Context, what string, failing bool, err error) bool {
	if err != nil && !failing && ctx.Err() == nil {
		slog.WarnContext(ctx, what, "error", err)
	}
	return err != nil
}

func (p *Process) writeLiveness(run context.Context, sent time.Time) error {
	p.mu.Lock()
	leaving := p.leaving
	p.mu.Unlock()
	body, err := encodeLiveness(p.id, leaving)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(run, p.beat)
	defer cancel()
	revision, err := p.liveness.PutWithin(ctx, p.id, body)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !time.Now().Before(p.provenUntil) {
		p.endAll(LivenessUnproven)
	}
	p.revision, p.provenUntil = revision, sent.Add(p.hold)
	if leaving {
		p.tell()
	}
	return nil
}

func (p *Process) expiries(run context.Context) {
	for {
		p.mu.Lock()
		left := time.Until(p.provenUntil)
		if left <= 0 {
			p.endAll(LivenessUnproven)
			left = p.look
		}
		p.mu.Unlock()
		timer := time.NewTimer(left)
		select {
		case <-run.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (p *Process) leave(run context.Context, slice int) {
	p.stopLooks()
	p.mu.Lock()
	p.endAll(ProcessIdle)
	p.mu.Unlock()
	p.quitOnce.Do(func() { close(p.quitBeats) })
	<-p.beatsDone
	ctx, cancel := context.WithTimeout(run, p.beat)
	defer cancel()
	changed(run, "fanout: the liveness key of a process that ends was not deleted", false, p.deleteLiveness(ctx))
	p.work.Idle(slice)
}

func (p *Process) deleteLiveness(ctx context.Context) error {
	var err error
	for range 2 {
		var entry bus.LeaderEntry
		if entry, err = p.liveness.ReadFromLeader(ctx, p.id); err != nil {
			return err
		}
		if entry.Kind == bus.LeaderAbsent || entry.Kind == bus.LeaderMarker {
			return nil
		}
		if err = p.liveness.DeleteWithin(ctx, p.id, jetstream.LastRevision(entry.Revision)); err == nil {
			return nil
		}
	}
	return err
}

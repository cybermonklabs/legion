// Package generation drives canonical generation decisions over production storage boundaries.
//
// Start executes one attempt; the caller owns its I/O deadline and when another attempt starts.
// Only a serving Result grants admission. The caller captures that Result before each write and
// passes it with the acknowledgement to RightToAnswer before answering or acting. It calls Recheck
// for the authority's minute check and Invalidate when the attempt's connection lifetime ends.
//
// Recovery scans retained mailbox history while admission is held, reconciles the generation
// copy, and applies DecideRecovery until every role is ready before completing the move. Every
// non-bootstrap move conservatively treats acknowledged lease writes as potentially lost. Sender
// notices do not gate completion; the serving runtime's ordinary pass owns their later settlement.
package generation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

// Store supplies atomic bucket operations, fenced listings and the stream's leader test.
type Store interface {
	rolelease.Bucket
	Leader(context.Context) (rolelease.LeaderRead, error)
}

// Object supplies the authority and its exact-version server creation time.
type Object interface {
	rolelease.Object
	Anchor(context.Context, rolelease.GenerationCopy) (time.Time, error)
}

// Result distinguishes a retry or unavailable attempt from the exact version being served.
type Result struct {
	Answer  rolelease.StartAnswer
	Copy    rolelease.GenerationCopy
	Created time.Time
	attempt uint64
}

// Serving reports whether this result grants admission under its pinned serving version.
func (r Result) Serving() bool { return r.Answer == rolelease.StartServe }

// ErrAttemptEnded marks an attempt invalidated while its I/O was in flight.
var ErrAttemptEnded = errors.New("generation: the serving attempt ended")

// Driver owns one replica's generation attempt, readiness and exact-token anchor cache.
type Driver struct {
	object        Object
	store         Store
	mailbox       rolelease.Mailbox
	notifications rolelease.Mailbox
	clock         rolelease.Clock
	startMu       sync.Mutex
	mu            sync.RWMutex
	epoch         uint64
	state         Result
	anchor        Result
}

// New binds a driver to existing stores; it creates neither buckets nor authority tables.
func New(object Object, store Store, mailbox, notifications rolelease.Mailbox, clock rolelease.Clock) *Driver {
	return &Driver{object: object, store: store, mailbox: mailbox, notifications: notifications, clock: clock}
}

// State returns the current serving version and its pinned creation time, if ready.
func (d *Driver) State() (Result, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return cloneResult(d.state), d.state.Serving()
}

// Invalidate ends admission and prevents an in-flight attempt from becoming ready.
func (d *Driver) Invalidate() { d.begin() }

func (d *Driver) begin() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.epoch++
	d.state = Result{}
	return d.epoch
}

// Start runs one ordered start or move attempt without introducing a retry timer.
func (d *Driver) Start(ctx context.Context) (Result, error) {
	d.startMu.Lock()
	defer d.startMu.Unlock()
	attempt := d.begin()
	if err := d.active(ctx, attempt); err != nil {
		return Result{}, err
	}
	first, err := d.object.Read(ctx)
	if err != nil {
		return Result{Answer: rolelease.StartNoObject}, err
	}
	leader, err := d.store.Leader(ctx)
	if err != nil {
		return Result{}, err
	}
	stamp, err := d.get(ctx, rolelease.StampKey)
	if err != nil {
		return Result{}, err
	}
	second, err := d.object.Read(ctx)
	if err != nil {
		return Result{Answer: rolelease.StartNoObject}, err
	}
	reads := rolelease.StartReads{First: &first, Leader: leader, Stamp: stamp, Second: &second}
	decision, err := rolelease.DecideStart(reads, d.cachedToken(first))
	if err != nil {
		return Result{}, err
	}
	switch decision.Answer {
	case rolelease.StartServe, rolelease.StartNotReady:
		return d.serve(ctx, attempt, first)
	case rolelease.StartFence:
		return d.fenced(ctx, attempt, decision)
	case rolelease.StartMove:
		return d.move(ctx, attempt, decision.Copy)
	default:
		return resultOf(decision), nil
	}
}

func (d *Driver) fenced(ctx context.Context, attempt uint64, start rolelease.StartDecision) (Result, error) {
	ack, err := d.apply(ctx, attempt, *start.Probe)
	if err != nil {
		return Result{}, err
	}
	stamp, err := d.get(ctx, rolelease.StampKey)
	if err != nil {
		return Result{}, err
	}
	var absence rolelease.LeaderRead
	if !stamp.Found || stamp.Entry.Deleted {
		absence, err = d.store.Leader(ctx)
		if err != nil {
			return Result{}, err
		}
	}
	again, err := d.object.Read(ctx)
	if err != nil {
		return Result{Answer: rolelease.StartNoObject}, err
	}
	decision, err := rolelease.DecideFencedStart(rolelease.FencedReads{First: start.Copy, Probe: ack, Stamp: stamp, Absence: absence, Again: &again})
	if err != nil {
		return Result{}, err
	}
	if decision.Answer == rolelease.StartRaise {
		if err := d.active(ctx, attempt); err != nil {
			return Result{}, err
		}
		err = rolelease.RaiseStart(ctx, d.object, decision)
	}
	return resultOf(decision), err
}

func (d *Driver) move(ctx context.Context, attempt uint64, copy rolelease.GenerationCopy) (Result, error) {
	stamp, err := d.confirmed(ctx, rolelease.StampKey)
	if err != nil {
		return Result{}, err
	}
	put, err := rolelease.MoveStampPut(copy, stamp)
	if err != nil {
		return Result{}, err
	}
	ack, err := d.apply(ctx, attempt, put)
	if err != nil {
		return Result{}, err
	}
	listing, err := d.list(ctx, ack)
	if err != nil {
		return Result{}, err
	}
	if err := d.active(ctx, attempt); err != nil {
		return Result{}, err
	}
	copy, err = rolelease.MoveRaise(ctx, d.object, copy, ack, listing)
	if err != nil {
		return Result{}, err
	}
	moving, err := rolelease.MoveStampMoving(copy, ack)
	if err != nil {
		return Result{}, err
	}
	movingAck, err := d.apply(ctx, attempt, moving)
	if err != nil {
		return Result{}, err
	}
	recovery, err := d.recovery(ctx, attempt, copy, movingAck)
	if err != nil {
		return Result{}, err
	}
	if err := recovery.run(ctx); err != nil {
		return Result{}, err
	}
	if err := d.active(ctx, attempt); err != nil {
		return Result{}, err
	}
	key, err := rolelease.CompleteKey(copy.Body.Generation)
	if err != nil {
		return Result{}, err
	}
	complete, err := d.confirmed(ctx, key)
	if err != nil {
		return Result{}, err
	}
	batch, err := rolelease.MoveComplete(copy, complete)
	if err != nil {
		return Result{}, err
	}
	if batch != nil {
		if _, err := d.apply(ctx, attempt, *batch); err != nil {
			return Result{}, err
		}
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	servingPut, serving, err := rolelease.MoveServingStamp(copy, movingAck, hex.EncodeToString(nonce[:]))
	if err != nil {
		return Result{}, err
	}
	if _, err := d.apply(ctx, attempt, servingPut); err != nil {
		return Result{}, err
	}
	if err := d.active(ctx, attempt); err != nil {
		return Result{}, err
	}
	served, err := rolelease.MoveServe(ctx, d.object, copy, serving)
	if err != nil {
		return Result{}, err
	}
	return d.serve(ctx, attempt, served)
}

func (d *Driver) serve(ctx context.Context, attempt uint64, copy rolelease.GenerationCopy) (Result, error) {
	d.mu.RLock()
	anchor := d.anchor
	d.mu.RUnlock()
	if anchor.Copy.Token != copy.Token || !rolelease.KeepServing(copy.Body, anchor.Copy, nil) {
		created, err := d.object.Anchor(ctx, copy)
		if err != nil {
			return Result{Answer: rolelease.StartNotReady, Copy: copy}, err
		}
		if created.IsZero() {
			return Result{Answer: rolelease.StartNotReady, Copy: copy}, fmt.Errorf("generation: the serving token has no server creation time")
		}
		anchor = Result{Copy: cloneCopy(copy), Created: created}
		d.mu.Lock()
		d.anchor = anchor
		d.mu.Unlock()
	}
	if err := d.startForward(ctx, attempt, copy); err != nil {
		return Result{Answer: rolelease.StartNotReady, Copy: copy}, err
	}
	decision := rolelease.ServeFrom(copy, anchor.Copy.Token)
	result := resultOf(decision)
	result.Created, result.attempt = anchor.Created, attempt
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if d.epoch != attempt {
		return Result{}, ErrAttemptEnded
	}
	d.state = cloneResult(result)
	return result, nil
}

func (d *Driver) startForward(ctx context.Context, attempt uint64, copy rolelease.GenerationCopy) error {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindForward, Generation: copy.Body.Generation})
	if err != nil {
		return err
	}
	read, err := d.confirmed(ctx, key)
	if err != nil {
		return err
	}
	var existing *rolelease.ForwardRead
	if read.Found && !read.Entry.Deleted {
		forward, err := rolelease.ReadForward(key, read.Entry)
		if err != nil {
			return err
		}
		existing = &forward
	}
	batch, err := rolelease.StartForward(copy.Body.Generation, d.clock.Now(), existing)
	if err != nil || batch == nil {
		return err
	}
	ack, err := d.apply(ctx, attempt, *batch)
	if err != nil {
		return err
	}
	stamp, err := d.get(ctx, rolelease.StampKey)
	if err != nil {
		return err
	}
	switch rolelease.DecideRightToAnswer(copy.Body, ack, stamp) {
	case rolelease.AnswerPermitted:
		return nil
	case rolelease.AnswerReadAgain:
		return rolelease.ErrReadBehind
	default:
		return ErrAttemptEnded
	}
}

// Recheck applies the canonical every-field authority check and ends stale readiness.
func (d *Driver) Recheck(ctx context.Context) (bool, error) {
	started, ready := d.State()
	if !ready {
		return false, nil
	}
	copy, err := d.object.Read(ctx)
	if !rolelease.KeepServing(started.Copy.Body, copy, err) || copy.Token != started.Copy.Token {
		d.end(started)
		return false, err
	}
	return d.current(started), nil
}

// RightToAnswer fences a write under the serving result captured before that write.
func (d *Driver) RightToAnswer(ctx context.Context, started Result, writeAck uint64) (rolelease.RightToAnswer, error) {
	if !d.current(started) {
		return rolelease.AnswerEndAttempt, nil
	}
	stamp, err := d.get(ctx, rolelease.StampKey)
	if err != nil {
		return rolelease.AnswerReadAgain, err
	}
	answer := rolelease.DecideRightToAnswer(started.Copy.Body, writeAck, stamp)
	if answer == rolelease.AnswerEndAttempt {
		d.end(started)
	}
	if !d.current(started) {
		return rolelease.AnswerEndAttempt, nil
	}
	return answer, nil
}

func (d *Driver) current(started Result) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return started.Serving() && d.state.Serving() && started.attempt == d.state.attempt && started.Copy.Token == d.state.Copy.Token
}

func (d *Driver) end(started Result) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state.attempt == started.attempt && d.state.Copy.Token == started.Copy.Token {
		d.epoch++
		d.state = Result{}
	}
}

func (d *Driver) cachedToken(copy rolelease.GenerationCopy) string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.anchor.Copy.Token == copy.Token && rolelease.KeepServing(copy.Body, d.anchor.Copy, nil) {
		return copy.Token
	}
	return ""
}

func (d *Driver) active(ctx context.Context, attempt uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.epoch != attempt {
		return ErrAttemptEnded
	}
	return nil
}

func (d *Driver) get(ctx context.Context, key string) (rolelease.KeyRead, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.KeyRead{}, err
	}
	entry, err := d.store.Get(ctx, key)
	if errors.Is(err, rolelease.ErrNotFound) {
		return rolelease.KeyRead{Entry: entry}, nil
	}
	return rolelease.KeyRead{Entry: entry, Found: err == nil}, err
}

func (d *Driver) confirmed(ctx context.Context, key string) (rolelease.KeyRead, error) {
	read, err := d.get(ctx, key)
	if err != nil || read.Found && !read.Entry.Deleted {
		return read, err
	}
	absent, err := d.store.Absent(ctx, key)
	if err != nil {
		return rolelease.KeyRead{}, err
	}
	if !absent {
		return rolelease.KeyRead{}, rolelease.ErrAbsenceUnconfirmed
	}
	return read, nil
}

func (d *Driver) list(ctx context.Context, bound uint64) (rolelease.Listing, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.Listing{}, err
	}
	listing, err := d.store.List(ctx)
	if err == nil && listing.LastSequence < bound {
		err = rolelease.ErrReadBehind
	}
	return listing, err
}

func (d *Driver) apply(ctx context.Context, attempt uint64, batch rolelease.Batch) (uint64, error) {
	if err := d.active(ctx, attempt); err != nil {
		return 0, err
	}
	applied, err := d.store.Apply(ctx, batch)
	if err != nil {
		return 0, err
	}
	if len(applied.Revisions) != len(batch.Ops) || len(applied.Revisions) == 0 {
		return 0, fmt.Errorf("generation: %w: an acknowledged batch has no complete revision answer", rolelease.ErrAnswerLost)
	}
	var ack uint64
	for _, revision := range applied.Revisions {
		ack = max(ack, revision)
	}
	if ack == 0 {
		return 0, fmt.Errorf("generation: %w: an acknowledged batch has sequence zero", rolelease.ErrAnswerLost)
	}
	return ack, nil
}

func resultOf(decision rolelease.StartDecision) Result {
	return Result{Answer: decision.Answer, Copy: decision.Copy}
}

func cloneCopy(copy rolelease.GenerationCopy) rolelease.GenerationCopy {
	if copy.Body.From != nil {
		from := *copy.Body.From
		copy.Body.From = &from
	}
	if copy.Body.Stamp != nil {
		stamp := *copy.Body.Stamp
		copy.Body.Stamp = &stamp
	}
	return copy
}

func cloneResult(result Result) Result {
	result.Copy = cloneCopy(result.Copy)
	return result
}

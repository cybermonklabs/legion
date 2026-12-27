// Package generation drives canonical generation decisions over production storage boundaries.
//
// Start executes one attempt; the caller owns its I/O deadline and when another attempt starts.
// Only a serving Result grants admission. The caller captures that Result before each write and
// passes it with the acknowledgement to RightToAnswer before answering or acting. It calls Recheck
// for the authority's minute check and Invalidate when the attempt's connection lifetime ends.
//
// A move goes by the identities of the lease bucket and the mailbox stream that its start read, from
// its first write to its complete key. An identity or a fact that gave no answer stays empty, which no
// decision takes for a proof. The recovery runs in passes: each takes the pin on the stamp, reads the
// stores again and applies DecideRecovery to every role until all are ready under that pin, and only
// then completes the move and serves. Whatever ends the pin ends the pass, and the next one starts at
// the pin and not at the move's first step: another replica's first step also moves the stamp, and
// replicas that began again for each other's would never end the move.
//
// A pass walks every role that the lease bucket, an admission record, a role mailbox or a fence
// subject names. After a loss of the bucket one of these can be all that is left of a move, whose late
// commit mark closes the old path of a role that is left out, so a source that cannot be read whole
// ends the attempt. Sender notices do not gate completion; the serving runtime's ordinary pass owns
// their later settlement.
package generation

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice/importscan"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/rolelease"
)

// Store supplies atomic bucket operations, fenced listings, the stream's leader test and its identity.
type Store interface {
	rolelease.Bucket
	Leader(context.Context) (rolelease.LeaderRead, error)
	Info(context.Context) (jsstore.BucketInfo, error)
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

// Mailbox is the mailbox stream. RecoveryRecord answers the stream's present identity where the
// record of the recovery that gave it stands, and "" where none does. Delete removes exactly the
// stored copy that it is given.
type Mailbox interface {
	rolelease.Mailbox
	RecoveryRecord(context.Context) (string, error)
	Delete(context.Context, rolelease.MailboxCopy) error
}

// Notifications is the notification stream, which holds the roles' fence subjects, their old lanes and
// the senders' notices. Subjects answers every subject under a filter that holds a message.
type Notifications interface {
	rolelease.Mailbox
	importscan.Reader
	Subjects(ctx context.Context, filter string) ([]string, error)
}

// Lister lists the keys of one bucket from its leader.
type Lister interface {
	List(ctx context.Context, filters ...string) (rolelease.Listing, error)
}

// Sources are what a recovery reads beside the stores of its generation: the succession bucket, whose
// suspend records name roles, and the path that roles took before they had a lease, with its claims.
type Sources struct {
	Succession Lister
	Claims     Lister
	Presence   rolelease.Presence
	// Action reads all evidence of the open legacy action whose SEND record is at key, from now on, with
	// the last position that the read reached.
	Action func(ctx context.Context, key string, record rolelease.SendRecord, now time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error)
	// Unattributed gets the subject and sequence of each stored message that a scan passed over, since
	// it names no role and cannot be read whole.
	Unattributed func(ctx context.Context, subject string, sequence uint64)
}

// Driver owns one replica's generation attempt, readiness and exact-token anchor cache.
type Driver struct {
	object        Object
	store         Store
	mailbox       Mailbox
	notifications Notifications
	sources       Sources
	clock         rolelease.Clock
	startMu       sync.Mutex
	mu            sync.RWMutex
	epoch         uint64
	state         Result
	anchor        Result
}

// New binds a driver to existing stores; it creates neither buckets nor authority tables.
func New(object Object, store Store, mailbox Mailbox, notifications Notifications, sources Sources, clock rolelease.Clock) *Driver {
	return &Driver{object: object, store: store, mailbox: mailbox, notifications: notifications, sources: sources, clock: clock}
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
	streams, unread := d.streams(ctx)
	second, err := d.object.Read(ctx)
	if err != nil {
		return Result{Answer: rolelease.StartNoObject}, err
	}
	reads := rolelease.StartReads{First: &first, Leader: leader, Stamp: stamp, Streams: streams, Second: &second}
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
		return d.move(ctx, attempt, decision.Copy, streams)
	default:
		return resultOf(decision), unread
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
	streams, unread := d.streams(ctx)
	again, err := d.object.Read(ctx)
	if err != nil {
		return Result{Answer: rolelease.StartNoObject}, err
	}
	decision, err := rolelease.DecideFencedStart(rolelease.FencedReads{
		First: start.Copy, Probe: lastRevision(ack), Stamp: stamp, Absence: absence, Streams: streams, Again: &again,
	})
	if err != nil {
		return Result{}, err
	}
	if decision.Answer != rolelease.StartRaise {
		return resultOf(decision), unread
	}
	if err := d.active(ctx, attempt); err != nil {
		return Result{}, err
	}
	return resultOf(decision), rolelease.RaiseStart(ctx, d.object, decision)
}

func (d *Driver) streams(ctx context.Context) (rolelease.StreamIdentities, error) {
	var streams rolelease.StreamIdentities
	lease, leaseErr := d.store.Info(ctx)
	if leaseErr == nil {
		streams.Lease = lease.StreamID
	}
	mailbox, mailboxErr := d.mailbox.Info(ctx)
	if mailboxErr == nil {
		streams.Mailbox = mailbox.StreamID
	}
	return streams, errors.Join(leaseErr, mailboxErr)
}

func (d *Driver) move(ctx context.Context, attempt uint64, object rolelease.GenerationCopy, streams rolelease.StreamIdentities) (Result, error) {
	for {
		served, err := d.moveOnce(ctx, attempt, object, streams)
		switch {
		case err == nil:
			return d.serve(ctx, attempt, served)
		case errors.Is(err, rolelease.ErrStreamReplaced), errors.Is(err, rolelease.ErrRecoveryOver):
			return Result{Answer: rolelease.StartNewAttempt}, err
		case !errors.Is(err, rolelease.ErrStampChanged):
			return Result{}, err
		}
		if activeErr := d.active(ctx, attempt); activeErr != nil {
			return Result{}, errors.Join(activeErr, err)
		}
		read, readErr := d.object.Read(ctx)
		if readErr != nil {
			return Result{Answer: rolelease.StartNoObject}, readErr
		}
		if read.Body.State != rolelease.GenerationMoving {
			return Result{Answer: rolelease.StartNewAttempt}, err
		}
		object = read
	}
}

func (d *Driver) moveOnce(ctx context.Context, attempt uint64, object rolelease.GenerationCopy, streams rolelease.StreamIdentities) (rolelease.GenerationCopy, error) {
	put, ack, err := d.stampPut(ctx, attempt, object, streams)
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	listing, err := d.list(ctx, ack)
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	if err := d.active(ctx, attempt); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	copy, err := rolelease.MoveRaise(ctx, d.object, object, ack, listing)
	if errors.Is(err, rolelease.ErrObjectConflict) {
		return rolelease.GenerationCopy{}, fmt.Errorf("%w: %w", rolelease.ErrStampChanged, err)
	}
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	basis, err := d.captureRecovery(ctx, copy, ack)
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	ack, err = d.stampMoving(ctx, attempt, copy, streams, put, ack)
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	recovery := &moveRecovery{driver: d, attempt: attempt, copy: copy, basis: basis, bound: ack}
	if err := recovery.copySource(ctx); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	serving, err := recovery.run(ctx)
	if err != nil {
		return rolelease.GenerationCopy{}, err
	}
	if err := d.active(ctx, attempt); err != nil {
		return rolelease.GenerationCopy{}, err
	}
	return rolelease.MoveServe(ctx, d.object, copy, serving)
}

func (d *Driver) stampPut(ctx context.Context, attempt uint64, object rolelease.GenerationCopy, streams rolelease.StreamIdentities) (rolelease.Batch, uint64, error) {
	for {
		stamp, err := d.leaderStamp(ctx, 0)
		if err != nil {
			return rolelease.Batch{}, 0, err
		}
		put, err := rolelease.MoveStampPut(object, streams, stamp)
		if err != nil {
			return rolelease.Batch{}, 0, err
		}
		applied, err := d.apply(ctx, attempt, put)
		if unsettled(err) {
			continue
		}
		return put, lastRevision(applied), err
	}
}

func (d *Driver) stampMoving(ctx context.Context, attempt uint64, copy rolelease.GenerationCopy, streams rolelease.StreamIdentities, put rolelease.Batch, bound uint64) (uint64, error) {
	for {
		read, err := d.leaderStamp(ctx, bound)
		if err != nil {
			return 0, err
		}
		moving, err := rolelease.MoveStampMoving(copy, streams, put, read)
		if err != nil {
			return 0, err
		}
		applied, err := d.apply(ctx, attempt, moving)
		if unsettled(err) {
			continue
		}
		return lastRevision(applied), err
	}
}

func (d *Driver) captureRecovery(ctx context.Context, copy rolelease.GenerationCopy, bound uint64) (rolelease.RecoveryBasis, error) {
	var evidence rolelease.RecoveryEvidence
	if from := copy.Body.From; from != nil && *from != 0 {
		key, err := rolelease.CompleteKey(*from)
		if err != nil {
			return rolelease.RecoveryBasis{}, err
		}
		if complete, err := d.leaderRead(ctx, bound, key); err == nil {
			evidence.Complete = complete
		}
	}
	if lease, err := d.store.Info(ctx); err == nil {
		evidence.LeaseStreamID = lease.StreamID
	}
	if recovered, err := d.mailbox.RecoveryRecord(ctx); err == nil {
		evidence.MailboxRecord = recovered
	}
	info, err := d.mailbox.Info(ctx)
	if err != nil {
		return rolelease.RecoveryBasis{}, err
	}
	return rolelease.CaptureRecovery(copy, info, evidence, d.clock.Now())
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
	applied, err := d.apply(ctx, attempt, *batch)
	if err != nil {
		return err
	}
	stamp, err := d.get(ctx, rolelease.StampKey)
	if err != nil {
		return err
	}
	switch rolelease.DecideRightToAnswer(copy.Body, lastRevision(applied), stamp) {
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

func (d *Driver) list(ctx context.Context, bound uint64, filters ...string) (rolelease.Listing, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.Listing{}, err
	}
	listing, err := d.store.List(ctx, filters...)
	if err == nil && listing.LastSequence < max(bound, listing.Tail) {
		err = rolelease.ErrReadBehind
	}
	return listing, err
}

func (d *Driver) leaderRead(ctx context.Context, bound uint64, key string) (rolelease.KeyRead, error) {
	listing, err := d.list(ctx, bound, key)
	if err != nil {
		return rolelease.KeyRead{}, err
	}
	for _, entry := range listing.Entries {
		if entry.Key == key {
			return rolelease.KeyRead{Entry: entry, Found: true}, nil
		}
	}
	return rolelease.KeyRead{}, nil
}

func (d *Driver) leaderStamp(ctx context.Context, bound uint64) (rolelease.KeyRead, error) {
	return d.leaderRead(ctx, bound, rolelease.StampKey)
}

func (d *Driver) apply(ctx context.Context, attempt uint64, batch rolelease.Batch) (rolelease.Applied, error) {
	if err := d.active(ctx, attempt); err != nil {
		return rolelease.Applied{}, err
	}
	applied, err := d.store.Apply(ctx, batch)
	if err != nil {
		return rolelease.Applied{}, err
	}
	if len(applied.Revisions) != len(batch.Ops) || lastRevision(applied) == 0 {
		return rolelease.Applied{}, fmt.Errorf("generation: %w: an acknowledged batch has no complete revision answer", rolelease.ErrAnswerLost)
	}
	return applied, nil
}

func lastRevision(applied rolelease.Applied) uint64 {
	var last uint64
	for _, revision := range applied.Revisions {
		last = max(last, revision)
	}
	return last
}

func unsettled(err error) bool {
	return errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost)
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

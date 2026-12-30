package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type moveSteps struct {
	raise      func(ctx context.Context, object rolelease.Object, read rolelease.GenerationCopy, putAck uint64, listing rolelease.Listing) (rolelease.GenerationCopy, error)
	moving     func(copy rolelease.GenerationCopy, streams rolelease.StreamIdentities, put rolelease.Batch, read rolelease.KeyRead) (rolelease.Batch, error)
	copy       func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error)
	take       func(plan rolelease.CopyPlan, n int, pin rolelease.RecoveryPin) (rolelease.Batch, error)
	serving    func(copy rolelease.GenerationCopy, pin rolelease.RecoveryPin, listing rolelease.Listing, nonce string) (rolelease.Batch, rolelease.Stamp, error)
	answer     func(started rolelease.GenerationBody, writeAck uint64, read rolelease.KeyRead) rolelease.RightToAnswer
	keep       func(started rolelease.GenerationBody, read rolelease.GenerationCopy, err error) bool
	reads      func(r *replica, ctx context.Context) (rolelease.StartReads, error)
	start      func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error)
	fenced     func(f rolelease.FencedReads) (rolelease.StartDecision, error)
	raiseStart func(ctx context.Context, object rolelease.Object, raise rolelease.StartDecision) error
	serveFrom  func(copy rolelease.GenerationCopy, anchor string) rolelease.StartDecision
	object     func(obj *leasetest.GenerationObject) rolelease.Object
	// ownSequences has steps 2 and 4 rest on the helper's own write before them, not on a new read.
	ownSequences bool
}

func rcMoveCopy(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
	return rolelease.MoveCopy(copy, movingAck, listing, rolelease.RecoveryBasis{Generation: copy.Body.Generation, Lossy: true, Start: at})
}

func rcUnheldBatch(plan rolelease.CopyPlan, n int, _ rolelease.RecoveryPin) (rolelease.Batch, error) {
	return plan.Batches[n], nil
}

var realMove = moveSteps{
	raise:      rolelease.MoveRaise,
	moving:     rolelease.MoveStampMoving,
	copy:       rcMoveCopy,
	take:       rolelease.CopyPlan.Take,
	serving:    rolelease.MoveServingStamp,
	answer:     rolelease.DecideRightToAnswer,
	keep:       rolelease.KeepServing,
	reads:      (*replica).attemptReads,
	start:      rolelease.DecideStart,
	fenced:     rolelease.DecideFencedStart,
	raiseStart: rolelease.RaiseStart,
	serveFrom:  rolelease.ServeFrom,
	object:     func(obj *leasetest.GenerationObject) rolelease.Object { return obj },
}

func (s moveSteps) with(change func(*moveSteps)) moveSteps {
	change(&s)
	return s
}

var testStreams = rolelease.StreamIdentities{Lease: leaseStream, Mailbox: s3MailboxStream}

type helper struct {
	streams rolelease.StreamIdentities
	before  func(batch *rolelease.Batch) error
	listed  func(listing *rolelease.Listing)
	basis   rolelease.RecoveryBasis
	b       *leasetest.Bucket
	obj     *leasetest.GenerationObject
	steps   moveSteps
	copy    rolelease.GenerationCopy
	put     rolelease.Batch
	putAck  uint64
	moving  uint64
	plan    rolelease.CopyPlan
}

func newHelper(b *leasetest.Bucket, obj *leasetest.GenerationObject, steps moveSteps) *helper {
	return &helper{b: b, obj: obj, steps: steps, streams: testStreams}
}

func (h *helper) recovery() rolelease.RecoveryBasis {
	if h.basis.Generation != 0 {
		return h.basis
	}
	return rolelease.RecoveryBasis{Generation: h.copy.Body.Generation, LeaseStreamID: h.streams.Lease, StreamID: h.streams.Mailbox}
}

func stampRead(ctx context.Context, b *leasetest.Bucket) (rolelease.KeyRead, error) {
	entry, err := b.Get(ctx, rolelease.StampKey)
	switch {
	case err == nil:
		return rolelease.KeyRead{Entry: entry, Found: true}, nil
	case !errors.Is(err, rolelease.ErrNotFound):
		return rolelease.KeyRead{}, err
	}
	absent, err := b.Absent(ctx, rolelease.StampKey)
	if err != nil || !absent {
		return rolelease.KeyRead{}, fmt.Errorf("an unconfirmed absence of stamp: %v", err)
	}
	return rolelease.KeyRead{}, nil
}

func applyMoveBatch(ctx context.Context, b *leasetest.Bucket, batch rolelease.Batch) (uint64, error) {
	applied, err := b.Apply(ctx, batch)
	if err != nil {
		return 0, err
	}
	return applied.Revisions[len(applied.Revisions)-1], nil
}

func (h *helper) begin(ctx context.Context) error {
	read, err := h.obj.Read(ctx)
	if err != nil {
		return err
	}
	stamp, err := stampRead(ctx, h.b)
	if err != nil {
		return err
	}
	put, err := rolelease.MoveStampPut(read, h.streams, stamp)
	if err != nil {
		return err
	}
	h.put = put
	ack, err := applyMoveBatch(ctx, h.b, put)
	if err != nil {
		return err
	}
	h.putAck = ack
	listing, err := h.b.List(ctx)
	if err != nil {
		return err
	}
	h.copy, err = h.steps.raise(ctx, h.obj, read, ack, listing)
	return err
}

func (h *helper) markMoving(ctx context.Context) error {
	entry, ok := h.b.Peek(rolelease.StampKey)
	if h.steps.ownSequences {
		entry.Revision = h.putAck
	}
	batch, err := h.steps.moving(h.copy, h.streams, h.put, rolelease.KeyRead{Entry: entry, Found: ok})
	if err != nil {
		return err
	}
	h.moving, err = applyMoveBatch(ctx, h.b, batch)
	return err
}

func (h *helper) copyFrom(ctx context.Context, pin rolelease.RecoveryPin, listing rolelease.Listing) error {
	plan, err := h.steps.copy(h.copy, h.moving, listing, time.Now())
	if err != nil {
		return err
	}
	h.plan = plan
	for n := range plan.Batches {
		if pin, err = h.land(ctx, n, pin); err != nil {
			return err
		}
	}
	return nil
}

func (h *helper) land(ctx context.Context, n int, pin rolelease.RecoveryPin) (rolelease.RecoveryPin, error) {
	batch, err := h.steps.take(h.plan, n, pin)
	if err != nil {
		return pin, err
	}
	if h.before != nil {
		if err := h.before(&batch); err != nil {
			return pin, err
		}
	}
	applied, err := h.b.Apply(ctx, batch)
	at := slices.IndexFunc(batch.Ops, func(op rolelease.KeyOp) bool { return op.Key == rolelease.StampKey })
	if err != nil || at < 0 {
		return pin, err
	}
	h.moving = applied.Revisions[at]
	return pin.Advance(batch, applied)
}

func (h *helper) copyNow(ctx context.Context) error {
	var lost error
	for range 10 {
		pin, err := h.pin()
		if err != nil {
			return err
		}
		listing, err := h.b.List(ctx)
		if err != nil {
			return err
		}
		lost = h.copyFrom(ctx, pin, listing)
		if !errors.Is(lost, rolelease.ErrConditionFailed) && !errors.Is(lost, rolelease.ErrPinLost) {
			return lost
		}
	}
	return fmt.Errorf("the copy did not end in 10 plans: %w", lost)
}

func (h *helper) pin() (rolelease.RecoveryPin, error) {
	entry, ok := h.b.Peek(rolelease.StampKey)
	if h.steps.ownSequences {
		entry.Revision = h.moving
	}
	return rolelease.PinRecovery(h.recovery(), rolelease.KeyRead{Entry: entry, Found: ok})
}

func (h *helper) complete(ctx context.Context) error {
	pin, err := h.pin()
	if err != nil {
		return err
	}
	if pin, err = h.completeAt(ctx, pin); err != nil {
		return err
	}
	_, err = h.finishAt(ctx, pin)
	return err
}

func (h *helper) moveKeys(ctx context.Context) (rolelease.Listing, error) {
	listing, err := h.b.List(ctx, rolelease.MoveFilters(h.copy.Body.Generation)...)
	if err == nil && h.listed != nil {
		h.listed(&listing)
	}
	return listing, err
}

func (h *helper) applyAt(ctx context.Context, pin rolelease.RecoveryPin, batch rolelease.Batch) (rolelease.RecoveryPin, error) {
	if h.before != nil {
		if err := h.before(&batch); err != nil {
			return pin, err
		}
	}
	applied, err := h.b.Apply(ctx, batch)
	if err != nil {
		return pin, err
	}
	return pin.Advance(batch, applied)
}

func (h *helper) completeAt(ctx context.Context, pin rolelease.RecoveryPin) (rolelease.RecoveryPin, error) {
	listing, err := h.moveKeys(ctx)
	if err != nil {
		return pin, err
	}
	batch, err := rolelease.MoveComplete(h.copy, pin, listing)
	if err != nil || batch == nil {
		return pin, err
	}
	return h.applyAt(ctx, pin, *batch)
}

func (h *helper) finishAt(ctx context.Context, pin rolelease.RecoveryPin) (rolelease.RecoveryPin, error) {
	for {
		listing, err := h.moveKeys(ctx)
		if err != nil {
			return pin, err
		}
		batch, err := rolelease.MoveFinish(h.copy, pin, listing, time.Now())
		if err != nil || batch == nil {
			return pin, err
		}
		if pin, err = h.applyAt(ctx, pin, *batch); err != nil {
			return pin, err
		}
	}
}

func (h *helper) servingStamp(ctx context.Context, nonce string) (rolelease.Stamp, error) {
	pin, err := h.pin()
	if err != nil {
		return rolelease.Stamp{}, err
	}
	return h.stampAt(ctx, pin, nonce)
}

func (h *helper) stampAt(ctx context.Context, pin rolelease.RecoveryPin, nonce string) (rolelease.Stamp, error) {
	listing, err := h.moveKeys(ctx)
	if err != nil {
		return rolelease.Stamp{}, err
	}
	batch, stamp, err := h.steps.serving(h.copy, pin, listing, nonce)
	if err != nil {
		return rolelease.Stamp{}, err
	}
	_, err = applyMoveBatch(ctx, h.b, batch)
	return stamp, err
}

func (h *helper) serve(ctx context.Context, stamp rolelease.Stamp) error {
	served, err := rolelease.MoveServe(ctx, h.obj, h.copy, stamp)
	if err == nil {
		h.copy = served
	}
	return err
}

func (h *helper) run(ctx context.Context, nonce string) error {
	if err := h.begin(ctx); err != nil {
		return err
	}
	return h.finish(ctx, nonce)
}

func (h *helper) finish(ctx context.Context, nonce string) error {
	if err := h.markMoving(ctx); err != nil {
		return err
	}
	return h.end(ctx, nonce)
}

func (h *helper) end(ctx context.Context, nonce string) error {
	for _, step := range []func(context.Context) error{h.copyNow, h.complete} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	stamp, err := h.servingStamp(ctx, nonce)
	if err != nil {
		return err
	}
	return h.serve(ctx, stamp)
}

type replica struct {
	steps      moveSteps
	obj        *leasetest.GenerationObject
	b          *leasetest.Bucket
	leaders    []*leasetest.Bucket
	stamps     []*leasetest.Bucket
	early      *rolelease.LeaderRead
	streams    []rolelease.StreamIdentities
	afterFirst func()
	anchor     string
	trace      []string
	raises     []error
}

func newReplica(b *leasetest.Bucket, obj *leasetest.GenerationObject, steps moveSteps) *replica {
	return &replica{steps: steps, obj: obj, b: b}
}

func nextBucket(queue *[]*leasetest.Bucket, leader *leasetest.Bucket) *leasetest.Bucket {
	if len(*queue) == 0 {
		return leader
	}
	next := (*queue)[0]
	*queue = (*queue)[1:]
	return next
}

func leaderReadOf(ctx context.Context, b *leasetest.Bucket) (rolelease.LeaderRead, error) {
	listing, err := b.List(ctx, rolelease.StampKey)
	if err != nil {
		return rolelease.LeaderRead{}, err
	}
	read := rolelease.LeaderRead{LastSequence: listing.LastSequence, StampAbsent: true}
	for _, entry := range listing.Entries {
		read.StampAbsent = read.StampAbsent && entry.Deleted
	}
	return read, nil
}

func (r *replica) readObject(ctx context.Context) *rolelease.GenerationCopy {
	r.trace = append(r.trace, "object")
	read, err := r.steps.object(r.obj).Read(ctx)
	if err != nil {
		return nil
	}
	return &read
}

func (r *replica) readLeader(ctx context.Context) (rolelease.LeaderRead, error) {
	r.trace = append(r.trace, "leader")
	return leaderReadOf(ctx, nextBucket(&r.leaders, r.b))
}

func (r *replica) readStamp(ctx context.Context) (rolelease.KeyRead, error) {
	r.trace = append(r.trace, "stamp")
	entry, err := nextBucket(&r.stamps, r.b).Get(ctx, rolelease.StampKey)
	switch {
	case err == nil:
		return rolelease.KeyRead{Entry: entry, Found: true}, nil
	case errors.Is(err, rolelease.ErrNotFound):
		return rolelease.KeyRead{}, nil
	}
	return rolelease.KeyRead{}, err
}

// readStreams reads both identities: the next of streams, and the last of them from then on.
func (r *replica) readStreams() rolelease.StreamIdentities {
	r.trace = append(r.trace, "streams")
	if len(r.streams) == 0 {
		return testStreams
	}
	next := r.streams[0]
	if len(r.streams) > 1 {
		r.streams = r.streams[1:]
	}
	return next
}

func (r *replica) attemptReads(ctx context.Context) (rolelease.StartReads, error) {
	var reads rolelease.StartReads
	var err error
	reads.First = r.readObject(ctx)
	if pause := r.afterFirst; pause != nil {
		r.afterFirst = nil
		pause()
	}
	if reads.Leader, err = r.readLeader(ctx); err != nil {
		return reads, err
	}
	if reads.Stamp, err = r.readStamp(ctx); err != nil {
		return reads, err
	}
	reads.Streams = r.readStreams()
	reads.Second = r.readObject(ctx)
	return reads, nil
}

func (r *replica) attempt(ctx context.Context) (rolelease.StartDecision, error) {
	reads, err := r.steps.reads(r, ctx)
	if err != nil {
		return rolelease.StartDecision{}, err
	}
	d, err := r.steps.start(reads, r.anchor)
	if err != nil || d.Answer != rolelease.StartFence {
		return d, err
	}
	ack, err := applyMoveBatch(ctx, r.b, *d.Probe)
	if err != nil {
		return d, err
	}
	for range 4 {
		f := rolelease.FencedReads{First: d.Copy, Probe: ack}
		if f.Stamp, err = r.readStamp(ctx); err != nil {
			return d, err
		}
		if !f.Stamp.Found {
			if f.Absence, err = r.readLeader(ctx); err != nil {
				return d, err
			}
		}
		f.Streams = r.readStreams()
		f.Again = r.readObject(ctx)
		fenced, err := r.steps.fenced(f)
		if err != nil || fenced.Answer != rolelease.StartReadAgain {
			return fenced, err
		}
	}
	return d, errors.New("four fenced reads of stamp decide nothing")
}

func (r *replica) start(ctx context.Context) (rolelease.StartDecision, error) {
	for range 6 {
		d, err := r.attempt(ctx)
		if err != nil {
			return d, err
		}
		switch d.Answer {
		case rolelease.StartRaise:
			r.raises = append(r.raises, r.steps.raiseStart(ctx, r.steps.object(r.obj), d))
		case rolelease.StartReadAgain, rolelease.StartNewAttempt:
		default:
			return d, nil
		}
	}
	return rolelease.StartDecision{}, errors.New("six attempts of the start decide nothing")
}

func (r *replica) serve(ctx context.Context, generation uint64) error {
	d, err := r.start(ctx)
	if err != nil {
		return err
	}
	if d.Answer != rolelease.StartNotReady {
		return fmt.Errorf("the start with the anchor %q answers %+v, want not ready", r.anchor, d)
	}
	current, err := r.obj.Read(ctx)
	if err != nil {
		return err
	}
	if d.Token != current.Token {
		return fmt.Errorf("the not-ready answer names the token %q, want %q, the token of the copy read", d.Token, current.Token)
	}
	r.anchor = d.Token
	if d, err = r.start(ctx); err != nil {
		return err
	}
	if d.Answer != rolelease.StartServe || d.Copy.Token != current.Token || !reflect.DeepEqual(d.Copy.Body, current.Body) || d.Copy.Body.Generation != generation {
		return fmt.Errorf("with the anchor of %q the start answers %+v, want it to serve generation %d from the copy read, %+v", r.anchor, d, generation, current)
	}
	return nil
}

func putValue(t testing.TB, b *leasetest.Bucket, key string, value []byte, err error) uint64 {
	t.Helper()
	if err != nil {
		t.Fatalf("encode %s: %v", key, err)
	}
	return b.Put(key, value)
}

func putComplete(t testing.TB, b *leasetest.Bucket, generation, from uint64) {
	t.Helper()
	key, _ := rolelease.CompleteKey(generation)
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: from, StreamID: leaseStream, MailboxStreamID: s3MailboxStream})
	putValue(t, b, key, value, err)
}

func putStamp(t testing.TB, b *leasetest.Bucket, s rolelease.Stamp) {
	t.Helper()
	value, err := rolelease.EncodeStamp(s)
	putValue(t, b, rolelease.StampKey, value, err)
}

func heldActive(generation, count uint64, handled uint64) *rolelease.Active {
	a := vacantActive(generation)
	a.Pair = leasetest.Pair(generation, count)
	a.Holder = actHolder()
	a.Holder.ClaimedAt = rolelease.RecordTime(recAt(-time.Hour))
	a.Projects = map[string]rolelease.ProjectState{recProject: {Handled: handled, Floor: handled, StreamID: recStream}}
	return a
}

func leaseAt(t testing.TB, b *leasetest.Bucket, generation uint64, role string) (rolelease.Lease, bool) {
	t.Helper()
	key, _ := rolelease.LeaseKey(generation, role)
	entry, ok := b.Peek(key)
	if !ok || entry.Deleted {
		return rolelease.Lease{}, false
	}
	lease, err := rolelease.DecodeLease(key, entry.Value)
	if err != nil {
		t.Fatal(err)
	}
	return lease, true
}

func servingObject(t testing.TB, generation uint64, stamp rolelease.Stamp, from uint64) *leasetest.GenerationObject {
	t.Helper()
	obj := leasetest.NewGenerationObject()
	text := stamp.String()
	if _, err := obj.Create(rolelease.GenerationBody{Generation: generation, RecoveryID: "lease-bucket:none:" + fmt.Sprint(generation-1), State: rolelease.GenerationServing, From: &from, Stamp: &text}); err != nil {
		t.Fatal(err)
	}
	return obj
}

func advanced(obj *leasetest.GenerationObject, generation uint64) {
	obj.Rollback(rolelease.GenerationBody{Generation: generation, RecoveryID: "advance-" + fmt.Sprint(generation), State: rolelease.GenerationMoving})
}

func highestOtherGeneration(t testing.TB, b *leasetest.Bucket, generation uint64) uint64 {
	t.Helper()
	listing, _ := b.List(context.Background())
	var highest uint64
	for _, entry := range listing.Entries {
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			t.Fatal(err)
		}
		if info.Generation != generation {
			highest = max(highest, info.Generation)
		}
	}
	return highest
}

func atGeneration(a *rolelease.Active, generation uint64) *rolelease.Active {
	a.Pair = leasetest.Pair(generation, 0)
	if a.Holder != nil {
		a.Pair = leasetest.Pair(generation, 1)
	}
	for _, state := range a.Projects {
		if state.Owner != nil {
			state.Owner.Pair = a.Pair
		}
	}
	return a
}

func fullActive(generation uint64) *rolelease.Active {
	pair := leasetest.Pair(generation, 41)
	holder := clHolder(recSession, "proc-1", 1, time.Time(leaseTime(1)))
	holder.HandBack = &rolelease.HandBack{AgeBase: leaseTime(2)}
	return &rolelease.Active{
		Holder: &holder,
		Pair:   pair, Side: rolelease.SideRoleService, SideSeq: 3,
		AdapterCut:         &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: 900}},
		LegacyConservative: true,
		PendingBoundary:    &rolelease.PendingBoundary{ID: keyHash32, Phase: rolelease.BoundaryCaptured, Captured: &rolelease.StreamPosition{StreamID: leaseStream, Sequence: 880}},
		PendingImport:      &rolelease.ImportDescriptor{ActivationID: leaseNonce, Boundary: rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 77}, LegacyBase: rolelease.LegacyBase{Revision: 12}, ScanID: leaseScan},
		SweepWatermark:     &rolelease.StreamPosition{StreamID: leaseStream, Sequence: 500},
		Projects: map[string]rolelease.ProjectState{
			recProject: {
				Handled: 510, Floor: 505, StreamID: leaseStream, ExposedThrough: 530, UncertainThrough: 520,
				Owner:     &rolelease.InputOwner{Session: recSession, ClientInstanceID: "proc-1", Pair: pair, AttemptID: "attempt-1", PublicationID: "pub-1", Role: recRole, Project: recProject, StreamID: leaseStream, Sequence: 530},
				Pending:   &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{PublicationID: "pub-0", Digest: recDigest, IDHash: recDigest, Sequence: 505, Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: leaseStream}},
				Retention: &rolelease.RetentionDescriptor{From: 400, Through: 480, StreamID: leaseStream, RangeID: leaseRange(recProject, "reviewer", 400, 480)},
			},
			"OTHER": {Handled: 3, StreamID: leaseStream, Pending: &rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{
				PublicationID: "pub-9", Digest: recDigest, IDHash: recDigest, StreamID: leaseStream, Subject: leaseMailbox("OTHER", "reviewer"), Sequence: 4, Reason: "not for this holder", Nonce: leaseNonce, Holder: "ses-earlier", Pair: leasetest.Pair(generation-1, 40),
			}}},
		},
	}
}

func TestGenerationMoveHandlesLeaseVariants(t *testing.T) {
	const from, to = 3, 4
	abortsActive := realMove.with(func(s *moveSteps) {
		s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			plan, err := rcMoveCopy(copy, movingAck, listing, at)
			var kept []rolelease.Batch
			for _, batch := range plan.Batches {
				if lease, err := rolelease.DecodeLease(batch.Ops[0].Key, batch.Ops[0].Value); err == nil && lease.Active != nil && lease.Active.PendingImport != nil {
					plan.Aborted = append(plan.Aborted, batch.Ops[0].Key)
					continue
				}
				kept = append(kept, batch)
			}
			plan.Batches = kept
			return plan, err
		}
	})
	dropsUnknownHolder := realMove.with(func(s *moveSteps) {
		s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			plan, err := rcMoveCopy(copy, movingAck, listing, at)
			for _, batch := range plan.Batches {
				for i, op := range batch.Ops {
					lease, err := rolelease.DecodeLease(op.Key, op.Value)
					if err != nil || lease.Active == nil || lease.Active.Holder == nil || lease.Active.Holder.LivePushContext != rolelease.UnknownContext {
						continue
					}
					lease.Active.Holder = nil
					if batch.Ops[i].Value, err = rolelease.EncodeLease(lease); err != nil {
						return plan, err
					}
				}
			}
			return plan, err
		}
	})
	editsLeases := func(edit func(lease *rolelease.Lease) (keep bool)) moveSteps {
		return realMove.with(func(s *moveSteps) {
			s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
				plan, err := rcMoveCopy(copy, movingAck, listing, at)
				plan.Batches = slices.DeleteFunc(plan.Batches, func(batch rolelease.Batch) bool {
					lease, err := rolelease.DecodeLease(batch.Ops[0].Key, batch.Ops[0].Value)
					if err != nil {
						return false
					}
					if !edit(&lease) {
						return true
					}
					batch.Ops[0].Value, err = rolelease.EncodeLease(lease)
					return err != nil
				})
				return plan, err
			}
		})
	}
	mark := rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 88}
	type world struct {
		b   *leasetest.Bucket
		obj *leasetest.GenerationObject
		h   *helper
	}
	setup := func(s moveSteps) (world, error) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		putComplete(t, b, from, 2)
		closing, err := rolelease.EncodeRebuiltClosed(rolelease.RebuiltClosed{Generation: to})
		putValue(t, b, rolelease.RebuiltClosedKey, closing, err)
		putLease(t, b, rolelease.Lease{Generation: from, Role: "INFRA.planner", Undecided: &mark})
		putLease(t, b, rolelease.Lease{Generation: from, Role: "INFRA.writer", Active: heldActive(from, 7, 10), Undecided: &mark})
		putStamp(t, b, rolelease.ServingStamp(from, "11", leaseNonce, testStreams))
		held := fullActive(from)
		putLease(t, b, rolelease.Lease{Generation: from, Role: recRole, Active: held})
		pending := vacantActive(from)
		pending.Holder = actHolder()
		pending.Holder.LivePushContext, pending.Holder.Context, pending.Holder.ClaimedAt = rolelease.UnknownContext, nil, leaseTime(1)
		pending.PendingImport = &rolelease.ImportDescriptor{ActivationID: recActivation, Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, ScanID: recWakeID}
		putLease(t, b, rolelease.Lease{Generation: from, Role: "INFRA.author", Active: pending})
		putLease(t, b, rolelease.Lease{Generation: from, Role: "INFRA.tester", Activating: prepared(recOtherMove, rolelease.MoverFirstUse, recAt(time.Minute))})
		putLease(t, b, rolelease.Lease{Generation: from, Role: "INFRA.checker", Activating: quiesced(actID(9), rolelease.MoverOperator, recAt(time.Minute), drainEvidence())})
		for role, id := range map[string]string{"INFRA.tester": recOtherMove, "INFRA.checker": actID(9)} {
			value, err := rolelease.EncodeControlHead(rolelease.ControlHeadKey(from, role), rolelease.ControlHead{Closed: id})
			putValue(t, b, rolelease.ControlHeadKey(from, role), value, err)
		}
		obj := leasetest.NewGenerationObject()
		advanced(obj, to)
		h := newHelper(b, obj, s)
		err = h.run(context.Background(), actID(1))
		return world{b, obj, h}, err
	}

	rows := []recRow[moveSteps]{
		{"active-carries-evidence", func(s moveSteps) error {
			w, err := setup(s)
			if err != nil {
				return err
			}
			for _, role := range []string{recRole, "INFRA.author"} {
				source, _ := leaseAt(t, w.b, from, role)
				copied, ok := leaseAt(t, w.b, to, role)
				if !ok || copied.Active.Pair != leasetest.Pair(to, 1) {
					return fmt.Errorf("the move carries %s at pair %+v, want the first pair of a held lease in generation %d", role, copied.Active.Pair, to)
				}
				if want := atGeneration(source.Active, to); !reflect.DeepEqual(copied.Active, want) {
					return fmt.Errorf("the move carries %s as %+v, want its Active value %+v at generation %d", role, copied.Active, want, to)
				}
			}
			return nil
		}},
		{"activating-aborts-for-retry", func(s moveSteps) error {
			w, err := setup(s)
			if err != nil {
				return err
			}
			for _, role := range []string{"INFRA.tester", "INFRA.checker"} {
				key, _ := rolelease.LeaseKey(from, role)
				if !slices.Contains(w.h.plan.Aborted, key) {
					return fmt.Errorf("the move does not report %s aborted: %v", key, w.h.plan.Aborted)
				}
				if _, ok := leaseAt(t, w.b, to, role); ok {
					return fmt.Errorf("the move carried %s's Activating value", role)
				}
				if _, ok := w.b.Peek(rolelease.ControlHeadKey(to, role)); ok {
					return fmt.Errorf("the move carried %s's CONTROL head", role)
				}
			}
			retries := map[string]rolelease.Mover{"INFRA.tester": rolelease.MoverFirstUse, "INFRA.checker": rolelease.MoverOperator}
			for role, mover := range retries {
				retry := newActWorld(t, w.b, role)
				retry.gen = to
				if err := retry.move(realActivation, actID(50), mover, drainEvidence()); err != nil {
					return fmt.Errorf("the %s's retry of %s: %w", mover, role, err)
				}
				if err := retry.commit(realActivation, actID(50), mover); err != nil {
					return fmt.Errorf("the %s's retry of %s: %w", mover, role, err)
				}
			}
			return nil
		}},
		{"undecided-is-carried-with-the-possible-loss", func(s moveSteps) error {
			w, err := setup(s)
			if err != nil {
				return err
			}
			carried := mark
			carried.PossibleLoss = true
			bare, ok := leaseAt(t, w.b, to, "INFRA.planner")
			if want := (rolelease.Lease{Generation: to, Role: "INFRA.planner", Undecided: &carried}); !ok || !reflect.DeepEqual(bare, want) {
				return fmt.Errorf("the lossy recovery's move carries the bare mark %t as %+v, want %+v alone", ok, bare, *want.Undecided)
			}
			beside, ok := leaseAt(t, w.b, to, "INFRA.writer")
			if !ok || beside.Undecided == nil || *beside.Undecided != carried {
				return fmt.Errorf("the lossy recovery's move carries the mark on an Active lease %t as %+v, want %+v", ok, beside.Undecided, carried)
			}
			if want := atGeneration(heldActive(from, 7, 10), to); !reflect.DeepEqual(beside.Active, want) {
				return fmt.Errorf("the move carries the lease under the mark as %+v, want %+v", beside.Active, want)
			}
			return nil
		}},
		{"the-closing-key-stops-no-move", func(s moveSteps) error {
			w, err := setup(s)
			if err != nil {
				return fmt.Errorf("with the closing key in every listing the move fails: %w", err)
			}
			if entry, ok := w.b.Peek(rolelease.RebuiltClosedKey); !ok || entry.Deleted {
				return errors.New("the move took the closing key away")
			}
			return nil
		}},
		{"committed-is-not-aborted", func(s moveSteps) error {
			w, err := setup(s)
			if err != nil {
				return err
			}
			key, _ := rolelease.LeaseKey(from, "INFRA.author")
			if slices.Contains(w.h.plan.Aborted, key) {
				return fmt.Errorf("the move aborted the committed lease %s", key)
			}
			author := newActWorld(t, w.b, "INFRA.author")
			author.gen = to
			active, err := author.active()
			if err != nil || active.PendingImport == nil || active.PendingImport.ActivationID != recActivation {
				return fmt.Errorf("the committed lease with its pending import reads %+v, %v in the new generation", active, err)
			}
			if err := author.abort(realActivation, recActivation); !errors.Is(err, rolelease.ErrRoleLeased) {
				return fmt.Errorf("an abort of the carried commit answers %v, want ErrRoleLeased", err)
			}
			return nil
		}},
	}
	faults := []recFault[moveSteps]{
		{"abort-an-active-lease", "committed-is-not-aborted", abortsActive},
		{"drop-a-holder-with-no-known-context", "active-carries-evidence", dropsUnknownHolder},
		{"leave-a-bare-mark-behind", "undecided-is-carried-with-the-possible-loss", editsLeases(func(lease *rolelease.Lease) bool { return lease.Active != nil })},
		{"clear-the-mark-on-an-active-lease", "undecided-is-carried-with-the-possible-loss", editsLeases(func(lease *rolelease.Lease) bool {
			if lease.Active != nil {
				lease.Undecided = nil
			}
			return true
		})},
		{"let-the-mark-keep-nothing-of-the-loss", "undecided-is-carried-with-the-possible-loss", editsLeases(func(lease *rolelease.Lease) bool {
			if lease.Undecided != nil {
				lease.Undecided.PossibleLoss = false
			}
			return true
		})},
		{"take-the-closing-key-for-a-key-of-no-form", "the-closing-key-stops-no-move", realMove.with(func(s *moveSteps) {
			s.raise = func(ctx context.Context, object rolelease.Object, read rolelease.GenerationCopy, putAck uint64, listing rolelease.Listing) (rolelease.GenerationCopy, error) {
				for i, entry := range listing.Entries {
					if entry.Key == rolelease.RebuiltClosedKey {
						listing.Entries[i].Key = "dropped.closed"
					}
				}
				return rolelease.MoveRaise(ctx, object, read, putAck, listing)
			}
		})},
	}
	recRunRows(t, realMove, rows, faults)
}

type markedMove func(copy rolelease.GenerationCopy, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error)

func TestThePossibleLossOfAMarkOutlivesEachLaterMove(t *testing.T) {
	real := markedMove(func(copy rolelease.GenerationCopy, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error) {
		return rolelease.MoveCopy(copy, listing.LastSequence, listing, basis)
	})
	from := uint64(3)
	moving := rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: 4, RecoveryID: "advance-4", State: rolelease.GenerationMoving, From: &from}, Token: "token-4"}
	carries := func(before, lossy, want bool) func(markedMove) error {
		return func(move markedMove) error {
			for _, active := range []*rolelease.Active{nil, vacantActive(from)} {
				b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
				putLease(t, b, rolelease.Lease{Generation: from, Role: recRole, Active: active, Undecided: &rolelease.Undecided{StreamID: recStream, Sequence: 88, PossibleLoss: before}})
				listing, err := b.List(context.Background())
				if err != nil {
					return err
				}
				plan, err := move(moving, listing, rolelease.RecoveryBasis{Generation: 4, Lossy: lossy, Start: recNow})
				if err != nil || len(plan.Batches) != 1 || len(plan.Batches[0].Ops) != 1 {
					return fmt.Errorf("the move of a mark plans %+v, %w", plan, err)
				}
				lease, err := rolelease.DecodeLease(plan.Batches[0].Ops[0].Key, plan.Batches[0].Ops[0].Value)
				if err != nil || lease.Undecided == nil || lease.Undecided.PossibleLoss != want {
					return fmt.Errorf("a mark with possible loss %t, moved by a recovery that can lose %t, reads %+v, %v; want %t", before, lossy, lease.Undecided, err, want)
				}
			}
			return nil
		}
	}
	rows := []recRow[markedMove]{
		{"a-lossless-recovery-of-a-lossless-mark", carries(false, false, false)},
		{"a-lossy-recovery-of-a-lossless-mark", carries(false, true, true)},
		{"a-lossless-recovery-of-a-lossy-mark", carries(true, false, true)},
	}
	take := func(loss func(before, basis bool) bool) markedMove {
		return func(copy rolelease.GenerationCopy, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error) {
			source, err := rolelease.DecodeLease(listing.Entries[0].Key, listing.Entries[0].Value)
			if err != nil {
				return rolelease.CopyPlan{}, err
			}
			plan, err := real(copy, listing, basis)
			if err != nil {
				return plan, err
			}
			op := &plan.Batches[0].Ops[0]
			lease, err := rolelease.DecodeLease(op.Key, op.Value)
			if err != nil {
				return plan, err
			}
			lease.Undecided.PossibleLoss = loss(source.Undecided.PossibleLoss, basis.Lossy)
			op.Value, err = rolelease.EncodeLease(lease)
			return plan, err
		}
	}
	recRunRows(t, real, rows, []recFault[markedMove]{
		{"take-the-present-recoverys-result-alone", "a-lossless-recovery-of-a-lossy-mark", take(func(_, basis bool) bool { return basis })},
		{"keep-the-marks-own-value-alone", "a-lossy-recovery-of-a-lossless-mark", take(func(before, _ bool) bool { return before })},
		{"take-each-mark-for-a-loss", "a-lossless-recovery-of-a-lossless-mark", take(func(_, _ bool) bool { return true })},
	})
}

func TestAMoveCarriesTheRecordsOfTheCopiesThatItsMailboxStillHolds(t *testing.T) {
	real := markedMove(func(copy rolelease.GenerationCopy, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error) {
		return rolelease.MoveCopy(copy, listing.LastSequence, listing, basis)
	})
	from := uint64(3)
	moving := rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: 4, RecoveryID: "advance-4", State: rolelease.GenerationMoving, From: &from}, Token: "token-4"}
	keyOf := func(generation uint64) string {
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindCopyRecord, Generation: generation, Role: recRole, Sequence: 88})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	value, err := rolelease.EncodeCopyRecord(keyOf(from), rolelease.CopyRecord{State: rolelease.CopyPending, StreamID: recStream, Sequence: 88, StoredAt: recNow, Nonce: s3Hex(0xc0)})
	if err != nil {
		t.Fatal(err)
	}
	carries := func(stream string, want bool) func(markedMove) error {
		return func(move markedMove) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			b.Put(keyOf(from), value)
			listing, err := b.List(context.Background())
			if err != nil {
				return err
			}
			plan, err := move(moving, listing, rolelease.RecoveryBasis{Generation: 4, StreamID: stream, Lossy: true, Start: recNow})
			if err != nil {
				return err
			}
			carried := len(plan.Batches) == 1 && len(plan.Batches[0].Ops) == 1 && plan.Batches[0].Ops[0].Op == rolelease.OpCreate && plan.Batches[0].Ops[0].Key == keyOf(4) && string(plan.Batches[0].Ops[0].Value) == string(value)
			return s2Expect(carried == want && (want || len(plan.Batches) == 0), "over the stream %s the move of a copy's record of %s plans %+v, want it carried byte for byte %t", stream, recStream, plan.Batches, want)
		}
	}
	over := func(stream string) markedMove {
		return func(copy rolelease.GenerationCopy, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error) {
			basis.StreamID = stream
			return real(copy, listing, basis)
		}
	}
	recRunRows(t, real, []recRow[markedMove]{
		{"the-stream-of-the-record", carries(recStream, true)},
		{"another-stream", carries(recOtherStream, false)},
	}, []recFault[markedMove]{
		{"drop-each-record", "the-stream-of-the-record", over(recOtherStream)},
		{"carry-a-record-of-the-stream-before", "another-stream", over(recStream)},
	})
}

type startWorld struct {
	b       *leasetest.Bucket
	obj     *leasetest.GenerationObject
	journal *leasetest.Journal
}

func newStartWorld(t testing.TB, generation uint64) startWorld {
	t.Helper()
	journal := leasetest.NewJournal()
	b := leasetest.NewBucket(rolelease.LeaseBucket, journal)
	stamp := rolelease.ServingStamp(generation, "40", leaseNonce, testStreams)
	putComplete(t, b, generation, generation-1)
	putStamp(t, b, stamp)
	putLease(t, b, rolelease.Lease{Generation: generation, Role: recRole, Active: heldActive(generation, 1, 10)})
	return startWorld{b: b, obj: servingObject(t, generation, stamp, generation-1), journal: journal}
}

func (w startWorld) current() rolelease.GenerationCopy {
	read, _ := w.obj.Read(context.Background())
	return read
}

func (w startWorld) startRaises() []string {
	var ids []string
	for _, call := range w.obj.Calls() {
		if call.Replace && call.Landed && call.Next.From == nil && call.Next.Stamp == nil {
			ids = append(ids, call.Next.RecoveryID)
		}
	}
	return ids
}

func (w startWorld) probePuts() int { return len(w.journal.Of(rolelease.WriteProbe)) }

func (w startWorld) probeKept() error {
	for _, landed := range w.journal.Landed() {
		if slices.Contains(landed.Keys, rolelease.ProbeKey) && !slices.Equal(landed.Kinds, []rolelease.WriteKind{rolelease.WriteProbe}) {
			return fmt.Errorf("a %v write of the move touches probe", landed.Kinds)
		}
	}
	return nil
}

func expectAnswer(d rolelease.StartDecision, err error, want rolelease.StartAnswer, generation uint64) error {
	switch {
	case err != nil:
		return err
	case d.Answer != want:
		return fmt.Errorf("the start answers %+v, want %s", d, want)
	case want == rolelease.StartMove && (d.Copy.Body.Generation != generation || d.Copy.Body.State != rolelease.GenerationMoving):
		return fmt.Errorf("the start moves from %+v, want the moving copy of generation %d", d.Copy.Body, generation)
	}
	return nil
}

func startOrderAndAnchor(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	other := newReplica(w.b, w.obj, s)
	other.anchor = "another-token"
	d, err := other.start(ctx)
	if err := expectAnswer(d, err, rolelease.StartNotReady, 5); err != nil {
		return fmt.Errorf("with the anchor of another token: %w", err)
	}
	if d.Token != w.current().Token {
		return fmt.Errorf("with the anchor of another token the not-ready answer names %q, want %q", d.Token, w.current().Token)
	}
	r := newReplica(w.b, w.obj, s)
	if err := r.serve(ctx, 5); err != nil {
		return err
	}
	if want := []string{"object", "leader", "stamp", "streams", "object"}; !slices.Equal(r.trace[:5], want) {
		return fmt.Errorf("an attempt reads %v, want %v", r.trace[:5], want)
	}
	if puts, raises := w.probePuts(), w.startRaises(); puts != 0 || len(raises) != 0 {
		return fmt.Errorf("a serving start with the bucket's stamp put probe %d times and raised %q", puts, raises)
	}
	return nil
}

func startMovingAndMissing(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	advanced(w.obj, 6)
	d, err := newReplica(w.b, w.obj, s).start(ctx)
	if err := expectAnswer(d, err, rolelease.StartMove, 6); err != nil {
		return fmt.Errorf("a start that reads the object moving: %w", err)
	}
	if puts, raises := w.probePuts(), w.startRaises(); puts != 0 || len(raises) != 0 {
		return fmt.Errorf("a start that reads the object moving put probe %d times and raised %q", puts, raises)
	}
	missing := newStartWorld(t, 5)
	missing.obj = leasetest.NewGenerationObject()
	unreadable := newStartWorld(t, 5)
	unreadable.obj.SetUnreadable(true)
	for name, w := range map[string]startWorld{"missing": missing, "unreadable": unreadable} {
		d, err := newReplica(w.b, w.obj, s).start(ctx)
		if err := expectAnswer(d, err, rolelease.StartNoObject, 0); err != nil {
			return fmt.Errorf("a start over a %s object: %w", name, err)
		}
		if landed := len(w.journal.Landed()); landed != 0 || slices.ContainsFunc(w.obj.Calls(), func(c leasetest.ObjectCall) bool { return c.Replace }) {
			return fmt.Errorf("a start over a %s object wrote %d writes or replaced the object", name, landed)
		}
	}
	return nil
}

func startTwoReplicas(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	older := rolelease.ServingStamp(4, "33", actID(4), testStreams)
	putStamp(t, w.b, older)
	want := "lease-bucket:" + older.String() + ":" + w.current().Token
	a, b := newReplica(w.b, w.obj, s), newReplica(w.b, w.obj, s)
	da, errA := a.attempt(ctx)
	db, errB := b.attempt(ctx)
	for _, d := range []struct {
		d   rolelease.StartDecision
		err error
	}{{da, errA}, {db, errB}} {
		if err := expectAnswer(d.d, d.err, rolelease.StartRaise, 0); err != nil {
			return err
		}
		if d.d.Next.RecoveryID != want || d.d.Next.Generation != 6 || d.d.Next.State != rolelease.GenerationMoving || d.d.Next.From != nil || d.d.Next.Stamp != nil {
			return fmt.Errorf("a replica raises to %+v, want generation 6 moving with no from and no stamp and the recovery id %s", *d.d.Next, want)
		}
	}
	w.obj.LoseNextAnswer()
	errA = s.raiseStart(ctx, s.object(w.obj), da)
	errB = s.raiseStart(ctx, s.object(w.obj), db)
	if errA != nil || !errors.Is(errB, rolelease.ErrObjectConflict) {
		return fmt.Errorf("the raise whose answer was lost settles as %v and the other raise answers %v; want it landed and the other's precondition failed", errA, errB)
	}
	if ids := w.startRaises(); len(ids) != 1 || ids[0] != want {
		return fmt.Errorf("the object records the landed raises %q, want one with %s", ids, want)
	}
	ha, hb := newHelper(w.b, w.obj, s), newHelper(w.b, w.obj, s)
	for _, step := range []struct {
		r *replica
		h *helper
	}{{a, ha}, {b, hb}} {
		d, err := step.r.start(ctx)
		if err := expectAnswer(d, err, rolelease.StartMove, 6); err != nil {
			return err
		}
		if err := step.h.begin(ctx); err != nil {
			return err
		}
		if got := step.h.copy.Body; got.Generation != 6 || got.From == nil || *got.From != 5 {
			return fmt.Errorf("the move's first step after the start's raise to 6 gives %+v; want generation 6 kept and from 5", got)
		}
	}
	if err := ha.finish(ctx, actID(30)); err != nil {
		return err
	}
	if got := w.current().Body; got.Generation != 6 || got.State != rolelease.GenerationServing {
		return fmt.Errorf("after the two replicas the object is %+v, want generation 6 serving", got)
	}
	return w.probeKept()
}

func startSecondRecreation(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	t5 := w.current().Token
	w.b.Recreate()
	a, b := newReplica(w.b, w.obj, s), newReplica(w.b, w.obj, s)
	da, errA := a.attempt(ctx)
	db, errB := b.attempt(ctx)
	if err := errors.Join(expectAnswer(da, errA, rolelease.StartRaise, 0), expectAnswer(db, errB, rolelease.StartRaise, 0)); err != nil {
		return err
	}
	a.raises = append(a.raises, s.raiseStart(ctx, s.object(w.obj), da))
	b.raises = append(b.raises, s.raiseStart(ctx, s.object(w.obj), db))
	ha, hb := newHelper(w.b, w.obj, s), newHelper(w.b, w.obj, s)
	for _, step := range []struct {
		r *replica
		h *helper
	}{{a, ha}, {b, hb}} {
		d, err := step.r.start(ctx)
		if err := expectAnswer(d, err, rolelease.StartMove, 6); err != nil {
			return err
		}
		if err := step.h.begin(ctx); err != nil {
			return err
		}
	}
	if err := ha.finish(ctx, actID(31)); err != nil {
		return err
	}
	t6 := w.current().Token
	if w.current().Body.Generation != 6 || t6 == t5 {
		return fmt.Errorf("after the first recreation the object is %+v at token %q, want generation 6 at a new token", w.current().Body, t6)
	}
	w.b.Recreate()
	d, err := b.start(ctx)
	if err := expectAnswer(d, err, rolelease.StartMove, 7); err != nil {
		return fmt.Errorf("after the second recreation: %w", err)
	}
	if err := newHelper(w.b, w.obj, s).run(ctx, actID(32)); err != nil {
		return err
	}
	if err := b.serve(ctx, 7); err != nil {
		return err
	}
	if ids, want := w.startRaises(), []string{"lease-bucket:none:" + t5, "lease-bucket:none:" + t6}; !slices.Equal(ids, want) {
		return fmt.Errorf("the two recreations raise with %q, want %q", ids, want)
	}
	return w.probeKept()
}

func startStaleObject(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	w.b.Recreate()
	var setup error
	b := newReplica(w.b, w.obj, s)
	b.afterFirst = func() {
		d, err := newReplica(w.b, w.obj, s).start(ctx)
		if setup = expectAnswer(d, err, rolelease.StartMove, 6); setup == nil {
			setup = newHelper(w.b, w.obj, s).begin(ctx)
		}
	}
	d, err := b.attempt(ctx)
	if setup != nil {
		return fmt.Errorf("replica A's raise and move: %w", setup)
	}
	if err := expectAnswer(d, err, rolelease.StartNewAttempt, 0); err != nil {
		return fmt.Errorf("B after its object read at generation 5 went stale: %w", err)
	}
	if puts, raises := w.probePuts(), w.startRaises(); puts != 1 || len(raises) != 1 {
		return fmt.Errorf("the stale-object run puts probe %d times and raises %q; want only A's put and raise", puts, raises)
	}
	d, err = b.start(ctx)
	if err := expectAnswer(d, err, rolelease.StartMove, 6); err != nil {
		return err
	}
	h := newHelper(w.b, w.obj, s)
	if err := h.begin(ctx); err != nil {
		return err
	}
	if h.copy.Body.Generation != 6 || w.current().Body.Generation != 6 {
		return fmt.Errorf("B's move is to %d and the object at %d, want 6", h.copy.Body.Generation, w.current().Body.Generation)
	}
	return nil
}

func startPausedStart(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	w.b.Recreate()
	paused := newReplica(w.b, w.obj, s)
	raise, err := paused.attempt(ctx)
	if err := expectAnswer(raise, err, rolelease.StartRaise, 0); err != nil {
		return err
	}
	r := newReplica(w.b, w.obj, s)
	for i, generation := range []uint64{6, 7} {
		if i > 0 {
			w.b.Recreate()
		}
		d, err := r.start(ctx)
		if err := expectAnswer(d, err, rolelease.StartMove, generation); err != nil {
			return err
		}
		if err := newHelper(w.b, w.obj, s).run(ctx, actID(33+i)); err != nil {
			return err
		}
	}
	if err := r.serve(ctx, 7); err != nil {
		return err
	}
	if err := s.raiseStart(ctx, s.object(w.obj), raise); !errors.Is(err, rolelease.ErrObjectConflict) {
		return fmt.Errorf("the paused start's raise from the copy of generation 5 answers %v, want its precondition failed", err)
	}
	if got := w.current().Body.Generation; got != 7 {
		return fmt.Errorf("after the paused start resumes the object is at %d, want 7", got)
	}
	return paused.serve(ctx, 7)
}

func startMinority(t testing.TB, s moveSteps, absence bool) error {
	ctx := context.Background()
	w := newStartWorld(t, 5)
	deposed := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	deposed.Restore(w.b.Cut())
	advanced(w.obj, 6)
	if err := newHelper(w.b, w.obj, s).run(ctx, actID(35)); err != nil {
		return err
	}
	c := newReplica(w.b, w.obj, s)
	c.leaders = []*leasetest.Bucket{deposed}
	c.stamps = []*leasetest.Bucket{deposed, deposed}
	if absence {
		empty := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		empty.Skip(deposed.LastSequence())
		c.leaders = append(c.leaders, empty)
		c.stamps[1] = empty
	}
	if err := c.serve(ctx, 6); err != nil {
		return err
	}
	if puts, raises := w.probePuts(), w.startRaises(); puts != 1 || len(raises) != 0 || w.current().Body.Generation != 6 {
		return fmt.Errorf("the deposed leader's reads make C put probe %d times and raise %q, and leave the object at %d; want one put, no raise and 6", puts, raises, w.current().Body.Generation)
	}
	return nil
}

func startMisreads(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	notFound := newStartWorld(t, 6)
	notFound.b.NotFoundOnce(rolelease.StampKey)
	nf := newReplica(notFound.b, notFound.obj, s)

	lagging := newStartWorld(t, 5)
	behind := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	behind.Restore(lagging.b.Cut())
	advanced(lagging.obj, 6)
	if err := newHelper(lagging.b, lagging.obj, s).run(ctx, actID(36)); err != nil {
		return err
	}
	lag := newReplica(lagging.b, lagging.obj, s)
	lag.stamps = []*leasetest.Bucket{behind}

	early := newStartWorld(t, 5)
	advanced(early.obj, 6)
	h := newHelper(early.b, early.obj, s)
	for _, step := range []func(context.Context) error{h.begin, h.markMoving} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	midMove := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	midMove.Restore(early.b.Cut())
	earlyRead, err := leaderReadOf(ctx, early.b)
	if err != nil {
		return err
	}
	if err := h.end(ctx, actID(37)); err != nil {
		return err
	}
	el := newReplica(early.b, early.obj, s)
	el.early, el.stamps = &earlyRead, []*leasetest.Bucket{midMove}

	for name, run := range map[string]struct {
		w startWorld
		r *replica
	}{"not-found": {notFound, nf}, "lagging-replica": {lagging, lag}, "early-leader-read": {early, el}} {
		if err := run.r.serve(ctx, 6); err != nil {
			return fmt.Errorf("the %s misread: %w", name, err)
		}
		if puts, raises := run.w.probePuts(), run.w.startRaises(); puts != 0 || len(raises) != 0 {
			return fmt.Errorf("the %s misread puts probe %d times and raises %q", name, puts, raises)
		}
	}
	return nil
}

func startRollback(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 7)
	stamp7 := rolelease.ServingStamp(7, "40", leaseNonce, testStreams)
	stamp3, from := rolelease.ServingStamp(3, "20", actID(3), testStreams).String(), uint64(2)
	rolled := w.obj.Rollback(rolelease.GenerationBody{Generation: 3, RecoveryID: "operator-3", State: rolelease.GenerationServing, From: &from, Stamp: &stamp3})
	d, err := newReplica(w.b, w.obj, s).start(ctx)
	if err := expectAnswer(d, err, rolelease.StartMove, 4); err != nil {
		return fmt.Errorf("the start over the rolled-back object: %w", err)
	}
	if ids, want := w.startRaises(), "lease-bucket:"+stamp7.String()+":"+rolled.Token; len(ids) != 1 || ids[0] != want {
		return fmt.Errorf("the start over the rolled-back object raises with %q, want %s", ids, want)
	}
	h := newHelper(w.b, w.obj, s)
	if err := h.run(ctx, actID(38)); err != nil {
		return err
	}
	if got := h.copy.Body; got.Generation != 8 || got.From == nil || *got.From != 7 {
		return fmt.Errorf("the move after the raise to 4 serves %+v; want generation 8 from 7, above the generation 7 that the bucket's keys name", got)
	}
	return w.probeKept()
}

func startMoveServe(t testing.TB, s moveSteps) error {
	ctx := context.Background()
	w := newStartWorld(t, 6)
	earlier := w.current().Token
	advanced(w.obj, 7)
	h := newHelper(w.b, w.obj, s)
	if err := h.run(ctx, actID(39)); err != nil {
		return err
	}
	t7 := h.copy.Token
	for _, anchor := range []string{"", earlier} {
		if d := s.serveFrom(h.copy, anchor); d.Answer != rolelease.StartNotReady || d.Token != t7 {
			return fmt.Errorf("the move's end with the anchor %q answers %+v, want not ready naming %q", anchor, d, t7)
		}
	}
	if d := s.serveFrom(h.copy, t7); d.Answer != rolelease.StartServe || !reflect.DeepEqual(d.Copy, h.copy) {
		return fmt.Errorf("the move's end with the anchor of %q answers %+v, want it to serve %+v", t7, d, h.copy)
	}
	return nil
}

func generationObjectRuns(t testing.TB, s moveSteps) error {
	var errs []error
	for name, run := range map[string]func(testing.TB, moveSteps) error{
		"order-and-anchor":   startOrderAndAnchor,
		"moving-and-missing": startMovingAndMissing,
		"two-replica":        startTwoReplicas,
		"second-recreation":  startSecondRecreation,
		"stale-object":       startStaleObject,
		"paused-start":       startPausedStart,
		"minority-partition": func(t testing.TB, s moveSteps) error { return startMinority(t, s, false) },
		"minority-404":       func(t testing.TB, s moveSteps) error { return startMinority(t, s, true) },
		"misread":            startMisreads,
		"rollback":           startRollback,
		"move-serve":         startMoveServe,
	} {
		if err := run(t, s); err != nil {
			errs = append(errs, fmt.Errorf("the %s run: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func TestRoleLeaseGenerationOrdersRestoreAndEmptyRecreation(t *testing.T) {
	onlyObjectGeneration := realMove.with(func(s *moveSteps) {
		s.raise = func(ctx context.Context, object rolelease.Object, read rolelease.GenerationCopy, putAck uint64, listing rolelease.Listing) (rolelease.GenerationCopy, error) {
			var own rolelease.Listing
			own.LastSequence = listing.LastSequence
			for _, entry := range listing.Entries {
				if info, err := rolelease.ParseKey(entry.Key); err == nil && info.Generation == read.Body.Generation {
					own.Entries = append(own.Entries, entry)
				}
			}
			return rolelease.MoveRaise(ctx, object, read, putAck, own)
		}
	})
	partialSource := realMove.with(func(s *moveSteps) {
		s.raise = func(ctx context.Context, object rolelease.Object, read rolelease.GenerationCopy, putAck uint64, listing rolelease.Listing) (rolelease.GenerationCopy, error) {
			named := map[uint64]bool{}
			for _, entry := range listing.Entries {
				if info, err := rolelease.ParseKey(entry.Key); err == nil && info.Generation > 1 && info.Generation != read.Body.Generation {
					named[info.Generation] = true
				}
			}
			for generation := range named {
				key, _ := rolelease.CompleteKey(generation)
				value, _ := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: generation - 1, StreamID: leaseStream, MailboxStreamID: s3MailboxStream})
				listing.Entries = append(listing.Entries, rolelease.Entry{Key: key, Value: value, Revision: listing.LastSequence})
			}
			return rolelease.MoveRaise(ctx, object, read, putAck, listing)
		}
	})
	copiesEarly := realMove.with(func(s *moveSteps) {
		s.copy = func(copy rolelease.GenerationCopy, _ uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			return rcMoveCopy(copy, 0, listing, at)
		}
		s.take = rcUnheldBatch
	})
	sharedNonce := realMove.with(func(s *moveSteps) {
		s.serving = func(copy rolelease.GenerationCopy, pin rolelease.RecoveryPin, listing rolelease.Listing, _ string) (rolelease.Batch, rolelease.Stamp, error) {
			return rolelease.MoveServingStamp(copy, pin, listing, keyHash32)
		}
	})
	skipsValidation := realMove.with(func(s *moveSteps) {
		s.answer = func(rolelease.GenerationBody, uint64, rolelease.KeyRead) rolelease.RightToAnswer {
			return rolelease.AnswerPermitted
		}
	})
	ignoresFields := realMove.with(func(s *moveSteps) {
		s.keep = func(started rolelease.GenerationBody, read rolelease.GenerationCopy, err error) bool {
			if err != nil {
				return false
			}
			masked := started
			masked.Generation, masked.State = read.Body.Generation, read.Body.State
			return rolelease.KeepServing(started, rolelease.GenerationCopy{Body: masked, Token: read.Token}, err)
		}
	})
	ctx := context.Background()

	rows := []recRow[moveSteps]{
		{"move-raises-above-bucket-keys", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 7, 6)
			putStamp(t, b, rolelease.ServingStamp(7, "40", leaseNonce, testStreams))
			putLease(t, b, rolelease.Lease{Generation: 7, Role: recRole, Active: heldActive(7, 3, 20)})
			obj := leasetest.NewGenerationObject()
			obj.Rollback(rolelease.GenerationBody{Generation: 3, RecoveryID: "bootstrap", State: rolelease.GenerationMoving})
			h := newHelper(b, obj, s)
			if err := h.run(ctx, actID(1)); err != nil {
				return err
			}
			if got := h.copy.Body; got.Generation != 8 || got.From == nil || *got.From != 7 || got.State != rolelease.GenerationServing {
				return fmt.Errorf("the rolled-back move serves %+v; want generation 8 from 7, above the generation 7 that the bucket's keys name", got)
			}
			if highest := highestOtherGeneration(t, b, h.copy.Body.Generation); highest >= h.copy.Body.Generation {
				return fmt.Errorf("epoch order: the move serves generation %d while a key names %d", h.copy.Body.Generation, highest)
			}
			if lease, ok := leaseAt(t, b, 8, recRole); !ok || lease.Active.Pair != leasetest.Pair(8, 1) {
				return fmt.Errorf("the move to 8 carries %+v", lease.Active)
			}

			b = leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 5, 4)
			putStamp(t, b, rolelease.ServingStamp(5, "40", leaseNonce, testStreams))
			putLease(t, b, rolelease.Lease{Generation: 5, Role: recRole, Active: heldActive(5, 3, 20)})
			obj = leasetest.NewGenerationObject()
			advanced(obj, 6)
			before, _ := obj.Read(ctx)
			h = newHelper(b, obj, s)
			if err := h.begin(ctx); err != nil {
				return err
			}
			if got := h.copy.Body; got.Generation != 6 || got.From == nil || *got.From != 5 || h.copy.Token == before.Token {
				return fmt.Errorf("after an advance to 6 over keys of 5, step 1 gives %+v; want generation 6 and from 5 by one Replace", got)
			}
			return nil
		}},
		{"helper-resumes-prepared-move", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 7, 6)
			putLease(t, b, rolelease.Lease{Generation: 7, Role: recRole, Active: heldActive(7, 3, 20)})
			obj := leasetest.NewGenerationObject()
			advanced(obj, 8)
			first := newHelper(b, obj, s)
			if err := first.begin(ctx); err != nil {
				return err
			}
			if err := first.markMoving(ctx); err != nil {
				return err
			}
			second := newHelper(b, obj, s)
			if err := second.begin(ctx); err != nil {
				return err
			}
			if second.copy.Token != first.copy.Token {
				return fmt.Errorf("a helper that resumes the move to 8 replaced the object: token %s, was %s", second.copy.Token, first.copy.Token)
			}
			if err := second.run(ctx, actID(2)); err != nil {
				return err
			}
			if second.copy.Body.Generation != 8 {
				return fmt.Errorf("the resumed move serves %d, want 8", second.copy.Body.Generation)
			}
			return nil
		}},
		{"moving-stamp-precedes-copying", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 6, 5)
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce, testStreams)
			putStamp(t, b, serving6)
			putLease(t, b, rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 1, 10)})
			obj := servingObject(t, 6, serving6, 5)
			started, _ := obj.Read(ctx)
			advanced(obj, 7)
			h := newHelper(b, obj, s)
			if err := h.begin(ctx); err != nil {
				return err
			}
			early, _ := b.List(ctx)

			key, _ := rolelease.LeaseKey(6, recRole)
			entry, _ := b.Peek(key)
			receipt := rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 1, 11)}
			value, _ := rolelease.EncodeLease(receipt)
			ack, err := applyMoveBatch(ctx, b, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteReceipt}, rolelease.UpdateOp(key, value, entry.Revision)))
			if err != nil {
				return err
			}
			read, _ := stampRead(ctx, b)
			if right := s.answer(started.Body, ack, read); right != rolelease.AnswerPermitted {
				return fmt.Errorf("the generation-6 receipt before the moving stamp gets %q, want it answered", right)
			}

			if err := h.markMoving(ctx); err != nil {
				return err
			}
			pin, err := h.pin()
			if err != nil {
				return err
			}
			if err := h.copyFrom(ctx, pin, early); err != nil {
				if !errors.Is(err, rolelease.ErrReadBehind) {
					return err
				}
				if err := h.copyNow(ctx); err != nil {
					return err
				}
			}
			if lease, ok := leaseAt(t, b, 7, recRole); !ok || lease.Active.Projects[recProject].Handled != 11 {
				return fmt.Errorf("the move to 7 carries %+v; want the answered receipt's handled position 11", lease.Active)
			}
			return nil
		}},
		{"two-helpers-copy-in-turn", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 7, 6)
			roles := []string{recRole, "INFRA.author", "INFRA.planner", "INFRA.tester"}
			for _, role := range roles {
				putLease(t, b, rolelease.Lease{Generation: 7, Role: role, Active: heldActive(7, 3, 20)})
			}
			obj := leasetest.NewGenerationObject()
			advanced(obj, 8)
			first, second := newHelper(b, obj, s), newHelper(b, obj, s)
			for _, h := range []*helper{first, second} {
				if err := errors.Join(h.begin(ctx), h.markMoving(ctx)); err != nil {
					return err
				}
			}
			copyLast := func() error {
				pin, err := second.pin()
				if err != nil {
					return err
				}
				listing, err := b.List(ctx)
				if err != nil {
					return err
				}
				if second.plan, err = s.copy(second.copy, second.moving, listing, time.Now()); err != nil || len(second.plan.Batches) == 0 {
					return err
				}
				_, err = second.land(ctx, len(second.plan.Batches)-1, pin)
				return err
			}
			var held []int
			first.before = func(*rolelease.Batch) error {
				err := copyLast()
				listing, listErr := b.List(ctx, "lease.8.>")
				held = append(held, len(listing.Entries))
				return errors.Join(err, listErr)
			}
			if err := first.copyNow(ctx); err != nil {
				return fmt.Errorf("the first helper, whose every batch meets a write of the second: %w", err)
			}
			first.before = nil
			if err := second.copyNow(ctx); err != nil || len(second.plan.Batches) != 0 {
				return fmt.Errorf("the second helper over a whole copy plans %d batches, %w", len(second.plan.Batches), err)
			}
			for _, role := range roles {
				if lease, ok := leaseAt(t, b, 8, role); !ok || lease.Active.Pair != leasetest.Pair(8, 1) {
					return fmt.Errorf("two helpers left %s with %+v in generation 8", role, lease)
				}
			}
			return errors.Join(
				s2Expect(slices.Equal(held, []int{1, 2, 3, 4}), "before each batch of the first helper the generation holds %v leases, want one more of the second's each time and none of the refused batches", held),
				first.complete(ctx), second.end(ctx, actID(4)),
				s2Expect(second.copy.Body.State == rolelease.GenerationServing, "the second helper leaves the generation %s", second.copy.Body.State))
		}},
		{"copy-batch-that-leaves-no-room-for-the-stamp", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 7, 6)
			obj := leasetest.NewGenerationObject()
			advanced(obj, 8)
			h := newHelper(b, obj, s)
			if err := errors.Join(h.begin(ctx), h.markMoving(ctx)); err != nil {
				return err
			}
			pin, err := h.pin()
			if err != nil {
				return err
			}
			ops := make([]rolelease.KeyOp, rolelease.MaxBatchOps)
			for n := range ops {
				ops[n] = rolelease.CreateOp(rolelease.AdmissionKey(8, fmt.Sprintf("%064x", n)), []byte("{}"))
			}
			of := func(n int) rolelease.CopyPlan {
				return rolelease.CopyPlan{Stamp: h.moving, Batches: []rolelease.Batch{rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteGenerationCopy}, ops[:n]...)}}
			}
			whole, err := s.take(of(rolelease.MaxBatchOps-1), 0, pin)
			_, over := s.take(of(rolelease.MaxBatchOps), 0, pin)
			return errors.Join(err,
				s2Expect(len(whole.Ops) == rolelease.MaxBatchOps, "a batch with room for the stamp alone holds %d operations, want %d", len(whole.Ops), rolelease.MaxBatchOps),
				s2Expect(errors.Is(over, rolelease.ErrBatchTooLarge), "a full batch is taken with %v, want ErrBatchTooLarge", over))
		}},
		{"complete-keys-select-the-source", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 5, 4)
			for _, role := range []string{recRole, "INFRA.author"} {
				putLease(t, b, rolelease.Lease{Generation: 5, Role: role, Active: heldActive(5, 2, 30)})
			}
			putLease(t, b, rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 2, 30)})
			putStamp(t, b, rolelease.MovingStamp(6, "41", testStreams))
			obj := leasetest.NewGenerationObject()
			advanced(obj, 7)
			h := newHelper(b, obj, s)
			if err := h.run(ctx, actID(3)); err != nil {
				return err
			}
			if h.copy.Body.From == nil || *h.copy.Body.From != 5 {
				return fmt.Errorf("the move to 7 copies from %v, want 5, the highest complete generation", h.copy.Body.From)
			}
			for _, role := range []string{recRole, "INFRA.author"} {
				if _, ok := leaseAt(t, b, 7, role); !ok {
					return fmt.Errorf("the move to 7 lost %s's lease from the partial generation 6", role)
				}
			}
			return nil
		}},
		{"distinct-nonces", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 6, 5)
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce, testStreams)
			putStamp(t, b, serving6)
			putLease(t, b, rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 1, 10)})
			obj := servingObject(t, 6, serving6, 5)
			advanced(obj, 7)
			a, late := newHelper(b, obj, s), newHelper(b, obj, s)
			if err := a.begin(ctx); err != nil {
				return err
			}
			for _, step := range []func(context.Context) error{late.begin, late.markMoving, late.copyNow, late.complete} {
				if err := step(ctx); err != nil {
					return err
				}
			}
			if err := a.markMoving(ctx); !errors.Is(err, rolelease.ErrStampChanged) {
				return fmt.Errorf("step 2 over the stamp that another helper moved on answers %v, want ErrStampChanged", err)
			}
			pin, err := late.pin()
			if err != nil {
				return err
			}
			listing, err := late.moveKeys(ctx)
			if err != nil {
				return err
			}
			inFlight, _, err := s.serving(late.copy, pin, listing, actID(11))
			if err != nil {
				return err
			}
			before := b.Cut()
			if err := a.run(ctx, actID(10)); err != nil {
				return err
			}
			started := a.copy.Body

			advanced(obj, 8)
			next := newHelper(b, obj, s)
			if err := next.begin(ctx); err != nil {
				return err
			}
			if err := next.markMoving(ctx); err != nil {
				return err
			}
			if _, err := b.Apply(ctx, inFlight); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("the late helper's serving stamp answers %v, want its condition failed", err)
			}
			b.Restore(before)
			if _, err := b.Apply(ctx, inFlight); err != nil {
				return fmt.Errorf("the late serving stamp on the restored bucket: %w", err)
			}

			key, _ := rolelease.LeaseKey(7, recRole)
			entry, _ := b.Peek(key)
			value, _ := rolelease.EncodeLease(rolelease.Lease{Generation: 7, Role: recRole, Active: heldActive(7, 1, 12)})
			ack, err := applyMoveBatch(ctx, b, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteReceipt}, rolelease.UpdateOp(key, value, entry.Revision)))
			if err != nil {
				return err
			}
			read, _ := stampRead(ctx, b)
			if right := s.answer(started, ack, read); right != rolelease.AnswerEndAttempt {
				return fmt.Errorf("a generation-7 write on a restored bucket, under a late helper's stamp %s, gets %q; want the attempt ended", read.Entry.Value, right)
			}
			return nil
		}},
		{"right-to-answer", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce, testStreams)
			putStamp(t, b, serving6)
			putLease(t, b, rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 1, 10)})
			obj := servingObject(t, 6, serving6, 5)
			started, _ := obj.Read(ctx)
			cut := b.Cut()
			key, _ := rolelease.LeaseKey(6, recRole)
			write := func(handled uint64) uint64 {
				entry, _ := b.Peek(key)
				value, _ := rolelease.EncodeLease(rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 1, handled)})
				ack, err := applyMoveBatch(ctx, b, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteReceipt}, rolelease.UpdateOp(key, value, entry.Revision)))
				if err != nil {
					t.Fatal(err)
				}
				return ack
			}
			ack := write(11)
			b.Lag(cut, 1)
			if read, _ := b.Get(ctx, rolelease.StampKey); s.answer(started.Body, ack, rolelease.KeyRead{Entry: read, Found: true}) != rolelease.AnswerReadAgain {
				return fmt.Errorf("a stamp read at %d, below the write's sequence %d, permits more than another read", read.UpTo, ack)
			}
			if s.answer(started.Body, ack, rolelease.KeyRead{}) != rolelease.AnswerReadAgain {
				return errors.New("a 404 for stamp permits more than another read")
			}
			read, _ := stampRead(ctx, b)
			if right := s.answer(started.Body, ack, read); right != rolelease.AnswerPermitted {
				return fmt.Errorf("an accepted read of the attempt's own stamp gets %q", right)
			}
			putStamp(t, b, rolelease.ServingStamp(7, "52", actID(4), testStreams))
			ack = write(12)
			read, _ = stampRead(ctx, b)
			if right := s.answer(started.Body, ack, read); right != rolelease.AnswerEndAttempt {
				return fmt.Errorf("an old attempt's write under generation 7's stamp gets %q, want the attempt ended", right)
			}
			return nil
		}},
		{"minute-read", func(s moveSteps) error {
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce, testStreams)
			obj := servingObject(t, 6, serving6, 5)
			started, _ := obj.Read(ctx)
			read, err := obj.Read(ctx)
			if !s.keep(started.Body, read, err) {
				return errors.New("an unchanged object ends serving")
			}
			old := rolelease.ServingStamp(6, "33", actID(5), testStreams).String()
			five := uint64(4)
			for name, body := range map[string]rolelease.GenerationBody{
				"rolled-back-stamp":   {Generation: 6, RecoveryID: started.Body.RecoveryID, State: rolelease.GenerationServing, From: started.Body.From, Stamp: &old},
				"changed-recovery-id": {Generation: 6, RecoveryID: "operator-1", State: rolelease.GenerationServing, From: started.Body.From, Stamp: started.Body.Stamp},
				"changed-from":        {Generation: 6, RecoveryID: started.Body.RecoveryID, State: rolelease.GenerationServing, From: &five, Stamp: started.Body.Stamp},
				"higher-generation":   {Generation: 7, RecoveryID: started.Body.RecoveryID, State: rolelease.GenerationServing, From: started.Body.From, Stamp: started.Body.Stamp},
				"moving":              {Generation: 6, RecoveryID: started.Body.RecoveryID, State: rolelease.GenerationMoving},
			} {
				obj.Rollback(body)
				read, err := obj.Read(ctx)
				if s.keep(started.Body, read, err) {
					return fmt.Errorf("%s: the minute read keeps serving over %+v", name, read.Body)
				}
			}
			obj.SetUnreadable(true)
			if read, err := obj.Read(ctx); s.keep(started.Body, read, err) {
				return errors.New("an unreadable object keeps serving")
			}
			obj.Delete()
			if read, err := obj.Read(ctx); s.keep(started.Body, read, err) {
				return errors.New("a missing object keeps serving")
			}
			return nil
		}},
		{"failed-write-restarts-attempt", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 6, 5)
			putLease(t, b, rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 1, 10)})
			obj := leasetest.NewGenerationObject()
			advanced(obj, 7)
			a, other := newHelper(b, obj, s), newHelper(b, obj, s)
			for _, h := range []*helper{a, other} {
				for _, step := range []func(context.Context) error{h.begin, h.markMoving, h.copyNow, h.complete} {
					if err := step(ctx); err != nil {
						return err
					}
				}
			}
			stampA, err := a.servingStamp(ctx, actID(20))
			if err != nil {
				return err
			}
			if err := other.run(ctx, actID(21)); err != nil {
				return err
			}
			if err := a.serve(ctx, stampA); !errors.Is(err, rolelease.ErrObjectConflict) {
				return fmt.Errorf("a serve from a copy that another helper replaced answers %v, want ErrObjectConflict", err)
			}
			read, _ := obj.Read(ctx)
			if read.Body.Stamp == nil || *read.Body.Stamp == stampA.String() {
				return errors.New("the failed serve's stamp reached the object")
			}
			stale, err := rolelease.MoveStampMoving(a.copy, a.streams, a.put, rolelease.KeyRead{Entry: rolelease.Entry{Key: rolelease.StampKey, Value: a.put.Ops[0].Value, Revision: 1}, Found: true})
			if err != nil {
				return err
			}
			if _, err := b.Apply(ctx, stale); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("a stamp write at a stale revision answers %v", err)
			}
			return nil
		}},
		{"copy-carries-records", func(s moveSteps) error {
			const from, to = 7, 8
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, from, 6)
			putStamp(t, b, rolelease.ServingStamp(from, "40", leaseNonce, testStreams))
			putLease(t, b, rolelease.Lease{Generation: from, Role: recRole, Active: fullActive(from)})
			carried := map[string]string{}
			var dropped []string
			stored := map[uint64]string{}
			for _, form := range sendForms() {
				record := form.record
				if strings.HasSuffix(form.name, "-after-first-reply") {
					record.PublicationID = "pub-" + form.name
				}
				if form.name == "imported-read-unknown" {
					record.Copy = &rolelease.StoredCopy{StreamID: recStream, Sequence: 89, StoredAt: record.Copy.StoredAt}
				}
				key := recKey(from, record)
				value := encodeSend(t, key, record)
				b.Put(key, value)
				open := record.State == rolelease.SendAccepting || record.State == rolelease.SendStored || record.State == rolelease.SendUncertain || record.State == rolelease.SendBound ||
					record.WakePending || record.Decision != nil && record.Decision.Owed
				if record.Rebuilt {
					ended := record
					ended.Rebuilt, ended.AnsweredAt = false, time.Now().UTC()
					value = encodeSend(t, recKey(to, ended), ended)
				}
				if open || record.AnsweredAt.IsZero() {
					carried[recKey(to, record)] = string(value)
					if open && record.Copy != nil && (record.Path == rolelease.PathCanonical || record.Converted) {
						stored[record.Copy.Sequence] = recKey(to, record)
					}
				} else {
					dropped = append(dropped, recKey(to, record))
				}
				if record.State == rolelease.SendStored {
					indexKey := rolelease.IndexKey(from, record.Role, record.Project, record.Copy.Sequence)
					indexValue, err := rolelease.EncodeIndexEntry(indexKey, rolelease.IndexEntry{Admission: key})
					putValue(t, b, indexKey, indexValue, err)
				}
			}
			for _, state := range []rolelease.ControlState{rolelease.ControlStarted, rolelease.ControlDone, rolelease.ControlEffectUnknown} {
				control := controlRecord(state)
				value, err := rolelease.EncodeAdmissionRecord(recControlKey(from, control), rolelease.AdmissionRecord{Control: &control})
				putValue(t, b, recControlKey(from, control), value, err)
				carried[recControlKey(to, control)] = string(value)
			}
			group := importGroup()
			groupValue, err := rolelease.EncodeImportGroup(importGroupKey(from, group), group)
			putValue(t, b, importGroupKey(from, group), groupValue, err)
			carried[importGroupKey(to, group)] = string(groupValue)
			coverageValue, err := rolelease.EncodeImportCoverage(rolelease.ImportCoverageKey(from, recRole), rolelease.ImportCoverage{StreamID: recStream, First: 10, Upper: 31})
			putValue(t, b, rolelease.ImportCoverageKey(from, recRole), coverageValue, err)
			carried[rolelease.ImportCoverageKey(to, recRole)] = string(coverageValue)
			headValue, err := rolelease.EncodeControlHead(rolelease.ControlHeadKey(from, recRole), rolelease.ControlHead{Open: 1})
			putValue(t, b, rolelease.ControlHeadKey(from, recRole), headValue, err)
			opValue, err := rolelease.EncodeControlOperation(rolelease.ControlOperationKey(from, recRole, recIDHash), rolelease.ControlOperation{ID: recIDHash, Kind: rolelease.ControlOperationCaller, Executor: "conn-17"})
			putValue(t, b, rolelease.ControlOperationKey(from, recRole, recIDHash), opValue, err)
			forwardValue, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(from), rolelease.ForwardRecord{Generation: from, Barrier: time.Now().Add(-100 * time.Hour), Evidence: "deploy-record-7", Outstanding: 9})
			putValue(t, b, rolelease.ForwardKey(from), forwardValue, err)
			rebuiltValue, err := rolelease.EncodeRebuiltRecord(rolelease.RebuiltKey(from), rolelease.RebuiltRecord{CheckedAt: recAt(-time.Hour)})
			putValue(t, b, rolelease.RebuiltKey(from), rebuiltValue, err)

			obj := leasetest.NewGenerationObject()
			advanced(obj, to)
			h := newHelper(b, obj, s)
			movedAt := time.Now()
			if err := h.run(ctx, actID(6)); err != nil {
				return err
			}
			source, _ := leaseAt(t, b, from, recRole)
			if copied, ok := leaseAt(t, b, to, recRole); !ok || !reflect.DeepEqual(copied.Active, atGeneration(source.Active, to)) {
				return fmt.Errorf("the lease's evidence is not carried whole: %+v", copied.Active)
			}
			for key, value := range carried {
				if entry, ok := b.Peek(key); !ok || string(entry.Value) != value {
					return fmt.Errorf("%s is not carried byte for byte: %q", key, entry.Value)
				}
			}
			for _, key := range dropped {
				if _, ok := b.Peek(key); ok {
					return fmt.Errorf("the move copied the settled or terminal record %s", key)
				}
			}
			listing, _ := b.List(ctx, "seq.8.>")
			if len(listing.Entries) != len(stored) {
				return fmt.Errorf("the new generation holds %d index keys, want one for each of the %d stored records", len(listing.Entries), len(stored))
			}
			for sequence, admission := range stored {
				indexKey := rolelease.IndexKey(to, recRole, recProject, sequence)
				entry, ok := b.Peek(indexKey)
				if !ok {
					return fmt.Errorf("the stored record %s has no index %s", admission, indexKey)
				}
				if index, err := rolelease.DecodeIndexEntry(indexKey, entry.Value); err != nil || index.Admission != admission {
					return fmt.Errorf("the index %s names %+v, %v; want %s", indexKey, index, err, admission)
				}
			}
			for _, batch := range h.plan.Batches {
				if batch.Class != "" || !slices.Equal(batch.Kinds, []rolelease.WriteKind{rolelease.WriteGenerationCopy}) {
					return fmt.Errorf("a copy batch describes itself as %q %v, want a generation copy with no class", batch.Class, batch.Kinds)
				}
				index, admission := -1, -1
				for i, op := range batch.Ops {
					if op.Op != rolelease.OpCreate {
						return fmt.Errorf("a copy of %s is a %s, not a create", op.Key, op.Op)
					}
					switch {
					case strings.HasPrefix(op.Key, "seq."):
						index = i
					case strings.HasPrefix(op.Key, "adm."):
						admission = i
					}
				}
				if index >= 0 && (admission < 0 || index > admission) {
					return fmt.Errorf("a copy batch does not put a stored record's index first, beside its record: %v", batch.Ops)
				}
			}
			entry, ok := b.Peek(rolelease.ForwardKey(to))
			if !ok {
				return errors.New("the move wrote no fwd record")
			}
			forward, err := rolelease.DecodeForwardRecord(rolelease.ForwardKey(to), entry.Value)
			if err != nil || forward.Outstanding != 2 || !forward.Barrier.Equal(movedAt) || forward.Evidence != "deploy-record-7" {
				return fmt.Errorf("the new fwd record is %+v, %v; want the 2 copied open legacy-form forwards, the barrier at the move and the evidence kept", forward, err)
			}
			for _, key := range []string{rolelease.ControlHeadKey(to, recRole), rolelease.ControlOperationKey(to, recRole, recIDHash), rolelease.RebuiltKey(to)} {
				if _, ok := b.Peek(key); ok {
					return fmt.Errorf("the move carried %s", key)
				}
			}
			completeKey, _ := rolelease.CompleteKey(to)
			entry, _ = b.Peek(completeKey)
			if complete, err := rolelease.DecodeComplete(completeKey, entry.Value); err != nil || complete.From != from {
				return fmt.Errorf("complete.8 reads %+v, %v", complete, err)
			}
			return nil
		}},
		{"generation-object", func(s moveSteps) error { return generationObjectRuns(t, s) }},
		{"replaced-stream", func(s moveSteps) error { return replacedStreamRuns(t, s) }},
		{"serving-over-another-token", func(s moveSteps) error { return servingOverAnotherToken(t, s) }},
		{"attempt-held-after-its-first-put", func(s moveSteps) error { return heldAttempt(false)(t, s) }},
		{"attempt-held-after-its-moving-stamp", func(s moveSteps) error { return heldAttempt(true)(t, s) }},
		{"moved-bucket", func(s moveSteps) error {
			const gen = 7
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			stamp := rolelease.ServingStamp(gen, "40", leaseNonce, testStreams)
			b.Skip(4)
			putComplete(t, b, gen, gen-1)
			b.Skip(3)
			putStamp(t, b, stamp)
			b.Skip(5)
			fwdRev := putValue(t, b, rolelease.ForwardKey(gen), encodeForwardValue(t, gen), nil)
			b.Skip(2)
			markersRev := putValue(t, b, rolelease.MarkersKey(gen), encodeMarkersValue(t, rolelease.LeaseBucket, gen), nil)
			b.Skip(4)
			rebuiltRev := putValue(t, b, rolelease.RebuiltKey(gen), encodeRebuiltValue(t, gen), nil)
			b.Skip(3)
			leaseRev := putLease(t, b, rolelease.Lease{Generation: gen, Role: recRole, Active: heldActive(gen, 1, 10)})
			moved, err := rcMove(b, rolelease.LeaseBucket, "")
			if err != nil {
				return err
			}
			obj := servingObject(t, gen, stamp, gen-1)
			r := newReplica(moved, obj, s)
			if err := r.serve(ctx, gen); err != nil {
				return err
			}
			succession, succMarkersRev, err := rcSuccessionBucket()
			if err != nil {
				return err
			}
			movedSuccession, err := rcMove(succession, rolelease.SuccessionBucket, "")
			if err != nil {
				return err
			}
			markersEntry, _ := moved.Peek(rolelease.MarkersKey(gen))
			fwdEntry, _ := moved.Peek(rolelease.ForwardKey(gen))
			rebuiltEntry, _ := moved.Peek(rolelease.RebuiltKey(gen))
			leaseKey, err := rolelease.LeaseKey(gen, recRole)
			if err != nil {
				return err
			}
			leaseEntry, _ := moved.Peek(leaseKey)
			succMarkers, _ := movedSuccession.Peek(rolelease.SuccessionMarkersKey)
			pinned := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteGenerationStamp}, rolelease.UpdateOp(rolelease.StampKey, mustPeek(b, rolelease.StampKey).Value, mustPeek(b, rolelease.StampKey).Revision))
			kept, refused := rcPinned(b, rolelease.StampKey, pinned)
			return errors.Join(kept, refused,
				s2Expect(len(r.raises) == 0, "the serving start on a moved bucket raised %v, want no higher generation", r.raises),
				s2Expect(fwdEntry.Revision == fwdRev && markersEntry.Revision == markersRev && rebuiltEntry.Revision == rebuiltRev && leaseEntry.Revision == leaseRev && succMarkers.Revision == succMarkersRev,
					"revisions after the move: fwd %d/%d, markers %d/%d, rebuilt %d/%d, lease %d/%d, succession markers %d/%d",
					fwdEntry.Revision, fwdRev, markersEntry.Revision, markersRev, rebuiltEntry.Revision, rebuiltRev, leaseEntry.Revision, leaseRev, succMarkers.Revision, succMarkersRev))
		}},
	}
	faults := []recFault[moveSteps]{
		{"use-only-the-rolled-back-object-generation", "move-raises-above-bucket-keys", onlyObjectGeneration},
		{"choose-partial-source-keys", "complete-keys-select-the-source", partialSource},
		{"copy-too-early", "moving-stamp-precedes-copying", copiesEarly},
		{"write-the-copy-with-no-stamp", "two-helpers-copy-in-turn", realMove.with(func(s *moveSteps) { s.take = rcUnheldBatch })},
		{"take-a-key-that-stands-for-a-missing-one", "two-helpers-copy-in-turn", realMove.with(func(s *moveSteps) {
			s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
				listing.Entries = slices.DeleteFunc(slices.Clone(listing.Entries), func(e rolelease.Entry) bool {
					info, err := rolelease.ParseKey(e.Key)
					return err == nil && info.Generation == copy.Body.Generation
				})
				return rcMoveCopy(copy, movingAck, listing, at)
			}
		})},
		{"leave-the-stamp-out-of-the-limit", "copy-batch-that-leaves-no-room-for-the-stamp", realMove.with(func(s *moveSteps) {
			s.take = func(plan rolelease.CopyPlan, n int, pin rolelease.RecoveryPin) (rolelease.Batch, error) {
				batch := plan.Batches[n]
				last := batch.Ops[len(batch.Ops)-1]
				batch.Ops = batch.Ops[:len(batch.Ops)-1]
				plan.Batches = []rolelease.Batch{batch}
				batch, err := plan.Take(0, pin)
				batch.Ops = append(batch.Ops, last)
				return batch, err
			}
		})},
		{"share-a-serving-stamp", "distinct-nonces", sharedNonce},
		{"put-the-moving-stamp-over-any-value", "distinct-nonces", realMove.with(func(s *moveSteps) {
			s.moving = func(copy rolelease.GenerationCopy, streams rolelease.StreamIdentities, _ rolelease.Batch, read rolelease.KeyRead) (rolelease.Batch, error) {
				own := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteGenerationStamp}, rolelease.UpdateOp(rolelease.StampKey, read.Entry.Value, read.Entry.Revision))
				return rolelease.MoveStampMoving(copy, streams, own, read)
			}
		})},
		{"skip-post-write-stamp-validation", "right-to-answer", skipsValidation},
		{"ignore-changed-object-fields", "minute-read", ignoresFields},
		{"raise-a-higher-generation-on-a-moved-bucket", "moved-bucket", realMove.with(func(s *moveSteps) {
			s.start = func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error) {
				reads.Stamp = rolelease.KeyRead{}
				reads.Leader.StampAbsent = true
				return rolelease.DecideStart(reads, anchor)
			}
		})},
	}
	for _, fault := range startFaults(onlyObjectGeneration) {
		faults = append(faults, recFault[moveSteps]{fault.name, "generation-object", fault.variant})
	}
	faults = append(faults, replacedStreamFaults()...)
	recRunRows(t, realMove, rows, faults)
}

func encodeForwardValue(t testing.TB, generation uint64) []byte {
	t.Helper()
	value, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(generation), rolelease.ForwardRecord{Generation: generation, Barrier: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func encodeMarkersValue(t testing.TB, bucket string, generation uint64) []byte {
	t.Helper()
	key := rolelease.MarkersKey(generation)
	value, err := rolelease.EncodeMarkerCollectionCheckpoint(key, rolelease.MarkerCollectionCheckpoint{Bucket: bucket, Generation: generation, StreamID: s3MailboxStream, StreamCreated: time.Now().Add(-time.Hour), Frontier: 1})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func encodeRebuiltValue(t testing.TB, generation uint64) []byte {
	t.Helper()
	value, err := rolelease.EncodeRebuiltRecord(rolelease.RebuiltKey(generation), rolelease.RebuiltRecord{CheckedAt: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func mustPeek(b *leasetest.Bucket, key string) rolelease.Entry {
	entry, _ := b.Peek(key)
	return entry
}

type startFault struct {
	name    string
	variant moveSteps
}

func startFaults(onlyObjectGeneration moveSteps) []startFault {
	start := func(change func(d rolelease.StartDecision, reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error)) moveSteps {
		return realMove.with(func(s *moveSteps) {
			s.start = func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error) {
				d, err := rolelease.DecideStart(reads, anchor)
				if err != nil {
					return d, err
				}
				return change(d, reads, anchor)
			}
		})
	}
	reads := func(change func(reads *rolelease.StartReads)) moveSteps {
		return realMove.with(func(s *moveSteps) {
			s.start = func(reads rolelease.StartReads, anchor string) (rolelease.StartDecision, error) {
				change(&reads)
				return rolelease.DecideStart(reads, anchor)
			}
		})
	}
	fenced := func(change func(f *rolelease.FencedReads), out func(d *rolelease.StartDecision, f rolelease.FencedReads)) moveSteps {
		return realMove.with(func(s *moveSteps) {
			s.fenced = func(f rolelease.FencedReads) (rolelease.StartDecision, error) {
				change(&f)
				d, err := rolelease.DecideFencedStart(f)
				if err == nil {
					out(&d, f)
				}
				return d, err
			}
		})
	}
	keep := func(*rolelease.FencedReads) {}
	same := func(*rolelease.StartDecision, rolelease.FencedReads) {}
	attempts := 0
	anchorHeld := func(reads rolelease.StartReads) string {
		if reads.First == nil {
			return ""
		}
		return reads.First.Token
	}
	return []startFault{
		{"raise-the-generation-only-at-the-start-never-in-a-move-s-first-step", onlyObjectGeneration},
		{"derive-the-recovery-id-per-replica-or-per-attempt", fenced(keep, func(d *rolelease.StartDecision, _ rolelease.FencedReads) {
			if d.Next != nil {
				attempts++
				d.Next.RecoveryID += fmt.Sprintf(":attempt-%d", attempts)
			}
		})},
		{"derive-the-recovery-id-without-the-read-token", fenced(keep, func(d *rolelease.StartDecision, f rolelease.FencedReads) {
			if d.Next != nil {
				d.Next.RecoveryID = strings.TrimSuffix(d.Next.RecoveryID, ":"+f.First.Token)
			}
		})},
		{"serve-or-write-with-no-object", reads(func(reads *rolelease.StartReads) {
			if reads.First == nil || reads.Second == nil {
				invented := rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: 1, RecoveryID: "invented", State: rolelease.GenerationServing}, Token: "invented"}
				reads.First, reads.Second = &invented, &invented
			}
		})},
		{"let-the-fake-s-replace-land-from-a-token-that-another-write-superseded", realMove.with(func(s *moveSteps) {
			s.object = func(obj *leasetest.GenerationObject) rolelease.Object { return supersededReplace{obj} }
		})},
		{"raise-by-advance-from-the-copy-that-a-read-at-the-time-of-the-write-gives", realMove.with(func(s *moveSteps) {
			s.raiseStart = func(ctx context.Context, object rolelease.Object, raise rolelease.StartDecision) error {
				current, err := object.Read(ctx)
				if err != nil || raise.Next == nil {
					return err
				}
				next := *raise.Next
				next.Generation = current.Body.Generation + 1
				_, err = object.Replace(ctx, current, next)
				return err
			}
		})},
		{"raise-by-a-replace-not-conditioned-on-the-first-read-copy-s-token", realMove.with(func(s *moveSteps) {
			s.raiseStart = func(_ context.Context, object rolelease.Object, raise rolelease.StartDecision) error {
				if raise.Next != nil {
					object.(*leasetest.GenerationObject).Rollback(*raise.Next)
				}
				return nil
			}
		})},
		{"raise-on-the-mismatch-path-without-the-probe-put", start(func(d rolelease.StartDecision, _ rolelease.StartReads, _ string) (rolelease.StartDecision, error) {
			if d.Answer != rolelease.StartFence {
				return d, nil
			}
			next := rolelease.GenerationBody{Generation: d.Copy.Body.Generation + 1, RecoveryID: "lease-bucket:unfenced:" + d.Copy.Token, State: rolelease.GenerationMoving}
			return rolelease.StartDecision{Answer: rolelease.StartRaise, Copy: d.Copy, Next: &next}, nil
		})},
		{"accept-a-stamp-read-below-the-probe-put-s-acknowledged-sequence", fenced(func(f *rolelease.FencedReads) {
			if f.Stamp.Found {
				f.Probe = 0
			}
		}, same)},
		{"accept-an-absence-check-below-the-probe-put-s-acknowledged-sequence", fenced(func(f *rolelease.FencedReads) {
			if f.Absence.StampAbsent {
				f.Absence.LastSequence = max(f.Absence.LastSequence, f.Probe)
			}
		}, same)},
		{"read-stamp-again-after-a-fenced-read-that-shows-the-object-s-stamp", fenced(keep, func(d *rolelease.StartDecision, _ rolelease.FencedReads) {
			if d.Answer == rolelease.StartNewAttempt {
				d.Answer = rolelease.StartReadAgain
			}
		})},
		{"serve-without-naming-the-copy-s-token", start(func(d rolelease.StartDecision, _ rolelease.StartReads, _ string) (rolelease.StartDecision, error) {
			if d.Answer == rolelease.StartServe {
				d.Copy = rolelease.GenerationCopy{}
			}
			return d, nil
		})},
		{"serve-without-naming-the-copy-s-token", start(func(d rolelease.StartDecision, reads rolelease.StartReads, _ string) (rolelease.StartDecision, error) {
			if d.Answer == rolelease.StartNotReady {
				return rolelease.DecideStart(reads, anchorHeld(reads))
			}
			return d, nil
		})},
		{"serve-without-naming-the-copy-s-token", realMove.with(func(s *moveSteps) {
			s.serveFrom = func(copy rolelease.GenerationCopy, _ string) rolelease.StartDecision {
				return rolelease.ServeFrom(copy, copy.Token)
			}
		})},
		{"answer-not-ready-without-the-token-whose-anchor-infra-8538-must-set-up", start(func(d rolelease.StartDecision, _ rolelease.StartReads, _ string) (rolelease.StartDecision, error) {
			if d.Answer == rolelease.StartNotReady {
				d.Token = ""
			}
			return d, nil
		})},
		{"answer-not-ready-without-the-token-whose-anchor-infra-8538-must-set-up", realMove.with(func(s *moveSteps) {
			s.serveFrom = func(copy rolelease.GenerationCopy, anchor string) rolelease.StartDecision {
				d := rolelease.ServeFrom(copy, anchor)
				if d.Answer == rolelease.StartNotReady {
					d.Token = "another-token"
				}
				return d
			}
		})},
		{"copy-or-delete-the-probe-key", realMove.with(func(s *moveSteps) {
			s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
				plan, err := rcMoveCopy(copy, movingAck, listing, at)
				for _, entry := range listing.Entries {
					if entry.Key == rolelease.ProbeKey {
						plan.Batches = append(plan.Batches, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteGenerationCopy}, rolelease.DeleteOp(rolelease.ProbeKey, entry.Revision)))
					}
				}
				return plan, err
			}
		})},
		{"raise-on-a-stamp-read-that-no-leader-confirmed", reads(func(reads *rolelease.StartReads) {
			reads.Leader = rolelease.LeaderRead{StampAbsent: true}
		})},
		{"raise-on-a-stamp-compared-with-an-object-copy-read-before-it", reads(func(reads *rolelease.StartReads) {
			reads.Second = reads.First
		})},
		{"confirm-a-stamp-against-a-leader-read-taken-before-the-object-read", realMove.with(func(s *moveSteps) {
			s.reads = func(r *replica, ctx context.Context) (rolelease.StartReads, error) {
				reads, err := r.attemptReads(ctx)
				if r.early != nil {
					reads.Leader = *r.early
				}
				return reads, err
			}
		})},
	}
}

type supersededReplace struct{ *leasetest.GenerationObject }

func (o supersededReplace) Replace(ctx context.Context, read rolelease.GenerationCopy, next rolelease.GenerationBody) (rolelease.GenerationCopy, error) {
	written, err := o.GenerationObject.Replace(ctx, read, next)
	if !errors.Is(err, rolelease.ErrObjectConflict) {
		return written, err
	}
	current, readErr := o.GenerationObject.Read(ctx)
	if readErr != nil {
		return written, err
	}
	return o.GenerationObject.Replace(ctx, current, next)
}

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
	raise   func(ctx context.Context, object rolelease.Object, read rolelease.GenerationCopy, putAck uint64, listing rolelease.Listing) (rolelease.GenerationCopy, error)
	copy    func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error)
	serving func(copy rolelease.GenerationCopy, stampRevision uint64, nonce string) (rolelease.Batch, rolelease.Stamp, error)
	answer  func(started rolelease.GenerationBody, writeAck uint64, read rolelease.KeyRead) rolelease.RightToAnswer
	keep    func(started rolelease.GenerationBody, read rolelease.GenerationCopy, err error) bool
}

var realMove = moveSteps{
	raise:   rolelease.MoveRaise,
	copy:    rolelease.MoveCopy,
	serving: rolelease.MoveServingStamp,
	answer:  rolelease.DecideRightToAnswer,
	keep:    rolelease.KeepServing,
}

func (s moveSteps) with(change func(*moveSteps)) moveSteps {
	change(&s)
	return s
}

type helper struct {
	b      *leasetest.Bucket
	obj    *leasetest.GenerationObject
	steps  moveSteps
	copy   rolelease.GenerationCopy
	moving uint64
	plan   rolelease.CopyPlan
}

func newHelper(b *leasetest.Bucket, obj *leasetest.GenerationObject, steps moveSteps) *helper {
	return &helper{b: b, obj: obj, steps: steps}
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
	put, err := rolelease.MoveStampPut(read, stamp)
	if err != nil {
		return err
	}
	ack, err := applyMoveBatch(ctx, h.b, put)
	if err != nil {
		return err
	}
	listing, err := h.b.List(ctx)
	if err != nil {
		return err
	}
	h.copy, err = h.steps.raise(ctx, h.obj, read, ack, listing)
	return err
}

func (h *helper) markMoving(ctx context.Context) error {
	entry, _ := h.b.Peek(rolelease.StampKey)
	batch, err := rolelease.MoveStampMoving(h.copy, entry.Revision)
	if err != nil {
		return err
	}
	h.moving, err = applyMoveBatch(ctx, h.b, batch)
	return err
}

func (h *helper) copyFrom(ctx context.Context, listing rolelease.Listing) error {
	plan, err := h.steps.copy(h.copy, h.moving, listing, time.Now())
	if err != nil {
		return err
	}
	h.plan = plan
	for _, batch := range plan.Batches {
		if _, err := applyMoveBatch(ctx, h.b, batch); err != nil {
			return err
		}
	}
	return nil
}

func (h *helper) copyNow(ctx context.Context) error {
	listing, err := h.b.List(ctx)
	if err != nil {
		return err
	}
	return h.copyFrom(ctx, listing)
}

func (h *helper) complete(ctx context.Context) error {
	key, _ := rolelease.CompleteKey(h.copy.Body.Generation)
	entry, ok := h.b.Peek(key)
	batch, err := rolelease.MoveComplete(h.copy, rolelease.KeyRead{Entry: entry, Found: ok})
	if err != nil || batch == nil {
		return err
	}
	_, err = applyMoveBatch(ctx, h.b, *batch)
	return err
}

func (h *helper) servingStamp(ctx context.Context, nonce string) (rolelease.Stamp, error) {
	entry, _ := h.b.Peek(rolelease.StampKey)
	batch, stamp, err := h.steps.serving(h.copy, entry.Revision, nonce)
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
	for _, step := range []func(context.Context) error{h.begin, h.markMoving, h.copyNow, h.complete} {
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
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: from})
	putValue(t, b, key, value, err)
}

func putStamp(t testing.TB, b *leasetest.Bucket, s rolelease.Stamp) {
	t.Helper()
	value, err := rolelease.EncodeStamp(s)
	putValue(t, b, rolelease.StampKey, value, err)
}

func heldActive(generation, count uint64, handled uint64) *rolelease.Active {
	a := vacantActive(generation)
	a.Pair.Count = count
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
	a.Pair.Generation = generation
	for _, state := range a.Projects {
		if state.Owner != nil {
			state.Owner.Pair = a.Pair
		}
	}
	return a
}

func fullActive(generation uint64) *rolelease.Active {
	pair := rolelease.Pair{Generation: generation, Count: 41}
	return &rolelease.Active{
		Holder: &rolelease.Holder{
			Session: recSession, ClientInstanceID: "proc-1", LivePushContext: keyHash64,
			ClaimedAt: leaseTime(1), HandBack: &rolelease.HandBack{AgeBase: leaseTime(2)},
		},
		Pair: pair, Side: rolelease.SideRoleService, SideSeq: 3,
		AdapterCut:         &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: 900}},
		LegacyConservative: true,
		PendingBoundary:    &rolelease.PendingBoundary{ID: keyHash32, Phase: rolelease.BoundaryCaptured, Captured: &rolelease.StreamPosition{StreamID: leaseStream, Sequence: 880}},
		PendingImport:      &rolelease.ImportDescriptor{ActivationID: leaseNonce, Boundary: rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 77}, LegacyBase: rolelease.LegacyBase{Revision: 12}, ScanID: leaseScan},
		SweepWatermark:     &rolelease.StreamPosition{StreamID: leaseStream, Sequence: 500},
		Projects: map[string]rolelease.ProjectState{
			recProject: {
				Handled: 510, Floor: 505, StreamID: leaseStream, ExposedThrough: 530, UncertainThrough: 520,
				Owner:     &rolelease.InputOwner{Session: recSession, ClientInstanceID: "proc-1", Pair: pair, AttemptID: "attempt-1", PublicationID: "pub-1", Role: recRole, Project: recProject, StreamID: leaseStream, Sequence: 530},
				Pending:   &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{PublicationID: "pub-0", Sequence: 505, Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: leaseStream}},
				Retention: &rolelease.RetentionDescriptor{From: 400, Through: 480, StreamID: leaseStream, RangeID: keyHash64},
			},
			"OTHER": {Handled: 3, StreamID: leaseStream, Pending: &rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{
				PublicationID: "pub-9", StreamID: leaseStream, Sequence: 4, Reason: "not for this holder", Nonce: leaseNonce, Holder: "ses-earlier", Pair: rolelease.Pair{Generation: generation - 1, Count: 40},
			}}},
		},
	}
}

func TestGenerationMoveHandlesLeaseVariants(t *testing.T) {
	const from, to = 3, 4
	abortsActive := realMove.with(func(s *moveSteps) {
		s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			plan, err := rolelease.MoveCopy(copy, movingAck, listing, at)
			var kept []rolelease.Batch
			for _, batch := range plan.Batches {
				if lease, err := rolelease.DecodeLease(batch.Ops[0].Key, batch.Ops[0].Value); err == nil && lease.Active.PendingImport != nil {
					plan.Aborted = append(plan.Aborted, batch.Ops[0].Key)
					continue
				}
				kept = append(kept, batch)
			}
			plan.Batches = kept
			return plan, err
		}
	})
	type world struct {
		b   *leasetest.Bucket
		obj *leasetest.GenerationObject
		h   *helper
	}
	setup := func(s moveSteps) (world, error) {
		b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
		putComplete(t, b, from, 2)
		putStamp(t, b, rolelease.ServingStamp(from, "11", leaseNonce))
		held := fullActive(from)
		putLease(t, b, rolelease.Lease{Generation: from, Role: recRole, Active: held})
		pending := vacantActive(from)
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
		err := h.run(context.Background(), actID(1))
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
				if !ok || copied.Active.Pair != (rolelease.Pair{Generation: to, Count: source.Active.Pair.Count}) {
					return fmt.Errorf("the move carries %s at pair %+v, want generation %d with the count %d kept", role, copied.Active.Pair, to, source.Active.Pair.Count)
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
	}
	recRunRows(t, realMove, rows, faults)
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
				value, _ := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: generation - 1})
				listing.Entries = append(listing.Entries, rolelease.Entry{Key: key, Value: value, Revision: listing.LastSequence})
			}
			return rolelease.MoveRaise(ctx, object, read, putAck, listing)
		}
	})
	copiesEarly := realMove.with(func(s *moveSteps) {
		s.copy = func(copy rolelease.GenerationCopy, _ uint64, listing rolelease.Listing, at time.Time) (rolelease.CopyPlan, error) {
			return rolelease.MoveCopy(copy, 0, listing, at)
		}
	})
	sharedNonce := realMove.with(func(s *moveSteps) {
		s.serving = func(copy rolelease.GenerationCopy, stampRevision uint64, _ string) (rolelease.Batch, rolelease.Stamp, error) {
			return rolelease.MoveServingStamp(copy, stampRevision, keyHash32)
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
			putStamp(t, b, rolelease.ServingStamp(7, "40", leaseNonce))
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
			if lease, ok := leaseAt(t, b, 8, recRole); !ok || lease.Active.Pair != (rolelease.Pair{Generation: 8, Count: 3}) {
				return fmt.Errorf("the move to 8 carries %+v", lease.Active)
			}

			b = leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 5, 4)
			putStamp(t, b, rolelease.ServingStamp(5, "40", leaseNonce))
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
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce)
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
			if err := h.copyFrom(ctx, early); err != nil {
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
		{"complete-keys-select-the-source", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, 5, 4)
			for _, role := range []string{recRole, "INFRA.author"} {
				putLease(t, b, rolelease.Lease{Generation: 5, Role: role, Active: heldActive(5, 2, 30)})
			}
			putLease(t, b, rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 2, 30)})
			putStamp(t, b, rolelease.MovingStamp(6, "41"))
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
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce)
			putStamp(t, b, serving6)
			putLease(t, b, rolelease.Lease{Generation: 6, Role: recRole, Active: heldActive(6, 1, 10)})
			obj := servingObject(t, 6, serving6, 5)
			advanced(obj, 7)
			a, late := newHelper(b, obj, s), newHelper(b, obj, s)
			if err := a.begin(ctx); err != nil {
				return err
			}
			for _, h := range []*helper{late, a} {
				if h == late {
					if err := late.begin(ctx); err != nil {
						return err
					}
				}
				for _, step := range []func(context.Context) error{h.markMoving, h.copyNow, h.complete} {
					if err := step(ctx); err != nil {
						return err
					}
				}
			}
			stampA, err := a.servingStamp(ctx, actID(10))
			if err != nil {
				return err
			}
			if err := a.serve(ctx, stampA); err != nil {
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
			if _, err := late.servingStamp(ctx, actID(11)); err != nil {
				return err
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
				return fmt.Errorf("a generation-7 write after the move to 8 began, under a late helper's stamp %s, gets %q; want the attempt ended", read.Entry.Value, right)
			}
			return nil
		}},
		{"right-to-answer", func(s moveSteps) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce)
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
			putStamp(t, b, rolelease.ServingStamp(7, "52", actID(4)))
			ack = write(12)
			read, _ = stampRead(ctx, b)
			if right := s.answer(started.Body, ack, read); right != rolelease.AnswerEndAttempt {
				return fmt.Errorf("an old attempt's write under generation 7's stamp gets %q, want the attempt ended", right)
			}
			return nil
		}},
		{"minute-read", func(s moveSteps) error {
			serving6 := rolelease.ServingStamp(6, "40", leaseNonce)
			obj := servingObject(t, 6, serving6, 5)
			started, _ := obj.Read(ctx)
			read, err := obj.Read(ctx)
			if !s.keep(started.Body, read, err) {
				return errors.New("an unchanged object ends serving")
			}
			old := rolelease.ServingStamp(6, "33", actID(5)).String()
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
			stale, _ := rolelease.MoveStampMoving(a.copy, 1)
			if _, err := b.Apply(ctx, stale); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("a stamp write at a stale revision answers %v", err)
			}
			return nil
		}},
		{"copy-carries-records", func(s moveSteps) error {
			const from, to = 7, 8
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			putComplete(t, b, from, 6)
			putStamp(t, b, rolelease.ServingStamp(from, "40", leaseNonce))
			putLease(t, b, rolelease.Lease{Generation: from, Role: recRole, Active: fullActive(from)})
			carried := map[string]string{}
			var dropped []string
			stored := map[uint64]string{}
			for i, form := range sendForms() {
				hash := fmt.Sprintf("%064x", i+1)
				record := form.record
				if form.name == "imported-read-unknown" {
					record.Copy = &rolelease.StoredCopy{StreamID: recStream, Sequence: 89, StoredAt: record.Copy.StoredAt}
				}
				key := rolelease.AdmissionKey(from, hash)
				value := encodeSend(t, key, record)
				b.Put(key, value)
				switch record.State {
				case rolelease.SendAccepting, rolelease.SendStored, rolelease.SendUncertain:
					carried[rolelease.AdmissionKey(to, hash)] = string(value)
					if record.State == rolelease.SendStored && (record.Path == rolelease.PathCanonical || record.Converted()) {
						stored[record.Copy.Sequence] = rolelease.AdmissionKey(to, hash)
					}
				default:
					dropped = append(dropped, rolelease.AdmissionKey(to, hash))
				}
				if record.State == rolelease.SendStored {
					indexKey := rolelease.IndexKey(from, record.Role, record.Project, record.Copy.Sequence)
					indexValue, err := rolelease.EncodeIndexEntry(indexKey, rolelease.IndexEntry{Admission: key})
					putValue(t, b, indexKey, indexValue, err)
				}
			}
			for i, state := range []rolelease.ControlState{rolelease.ControlStarted, rolelease.ControlDone, rolelease.ControlEffectUnknown} {
				hash := fmt.Sprintf("%064x", 100+i)
				control := controlRecord(state)
				value, err := rolelease.EncodeAdmissionRecord(rolelease.AdmissionKey(from, hash), rolelease.AdmissionRecord{Control: &control})
				putValue(t, b, rolelease.AdmissionKey(from, hash), value, err)
				carried[rolelease.AdmissionKey(to, hash)] = string(value)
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
			forwardValue, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(from), rolelease.ForwardRecord{Generation: from, Barrier: recAt(-100 * time.Hour), Evidence: "deploy-record-7", Outstanding: 9})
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
				if batch.Class != rolelease.Ordinary || !slices.Equal(batch.Kinds, []rolelease.WriteKind{rolelease.WriteGenerationCopy}) {
					return fmt.Errorf("a copy batch describes itself as %s %v", batch.Class, batch.Kinds)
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
	}
	faults := []recFault[moveSteps]{
		{"use-only-the-rolled-back-object-generation", "move-raises-above-bucket-keys", onlyObjectGeneration},
		{"choose-partial-source-keys", "complete-keys-select-the-source", partialSource},
		{"copy-too-early", "moving-stamp-precedes-copying", copiesEarly},
		{"share-a-serving-stamp", "distinct-nonces", sharedNonce},
		{"skip-post-write-stamp-validation", "right-to-answer", skipsValidation},
		{"ignore-changed-object-fields", "minute-read", ignoresFields},
	}
	recRunRows(t, realMove, rows, faults)
}

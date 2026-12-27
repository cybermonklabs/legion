package roleepoch_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/rolelease"
)

type lrAttempt struct {
	write   *rolelease.Batch
	started rolelease.GenerationBody
	gen     uint64
	ack     uint64
	held    lrHeld
}

type lrHelper struct {
	copy  rolelease.GenerationCopy
	rev   uint64
	nonce string
}

func init() {
	maps.Copy(lrSteps, map[string]lrStep{
		"startServe":      (*lrWorld).startServeStep,
		"startRaise":      (*lrWorld).startRaiseStep,
		"moveBegin":       (*lrWorld).moveBeginStep,
		"moveCopy":        (*lrWorld).moveCopyStep,
		"moveCopyPartial": (*lrWorld).moveCopyPartialStep,
		"moveResume":      (*lrWorld).moveResumeStep,
		"moveServe":       (*lrWorld).moveServeStep,
		"lateStamp":       (*lrWorld).lateStampStep,
		"rollbackObject":  (*lrWorld).rollbackObjectStep,
		"recreateBucket":  (*lrWorld).recreateBucketStep,
		"copyBucket":      (*lrWorld).copyBucketStep,
		"restoreBucket":   (*lrWorld).restoreBucketStep,
		"attemptStart":    (*lrWorld).attemptStartStep,
		"attemptWrite":    (*lrWorld).attemptWriteStep,
		"attemptAnswer":   (*lrWorld).attemptAnswerStep,
		"restorePreClaim": (*lrWorld).restorePreClaimStep,
	})
}

func (w *lrWorld) stampRead() rolelease.KeyRead { return w.keyRead(rolelease.StampKey) }

func (w *lrWorld) stampRevision() uint64 {
	entry, _ := w.leases.Peek(rolelease.StampKey)
	return entry.Revision
}

func (w *lrWorld) moving() (rolelease.GenerationCopy, error) {
	read, err := w.object.Read(w.ctx)
	if err == nil && read.Body.State != rolelease.GenerationMoving {
		err = fmt.Errorf("the object is %s at generation %d, not moving", read.Body.State, read.Body.Generation)
	}
	return read, err
}

func (w *lrWorld) startDecision() (rolelease.StartDecision, error) {
	first, err := w.object.Read(w.ctx)
	if err != nil {
		return rolelease.StartDecision{}, err
	}
	leader, err := w.leaderRead()
	if err != nil {
		return rolelease.StartDecision{}, err
	}
	stamp := w.stampRead()
	second, err := w.object.Read(w.ctx)
	if err != nil {
		return rolelease.StartDecision{}, err
	}
	return rolelease.DecideStart(rolelease.StartReads{First: &first, Leader: leader, Stamp: stamp, Second: &second}, first.Token)
}

func (w *lrWorld) leaderRead() (rolelease.LeaderRead, error) {
	absent, err := w.leases.Absent(w.ctx, rolelease.StampKey)
	return rolelease.LeaderRead{LastSequence: w.leases.LastSequence(), StampAbsent: absent}, err
}

func (w *lrWorld) startServeStep(outcome) (string, error) {
	d, err := w.startDecision()
	if err != nil || d.Answer != rolelease.StartServe {
		return string(d.Answer), err
	}
	w.started = d.Copy.Body
	return "serving", nil
}

func (w *lrWorld) highestKeyGeneration() (uint64, error) {
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return 0, err
	}
	var highest uint64
	for _, e := range listing.Entries {
		info, err := rolelease.ParseKey(e.Key)
		if err != nil || e.Deleted {
			continue
		}
		highest = max(highest, info.Generation)
		if info.Kind == rolelease.KindStamp {
			if stamp, err := rolelease.DecodeStamp(e.Key, e.Value); err == nil {
				highest = max(highest, stamp.Generation)
			}
		}
	}
	return highest, nil
}

func (w *lrWorld) advance(recoveryID string) error {
	read, err := w.object.Read(w.ctx)
	if err != nil {
		return err
	}
	highest, err := w.highestKeyGeneration()
	if err != nil {
		return err
	}
	next := read.Body
	next.Generation, next.State, next.From, next.RecoveryID = max(read.Body.Generation, highest)+1, rolelease.GenerationMoving, nil, recoveryID
	_, err = w.object.Replace(w.ctx, read, next)
	return err
}

func (w *lrWorld) startRaiseStep(outcome) (string, error) {
	d, err := w.startDecision()
	switch {
	case err != nil:
		return "", err
	case d.Answer == rolelease.StartServe:
		return "serving", nil
	case d.Answer != rolelease.StartFence:
		return string(d.Answer), nil
	}
	if err := w.apply(d.Probe); err != nil {
		return "", err
	}
	probe := w.leases.LastSequence()
	absence, err := w.leaderRead()
	if err != nil {
		return "", err
	}
	again, err := w.object.Read(w.ctx)
	if err != nil {
		return "", err
	}
	raise, err := rolelease.DecideFencedStart(rolelease.FencedReads{First: d.Copy, Probe: probe, Stamp: w.stampRead(), Absence: absence, Again: &again})
	if err != nil || raise.Answer != rolelease.StartRaise {
		return string(raise.Answer), err
	}
	return "moving", rolelease.RaiseStart(w.ctx, w.object, raise)
}

func (w *lrWorld) moveBeginStep(outcome) (string, error) {
	read, err := w.moving()
	if err != nil {
		return "", err
	}
	put, err := rolelease.MoveStampPut(read, w.stampRead())
	if err != nil {
		return "", err
	}
	if err := w.apply(&put); err != nil {
		return "", err
	}
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return "", err
	}
	copy, err := rolelease.MoveRaise(w.ctx, w.object, read, w.leases.LastSequence(), listing)
	if err != nil {
		return "", err
	}
	stamp, err := rolelease.MoveStampMoving(copy, w.stampRevision())
	if err != nil {
		return "", err
	}
	return "moving", w.apply(&stamp)
}

func (w *lrWorld) copyPlan() (rolelease.GenerationCopy, rolelease.CopyPlan, error) {
	copy, err := w.moving()
	if err != nil {
		return copy, rolelease.CopyPlan{}, err
	}
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return copy, rolelease.CopyPlan{}, err
	}
	basis, err := w.captureRecovery(copy.Body.Generation, w.lossy)
	if err != nil {
		return copy, rolelease.CopyPlan{}, err
	}
	plan, err := rolelease.MoveCopy(copy, w.stampRevision(), listing, basis)
	if err != nil || !w.lossy {
		return copy, plan, err
	}
	w.recovery = &lrRecovery{basis: basis, copy: copy}
	plan, err = rolelease.ReconcileCopy(plan, basis, w.roleCopies())
	return copy, plan, err
}

func (w *lrWorld) completeMove(copy rolelease.GenerationCopy) (string, error) {
	key, err := rolelease.CompleteKey(copy.Body.Generation)
	if err != nil {
		return "", err
	}
	complete, err := rolelease.MoveComplete(copy, w.keyRead(key))
	if err != nil {
		return "", err
	}
	if err := w.apply(complete); err != nil {
		return "", err
	}
	w.facts.carry(*copy.Body.From, copy.Body.Generation)
	w.switchTo(copy.Body.Generation)
	w.helpers = map[int64]lrHelper{}
	for h, m := range w.state().Replicas.Helpers {
		w.helpers[h] = lrHelper{copy: copy, rev: w.stampRevision(), nonce: w.fixtureNonce(m.Stamp.Nonce)}
	}
	if _, found, err := w.current(); err != nil || !found {
		return "empty", err
	}
	return "copied", nil
}

func (w *lrWorld) moveCopyStep(outcome) (string, error) {
	copy, plan, err := w.copyPlan()
	if err != nil {
		return "", err
	}
	for _, batch := range plan.Batches {
		if err := w.apply(&batch); err != nil {
			return "", err
		}
	}
	if w.recovery != nil {
		w.switchTo(copy.Body.Generation)
		if err := w.recoverToReady(); err != nil {
			return "", err
		}
		w.recovery, w.lossy = nil, false
	}
	return w.completeMove(copy)
}

func lrCreatesLease(batch rolelease.Batch) bool {
	return slices.ContainsFunc(batch.Ops, func(op rolelease.KeyOp) bool {
		info, err := rolelease.ParseKey(op.Key)
		return err == nil && info.Kind == rolelease.KindLease
	})
}

func (w *lrWorld) moveCopyPartialStep(outcome) (string, error) {
	_, plan, err := w.copyPlan()
	w.recovery = nil
	if err != nil {
		return "", err
	}
	for _, batch := range plan.Batches {
		if lrCreatesLease(batch) {
			continue
		}
		if err := w.apply(&batch); err != nil {
			return "", err
		}
	}
	return "partial", nil
}

func (w *lrWorld) moveResumeStep(outcome) (string, error) {
	copy, err := w.moving()
	if err != nil {
		return "", err
	}
	if _, err := w.completeMove(copy); errors.Is(err, rolelease.ErrNotMoving) {
		return "not moving", nil
	} else if err != nil {
		return "", err
	}
	return "resumed", nil
}

func (w *lrWorld) takeHelper(h int64) (lrHelper, error) {
	a, ok := w.helpers[h]
	if !ok {
		return lrHelper{}, fmt.Errorf("helper %d holds no copy of a move", h)
	}
	delete(w.helpers, h)
	return a, nil
}

func (w *lrWorld) servingStamp(a lrHelper) (rolelease.Stamp, bool, error) {
	batch, stamp, err := rolelease.MoveServingStamp(a.copy, a.rev, a.nonce)
	if err != nil {
		return stamp, false, err
	}
	switch err := w.apply(&batch); {
	case errors.Is(err, rolelease.ErrConditionFailed):
		return stamp, false, nil
	case err != nil:
		return stamp, false, err
	}
	return stamp, true, nil
}

func (w *lrWorld) moveServeStep(o outcome) (string, error) {
	a, err := w.takeHelper(o.Helper)
	if err != nil {
		return "", err
	}
	stamp, stamped, err := w.servingStamp(a)
	if err != nil || !stamped {
		return "refused", err
	}
	served, err := rolelease.MoveServe(w.ctx, w.object, a.copy, stamp)
	if errors.Is(err, rolelease.ErrObjectConflict) {
		return "object_conflict", nil
	} else if err != nil {
		return "", err
	}
	w.started = served.Body
	return "serving", nil
}

func (w *lrWorld) lateStampStep(o outcome) (string, error) {
	a, err := w.takeHelper(o.Helper)
	if err != nil {
		return "", err
	}
	if _, stamped, err := w.servingStamp(a); err != nil || !stamped {
		return "refused", err
	}
	return "stamped", nil
}

func (w *lrWorld) rollbackObjectStep(o outcome) (string, error) {
	body, ok := w.bodies[o.Copy]
	if !ok {
		return "", fmt.Errorf("the object never held the model's value %+v", o.Copy)
	}
	w.object.Rollback(body)
	return "rolled back", nil
}

func (w *lrWorld) recreateBucketStep(outcome) (string, error) {
	w.recreateLeases()
	w.lossy = true
	return "recreated", nil
}

func (w *lrWorld) copyBucketStep(outcome) (string, error) {
	w.snapshot, w.snapshotGen, w.snapshotted = w.leases.Cut(), w.gen, w.facts.clone()
	return "copied", nil
}

func (w *lrWorld) restoreBucketStep(outcome) (string, error) {
	w.restoreLeases()
	w.lossy = true
	return "restored", w.advance(fmt.Sprintf("restore:%d", w.k))
}

func (w *lrWorld) attemptStartStep(outcome) (string, error) {
	gen := uint64(w.state().Replicas.Attempt.Generation)
	key, err := rolelease.LeaseKey(gen, lrRole)
	if err != nil {
		return "", err
	}
	entry, ok := w.leases.Peek(key)
	if !ok || entry.Deleted {
		return "no_lease", nil
	}
	read := rolelease.LeaseRead{Key: key, Found: true, Entry: entry}
	r, err := read.Record()
	if err != nil {
		return "", err
	}
	a := &lrAttempt{started: w.started, gen: gen}
	if h := r.Lease.Active.Holder; h != nil {
		a.held = lrHeld{push: fmt.Sprintf("%064x", 0xa77e0000+w.k), at: w.now()}
		d, err := rolelease.DecideClaim(w.ctx, read, rolelease.ClaimRequest{
			Session: h.Session, ClientInstanceID: h.ClientInstanceID, Context: a.held.push,
			Projects: []string{lrProject("a"), lrProject("b")}, Mode: rolelease.ClaimHard, NativeSession: true, Coordinator: true,
		}, w.presence, rolelease.MarkEvidence{}, w.now(), false)
		if err != nil {
			return "", err
		}
		a.write = d.Write
	} else {
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteClaim}, rolelease.UpdateOp(key, entry.Value, entry.Revision))
		a.write = &batch
	}
	w.attempt = a
	return "started", nil
}

func (w *lrWorld) attemptWriteStep(outcome) (string, error) {
	a := w.attempt
	if a == nil || a.write == nil {
		return "", errors.New("no attempt holds a write")
	}
	switch err := w.apply(a.write); {
	case errors.Is(err, rolelease.ErrConditionFailed):
		return "refused", nil
	case err != nil:
		return "", err
	}
	a.ack, w.facts.held[a.gen] = w.leases.LastSequence(), a.held
	read, err := w.object.Read(w.ctx)
	if err != nil {
		return "", err
	}
	if read.Body.Generation == a.gen {
		return "current", nil
	}
	return "old", nil
}

func (w *lrWorld) attemptAnswerStep(outcome) (string, error) {
	a := w.attempt
	if a == nil {
		return "", errors.New("no attempt has written")
	}
	if rolelease.DecideRightToAnswer(a.started, a.ack, w.stampRead()) == rolelease.AnswerPermitted {
		return "answered", nil
	}
	return "retry", nil
}

func (w *lrWorld) compareGeneration() error {
	s := w.state()
	var d lrDiff
	read, err := w.object.Read(w.ctx)
	if err != nil {
		return err
	}
	b := read.Body
	var from int64
	if b.From != nil {
		from = int64(*b.From)
	}
	d.want("object generation", int64(b.Generation), s.World.Object.Generation)
	d.want("object state", string(b.State), s.World.Object.State)
	d.want("object from", from, s.World.Object.From)
	var objectStamp string
	if b.Stamp != nil {
		objectStamp = *b.Stamp
	}
	w.compareStamp(&d, "object stamp", objectStamp, s.World.Object.Stamp)
	var bucketStamp string
	if entry, ok := w.leases.Peek(rolelease.StampKey); ok && !entry.Deleted {
		stamp, err := rolelease.DecodeStamp(rolelease.StampKey, entry.Value)
		if err != nil {
			return err
		}
		bucketStamp = stamp.String()
	}
	w.compareStamp(&d, "bucket stamp", bucketStamp, s.Bucket.Stamp)
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return err
	}
	code := map[int64]generationKeys{}
	for _, e := range listing.Entries {
		info, err := rolelease.ParseKey(e.Key)
		if err != nil || e.Deleted {
			continue
		}
		keys := code[int64(info.Generation)]
		switch info.Kind {
		case rolelease.KindLease:
			keys.Lease = true
		case rolelease.KindComplete:
			keys.Complete = true
		default:
			continue
		}
		code[int64(info.Generation)] = keys
	}
	for _, g := range slices.Sorted(maps.Keys(s.Bucket.Generations)) {
		m := s.Bucket.Generations[g]
		d.want(fmt.Sprintf("generation %d's lease key", g), code[g].Lease, m.Lease)
		d.want(fmt.Sprintf("generation %d's complete key", g), code[g].Complete, m.Complete)
		delete(code, g)
	}
	for _, g := range slices.Sorted(maps.Keys(code)) {
		d.add("the code holds keys %+v of generation %d, the model none", code[g], g)
	}
	return d.err("the generation")
}

func (w *lrWorld) compareStamp(d *lrDiff, what, code string, m stamp) {
	if code == "" || m.Kind == "none" {
		if code != "" || m.Kind != "none" {
			d.add("%s %q, the model's %+v", what, code, m)
		}
		return
	}
	parsed, err := rolelease.ParseStamp(code)
	if err != nil {
		d.add("%s %q does not parse: %v", what, code, err)
		return
	}
	d.want(what+" state", string(parsed.State), m.Kind)
	d.want(what+" generation", int64(parsed.Generation), m.Gen)
	if m.Kind != "serving" {
		return
	}
	if bound, ok := w.stamps[code]; ok && bound != m {
		d.add("%s %s stands for the model's %+v, and here for %+v", what, code, bound, m)
	}
	w.stamps[code] = m
}

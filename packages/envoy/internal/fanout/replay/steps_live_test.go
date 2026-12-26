//go:build natslive

package replay_test

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// newRecord is the record a step appended to the model's stream, false where it appended none.
func newRecord(before, after modelState) (modelSrc, bool) {
	if len(after.stream) != len(before.stream)+1 {
		return modelSrc{}, false
	}
	return after.stream[len(after.stream)-1], true
}

// publish stores the environment's record: a message as the test writer, or a follow as catch-up
// commits it.
func (r *replay) publish(before, after modelState) error {
	e, ok := newRecord(before, after)
	if !ok {
		return errors.New("publish appended no record to the model's stream")
	}
	switch e.kind {
	case "msg":
		r.addRecord(r.w.publish(e.topic))
	case "follow":
		r.addRecord(r.w.headsOf(e.ctx).Follow(topicOf(e.topic)))
	default:
		return fmt.Errorf("the model publishes a record of kind %q, which the replay stores no way", e.kind)
	}
	return nil
}

// registerN commits N's registration of A and B, as catch-up commits a registration, and the
// owner confirms it (store.Owner.ConfirmRegistration) when it decides it.
func (r *replay) registerN(before, after modelState) error {
	e, ok := newRecord(before, after)
	if !ok || e.kind != "register" || e.ctx != "N" {
		return fmt.Errorf("registerN appended %+v, not N's registration", e)
	}
	r.addRecord(r.w.register("N", e.topics))
	return nil
}

// retireO commits O's retirement, as catch-up commits the library's retirement of O.
func (r *replay) retireO(before, after modelState) error {
	e, ok := newRecord(before, after)
	if !ok || e.kind != "retire" || e.ctx != "O" {
		return fmt.Errorf("retireO appended %+v, not O's retirement", e)
	}
	r.addRecord(r.w.headsOf("O").Retire())
	return nil
}

// reregister commits, as catch-up does, the registration a heartbeat or a connection makes again of
// a context whose record in force is a retirement; a heartbeat or connection that registers
// nothing changes nothing of fan-out.
func (r *replay) reregister(before, after modelState) error {
	e, ok := newRecord(before, after)
	if !ok {
		return nil
	}
	if e.kind != "register" {
		return fmt.Errorf("%s appended %+v, not a registration", after.action, e)
	}
	r.addRecord(r.w.register(e.ctx, e.topics))
	return nil
}

// inForce is the position of the record in force on context c's subject before position before,
// by the model's rule (promise's inForce): 0 for a registration at the start. An owner's retirement
// takes no effect unless it names the record just before it.
func inForce(s modelState, c string, before int) int {
	at, last := 0, 0
	for j := 1; j < before; j++ {
		e := s.stream[j-1]
		if e.ctx != c || (e.kind != "register" && e.kind != "follow" && e.kind != "retire") {
			continue
		}
		if e.kind == "retire" && e.term > 0 && e.named != last {
			last = j
			continue
		}
		at, last = j, j
	}
	return at
}

// absenceRetire has the owner of the model's term check absence, past the limit since the tick
// moved its clock: its retirement request under its copy fence stands for the model's retirement
// record, and catch-up commits the retirement while the head key still holds the revision the
// request names. A request the copy fence refuses stops the owner, as the model's process stops.
func (r *replay) absenceRetire(before, after modelState) error {
	term := before.fanout.ownerTerm
	named, err := after.pickInt("named")
	if err != nil {
		return err
	}
	last := r.w.streamLast(bus.Stream)
	if err := r.arm.checkAbsence(term); err != nil && r.arm.stopped(term) == nil {
		return err
	}
	e, ok := newRecord(before, after)
	if !ok {
		return nil
	}
	request := r.w.awaitStored("the owner's retirement request", bus.Stream, native.RetirementRequestSubject(0), last)
	r.addRecord(request.Sequence)
	if inForce(before, e.ctx, len(after.stream)) != named {
		return fmt.Errorf("the model's owner names record %d of %s, which is not the record in force; the arm's owner names only the revision of the head it applied", named, e.ctx)
	}
	if _, committed := r.w.commitRetirement(request.Sequence, e.ctx); !committed {
		return fmt.Errorf("catch-up's stand-in found %s's head key moved past the revision the owner's request names", e.ctx)
	}
	return nil
}

// takeover has model term 2's replica take the owner key, the acquisition's first step.
func (r *replay) takeover(before, after modelState) error {
	if err := r.arm.contend(2); err != nil {
		return err
	}
	r.terms[r.arm.armTerm(2)] = 2
	r.orev[2] = r.ownerRevision()
	return nil
}

// restartOwner restarts the owner's process: a restart is an activation under a new model term,
// above the owner key's and every fence's, which replaces the process it restarts (promise's
// restarted). The arm stops the owner of the term it replaces, which commits nothing more, and has
// the new term's holder acquire in every step, whose recovery starts it again from the checkpoint;
// the arm's term must rise by exactly one. The forced restart after a restore stopped the owner
// replaces the stopped process the same way (reactivate). Either activation takes the writer's
// lead over, and may repair it (addRepair). On the router arm, the restarted owner's run takes its
// first turn, at which it passes, and ends it before the arm asks the owner its position
// (firstTurn).
func (r *replay) restartOwner(before, after modelState) error {
	n := after.fanout.ownerTerm
	old := 0
	for term, p := range after.fanout.procs {
		if p.role == "retired" && before.fanout.procs[term].role != "retired" {
			old = term
		}
	}
	if old == 0 {
		return fmt.Errorf("the restart to model term %d retired no process", n)
	}
	last := r.w.streamLast(bus.Stream)
	if before.fanout.procs[old].role == "stopped" {
		if err := r.reactivate(old, n, after); err != nil {
			return err
		}
		return r.addRepair(before, after, last)
	}
	prev := r.arm.armTerm(old)
	r.arm.stop(old)
	r.retired[old] = true
	if err := r.acquire(n); err != nil {
		return err
	}
	if err := r.addRepair(before, after, last); err != nil {
		return err
	}
	if now := r.arm.armTerm(n); now != prev+1 {
		return fmt.Errorf("the restarted owner of model term %d took the arm's term %d after its term %d of model term %d, want exactly one above it", n, now, prev, old)
	}
	if ra, ok := r.arm.(*routerArm); ok {
		ra.firstTurn(n)
	}
	through, err := r.arm.resumedThrough(n)
	if err != nil {
		return err
	}
	if got, want := r.modelAt(through.identity, through.seq), after.fanout.procs[n].cur-1; got != want {
		return fmt.Errorf("the restarted owner of model term %d resumed through model source %d, want %d (arm source %s:%d)", n, got, want, through.identity, through.seq)
	}
	if ra, ok := r.arm.(*routerArm); ok {
		ra.restarted()
	}
	return nil
}

func (r *replay) installCopyFence(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	return r.arm.installCopyFence(term)
}

func (r *replay) installMailboxFence(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	return r.arm.installMailboxFence(term)
}

func (r *replay) activate(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	last := r.w.streamLast(bus.Stream)
	if err := r.activateOwner(term); err != nil {
		return err
	}
	return r.addRepair(before, after, last)
}

// addRepair records the pass an activation's takeover of the writer's lead stored past last, where
// the model's activation repaired a lead of one (promise's ledStream): ENVOY_CONTROL's newest copy,
// whose pass ENVOY_NOTIFICATIONS lacked, stored there under the new term.
func (r *replay) addRepair(before, after modelState, last uint64) error {
	e, appended := newRecord(before, after)
	if !appended {
		return nil
	}
	if e.kind != "pass" {
		return fmt.Errorf("the model's activation appended a record of kind %q, where its takeover of the lead stores only a pass", e.kind)
	}
	pass, found := r.w.passAfter(last)
	if !found {
		return errors.New("the takeover of the writer's lead stored no repair of the lead the model's activation repaired")
	}
	r.addRecord(pass.Sequence)
	return nil
}

// tick moves the model's clock: in an authority profile its freshness epoch, a wait on the wall
// clock past the freshness window since the epoch's newest record; in the absence profile the fake
// clock the owners weigh absence by, past the absence limit. In every other profile the tick moves
// only the retention clock, which the clients and expire read and fan-out does not.
func (r *replay) tick(before, after modelState) error {
	switch {
	case authorityProfile(r.profile):
		if n := len(r.records); n > 0 {
			waitPast(r.w.storedAt(r.records[n-1].seq), freshnessWindow+time.Second)
		}
		r.epoch = time.Time{}
	case r.profile == "absence":
		r.arm.tick(tickJump)
	}
	return nil
}

// expire deletes the arm's mailbox message that stands for the model's message the action expired,
// as its Nats-TTL does.
func (r *replay) expire(before, after modelState) error {
	q, err := after.pickInt("k")
	if err != nil {
		return err
	}
	if q < 1 || q > len(before.items) {
		return fmt.Errorf("expire names mailbox message %d of %d", q, len(before.items))
	}
	seq, err := r.armItemOf(before, q)
	if err != nil {
		return err
	}
	r.w.expire(seq)
	r.expired[seq] = true
	return nil
}

// armItemOf is the arm's mailbox message that stands for model mailbox message q: the same
// occurrence of its context, kind and source in its mailbox.
func (r *replay) armItemOf(s modelState, q int) (uint64, error) {
	item := s.items[q-1]
	occurrence := 0
	for _, it := range s.items[:q-1] {
		if it.ctx == item.ctx && it.kind == item.kind && it.src == item.src {
			occurrence++
		}
	}
	for _, m := range r.w.mailbox(item.ctx) {
		if r.baseline[m.seq] {
			continue
		}
		if e := r.entryOf(s, item.ctx, m); e.kind == item.kind && e.src == item.src {
			if occurrence == 0 {
				return m.seq, nil
			}
			occurrence--
		}
	}
	return 0, fmt.Errorf("the arm's mailbox of %s holds no message for model mailbox message %d (%+v)", item.ctx, q, item)
}

// restore restores ENVOY_MAILBOXES to its first k model messages under a new identity and, where
// the restore loses model records past j, ENVOY_NOTIFICATIONS to its first j, each with its
// recovery record, while the arm's storage connections are held, as a restore holds its writers.
// The live owner reads the restore after the hold and recovers in place (RecoverAfterHold), which
// stores the gap markers the model's restore stores.
func (r *replay) restore(before, after modelState) error {
	k, err := after.pickInt("k")
	if err != nil {
		return err
	}
	j, err := after.pickInt("j")
	if err != nil {
		return err
	}
	snap, kept, deletes, err := r.mailboxSnapshot(k)
	if err != nil {
		return err
	}
	later := r.auditPoints()
	logsFrom := len(r.w.logs.Records())
	maps.DeleteFunc(r.expired, func(seq uint64, _ bool) bool { return !slices.Contains(kept, seq) })
	r.arm.hold()
	link := r.w.restoreMailboxes(snap, deletes, "restore-mailboxes")
	if j < len(before.stream) {
		notifications, err := r.notificationSnapshot(j)
		if err != nil {
			return err
		}
		r.links = append(r.links, r.w.restore(bus.Stream, notifications, "restore-notifications"))
	}
	r.arm.heal()
	met, err := r.endPassMet(before)
	if err != nil {
		return err
	}
	if err := r.recover(before.fanout.ownerTerm, after, met); err != nil {
		return err
	}
	wantNoAdded := k == 1 && j == len(before.stream) && before.fanout.ownerTerm == 1
	return r.assertInitializationRecovery(after, logsFrom, link.RestoredThrough, later, wantNoAdded)
}

// notificationSnapshot is the snapshot of ENVOY_NOTIFICATIONS at the model's first j records: the
// one taken after a restart, where there is one, which holds the restart's copy fence.
func (r *replay) notificationSnapshot(j int) (testnats.StreamSnapshot, error) {
	if snap, ok := r.restartedNotificationSnaps[j]; ok {
		return snap, nil
	}
	if snap, ok := r.notificationSnaps[j]; ok {
		return snap, nil
	}
	return testnats.StreamSnapshot{}, fmt.Errorf("the replay took no snapshot of ENVOY_NOTIFICATIONS at the model's %d records", j)
}

// restoreNotifications restores ENVOY_NOTIFICATIONS alone to its first s model records under a new
// identity, with its recovery record, while the arm's storage connections are held, as restore
// does; ENVOY_MAILBOXES keeps its identity. The restore retires the bucket's source it replaces
// first, and before any owner reads after the hold attaches the next epoch's, as a restore of
// either stream does: that source alone lands again each context record the snapshot lost, the
// records the model lands again. With the model's replace, the library registers N again before
// the source lands N's lost record, so the next epoch's source starts after the bucket's last
// revision and lands N's replacing registration alone. The live owner then reads the restore and
// recovers in place (recover).
func (r *replay) restoreNotifications(before, after modelState) error {
	j, err := after.pickInt("s")
	if err != nil {
		return err
	}
	notifications, err := r.notificationSnapshot(j)
	if err != nil {
		return err
	}
	landed := after.stream[len(before.stream):]
	var replacing *modelSrc
	if n := len(landed); n > 0 && landed[n-1].kind == "register" && landed[n-1].rev == len(after.stream) {
		replacing, landed = &landed[n-1], landed[:n-1]
	}
	if replacing != nil && len(landed) > 0 {
		return fmt.Errorf("the model lands %d context records again besides %s's replacing registration, which the replay's source lands only from the bucket's last revision", len(landed), replacing.ctx)
	}
	contexts := map[string]bool{}
	for _, e := range landed {
		if contexts[e.ctx] {
			return fmt.Errorf("the model lands two records of %s again, where the bucket keeps the newest value of its head alone", e.ctx)
		}
		contexts[e.ctx] = true
	}
	r.arm.hold()
	r.w.heads.DetachEpoch()
	r.links = append(r.links, r.w.restore(bus.Stream, notifications, "restore-notifications"))
	r.arm.heal()
	met, err := r.endPassMet(before)
	if err != nil {
		return err
	}
	if replacing != nil {
		r.w.heads.AttachNextEpochAfterBucket()
		r.addRecord(r.w.register(replacing.ctx, replacing.topics))
	} else {
		r.w.heads.AttachNextEpoch()
		for _, e := range landed {
			r.addRecord(r.w.headsOf(e.ctx).Landed())
		}
	}
	return r.recover(before.fanout.ownerTerm, after, met)
}

// restoreFanout restores envoy_fanout's stream to the snapshot taken at the model's checkpoint s,
// while the arm's storage connections are held; the live owner reads the restore after the hold
// and recovers in place.
func (r *replay) restoreFanout(before, after modelState) error {
	s, err := after.pickInt("s")
	if err != nil {
		return err
	}
	snap, ok := r.stateSnaps[s]
	if !ok {
		return fmt.Errorf("the replay took no snapshot of envoy_fanout at the model's checkpoint %d", s)
	}
	r.arm.hold()
	r.w.restore(stateStream, snap, "restore-fanout")
	r.arm.heal()
	return r.recover(before.fanout.ownerTerm, after, false)
}

// endPassMet ends the pass in flight of the owner a restore met, whose held write the restore's
// hold cut, and reports whether there was one: the arm ends it as it ends a write the hold left
// unanswered, before the owner reads the restore, since one goroutine runs the owner's pass and its
// recovery. The model's restore stops that owner.
func (r *replay) endPassMet(before modelState) (bool, error) {
	term := before.fanout.ownerTerm
	if term == 0 || before.fanout.passing != term {
		return false, nil
	}
	if err := r.arm.landPass(term); err != nil && r.arm.stopped(term) == nil {
		return true, err
	}
	return true, nil
}

// recover has the live owner of term read the restore after the hold. The scan arm's owner
// begins the rebuild, whose steps the model's rebuild steps take; the router arm's owner runs it
// whole within its own run's next turn, which a move of its clock past its retry interval starts,
// and the comparison waits for the model's rebuild to end. Where the restore put back an older
// fence, or none, or took the owner key back, the model's process stops with no write, and so
// does the arm's owner (store.ErrRestored), until the model's forced restartOwner; where the
// restore met the owner's pass in flight (met), both stop at that pass's write, which the hold
// left unanswered (store.ErrUnanswered).
func (r *replay) recover(term int, after modelState, met bool) error {
	stopped := after.fanout.procs[term].role == "stopped"
	if ra, ok := r.arm.(*routerArm); ok {
		r.absorbed = !stopped
		if r.w.retained != nil {
			r.w.retained.capture(r, "before_native_recovery")
		}
		err := ra.awaitRecovery(term, r.rebuildCompletes(after), stopped)
		if r.w.retained != nil {
			r.w.retained.capture(r, "after_native_recovery")
		}
		return err
	}
	began, err := r.arm.(*scanArm).recoverAfterHold(term)
	if err != nil {
		if stopped && (errors.Is(err, store.ErrRestored) || met && errors.Is(err, store.ErrUnanswered)) {
			return nil
		}
		return err
	}
	if !began {
		return errors.New("the live owner read no restore after the hold")
	}
	r.rebuilding[term] = true
	return nil
}

// reactivate replaces old's process, which a restore stopped, with a new model term n's: the arm
// stops old's owner, and n's holder acquires, its arm term exactly one above old's. Its activation
// recovers from the restore, storing the gap markers: the scan arm's owner starts at once, as an
// activation starts its owner before it finishes the rebuild (scan.Acquisition's activate), and
// its rebuild's steps are the model's rebuild steps; the router arm's owner rebuilds whole and
// starts at once, and the comparison waits for the model's rebuild to end.
func (r *replay) reactivate(old, n int, after modelState) error {
	prev := r.arm.armTerm(old)
	r.arm.stop(old)
	r.retired[old] = true
	if err := r.arm.contend(n); err != nil {
		return err
	}
	now := r.arm.armTerm(n)
	if now != prev+1 {
		return fmt.Errorf("model term %d, which replaced model term %d after the restore stopped it, took the arm's term %d after its term %d, want exactly one above it", n, old, now, prev)
	}
	r.terms[now] = n
	for _, step := range []func(int) error{r.arm.installCopyFence, r.arm.installMailboxFence, r.arm.activate} {
		if err := step(n); err != nil {
			return err
		}
	}
	r.orev[n] = r.ownerRevision()
	if _, ok := r.arm.(*routerArm); ok {
		r.absorbed = after.fanout.rebuildTo > 0
		if r.w.retained != nil {
			r.w.retained.capture(r, "before_native_activation_rebuild")
		}
		for {
			done, err := r.arm.rebuildStep(n)
			if err != nil {
				return err
			}
			if done {
				break
			}
		}
		if r.w.retained != nil {
			r.w.retained.capture(r, "after_native_activation_end_markers")
		}
		if err := r.arm.start(n); err != nil {
			return err
		}
		r.orev[n] = r.ownerRevision()
		if r.w.retained != nil {
			r.w.retained.capture(r, "after_native_activation_start")
		}
		return nil
	}
	if err := r.arm.start(n); err != nil {
		return err
	}
	r.orev[n] = r.ownerRevision()
	r.rebuilding[n] = true
	return nil
}

// rebuildCompletes are the contexts whose mailbox the model's rebuild ends with a rebuild_complete
// marker in, read from the trace's state where the rebuild that after began has ended.
func (r *replay) rebuildCompletes(after modelState) []string {
	for _, s := range r.trace[after.index:] {
		if s.fanout.rebuildTo == 0 {
			var out []string
			for i := len(after.items); i < len(s.items); i++ {
				if s.items[i].kind == "rebuild_complete" && !slices.Contains(out, s.items[i].ctx) {
					out = append(out, s.items[i].ctx)
				}
			}
			return out
		}
	}
	return nil
}

// rebuildStep takes the live owner's rebuild through the model's rebuild step: each arm record
// through the arm's record of the model's record at rebuildAt, or, once rebuildAt reaches the
// restore boundary, every arm record left and the rebuild_complete markers, and then the commit
// through the rebuild's end that ends an owner's rebuild (scan.Partition.FinishRebuild). A record a
// restore lost is no source of the arm's rebuild. Where the arm's rebuild has ended before the
// model's, the step takes nothing, and the comparison reports it. The router arm's owner ran its
// rebuild whole within its run.
func (r *replay) rebuildStep(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	if r.absorbed {
		if after.fanout.rebuildTo == 0 {
			r.absorbed = false
		}
		return nil
	}
	if !r.rebuilding[term] {
		return nil
	}
	through := uint64(math.MaxUint64)
	if at := before.fanout.rebuildAt; at < before.fanout.rebuildTo {
		p := live(before, at)
		if p == 0 {
			return nil
		}
		seq, ok := r.seqIn(p, r.identity())
		if !ok {
			return fmt.Errorf("the model's record %d has no record in ENVOY_NOTIFICATIONS now", p)
		}
		through = seq
	}
	done, err := r.arm.(*scanArm).rebuildThrough(term, through)
	if err != nil {
		if r.arm.stopped(term) != nil {
			return nil
		}
		return err
	}
	if done {
		delete(r.rebuilding, term)
		if err := r.arm.commit(term); err != nil && r.arm.stopped(term) == nil {
			return err
		}
	}
	return nil
}

// rebuildCommit takes term's commit during its rebuild, which the scan arm's owner makes as it
// makes each commit while its rebuild runs (scan.Partition.CommitStep): the rebuild's progress
// with the rebuild's decision, under the source a live owner had reached where it recovers in
// place. The router arm's owner commits within its own run, which runs the rebuild whole.
func (r *replay) rebuildCommit(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	if !r.rebuilding[term] {
		return nil
	}
	if err := r.arm.commit(term); err != nil && r.arm.stopped(term) == nil {
		return err
	}
	return nil
}

// copyStep has term's owner decide the model's record its process handles, after every arm record
// before it; a record a restore lost is no source of the arm's. A write the mailbox fence refuses
// stops the owner, as the model's process stops. On the router arm, a repository source the model's
// step decides is settled within the step (routerArm.settleThrough).
func (r *replay) copyStep(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	cur := before.fanout.procs[term].cur
	if cur < 1 || cur > len(before.stream) {
		return fmt.Errorf("term %d's process handles record %d of %d", term, cur, len(before.stream))
	}
	if before.stream[cur-1].lost {
		return nil
	}
	seq, ok := r.seqIn(cur, r.identity())
	if !ok {
		return fmt.Errorf("the model's record %d has no record in ENVOY_NOTIFICATIONS now", cur)
	}
	if err := r.arm.copyThrough(term, seq); err != nil && r.arm.stopped(term) == nil {
		return err
	}
	if ra, ok := r.arm.(*routerArm); ok && before.stream[cur-1].topic == "G" && after.fanout.procs[term].role == "active" {
		return ra.settleThrough(term, seq)
	}
	return nil
}

// commitStep takes term's commit step; a state batch the owner key's revision refuses stops the
// owner, as the model's process stops.
func (r *replay) commitStep(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	if err := r.arm.commit(term); err != nil && r.arm.stopped(term) == nil {
		return err
	}
	return nil
}

// writerCopy begins term's authority pass with Cipher answering the model's ok, P read or P
// failed: the writer stores the pass's copy in ENVOY_CONTROL, which stands for the model's copy,
// and holds its pass record in flight until writerPass. A copy the control fence refuses stops the
// owner, as the model's process stops.
func (r *replay) writerCopy(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	ok, err := after.pickBool("ok")
	if err != nil {
		return err
	}
	r.w.cipher.answer(ok)
	seq, err := r.arm.startPass(term)
	if err != nil && r.arm.stopped(term) == nil {
		return err
	}
	if len(after.fanout.control) == len(before.fanout.control) {
		return nil
	}
	if seq == 0 {
		return errors.New("the writer stored no copy in ENVOY_CONTROL")
	}
	r.copies = append(r.copies, seq)
	return nil
}

// writerPass lets term's pass in flight go on: its pass record stands for the model's. A pass
// record the copy fence refuses stops the owner, as the model's process stops.
func (r *replay) writerPass(before, after modelState) error {
	term, err := after.pickInt("t")
	if err != nil {
		return err
	}
	last := r.w.streamLast(bus.Stream)
	if err := r.arm.landPass(term); err != nil && r.arm.stopped(term) == nil {
		return err
	}
	if _, appended := newRecord(before, after); !appended {
		return nil
	}
	pass, found := r.w.passAfter(last)
	if !found {
		return errors.New("the writer stored no pass record")
	}
	r.addRecord(pass.Sequence)
	return nil
}

// recoveryTurns bounds the turns of its run that awaitRecovery gives a recovering owner, so a wait
// for a marker the owner never stores fails by name rather than at the test binary's deadline. The
// moves of the owner's clock, 1 s and then a retry interval per turn, add up to 6 s, short of
// passEvery, the shortest interval the model's steps move, so none of them fires a pass the model
// does not take.
const recoveryTurns = 50

// awaitRecovery moves term's owner's clock past its retry interval, so its run's next turn reads
// the restore and runs its rebuild, and then one retry interval at each poll, a turn of its run
// each, as production's run takes its next turn a retry interval later on the wall clock, until
// each of contexts' mailboxes holds a rebuild_complete marker past those it held, or the owner
// stops; with wantStopped, until the owner stops. It fails once recoveryTurns turns have passed.
func (a *routerArm) awaitRecovery(term int, contexts []string, wantStopped bool) error {
	o, err := a.owner(term)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, c := range contexts {
		counts[c] = a.completes(c)
	}
	recovered := func() bool {
		if o.Err() != nil {
			return true
		}
		if wantStopped {
			return false
		}
		for _, c := range contexts {
			if a.completes(c) <= counts[c] {
				return false
			}
		}
		return true
	}
	a.advance(term, time.Second)
	for range recoveryTurns {
		if recovered() {
			return nil
		}
		a.advance(term, retryEvery)
	}
	if recovered() {
		return nil
	}
	if wantStopped {
		return fmt.Errorf("term %d's owner did not stop within %d turns of its run after the restore", term, recoveryTurns)
	}
	held := map[string][]string{}
	for _, c := range contexts {
		for _, m := range a.w.mailbox(c) {
			held[c] = append(held[c], m.kind)
		}
	}
	return fmt.Errorf("term %d's owner did not store a rebuild_complete marker in each of %v past those it held (%v) within %d turns of its run after the restore; the mailboxes hold %v",
		term, contexts, counts, recoveryTurns, held)
}

// completes is how many rebuild_complete markers context c's mailbox holds.
func (a *routerArm) completes(c string) int {
	n := 0
	for _, m := range a.w.mailbox(c) {
		if m.kind == "rebuild_complete" {
			n++
		}
	}
	return n
}

// mailboxSnapshot is the snapshot of ENVOY_MAILBOXES taken at the fewest model messages at or
// above k, the arm messages that stand for the model's first k, and the arm messages a restore to
// k deletes from the snapshot: those past the model's k-th, since one step can store several model
// messages and the replay snapshots between steps, and each of the first k that expire deleted
// after the snapshot, since promise's restore keeps an expired copy expired. At exactly k it is
// the snapshot taken after a restart, where there is one, which holds the restart's fence.
func (r *replay) mailboxSnapshot(k int) (testnats.StreamSnapshot, []uint64, []uint64, error) {
	n := k
	m, ok := r.restartedMailboxSnaps[k]
	if !ok {
		n = -1
		for c := range r.mailboxSnaps {
			if c >= k && (n < 0 || c < n) {
				n = c
			}
		}
		if n < 0 {
			return testnats.StreamSnapshot{}, nil, nil, fmt.Errorf("the replay took no snapshot of ENVOY_MAILBOXES at or past the model's %d messages", k)
		}
		m = r.mailboxSnaps[n]
	}
	if len(m.seqs) < n {
		return testnats.StreamSnapshot{}, nil, nil, fmt.Errorf("the snapshot at the model's %d messages holds %d of the arm's", n, len(m.seqs))
	}
	var deletes []uint64
	for i, seq := range m.seqs[:n] {
		if !m.expired[seq] && (i >= k || r.expired[seq]) {
			deletes = append(deletes, seq)
		}
	}
	return m.snap, m.seqs[:k], deletes, nil
}

// restoreMailboxes restores ENVOY_MAILBOXES from snap with deletes deleted before any writer
// resumes, so the restored stream holds the model's first messages alone, those expired aside, and
// writes its recovery record.
func (w *world) restoreMailboxes(snap testnats.StreamSnapshot, deletes []uint64, recoveryID string) listenerwire.RecoveryLink {
	w.t.Helper()
	return w.restoreWith(native.MailboxStream, snap, recoveryID, func() {
		s, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(w.t), native.MailboxStream)
		if err != nil {
			w.t.Fatalf("read the restored %s: %v", native.MailboxStream, err)
		}
		for _, seq := range deletes {
			if err := s.DeleteMsg(testnats.Context(w.t), seq); err != nil {
				w.t.Fatalf("delete the restored %s's message at %d, which the model's restore does not keep unexpired: %v", native.MailboxStream, seq, err)
			}
		}
	})
}

// storedAfter is the first message stream holds on subject past after, false with none.
func (w *world) storedAfter(stream, subject string, after uint64) (bus.SubjectMessage, bool) {
	for _, msg := range w.messagesOn(stream, subject) {
		if msg.Sequence > after {
			return msg, true
		}
	}
	return bus.SubjectMessage{}, false
}

// pickBool is the boolean the state's action picked for name.
func (s modelState) pickBool(name string) (bool, error) {
	v, err := s.pick(name)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("the action %s picked %v for %s, not a boolean", s.action, v, name)
	}
	return b, nil
}

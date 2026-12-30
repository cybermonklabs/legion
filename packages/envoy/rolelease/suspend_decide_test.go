package rolelease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	suspendAuthor = "INFRA.author"
	suspendOther  = "ses_03other"
)

type suspendImpl struct {
	step func(*suspendWorld, rolelease.SuspendInput) (rolelease.SuspendStep, error)
}

// suspendWorld is one session with its leases in generation 3, its suspend record and its mark.
type suspendWorld struct {
	impl               suspendImpl
	leases, succession *leasetest.Bucket
	mark               rolelease.SessionMark
	presence           rolelease.HolderState
	presenceAt         time.Time
	servingSince       time.Time
	object             rolelease.GenerationCopy
	projectsRead       bool
	now                time.Time
}

func newSuspendWorld(impl suspendImpl) *suspendWorld {
	return &suspendWorld{
		impl: impl, leases: leasetest.NewBucket(rolelease.LeaseBucket, nil), succession: leasetest.NewBucket(rolelease.SuccessionBucket, nil),
		mark: standingMark(5), presence: rolelease.HolderLive, presenceAt: recNow, servingSince: recAt(-time.Hour), projectsRead: true, now: recNow,
		object: rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: 3, State: rolelease.GenerationServing}},
	}
}

func standingMark(n uint64) rolelease.SessionMark {
	return rolelease.SessionMark{Session: recSession, Record: &native.MarkRecord{
		Owner: "legion", BindingGeneration: 2, N: n, MarkedAt: recAt(-time.Minute), StoredVisibility: &native.Visibility{Known: true, Projects: []string{recProject}},
	}}
}

func endedMark(binding, n uint64) rolelease.SessionMark {
	mark := standingMark(n)
	mark.Record.BindingGeneration, mark.Record.Ended = binding, &native.MarkEnded{Case: native.MarkEndCaseA, N: n, At: recNow}
	return mark
}

func suspendLease(role, session string, count uint64) rolelease.Lease {
	lease := rolelease.Lease{Generation: 3, Role: role, Active: &rolelease.Active{Pair: leasetest.Pair(3, count), Side: rolelease.SideRoleService, Projects: map[string]rolelease.ProjectState{}}}
	if session != "" {
		r := suspendedRole(session, role, count)
		lease.Active.Holder = &rolelease.Holder{Session: session, ClientInstanceID: r.ClientInstanceID, LivePushContext: r.LivePushContext, Context: r.Context, ClaimedAt: rolelease.RecordTime(r.ClaimedAt)}
	}
	return lease
}

func (w *suspendWorld) put(lease rolelease.Lease) uint64 {
	key, keyErr := lease.Key()
	value, err := rolelease.EncodeLease(lease)
	if err := errors.Join(keyErr, err); err != nil {
		panic(err)
	}
	return w.leases.Put(key, value)
}

func (w *suspendWorld) record(state rolelease.SuspendState, form rolelease.SuspendForm, last *rolelease.SuspendForm) uint64 {
	return w.store(suspendRecord(state, form, last))
}

func (w *suspendWorld) store(record rolelease.SuspendRecord) uint64 {
	value, err := rolelease.EncodeSuspendRecord(suspendKey, record)
	if err != nil {
		panic(err)
	}
	return w.succession.Put(suspendKey, value)
}

func (w *suspendWorld) stored() *rolelease.SuspendRecord {
	entry, ok := w.succession.Peek(suspendKey)
	if !ok || entry.Deleted {
		return nil
	}
	record, err := rolelease.DecodeSuspendRecord(suspendKey, entry.Value)
	if err != nil {
		panic(err)
	}
	return &record
}

func (w *suspendWorld) sessionLeases(change func(*rolelease.Listing)) (rolelease.SessionLeases, error) {
	listing, err := w.leases.List(context.Background(), rolelease.SessionLeaseFilter(3))
	if err != nil {
		return rolelease.SessionLeases{}, err
	}
	if change != nil {
		change(&listing)
	}
	return rolelease.ReadSessionLeases(3, listing)
}

func (w *suspendWorld) look() (rolelease.SuspendStep, error) {
	leases, err := w.sessionLeases(nil)
	if err != nil {
		return rolelease.SuspendStep{}, err
	}
	return w.impl.step(w, w.input(leases))
}

func (w *suspendWorld) input(leases rolelease.SessionLeases) rolelease.SuspendInput {
	return rolelease.SuspendInput{
		Mark: w.mark, Leases: leases, Suspended: readSuspended(w.succession, recSession), Object: w.object,
		Presence: w.presence, PresenceAt: w.presenceAt, ServingSince: w.servingSince, ProjectsRead: w.projectsRead, Now: w.now,
	}
}

func (w *suspendWorld) land(writes []rolelease.Batch) error {
	for _, batch := range writes {
		bucket := w.leases
		if batch.Bucket == rolelease.SuccessionBucket {
			bucket = w.succession
		}
		if _, err := bucket.Apply(context.Background(), batch); err != nil {
			return err
		}
	}
	return nil
}

func (w *suspendWorld) pass() (rolelease.SuspendStep, error) {
	step, err := w.look()
	if err != nil {
		return step, err
	}
	return step, w.land(step.Writes)
}

// settle passes until nothing is left to write.
func (w *suspendWorld) settle() (rolelease.SuspendStep, error) {
	for range 5 {
		step, err := w.pass()
		if err != nil || len(step.Writes) == 0 {
			return step, err
		}
	}
	return rolelease.SuspendStep{}, errors.New("five passes leave a write to do")
}

func rolesOf(form *rolelease.SuspendForm) string {
	if form == nil {
		return "none"
	}
	text := fmt.Sprintf("N%d", form.N)
	for _, role := range form.Roles {
		text += fmt.Sprintf(" %s@%d", role.Role, role.Pair.Count-leasetest.Count(role.Pair.Generation, 0))
		if role.Leaving {
			text += "!"
		}
	}
	return text
}

func wantRecord(what string, got *rolelease.SuspendRecord, state rolelease.SuspendState, form, last string) error {
	if got == nil {
		return fmt.Errorf("%s leaves no record, want a %s one of %s", what, state, form)
	}
	return s3Expect(got.State == state && rolesOf(&got.Form) == form && rolesOf(got.Last) == last, "%s leaves the record %s of %q with the last complete form %q; want %s of %q with %q",
		what, got.State, rolesOf(&got.Form), rolesOf(got.Last), state, form, last)
}

func wantIdle(what string, step rolelease.SuspendStep, err error, stands bool) error {
	return errors.Join(err, s3Expect(len(step.Writes) == 0 && step.Stands == stands, "%s writes %+v and lets none-waits be answered: %t; want no write and %t", what, step.Writes, step.Stands, stands))
}

func suspendThreeSteps(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.put(suspendLease(recRole, recSession, 4))
	w.put(suspendLease(suspendAuthor, recSession, 2))
	w.put(suspendLease("INFRA.other", suspendOther, 9))
	w.put(suspendLease("INFRA.vacant", "", 9))
	before := w.leases.LastSequence()
	first, err := w.pass()
	if err != nil {
		return err
	}
	if err := wantRecord("the first step", w.stored(), rolelease.SuspendIncomplete, "N5 INFRA.author@2 INFRA.reviewer@4", "none"); err != nil {
		return err
	}
	if made := w.stored(); first.Stands || !made.MadeAt.Equal(recNow) || w.leases.LastSequence() != before || !reflect.DeepEqual(made.Form.Roles[1], suspendedRole(recSession, recRole, 4)) || made.Form.Owner != "legion" || made.Form.BindingGeneration != 2 {
		return fmt.Errorf("the first step lets none-waits be answered: %t, writes leases up to %d after %d, and records %+v", first.Stands, w.leases.LastSequence(), before, made)
	}
	at, _ := w.succession.Peek(suspendKey)
	second, err := w.look()
	if err != nil {
		return err
	}
	if len(second.Writes) != 2 || second.Stands || second.Writes[0].Bucket != rolelease.LeaseBucket || len(second.Writes[0].Ops) != 2 || second.Writes[1].Ops[0].Revision != at.Revision {
		return fmt.Errorf("the second step writes %+v and lets none-waits be answered: %t; want both leases, then the record at revision %d", second.Writes, second.Stands, at.Revision)
	}
	for _, op := range second.Writes[0].Ops {
		if entry, _ := w.leases.Peek(op.Key); op.Op != rolelease.OpUpdate || op.Revision != entry.Revision || !bytes.Equal(op.Value, entry.Value) {
			return fmt.Errorf("the second step writes %s as %s at revision %d, want it unchanged at %d", op.Key, op.Value, op.Revision, entry.Revision)
		}
	}
	if err := w.land(second.Writes); err != nil {
		return err
	}
	if err := wantRecord("the last step", w.stored(), rolelease.SuspendComplete, "N5 INFRA.author@2 INFRA.reviewer@4", "none"); err != nil {
		return err
	}
	last, err := w.pass()
	return wantIdle("a pass over the complete record", last, err, true)
}

func suspendClaimUnderWay(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.put(suspendLease(recRole, recSession, 4))
	if _, err := w.pass(); err != nil {
		return err
	}
	step, err := w.look()
	if err != nil {
		return err
	}
	w.put(suspendLease(recRole, suspendOther, 5))
	if err := w.land(step.Writes); !errors.Is(err, rolelease.ErrConditionFailed) {
		return fmt.Errorf("the lease written again after another session's claim answers %v, want the condition to fail", err)
	}
	if err := wantRecord("the refused step", w.stored(), rolelease.SuspendIncomplete, "N5 INFRA.reviewer@4", "none"); err != nil {
		return err
	}
	settled, err := w.settle()
	return errors.Join(wantIdle("the settled pass", settled, err, true), wantRecord("the next making", w.stored(), rolelease.SuspendComplete, "N5", "none"))
}

func suspendTakeUnderWay(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.put(suspendLease(recRole, recSession, 4))
	w.presence = rolelease.HolderGone
	marked := suspendForm(5, suspendedRole(recSession, recRole, 4))
	marked.Roles[0].Leaving = true
	w.record(rolelease.SuspendComplete, marked, nil)
	stopped, err := w.look()
	if err != nil || stopped.Stands || stopped.Wake != nil {
		return fmt.Errorf("a pass over a take that stopped lets none-waits be answered: %t, and wakes with %+v, %v", stopped.Stands, stopped.Wake, err)
	}
	if err := w.land(stopped.Writes); err != nil {
		return err
	}
	if err := wantRecord("the pass after a take that stopped", w.stored(), rolelease.SuspendIncomplete, "N5 INFRA.reviewer@4", "N5 INFRA.reviewer@4!"); err != nil {
		return err
	}
	between, err := w.look()
	if err != nil || between.Wake != nil {
		return fmt.Errorf("a pass between two steps wakes with %+v, %v", between.Wake, err)
	}
	settled, err := w.settle()
	return errors.Join(wantIdle("the settled pass", settled, err, true), wantRecord("the record made again", w.stored(), rolelease.SuspendComplete, "N5 INFRA.reviewer@4", "none"))
}

func suspendLaterMark(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.record(rolelease.SuspendComplete, suspendForm(5, suspendedRole(recSession, recRole, 4)), nil)
	w.put(suspendLease(recRole, recSession, 6))
	w.mark = standingMark(6)
	if _, err := w.pass(); err != nil {
		return err
	}
	if err := wantRecord("the first step for a later mark", w.stored(), rolelease.SuspendIncomplete, "N6 INFRA.reviewer@6", "N5 INFRA.reviewer@4"); err != nil {
		return err
	}
	settled, err := w.settle()
	return errors.Join(wantIdle("the settled pass", settled, err, true), wantRecord("the later mark", w.stored(), rolelease.SuspendComplete, "N6 INFRA.reviewer@6", "none"))
}

func suspendRolesLeave(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.presence = rolelease.HolderGone
	gone := suspendedRole(recSession, "INFRA.gone", 3)
	gone.Leaving = true
	w.record(rolelease.SuspendComplete, suspendForm(5, suspendedRole(recSession, suspendAuthor, 2), gone, suspendedRole(recSession, recRole, 4), suspendedRole(recSession, "INFRA.vacant", 1)), nil)
	w.put(suspendLease(suspendAuthor, recSession, 2))
	w.put(suspendLease(recRole, suspendOther, 5))
	w.put(suspendLease("INFRA.vacant", "", 2))
	settled, err := w.settle()
	return errors.Join(wantIdle("a pass over a role whose lease is missing", settled, err, false),
		wantRecord("the pass", w.stored(), rolelease.SuspendIncomplete, "N5 INFRA.author@2 INFRA.gone@3!", "N5 INFRA.author@2 INFRA.gone@3! INFRA.reviewer@4 INFRA.vacant@1"))
}

func suspendFirstNeedsPresence(impl suspendImpl) error {
	var errs []error
	for _, presence := range []rolelease.HolderState{"", rolelease.HolderUnresponsive, rolelease.HolderGone, rolelease.HolderStopped} {
		w := newSuspendWorld(impl)
		w.presence = presence
		w.put(suspendLease(recRole, recSession, 4))
		step, err := w.pass()
		errs = append(errs, wantIdle(fmt.Sprintf("a first record while the session reads %q", presence), step, err, false))

		w.mark = standingMark(6)
		w.record(rolelease.SuspendComplete, suspendForm(5, suspendedRole(recSession, recRole, 4)), nil)
		step, err = w.pass()
		errs = append(errs, wantIdle(fmt.Sprintf("a record for a later mark while the session reads %q", presence), step, err, false))

		w.mark = standingMark(5)
		w.record(rolelease.SuspendIncomplete, suspendForm(5, suspendedRole(recSession, recRole, 3)), nil)
		step, err = w.settle()
		errs = append(errs, wantIdle(fmt.Sprintf("a record that never was complete while the session reads %q", presence), step, err, false),
			wantRecord("its correction", w.stored(), rolelease.SuspendIncomplete, "N5 INFRA.reviewer@4", "none"))
	}
	return errors.Join(errs...)
}

func suspendFirstNeedsANewPresence(impl suspendImpl) error {
	served := recAt(-time.Minute)
	var errs []error
	for name, at := range map[string]struct{ presence, serving time.Time }{
		"from before the generation served": {served.Add(-time.Second), served}, "of the moment when it began to": {served, served},
		"of no known time": {time.Time{}, served}, "under a generation of no known start": {recNow, time.Time{}},
	} {
		w := newSuspendWorld(impl)
		w.presenceAt, w.servingSince = at.presence, at.serving
		w.put(suspendLease(recRole, recSession, 4))
		step, err := w.pass()
		errs = append(errs, wantIdle("a first record on a live presence "+name, step, err, false))
		w.presence = rolelease.HolderGone
		step, err = w.look()
		errs = append(errs, err, s3Expect(step.Wake != nil, "a session with no record and a last presence %s gets no wake", name))
		w.presence, w.presenceAt, w.servingSince = rolelease.HolderLive, served.Add(time.Second), served
		step, err = w.settle()
		errs = append(errs, wantIdle("a first record after the next presence", step, err, true))
	}
	return errors.Join(errs...)
}

func suspendMoreRolesThanOneRecordNames(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	for n := range rolelease.MaxSuspendedRoles {
		w.put(suspendLease(fmt.Sprintf("INFRA.r%03d", n), recSession, 1))
	}
	settled, err := w.settle()
	if err := wantIdle("256 roles", settled, err, true); err != nil {
		return err
	}
	w.put(suspendLease("INFRA.s", recSession, 1))
	settled, err = w.settle()
	return errors.Join(wantIdle("257 roles", settled, err, false), s3Expect(len(w.stored().Form.Roles) == rolelease.MaxSuspendedRoles, "257 roles leave a record of %d", len(w.stored().Form.Roles)))
}

func suspendGenerationLeft(impl suspendImpl) error {
	var errs []error
	for name, body := range map[string]rolelease.GenerationBody{
		"a later generation": {Generation: 4, State: rolelease.GenerationServing}, "a move": {Generation: 3, State: rolelease.GenerationMoving}, "nothing": {},
	} {
		w := newSuspendWorld(impl)
		w.object.Body = body
		w.put(suspendLease(recRole, recSession, 4))
		step, err := w.pass()
		errs = append(errs, wantIdle("a first record under an object that names "+name, step, err, false))
		w.record(rolelease.SuspendComplete, suspendForm(5, suspendedRole(recSession, recRole, 4)), nil)
		step, err = w.pass()
		errs = append(errs, wantIdle("a complete record under an object that names "+name, step, err, false))
		w.mark = endedMark(2, 5)
		step, err = w.pass()
		errs = append(errs, wantIdle("an ended mark under an object that names "+name, step, err, false))
	}
	return errors.Join(errs...)
}

// newLostWorld is the live session of a record that a recovery set to lost, since it vacated INFRA.reviewer.
func newLostWorld(impl suspendImpl) *suspendWorld {
	leaving := suspendedRole(recSession, recRole, 4)
	leaving.Leaving = true
	w := newSuspendWorld(impl)
	w.put(suspendLease(recRole, "", 5))
	w.record(rolelease.SuspendLost, suspendForm(5, leaving), nil)
	return w
}

func (w *suspendWorld) staysLost(what string) error {
	step, err := w.pass()
	return errors.Join(wantIdle(what, step, err, false), wantRecord(what, w.stored(), rolelease.SuspendLost, "N5 INFRA.reviewer@4!", "none"))
}

func suspendLostStaysLost(impl suspendImpl) error {
	var errs []error
	for _, presence := range []rolelease.HolderState{"", rolelease.HolderUnresponsive, rolelease.HolderGone, rolelease.HolderStopped} {
		w := newLostWorld(impl)
		w.presence = presence
		w.put(suspendLease(recRole, recSession, 6))
		errs = append(errs, w.staysLost(fmt.Sprintf("a pass over the role held again while the session reads %q", presence)))
	}
	return errors.Join(errs...)
}

func suspendLostWhileItsAgentStopped(impl suspendImpl) error {
	var errs []error
	for name, servingSince := range map[string]time.Time{"before": recAt(-time.Minute), "after": recAt(-5 * time.Minute)} {
		w := newLostWorld(impl)
		w.presenceAt, w.servingSince = recAt(-3*time.Minute), servingSince
		errs = append(errs, w.staysLost("a pass 3 minutes after the last presence, which is from "+name+" the loss,"))
		w.presence = rolelease.HolderGone
		for _, after := range []time.Duration{0, time.Minute} {
			w.now = w.presenceAt.Add(rolelease.PresenceExpiry + after)
			step, err := w.look()
			errs = append(errs, wantIdle("a pass once that presence expired", step, err, false),
				s3Expect(reflect.DeepEqual(step.Wake, wakeAt(5, recAt(-time.Minute))), "with a last presence from %s the loss the wake is %+v once it expired", name, step.Wake))
		}
	}
	return errors.Join(errs...)
}

func suspendLostUntilEachRoleIsHeld(impl suspendImpl) error {
	w := newLostWorld(impl)
	record := *w.stored()
	record.Vacated = []string{suspendAuthor, recRole}
	w.store(record)
	w.put(suspendLease(recRole, recSession, 6))
	if err := w.staysLost("a pass with one role claimed again and no lease of the other"); err != nil {
		return err
	}
	w.put(suspendLease(suspendAuthor, "", 2))
	if err := w.staysLost("a pass with one role claimed again and the other vacant"); err != nil {
		return err
	}
	w.put(suspendLease(suspendAuthor, suspendOther, 3))
	if _, err := w.pass(); err != nil {
		return err
	}
	if err := wantRecord("the pass with a holder of each role", w.stored(), rolelease.SuspendIncomplete, "N5 INFRA.reviewer@6", "N5 INFRA.reviewer@4!"); err != nil {
		return err
	}
	settled, err := w.settle()
	return errors.Join(wantIdle("the settled pass", settled, err, true), wantRecord("the settled pass", w.stored(), rolelease.SuspendComplete, "N5 INFRA.reviewer@6", "none"))
}

func suspendLostAtALaterMark(impl suspendImpl) error {
	w := newLostWorld(impl)
	w.mark = standingMark(6)
	if err := w.staysLost("a pass of the live session at a later mark"); err != nil {
		return err
	}
	w.mark.Record.PriorEnds = []native.MarkPriorEnd{{Owner: "legion", BindingGeneration: 2, N: 5}}
	w.presence = rolelease.HolderUnresponsive
	if err := w.staysLost("a pass at a later mark that keeps the end of the record's N"); err != nil {
		return err
	}
	w.presence = rolelease.HolderGone
	step, err := w.look()
	if err := errors.Join(wantIdle("a pass once the presence expired", step, err, false), s3Expect(reflect.DeepEqual(step.Wake, wakeAt(6, recAt(-time.Minute))), "the wake at the later mark is %+v", step.Wake)); err != nil {
		return err
	}
	w.presence = rolelease.HolderLive
	w.put(suspendLease(recRole, recSession, 6))
	settled, err := w.settle()
	return errors.Join(wantIdle("the settled pass", settled, err, true), wantRecord("the settled pass", w.stored(), rolelease.SuspendComplete, "N6 INFRA.reviewer@6", "none"))
}

func suspendLostWithAFullList(impl suspendImpl) error {
	w := newLostWorld(impl)
	record := *w.stored()
	record.Vacated = fullList()
	for _, role := range record.Vacated {
		w.put(suspendLease(role, suspendOther, 1))
	}
	w.store(record)
	return w.staysLost("a pass over a full list of roles that are all held again")
}

func suspendRefusedReads(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.put(suspendLease(recRole, recSession, 4))
	w.succession.Unreadable(suspendKey, true)
	if step, err := w.look(); err == nil || len(step.Writes) != 0 {
		return fmt.Errorf("a pass over an unread record writes %+v, %v; want an error", step.Writes, err)
	}
	return nil
}

func suspendRefusedLeases(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.put(suspendLease(recRole, recSession, 4))
	for name, change := range map[string]func(*rolelease.Listing){
		"a listing from before the tail": func(l *rolelease.Listing) { l.Tail++ },
		"a listing of one role":          func(l *rolelease.Listing) { l.Filters = []string{"lease.3." + recRole} },
		"a lease that does not decode":   func(l *rolelease.Listing) { l.Entries[0].Value = []byte(`{}`) },
	} {
		if _, err := w.sessionLeases(change); err == nil {
			return fmt.Errorf("%s reads as the leases of the generation", name)
		}
	}
	_, err := w.impl.step(w, w.input(rolelease.SessionLeases{}))
	return s3Expect(errors.Is(err, rolelease.ErrIncompleteEvidence), "a pass over leases that were never read answers %v", err)
}

func suspendReal() suspendImpl {
	return suspendImpl{step: func(_ *suspendWorld, in rolelease.SuspendInput) (rolelease.SuspendStep, error) {
		return rolelease.DecideSuspendStep(in)
	}}
}

func suspendReading(change func(*suspendWorld, *rolelease.SuspendInput)) suspendImpl {
	return suspendImpl{step: func(w *suspendWorld, in rolelease.SuspendInput) (rolelease.SuspendStep, error) {
		change(w, &in)
		return rolelease.DecideSuspendStep(in)
	}}
}

func suspendDeciding(change func(rolelease.SuspendInput, *rolelease.SuspendStep)) suspendImpl {
	return suspendImpl{step: func(_ *suspendWorld, in rolelease.SuspendInput) (rolelease.SuspendStep, error) {
		step, err := rolelease.DecideSuspendStep(in)
		change(in, &step)
		return step, err
	}}
}

func lostAsComplete(r *rolelease.SuspendRecord) {
	if r.State == rolelease.SuspendLost {
		r.State, r.Last, r.Vacated = rolelease.SuspendComplete, nil, nil
	}
}

// TestASuspendRecordIsMadeInThreeSteps makes the record of a session that is being suspended, and makes it
// again where the session's leases differ from it.
func TestASuspendRecordIsMadeInThreeSteps(t *testing.T) {
	live := suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) { in.Presence = rolelease.HolderLive })
	lostCounts := func(when func(rolelease.SuspendInput) bool) suspendImpl {
		return suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			if when(*in) {
				in.Suspended = reRecorded(in.Suspended, lostAsComplete)
			}
		})
	}
	recRunRows(t, suspendReal(), []recRow[suspendImpl]{
		{"three-steps", suspendThreeSteps},
		{"claim-under-way", suspendClaimUnderWay},
		{"take-that-stopped", suspendTakeUnderWay},
		{"later-mark", suspendLaterMark},
		{"roles-leave", suspendRolesLeave},
		{"first-needs-presence", suspendFirstNeedsPresence},
		{"first-needs-a-new-presence", suspendFirstNeedsANewPresence},
		{"more-than-256-roles", suspendMoreRolesThanOneRecordNames},
		{"generation-left", suspendGenerationLeft},
		{"lost", suspendLostStaysLost},
		{"lost-and-stopped", suspendLostWhileItsAgentStopped},
		{"lost-and-claimed-again", suspendLostUntilEachRoleIsHeld},
		{"lost-at-a-later-mark", suspendLostAtALaterMark},
		{"lost-with-a-full-list", suspendLostWithAFullList},
		{"unread-record", suspendRefusedReads},
		{"unread-leases", suspendRefusedLeases},
	}, []recFault[suspendImpl]{
		{"record-complete-without-lease-rewrite", "three-steps", suspendDeciding(func(_ rolelease.SuspendInput, step *rolelease.SuspendStep) {
			step.Writes = slices.DeleteFunc(step.Writes, func(b rolelease.Batch) bool { return b.Bucket == rolelease.LeaseBucket })
		})},
		{"none-waits-from-first-record", "three-steps", suspendDeciding(func(in rolelease.SuspendInput, step *rolelease.SuspendStep) { step.Stands = in.Suspended.Record.Found })},
		{"complete-before-the-leases-are-written-again", "claim-under-way", suspendDeciding(func(_ rolelease.SuspendInput, step *rolelease.SuspendStep) { slices.Reverse(step.Writes) })},
		{"write-the-leases-again-at-any-revision", "claim-under-way", suspendDeciding(func(_ rolelease.SuspendInput, step *rolelease.SuspendStep) {
			for _, batch := range step.Writes {
				for n, op := range batch.Ops {
					if batch.Bucket == rolelease.LeaseBucket {
						batch.Ops[n] = rolelease.PutOp(op.Key, op.Value)
					}
				}
			}
		})},
		{"remade-record-read-as-none", "take-that-stopped", suspendDeciding(func(in rolelease.SuspendInput, step *rolelease.SuspendStep) {
			for n := range step.Writes {
				step.Writes[n] = *reBatchedRecord(step.Writes[n], func(r *rolelease.SuspendRecord) { r.Last = nil })
			}
		})},
		{"keep-the-mark-of-a-take-that-stopped", "take-that-stopped", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, func(r *rolelease.SuspendRecord) {
				for n := range r.Form.Roles {
					r.Form.Roles[n].Leaving = false
				}
			})
		})},
		{"drop-the-last-complete-form-at-a-later-mark", "later-mark", suspendDeciding(func(_ rolelease.SuspendInput, step *rolelease.SuspendStep) {
			for n := range step.Writes {
				step.Writes[n] = *reBatchedRecord(step.Writes[n], func(r *rolelease.SuspendRecord) { r.Last = nil })
			}
		})},
		{"missing-lease-empties-record", "roles-leave", suspendReading(func(w *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, func(r *rolelease.SuspendRecord) {
				r.Form.Roles = slices.DeleteFunc(r.Form.Roles, func(role rolelease.SuspendedRole) bool {
					_, held := w.leases.Peek("lease.3." + role.Role)
					return !held
				})
			})
		})},
		{"first-record-without-presence", "first-needs-presence", live},
		{"first-record-without-presence", "first-needs-a-new-presence", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.PresenceAt, in.ServingSince = in.Now, in.Now.Add(-time.Second)
		})},
		{"cut-the-roles-at-the-bound", "more-than-256-roles", suspendReading(func(w *suspendWorld, in *rolelease.SuspendInput) {
			in.Leases, _ = w.sessionLeases(func(l *rolelease.Listing) { l.Entries = l.Entries[:min(len(l.Entries), rolelease.MaxSuspendedRoles)] })
		})},
		{"write-under-a-generation-that-was-left", "generation-left", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Object.Body = rolelease.GenerationBody{Generation: 3, State: rolelease.GenerationServing}
		})},
		{"lost-record-completed-before-wake", "lost", live},
		{"lost-record-completed-before-wake", "lost-and-stopped", lostCounts(func(in rolelease.SuspendInput) bool { return in.Presence == rolelease.HolderLive })},
		{"make-it-again-on-a-presence-newer-than-the-loss", "lost-and-stopped", lostCounts(func(in rolelease.SuspendInput) bool {
			return in.Presence == rolelease.HolderLive && in.PresenceAt.After(in.ServingSince)
		})},
		{"ask-for-one-vacated-role-alone", "lost-and-claimed-again", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, func(r *rolelease.SuspendRecord) {
				if r.State == rolelease.SuspendLost {
					r.Vacated = r.Vacated[1:]
				}
			})
		})},
		{"take-a-vacant-lease-for-a-held-one", "lost-and-claimed-again", suspendReading(func(w *suspendWorld, in *rolelease.SuspendInput) {
			in.Leases, _ = w.sessionLeases(func(l *rolelease.Listing) {
				for n, e := range l.Entries {
					if lease, err := rolelease.DecodeLease(e.Key, e.Value); err == nil && lease.Active.Holder == nil {
						l.Entries[n].Value, _ = rolelease.EncodeLease(suspendLease(lease.Role, suspendOther, 3))
					}
				}
			})
		})},
		{"wait-until-the-session-holds-each-role", "lost-and-claimed-again", suspendReading(func(w *suspendWorld, in *rolelease.SuspendInput) {
			in.Leases, _ = w.sessionLeases(func(l *rolelease.Listing) {
				l.Entries = slices.DeleteFunc(l.Entries, func(e rolelease.Entry) bool {
					lease, err := rolelease.DecodeLease(e.Key, e.Value)
					return err == nil && lease.Active.Holder != nil && lease.Active.Holder.Session != recSession
				})
			})
		})},
		{"replace-a-lost-record-for-a-later-n", "lost-at-a-later-mark", lostCounts(func(in rolelease.SuspendInput) bool { return in.Mark.Record.N > 5 })},
		{"delete-a-lost-record-under-a-later-mark", "lost-at-a-later-mark", suspendDeciding(func(in rolelease.SuspendInput, step *rolelease.SuspendStep) {
			if in.Presence == rolelease.HolderUnresponsive {
				step.Writes = []rolelease.Batch{rolelease.NewBatch(rolelease.SuccessionBucket, []rolelease.WriteKind{rolelease.WriteSuspendDelete}, rolelease.DeleteOp(suspendKey, in.Suspended.Record.Entry.Revision))}
			}
		})},
		{"take-a-full-list-for-a-whole-one", "lost-with-a-full-list", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, func(r *rolelease.SuspendRecord) { r.Vacated = r.Vacated[1:] })
		})},
		{"unread-record-as-absent", "unread-record", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended.Record = rolelease.LeaseRead{Key: suspendKey, Absent: true}
		})},
		{"unread-leases-as-none", "unread-leases", suspendReading(func(w *suspendWorld, in *rolelease.SuspendInput) {
			in.Leases, _ = rolelease.ReadSessionLeases(3, rolelease.Listing{Filters: []string{rolelease.SessionLeaseFilter(3)}})
		})},
	})
}

func reBatchedRecord(batch rolelease.Batch, change func(*rolelease.SuspendRecord)) *rolelease.Batch {
	if batch.Bucket != rolelease.SuccessionBucket || batch.Ops[0].Op == rolelease.OpDelete {
		return &batch
	}
	return reBatched(&batch, change)
}

type wakeCase struct {
	name   string
	set    func(*suspendWorld)
	stands bool
	wake   *rolelease.UnmatchedWake
}

func wakeAt(n uint64, at time.Time) *rolelease.UnmatchedWake {
	return &rolelease.UnmatchedWake{Session: recSession, Lane: native.OwnerWakePrefix + "legion", N: n, At: at}
}

// suspendWakes reads each case with a session whose presence has expired, that holds one role, and whose
// record for N 5 stands complete, except as the case sets it.
func suspendWakes(cases ...wakeCase) func(suspendImpl) error {
	return func(impl suspendImpl) error {
		var errs []error
		for _, c := range cases {
			w := newSuspendWorld(impl)
			w.presence = rolelease.HolderGone
			w.put(suspendLease(recRole, recSession, 4))
			w.record(rolelease.SuspendComplete, suspendForm(5, suspendedRole(recSession, recRole, 4)), nil)
			c.set(w)
			step, err := w.look()
			if err != nil || step.Stands != c.stands || !reflect.DeepEqual(step.Wake, c.wake) {
				errs = append(errs, fmt.Errorf("%s: none-waits can be answered: %t, and the wake is %+v, %v; want %t and %+v", c.name, step.Stands, step.Wake, err, c.stands, c.wake))
			}
		}
		return errors.Join(errs...)
	}
}

// TestASuspendedSessionWithNoMatchingRecordIsWoken reads the marks and records of a suspended session.
func TestASuspendedSessionWithNoMatchingRecordIsWoken(t *testing.T) {
	role := suspendedRole(recSession, recRole, 4)
	marked, made := recAt(-time.Minute), recNow
	state := func(state rolelease.SuspendState, form rolelease.SuspendForm, last *rolelease.SuspendForm) func(*suspendWorld) {
		return func(w *suspendWorld) { w.record(state, form, last) }
	}
	four, five, six := suspendForm(4, role), suspendForm(5, role), suspendForm(6, role)
	otherOwner, otherBinding := suspendForm(5, role), suspendForm(5, role)
	otherOwner.Owner, otherBinding.BindingGeneration = "other", 3
	absent := func(next func(*suspendWorld)) func(*suspendWorld) {
		return func(w *suspendWorld) {
			next(w)
			w.mark = rolelease.SessionMark{Session: recSession, Absent: true}
		}
	}
	none := func(*suspendWorld) {}
	presence := func(state rolelease.HolderState) func(*suspendWorld) {
		return func(w *suspendWorld) {
			w.succession.Recreate()
			w.presence = state
		}
	}
	recRunRows(t, suspendReal(), []recRow[suspendImpl]{
		{"matched", suspendWakes(wakeCase{"the complete record of the mark", none, true, nil})},
		{"unmatched", suspendWakes(
			wakeCase{"no record", func(w *suspendWorld) { w.succession.Recreate() }, false, wakeAt(5, marked)},
			wakeCase{"a record of an earlier N", state(rolelease.SuspendComplete, four, nil), false, wakeAt(5, marked)},
			wakeCase{"a record of a later N", state(rolelease.SuspendComplete, six, nil), false, wakeAt(5, marked)},
			wakeCase{"a record of another owner", state(rolelease.SuspendComplete, otherOwner, nil), false, wakeAt(5, marked)},
			wakeCase{"a record of another binding", state(rolelease.SuspendComplete, otherBinding, nil), false, wakeAt(5, marked)},
			wakeCase{"a record that never was complete", state(rolelease.SuspendIncomplete, five, nil), false, wakeAt(5, marked)},
			wakeCase{"a record made for this N, complete for an earlier one", state(rolelease.SuspendIncomplete, five, &four), false, wakeAt(5, marked)},
			wakeCase{"a record made for a later N, complete for this one", state(rolelease.SuspendIncomplete, six, &five), false, wakeAt(5, marked)},
		)},
		{"lost", suspendWakes(
			wakeCase{"a lost record", state(rolelease.SuspendLost, five, nil), false, wakeAt(5, marked)},
			wakeCase{"a record lost while it was made again", state(rolelease.SuspendLost, five, &five), false, wakeAt(5, marked)},
		)},
		{"made-again", suspendWakes(wakeCase{"a record made again for the same N", state(rolelease.SuspendIncomplete, five, &five), false, nil})},
		{"unknown-visibility", suspendWakes(
			wakeCase{"a mark of unknown visibility", func(w *suspendWorld) { w.mark.Record.StoredVisibility = &native.Visibility{} }, false, wakeAt(5, marked)},
			wakeCase{"a mark that holds no visibility", func(w *suspendWorld) { w.mark.Record.StoredVisibility = nil }, false, wakeAt(5, marked)},
		)},
		{"lease-with-no-scope", suspendWakes(wakeCase{"a lease that records no scope", func(w *suspendWorld) {
			lease := suspendLease(recRole, recSession, 4)
			lease.Active.Holder.LivePushContext, lease.Active.Holder.Context = rolelease.UnknownContext, nil
			w.put(lease)
			unknown := role
			unknown.LivePushContext, unknown.Context = rolelease.UnknownContext, nil
			w.record(rolelease.SuspendComplete, suspendForm(5, unknown), nil)
		}, false, wakeAt(5, marked)})},
		{"projects-unread", suspendWakes(wakeCase{"a pass that no answer on public projects reached", func(w *suspendWorld) { w.projectsRead = false }, false, wakeAt(5, marked)})},
		{"presence", suspendWakes(
			wakeCase{"a live session", presence(rolelease.HolderLive), false, nil},
			wakeCase{"an unresponsive session", presence(rolelease.HolderUnresponsive), false, nil},
			wakeCase{"a session of unread presence", presence(""), false, nil},
			wakeCase{"a stopped session", presence(rolelease.HolderStopped), false, wakeAt(5, marked)},
		)},
		{"unknown-mark", suspendWakes(
			wakeCase{"an unread mark beside a complete record", func(w *suspendWorld) { w.mark = rolelease.SessionMark{Session: recSession} }, false, nil},
			wakeCase{"an unread mark with no record", func(w *suspendWorld) {
				w.succession.Recreate()
				w.mark = rolelease.SessionMark{Session: recSession}
			}, false, nil},
		)},
		{"absent-mark", suspendWakes(
			wakeCase{"a complete record", absent(none), false, wakeAt(5, made)},
			wakeCase{"a lost record", absent(state(rolelease.SuspendLost, five, nil)), false, wakeAt(5, made)},
			wakeCase{"a record made again for the same N", absent(state(rolelease.SuspendIncomplete, five, &five)), false, wakeAt(5, made)},
			wakeCase{"a record that never was complete", absent(state(rolelease.SuspendIncomplete, five, nil)), false, nil},
			wakeCase{"no record", absent(func(w *suspendWorld) { w.succession.Recreate() }), false, nil},
			wakeCase{"a mark that ended before the record's N", func(w *suspendWorld) { w.mark = endedMark(2, 4) }, false, wakeAt(5, made)},
		)},
		{"ended-mark", suspendWakes(wakeCase{"the end of the record's N", func(w *suspendWorld) { w.mark = endedMark(2, 5) }, false, nil})},
	}, []recFault[suspendImpl]{
		{"wake-every-suspended-session", "matched", suspendDeciding(func(in rolelease.SuspendInput, step *rolelease.SuspendStep) {
			step.Wake = wakeAt(5, in.Mark.Record.MarkedAt)
		})},
		{"match-any-record", "unmatched", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, func(r *rolelease.SuspendRecord) {
				r.Form.Owner, r.Form.BindingGeneration, r.Form.N = in.Mark.Record.Owner, in.Mark.Record.BindingGeneration, in.Mark.Record.N
			})
		})},
		{"count-the-form-under-way", "unmatched", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, func(r *rolelease.SuspendRecord) { r.State, r.Last = rolelease.SuspendComplete, nil })
		})},
		{"match-a-lost-record", "lost", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, lostAsComplete)
		})},
		{"remade-record-read-as-none", "made-again", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Suspended = reRecorded(in.Suspended, func(r *rolelease.SuspendRecord) { r.Last = nil })
		})},
		{"unknown-mark-matches-record", "unknown-visibility", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			mark := *in.Mark.Record
			mark.StoredVisibility = &native.Visibility{Known: true}
			in.Mark.Record = &mark
		})},
		{"match-a-lease-with-no-scope", "lease-with-no-scope", suspendReading(func(w *suspendWorld, in *rolelease.SuspendInput) {
			in.Leases, _ = w.sessionLeases(func(l *rolelease.Listing) {
				l.Entries[0].Value, _ = rolelease.EncodeLease(suspendLease(recRole, recSession, 4))
			})
		})},
		{"match-with-the-projects-unread", "projects-unread", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) { in.ProjectsRead = true })},
		{"wake-before-the-presence-expired", "presence", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) { in.Presence = rolelease.HolderGone })},
		{"unread-mark-as-absent", "unknown-mark", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) { in.Mark.Absent = true })},
		{"tell-nobody-of-an-absent-mark", "absent-mark", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) { in.Mark.Absent = false })},
		{"wake-after-the-end", "ended-mark", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			in.Mark = rolelease.SessionMark{Session: recSession, Absent: true}
		})},
	})
}

func (w *suspendWorld) completeFor(n uint64) uint64 {
	w.presence = rolelease.HolderGone
	w.put(suspendLease(recRole, recSession, 4))
	return w.record(rolelease.SuspendComplete, suspendForm(n, suspendedRole(recSession, recRole, 4)), nil)
}

func suspendEndDeletes(impl suspendImpl) error {
	prior := standingMark(7)
	prior.Record.PriorEnds = []native.MarkPriorEnd{{Owner: "legion", BindingGeneration: 2, N: 3}, {Owner: "legion", BindingGeneration: 2, N: 5}}
	var errs []error
	for name, mark := range map[string]rolelease.SessionMark{
		"the record's N": endedMark(2, 5), "a later N": endedMark(2, 6), "a later binding": endedMark(3, 1), "the record's N, before a later mark": prior,
	} {
		w := newSuspendWorld(impl)
		revision := w.completeFor(5)
		w.mark = mark
		step, err := w.look()
		if err != nil || len(step.Writes) != 1 || !slices.Equal(step.Writes[0].Kinds, []rolelease.WriteKind{rolelease.WriteSuspendDelete}) || !reflect.DeepEqual(step.Writes[0].Ops, []rolelease.KeyOp{rolelease.DeleteOp(suspendKey, revision)}) {
			errs = append(errs, fmt.Errorf("an end of %s writes %+v, %v; want the delete at revision %d", name, step.Writes, err, revision))
		}
	}
	return errors.Join(errs...)
}

func suspendEarlierEndKeeps(impl suspendImpl) error {
	other := endedMark(2, 9)
	other.Record.Owner = "other"
	var errs []error
	for name, mark := range map[string]rolelease.SessionMark{"an earlier N": endedMark(2, 4), "an earlier binding": endedMark(1, 9), "another owner's mark": other} {
		w := newSuspendWorld(impl)
		w.completeFor(5)
		w.mark = mark
		if _, err := w.pass(); err != nil {
			return err
		}
		errs = append(errs, wantRecord("an end of "+name, w.stored(), rolelease.SuspendComplete, "N5 INFRA.reviewer@4", "none"))
	}
	return errors.Join(errs...)
}

func (w *suspendWorld) passAt(after time.Duration) (rolelease.SuspendStep, error) {
	w.now = recAt(after)
	return w.pass()
}

func suspendAbsentEndsByTime(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.completeFor(5)
	w.mark = rolelease.SessionMark{Session: recSession, Absent: true}
	if _, err := w.passAt(0); err != nil {
		return err
	}
	if record := w.stored(); record == nil || !record.AbsentSince.Equal(recNow) || record.State != rolelease.SuspendComplete || !record.MadeAt.Equal(recNow) {
		return fmt.Errorf("the first absent read leaves %+v, want the complete record with the note of %s", record, recNow)
	}
	for _, after := range []time.Duration{time.Minute, rolelease.SuspendRecordRetention - time.Second} {
		step, err := w.passAt(after)
		if err := errors.Join(wantIdle(fmt.Sprintf("a pass %s after the note", after), step, err, false), s3Expect(step.Wake != nil, "no wake %s after the note", after)); err != nil {
			return err
		}
	}
	revision, _ := w.succession.Peek(suspendKey)
	step, err := w.passAt(rolelease.SuspendRecordRetention)
	if err != nil || w.stored() != nil || step.Wake != nil || step.Writes[0].Ops[0].Revision != revision.Revision {
		return fmt.Errorf("72 hours after the note the record is %+v and the wake %+v, %v; want neither", w.stored(), step.Wake, err)
	}
	return nil
}

func suspendMarkReadAgain(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.completeFor(5)
	absent := rolelease.SessionMark{Session: recSession, Absent: true}
	w.mark = absent
	if _, err := w.passAt(0); err != nil {
		return err
	}
	w.mark = standingMark(5)
	if _, err := w.passAt(48 * time.Hour); err != nil {
		return err
	}
	if record := w.stored(); record == nil || !record.AbsentSince.IsZero() || record.State != rolelease.SuspendComplete {
		return fmt.Errorf("the mark read again leaves %+v, want the complete record with no note", record)
	}
	step, err := w.passAt(49 * time.Hour)
	if err := wantIdle("a pass after the note went", step, err, true); err != nil {
		return err
	}
	w.mark = absent
	if _, err := w.passAt(73 * time.Hour); err != nil {
		return err
	}
	return s3Expect(w.stored() != nil && w.stored().AbsentSince.Equal(recAt(73*time.Hour)), "the next absent read leaves %+v, want a note of its own", w.stored())
}

func suspendUnreadMarkEndsNothing(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.completeFor(5)
	noted := *w.stored()
	noted.AbsentSince = recNow
	w.store(noted)
	w.mark = rolelease.SessionMark{Session: recSession}
	step, err := w.passAt(100 * time.Hour)
	return wantIdle("a pass 100 hours after the note that reads no mark", step, err, false)
}

func suspendLostIsNoted(impl suspendImpl) error {
	w := newSuspendWorld(impl)
	w.completeFor(5)
	w.record(rolelease.SuspendLost, suspendForm(5, suspendedRole(recSession, recRole, 3)), nil)
	w.mark = rolelease.SessionMark{Session: recSession, Absent: true}
	if _, err := w.passAt(0); err != nil {
		return err
	}
	if err := wantRecord("the note", w.stored(), rolelease.SuspendLost, "N5 INFRA.reviewer@3", "none"); err != nil {
		return err
	}
	if _, err := w.passAt(rolelease.SuspendRecordRetention); err != nil {
		return err
	}
	return s3Expect(w.stored() == nil, "72 hours after the note the lost record is %+v", w.stored())
}

// TestASuspendRecordEndsWithItsMark reads the end of a mark, and its absence with no end.
func TestASuspendRecordEndsWithItsMark(t *testing.T) {
	keep := suspendDeciding(func(_ rolelease.SuspendInput, step *rolelease.SuspendStep) {
		step.Writes = slices.DeleteFunc(step.Writes, func(b rolelease.Batch) bool { return b.Ops[0].Op == rolelease.OpDelete })
	})
	recRunRows(t, suspendReal(), []recRow[suspendImpl]{
		{"end", suspendEndDeletes},
		{"earlier-end", suspendEarlierEndKeeps},
		{"absent", suspendAbsentEndsByTime},
		{"read-again", suspendMarkReadAgain},
		{"unread", suspendUnreadMarkEndsNothing},
		{"lost", suspendLostIsNoted},
	}, []recFault[suspendImpl]{
		{"keep-the-record-of-an-ended-mark", "end", keep},
		{"compare-n-alone", "end", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) {
			if in.Mark.Record != nil && in.Mark.Record.BindingGeneration == 3 {
				mark := *in.Mark.Record
				mark.BindingGeneration = 2
				in.Mark.Record = &mark
			}
		})},
		{"end-with-any-mark", "earlier-end", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) { in.Mark = endedMark(2, 5) })},
		{"absent-mark-record-never-ends", "absent", keep},
		{"absent-mark-record-deleted-at-once", "absent", suspendDeciding(func(in rolelease.SuspendInput, step *rolelease.SuspendStep) {
			step.Writes = []rolelease.Batch{rolelease.NewBatch(rolelease.SuccessionBucket, []rolelease.WriteKind{rolelease.WriteSuspendDelete}, rolelease.DeleteOp(suspendKey, in.Suspended.Record.Entry.Revision))}
		})},
		{"keep-the-note", "read-again", suspendDeciding(func(in rolelease.SuspendInput, step *rolelease.SuspendStep) {
			if in.Mark.Record != nil {
				step.Writes = nil
			}
		})},
		{"unread-mark-as-absent", "unread", suspendReading(func(_ *suspendWorld, in *rolelease.SuspendInput) { in.Mark.Absent = true })},
		{"leave-a-lost-record-for-good", "lost", suspendDeciding(func(in rolelease.SuspendInput, step *rolelease.SuspendStep) { step.Writes = nil })},
	})
}

type lossCase struct {
	restored *rolelease.Active
	records  []rolelease.SuspendRecord
}

type lossImpl struct {
	decide func(lossCase) (rolelease.HolderAfterLoss, error)
	write  func(lossCase, rolelease.HolderAfterLoss, rolelease.Pair) ([]rolelease.Batch, error)
}

func lossRecords(records []rolelease.SuspendRecord) (rolelease.SuspendRecords, *leasetest.Bucket, error) {
	b := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
	for _, record := range records {
		value, err := rolelease.EncodeSuspendRecord("suspended."+record.Session, record)
		if err != nil {
			return rolelease.SuspendRecords{}, nil, err
		}
		b.Put("suspended."+record.Session, value)
	}
	listing, err := b.List(context.Background(), rolelease.SuspendRecordFilter)
	if err != nil {
		return rolelease.SuspendRecords{}, nil, err
	}
	read, err := rolelease.ReadSuspendRecords(listing)
	return read, b, err
}

func lossReal() lossImpl {
	return lossImpl{
		decide: func(c lossCase) (rolelease.HolderAfterLoss, error) {
			records, _, err := lossRecords(c.records)
			if err != nil {
				return rolelease.HolderAfterLoss{}, err
			}
			return rolelease.DecideHolderAfterLoss(rolelease.HolderAfterLossInput{Role: recRole, Restored: c.restored, Records: records})
		},
		write: func(c lossCase, after rolelease.HolderAfterLoss, given rolelease.Pair) ([]rolelease.Batch, error) {
			records, _, err := lossRecords(c.records)
			if err != nil {
				return nil, err
			}
			return rolelease.DecideSuspendAfterLoss(records, recRole, after, given)
		},
	}
}

func restoredLease(session string, count uint64) *rolelease.Active {
	a := suspendLease(recRole, session, count).Active
	if a.Holder != nil {
		a.Holder.ClientInstanceID = "proc-lease"
	}
	return a
}

func recordOf(session string, state rolelease.SuspendState, form rolelease.SuspendForm, last *rolelease.SuspendForm) rolelease.SuspendRecord {
	record := suspendRecord(state, form, last)
	record.Session = session
	return record
}

func keptAt(session string, count uint64) rolelease.SuspendForm {
	return suspendForm(5, suspendedRole(session, "INFRA.kept", 1), suspendedRole(session, recRole, count))
}

func leavingAt(session string, count uint64) rolelease.SuspendForm {
	form := keptAt(session, count)
	form.Roles[1].Leaving = true
	return form
}

type lossWant struct {
	name    string
	c       lossCase
	proved  bool
	session string
	process string
	count   uint64
	lost    []string
}

func lossRows(wants ...lossWant) func(lossImpl) error {
	return func(impl lossImpl) error {
		var errs []error
		for _, want := range wants {
			got, err := impl.decide(want.c)
			if err != nil {
				return fmt.Errorf("%s: %w", want.name, err)
			}
			var session, process string
			if got.Holder != nil {
				session, process = got.Holder.Session, got.Holder.ClientInstanceID
			}
			pair := rolelease.Pair{}
			if want.count > 0 {
				pair = leasetest.Pair(3, want.count)
			}
			if got.Proved != want.proved || session != want.session || process != want.process || got.Pair != pair || !slices.Equal(got.Lost, want.lost) {
				errs = append(errs, fmt.Errorf("%s: proved %t, held by %q/%q at %+v, lost %v; want %t, %q/%q at %+v, %v", want.name, got.Proved, session, process, got.Pair, got.Lost, want.proved, want.session, want.process, pair, want.lost))
			}
		}
		return errors.Join(errs...)
	}
}

func lossKeepsTheHolder(impl lossImpl) error {
	form := keptAt(recSession, 4)
	got, err := impl.decide(lossCase{records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendComplete, form, nil)}})
	want := suspendLease(recRole, recSession, 4).Active.Holder
	if err != nil || got.Holder == nil || got.Holder.LivePushContext != want.LivePushContext || !reflect.DeepEqual(got.Holder.Context, want.Context) || !time.Time(got.Holder.ClaimedAt).Equal(time.Time(want.ClaimedAt)) || got.Holder.HandBack != nil {
		return fmt.Errorf("the record gives the holder %+v, %v; want %+v", got.Holder, err, want)
	}
	return nil
}

func lossNeedsTheRecords(impl lossImpl) error {
	got, err := impl.decide(lossCase{})
	if err != nil || got.Proved {
		return fmt.Errorf("no record at all proves %+v, %v", got, err)
	}
	_, err = rolelease.DecideHolderAfterLoss(rolelease.HolderAfterLossInput{Role: recRole, Restored: restoredLease(recSession, 4)})
	_, writeErr := rolelease.DecideSuspendAfterLoss(rolelease.SuspendRecords{}, recRole, rolelease.HolderAfterLoss{}, leasetest.Pair(4, 1))
	return s3Expect(errors.Is(err, rolelease.ErrIncompleteEvidence) && errors.Is(writeErr, rolelease.ErrIncompleteEvidence), "records that were never read answer %v and %v", err, writeErr)
}

// recover decides the role on c and lands what the recovery writes into the records, and returns the
// records as they then stand with the count of the writes.
func (i lossImpl) recover(c lossCase, given rolelease.Pair) (rolelease.HolderAfterLoss, []rolelease.SuspendRecord, int, error) {
	after, err := i.decide(c)
	if err != nil {
		return after, nil, 0, err
	}
	writes, err := i.write(c, after, given)
	if err != nil {
		return after, nil, 0, err
	}
	_, b, err := lossRecords(c.records)
	if err != nil {
		return after, nil, 0, err
	}
	for _, batch := range writes {
		if _, err := b.Apply(context.Background(), batch); err != nil {
			return after, nil, 0, err
		}
	}
	listing, err := b.List(context.Background(), rolelease.SuspendRecordFilter)
	if err != nil {
		return after, nil, 0, err
	}
	read, err := rolelease.ReadSuspendRecords(listing)
	if err != nil {
		return after, nil, 0, err
	}
	held, err := read.All()
	records := make([]rolelease.SuspendRecord, len(held))
	for n, record := range held {
		records[n] = record.SuspendRecord
	}
	return after, records, len(writes), err
}

func lossWritesTheGivenPair(impl lossImpl) error {
	given := leasetest.Pair(4, 1)
	form, last := keptAt(recSession, 4), keptAt(recSession, 4)
	c := lossCase{records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendIncomplete, form, &last), recordOf(suspendOther, rolelease.SuspendComplete, suspendForm(5), nil)}}
	_, records, writes, err := impl.recover(c, given)
	if err != nil {
		return err
	}
	for _, form := range []*rolelease.SuspendForm{&records[0].Form, records[0].Last} {
		want := suspendedRole(recSession, recRole, 4)
		want.Pair = given
		if writes != 1 || records[0].State != rolelease.SuspendIncomplete || !reflect.DeepEqual(form.Roles[1], want) || form.Roles[0].Pair != leasetest.Pair(3, 1) {
			return fmt.Errorf("%d writes leave the %s record with the roles %+v; want one that sets the pair %+v alone", writes, records[0].State, form.Roles, given)
		}
	}
	_, _, writes, err = impl.recover(lossCase{restored: restoredLease(recSession, 4), records: records}, given)
	if err != nil || writes != 0 {
		return fmt.Errorf("the recovery's second helper writes %d records, %v; want none", writes, err)
	}
	return nil
}

func lossRecordsANewerLease(impl lossImpl) error {
	c := lossCase{restored: restoredLease(recSession, 6), records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendComplete, leavingAt(recSession, 4), nil)}}
	_, records, writes, err := impl.recover(c, leasetest.Pair(4, 1))
	if err != nil {
		return err
	}
	role := records[0].Form.Roles[1]
	return s3Expect(writes == 1 && role.ClientInstanceID == "proc-lease" && role.Pair == leasetest.Pair(4, 1) && !role.Leaving && records[0].State == rolelease.SuspendComplete,
		"%d writes leave %+v; want what the newer lease says of the holder, at the pair given", writes, role)
}

func lossLateHelper(impl lossImpl) error {
	form := keptAt(recSession, 4)
	form.Roles[1].Pair = leasetest.Pair(5, 3)
	c := lossCase{records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendComplete, form, nil)}}
	_, _, writes, err := impl.recover(c, leasetest.Pair(4, 1))
	return errors.Join(err, s3Expect(writes == 0, "a helper of an earlier recovery writes %d records over a later pair", writes))
}

func lossSetsLost(impl lossImpl) error {
	var errs []error
	for name, c := range map[string]lossCase{
		"a leaving role":                        {records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendComplete, leavingAt(recSession, 4), nil)}},
		"a lease that the record does not name": {restored: restoredLease(recSession, 4), records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendComplete, suspendForm(5), nil)}},
	} {
		first, records, writes, err := impl.recover(c, leasetest.Pair(4, 0))
		if err != nil {
			return err
		}
		if writes != 1 || records[0].State != rolelease.SuspendLost || rolesOf(&records[0].Form) != rolesOf(&c.records[0].Form) || records[0].Last != nil {
			errs = append(errs, fmt.Errorf("%s: %d writes leave %+v, want the record lost with its roles as they were", name, writes, records[0]))
		}
		second, _, writes, err := impl.recover(lossCase{restored: c.restored, records: records}, leasetest.Pair(4, 0))
		if err != nil || writes != 0 || !reflect.DeepEqual(first, second) {
			errs = append(errs, fmt.Errorf("%s: a second helper decides %+v after %+v and writes %d records, %v; want the same and none", name, second, first, writes, err))
		}
	}
	return errors.Join(errs...)
}

func lossNamesEachVacatedRole(impl lossImpl) error {
	kept := suspendForm(5, suspendedRole(recSession, "INFRA.kept", 1))
	lostBefore := recordOf(recSession, rolelease.SuspendLost, leavingAt(recSession, 4), nil)
	lostBefore.Vacated = []string{suspendAuthor, "INFRA.writer"}
	var errs []error
	for name, c := range map[string]struct {
		loss lossCase
		want []string
	}{
		"a leaving role":                        {lossCase{records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendComplete, leavingAt(recSession, 4), nil)}}, []string{recRole}},
		"a lease that the record does not name": {lossCase{restored: restoredLease(recSession, 4), records: []rolelease.SuspendRecord{recordOf(recSession, rolelease.SuspendComplete, kept, nil)}}, []string{recRole}},
		"a further role of a lost record":       {lossCase{records: []rolelease.SuspendRecord{lostBefore}}, []string{suspendAuthor, recRole, "INFRA.writer"}},
	} {
		_, records, writes, err := impl.recover(c.loss, leasetest.Pair(4, 0))
		if err != nil || writes != 1 || records[0].State != rolelease.SuspendLost || !slices.Equal(records[0].Vacated, c.want) {
			errs = append(errs, fmt.Errorf("%s: %d writes leave the records %+v, %v; want one lost with the vacated roles %v", name, writes, records, err, c.want))
		}
	}
	return errors.Join(append(errs, s3Expect(slices.Equal(lostBefore.Vacated, []string{suspendAuthor, "INFRA.writer"}), "the decision changed the record that it read to %v", lostBefore.Vacated))...)
}

func fullList() []string {
	var roles []string
	for n := range rolelease.MaxSuspendedRoles {
		roles = append(roles, fmt.Sprintf("INFRA.a%03d", n))
	}
	return roles
}

func lossOfMoreRolesThanARecordNames(impl lossImpl) error {
	full := recordOf(recSession, rolelease.SuspendLost, leavingAt(recSession, 4), nil)
	full.Vacated = fullList()
	after, records, _, err := impl.recover(lossCase{records: []rolelease.SuspendRecord{full}}, leasetest.Pair(4, 0))
	return errors.Join(err, s3Expect(after.Holder == nil && len(records) == 1 && slices.Equal(records[0].Vacated, full.Vacated), "a role past the full list leaves %+v held by %+v, want the list as it was and a vacant lease", records, after.Holder))
}

// TestASuspendRecordGivesTheRoleBackAfterALoss decides who holds a role once the leases are lost, from the
// lease that a backup restored and the suspend records.
func TestASuspendRecordGivesTheRoleBackAfterALoss(t *testing.T) {
	real := lossReal()
	complete := func(session string, form rolelease.SuspendForm) rolelease.SuspendRecord {
		return recordOf(session, rolelease.SuspendComplete, form, nil)
	}
	with := func(restored *rolelease.Active, records ...rolelease.SuspendRecord) lossCase {
		return lossCase{restored, records}
	}
	kept4, kept6, leaving4, unnamed := keptAt(recSession, 4), keptAt(recSession, 6), leavingAt(recSession, 4), suspendForm(5)
	lost := []string{recSession}
	reading := func(change func(*lossCase)) lossImpl {
		return lossImpl{decide: func(c lossCase) (rolelease.HolderAfterLoss, error) {
			c.records = slices.Clone(c.records)
			change(&c)
			return real.decide(c)
		}, write: real.write}
	}
	eachRecord := func(change func(*rolelease.SuspendRecord)) lossImpl {
		return reading(func(c *lossCase) {
			for n := range c.records {
				change(&c.records[n])
			}
		})
	}
	deciding := func(change func(lossCase, *rolelease.HolderAfterLoss)) lossImpl {
		return lossImpl{decide: func(c lossCase) (rolelease.HolderAfterLoss, error) {
			d, err := real.decide(c)
			change(c, &d)
			return d, err
		}, write: real.write}
	}
	noWrite := lossImpl{decide: real.decide, write: func(lossCase, rolelease.HolderAfterLoss, rolelease.Pair) ([]rolelease.Batch, error) { return nil, nil }}
	writing := func(change func(*rolelease.SuspendRecord)) lossImpl {
		return lossImpl{decide: real.decide, write: func(c lossCase, after rolelease.HolderAfterLoss, given rolelease.Pair) ([]rolelease.Batch, error) {
			writes, err := real.write(c, after, given)
			for n := range writes {
				writes[n] = *reBatched(&writes[n], change)
			}
			return writes, err
		}}
	}
	lostAsNone := reading(func(c *lossCase) {
		c.records = slices.DeleteFunc(c.records, func(r rolelease.SuspendRecord) bool { return r.State == rolelease.SuspendLost })
	})
	recRunRows(t, real, []recRow[lossImpl]{
		{"kept", lossRows(
			lossWant{"no lease", with(nil, complete(recSession, kept4)), true, recSession, "proc-1", 4, nil},
			lossWant{"an older lease of another session", with(restoredLease(suspendOther, 3), complete(recSession, kept4)), true, recSession, "proc-1", 4, nil},
			lossWant{"an older vacant lease", with(restoredLease("", 3), complete(recSession, kept4)), true, recSession, "proc-1", 4, nil},
			lossWant{"the lease of the same pair", with(restoredLease(recSession, 4), complete(recSession, kept4)), true, recSession, "proc-1", 4, nil},
			lossWant{"an older lease of a session whose record does not name the role", with(restoredLease(suspendOther, 3), complete(recSession, kept4), complete(suspendOther, unnamed)), true, recSession, "proc-1", 4, nil},
		)},
		{"holder", lossKeepsTheHolder},
		{"newer-lease", lossRows(
			lossWant{"of another session", with(restoredLease(suspendOther, 5), complete(recSession, kept4)), true, suspendOther, "proc-lease", 5, nil},
			lossWant{"of the session's new process", with(restoredLease(recSession, 5), complete(recSession, kept4)), true, recSession, "proc-lease", 5, nil},
			lossWant{"that is vacant", with(restoredLease("", 5), complete(recSession, leaving4)), true, "", "", 5, nil},
			lossWant{"over a leaving role", with(restoredLease(suspendOther, 5), complete(recSession, leaving4)), true, suspendOther, "proc-lease", 5, nil},
		)},
		{"leaving", lossRows(
			lossWant{"no lease", with(nil, complete(recSession, leaving4)), true, "", "", 4, lost},
			lossWant{"an older lease", with(restoredLease(suspendOther, 3), complete(recSession, leaving4)), true, "", "", 4, lost},
			lossWant{"the lease of the same pair", with(restoredLease(recSession, 4), complete(recSession, leaving4)), true, "", "", 4, lost},
		)},
		{"two-records", lossRows(
			lossWant{"one leaving, and the taker's", with(nil, complete(recSession, leaving4), complete(suspendOther, keptAt(suspendOther, 5))), true, suspendOther, "proc-1", 5, nil},
			lossWant{"one leaving, and the earlier holder's", with(nil, complete(recSession, keptAt(recSession, 5)), complete(suspendOther, leavingAt(suspendOther, 4))), true, recSession, "proc-1", 5, nil},
			lossWant{"both leaving", with(nil, complete(recSession, leaving4), complete(suspendOther, leavingAt(suspendOther, 5))), true, "", "", 5, []string{suspendOther}},
		)},
		{"unnamed", lossRows(
			lossWant{"by a complete record", with(restoredLease(recSession, 4), complete(recSession, unnamed)), false, "", "", 4, lost},
			lossWant{"by a lost record", with(restoredLease(recSession, 4), recordOf(recSession, rolelease.SuspendLost, unnamed, nil)), false, "", "", 4, lost},
			lossWant{"beside an older record of another session", with(restoredLease(recSession, 4), complete(recSession, unnamed), complete(suspendOther, leavingAt(suspendOther, 3))), true, "", "", 4, lost},
			lossWant{"by a record that is being made again", with(restoredLease(recSession, 4), recordOf(recSession, rolelease.SuspendIncomplete, kept4, &unnamed)), false, recSession, "proc-lease", 4, nil},
			lossWant{"by the record of another session", with(restoredLease(recSession, 4), complete(suspendOther, unnamed)), false, recSession, "proc-lease", 4, nil},
		)},
		{"last-complete-form", lossRows(
			lossWant{"of a record made again", with(nil, recordOf(recSession, rolelease.SuspendIncomplete, kept6, &kept4)), true, recSession, "proc-1", 4, nil},
			lossWant{"of a record lost while it was made again", with(nil, recordOf(recSession, rolelease.SuspendLost, kept6, &kept4)), true, recSession, "proc-1", 4, nil},
			lossWant{"of a lost record", with(nil, recordOf(recSession, rolelease.SuspendLost, kept4, nil)), true, recSession, "proc-1", 4, nil},
			lossWant{"of a record that never had one", with(nil, recordOf(recSession, rolelease.SuspendIncomplete, kept4, nil)), false, "", "", 0, nil},
		)},
		{"no-record", lossRows(
			lossWant{"and a lease", with(restoredLease(recSession, 4)), false, recSession, "proc-lease", 4, nil},
			lossWant{"and no lease", with(nil), false, "", "", 0, nil},
		)},
		{"unread-records", lossNeedsTheRecords},
		{"given-pair", lossWritesTheGivenPair},
		{"given-newer-lease", lossRecordsANewerLease},
		{"late-helper", lossLateHelper},
		{"set-lost", lossSetsLost},
		{"vacated-roles", lossNamesEachVacatedRole},
		{"full-list", lossOfMoreRolesThanARecordNames},
	}, []recFault[lossImpl]{
		{"restored-lease-beats-record", "kept", deciding(func(c lossCase, d *rolelease.HolderAfterLoss) {
			if c.restored != nil {
				d.Holder = c.restored.Holder
			}
		})},
		{"leave-the-context-out", "holder", deciding(func(_ lossCase, d *rolelease.HolderAfterLoss) {
			if d.Holder != nil {
				d.Holder.LivePushContext, d.Holder.Context = rolelease.UnknownContext, nil
			}
		})},
		{"record-beats-a-newer-lease", "newer-lease", reading(func(c *lossCase) { c.restored = nil })},
		{"compare-the-pair-that-the-move-gave", "kept", reading(func(c *lossCase) {
			if c.restored != nil {
				moved := *c.restored
				moved.Pair = leasetest.Pair(4, 1)
				c.restored = &moved
			}
		})},
		{"give-a-leaving-role-back", "leaving", eachRecord(func(r *rolelease.SuspendRecord) {
			r.Form.Roles = slices.Clone(r.Form.Roles)
			for n := range r.Form.Roles {
				r.Form.Roles[n].Leaving = false
			}
		})},
		{"wake-nobody-for-a-leaving-role", "leaving", deciding(func(_ lossCase, d *rolelease.HolderAfterLoss) { d.Lost = nil })},
		{"ask-one-record-alone", "two-records", reading(func(c *lossCase) { c.records = c.records[:min(1, len(c.records))] })},
		{"keep-a-restored-lease-that-the-record-does-not-name", "unnamed", deciding(func(c lossCase, d *rolelease.HolderAfterLoss) { d.Holder, d.Lost = c.restored.Holder, nil })},
		{"prove-the-form-under-way", "last-complete-form", eachRecord(func(r *rolelease.SuspendRecord) {
			r.State, r.Last, r.Vacated = rolelease.SuspendComplete, nil, nil
		})},
		{"vacate-what-no-record-names", "no-record", deciding(func(_ lossCase, d *rolelease.HolderAfterLoss) { d.Holder = nil })},
		{"refuse-where-there-is-no-record", "unread-records", lossImpl{decide: func(c lossCase) (rolelease.HolderAfterLoss, error) {
			return rolelease.DecideHolderAfterLoss(rolelease.HolderAfterLossInput{Role: recRole, Restored: c.restored})
		}, write: real.write}},
		{"leave-the-old-pair-in-the-record", "given-pair", noWrite},
		{"leave-the-former-process-in-the-record", "given-newer-lease", lossImpl{decide: real.decide, write: func(c lossCase, after rolelease.HolderAfterLoss, given rolelease.Pair) ([]rolelease.Batch, error) {
			older := *after.Holder
			older.ClientInstanceID = "proc-1"
			after.Holder = &older
			return real.write(c, after, given)
		}}},
		{"write-an-earlier-pair-over-a-later-one", "late-helper", lossImpl{decide: real.decide, write: func(c lossCase, after rolelease.HolderAfterLoss, given rolelease.Pair) ([]rolelease.Batch, error) {
			c.records[0].Form.Roles[1].Pair = leasetest.Pair(3, 4)
			return real.write(c, after, given)
		}}},
		{"leave-a-leaving-role's-record-complete", "set-lost", noWrite},
		{"name-the-roles-of-the-form", "vacated-roles", writing(func(r *rolelease.SuspendRecord) {
			r.Vacated = nil
			for _, role := range r.Form.Roles {
				r.Vacated = append(r.Vacated, role.Role)
			}
		})},
		{"name-the-first-vacated-role-alone", "vacated-roles", lossImpl{decide: real.decide, write: func(c lossCase, after rolelease.HolderAfterLoss, given rolelease.Pair) ([]rolelease.Batch, error) {
			if c.records[0].State == rolelease.SuspendLost {
				return nil, nil
			}
			return real.write(c, after, given)
		}}},
		{"push-a-named-role-out-of-a-full-list", "full-list", lossImpl{decide: real.decide, write: func(c lossCase, after rolelease.HolderAfterLoss, given rolelease.Pair) ([]rolelease.Batch, error) {
			c.records = slices.Clone(c.records)
			c.records[0].Vacated = c.records[0].Vacated[1:]
			return real.write(c, after, given)
		}}},
		{"read-a-lost-record-as-none", "set-lost", lostAsNone},
		{"read-a-lost-record-as-none", "unnamed", lostAsNone},
	})
}

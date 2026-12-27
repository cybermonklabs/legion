package roleservice

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	defaultOwnerWakeRestoreInterval = 12 * time.Hour
	unmatchedWakeBound              = 20 * time.Second
)

// OwnerMarksConfig supplies attempt-bound, qualified mark reads and owner-lane prerequisites.
// ReadMarkForRecovery reads the leader without a marks-fence put and must not serve a none-waits
// answer. ListRecoverySessions, when supplied, lists every marked session: the pass looks there for
// each missed wake, and for each suspended session that it wakes where Dispatch gave no answer.
// ReadPresence reads the presence of every process of a session at the leader, as
// presence.ReadSession does: the pass wakes a suspended session only once all of it has expired.
// A zero RestoreInterval selects 12 hours. Unavailable callbacks leave their decisions owed.
type OwnerMarksConfig struct {
	ReadMark             func(context.Context, string, jsstore.MarkReadOptions) (jsstore.MarkEvidence, error)
	ReadMarkForRecovery  func(context.Context, string, native.MarkPosition) (jsstore.MarkEvidence, error)
	ListRecoverySessions func(context.Context) ([]string, error)
	ReadPresence         func(context.Context, string) (presence.SessionPresence, error)
	PutRolesFence        func(context.Context) (uint64, error)
	LeaseStreamID        func(context.Context) (string, error)
	WakeKey              func(context.Context) ([]byte, error)
	RestoreInterval      time.Duration
}

type ownerMarkBinding struct {
	owner      string
	generation uint64
	n          uint64
}

func markBinding(rec native.MarkRecord) ownerMarkBinding {
	return ownerMarkBinding{owner: rec.Owner, generation: rec.BindingGeneration, n: rec.N}
}

// MarksHistory names one history of the marks stream that an Engine adopted. Sequences of two
// histories are not comparable, even under one stream identity. Zero names the time before the
// first adoption.
type MarksHistory uint64

type ownerMarkWork struct {
	session  string
	history  MarksHistory
	observed native.MarkPosition
	binding  ownerMarkBinding
	answer   bool
	recovery bool
	revision uint64
}

type ownerWakeRecord struct {
	binding  ownerMarkBinding
	digest   string
	interval uint64
	revision uint64
}

type ownerMarksState struct {
	mu       sync.Mutex
	revision uint64
	history  MarksHistory
	marksID  string
	created  time.Time
	wakes    map[string]ownerMarkWork
	answers  map[string]ownerMarkWork
	roles    map[string]uint64
	woken    map[string]ownerWakeRecord
	lost     map[string]bool
}

func newOwnerMarksState() *ownerMarksState {
	return &ownerMarksState{
		wakes:   make(map[string]ownerMarkWork),
		answers: make(map[string]ownerMarkWork),
		roles:   make(map[string]uint64),
		woken:   make(map[string]ownerWakeRecord),
		lost:    make(map[string]bool),
	}
}

func mergeObserved(prev, next native.MarkPosition) native.MarkPosition {
	if next.StreamID == "" || next.Seq == 0 || prev.StreamID == next.StreamID && prev.Seq > next.Seq {
		return prev
	}
	return next
}

func (s *ownerMarksState) adopt(streamID string, created time.Time) MarksHistory {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.marksID == streamID && s.created.Equal(created) {
		return s.history
	}
	s.marksID, s.created = streamID, created
	s.history++
	for _, debts := range []map[string]ownerMarkWork{s.wakes, s.answers} {
		for session, work := range debts {
			debts[session] = s.rebased(work)
		}
	}
	return s.history
}

func (s *ownerMarksState) rebased(work ownerMarkWork) ownerMarkWork {
	if work.history != s.history {
		work.history, work.observed, work.binding = s.history, native.MarkPosition{}, ownerMarkBinding{}
	}
	return work
}

func (s *ownerMarksState) stale(work ownerMarkWork) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return work.history != s.history
}

func (s *ownerMarksState) begin(work ownerMarkWork) ownerMarkWork {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	work = s.rebased(work)
	work.revision = s.revision
	return work
}

func (s *ownerMarksState) owe(work ownerMarkWork) {
	s.mu.Lock()
	defer s.mu.Unlock()
	debts := s.wakes
	if work.answer {
		debts = s.answers
	}
	prior := debts[work.session]
	if prior.revision > work.revision {
		return
	}
	work = s.rebased(work)
	work.observed = mergeObserved(prior.observed, work.observed)
	debts[work.session] = work
}

func (s *ownerMarksState) settle(work ownerMarkWork, wake, answer, forgetWake bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if work.history != s.history {
		return
	}
	if wake && s.wakes[work.session].revision <= work.revision {
		delete(s.wakes, work.session)
	}
	if answer && s.answers[work.session].revision <= work.revision {
		delete(s.answers, work.session)
	}
	if forgetWake && s.woken[work.session].revision <= work.revision {
		delete(s.woken, work.session)
	}
}

func (s *ownerMarksState) lastWoken(session string) (ownerWakeRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wake, ok := s.woken[session]
	return wake, ok
}

func (s *ownerMarksState) setWoken(work ownerMarkWork, wake ownerWakeRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.woken[work.session].revision <= work.revision {
		wake.revision = work.revision
		s.woken[work.session] = wake
	}
}

func (s *ownerMarksState) loseWake(id string) {
	s.mu.Lock()
	s.lost[id] = true
	s.mu.Unlock()
}

func (s *ownerMarksState) takeLostWake(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	lost := s.lost[id]
	delete(s.lost, id)
	return lost
}

func (s *ownerMarksState) oweRole(role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	s.roles[role] = s.revision
}

func (s *ownerMarksState) settleRole(role string, revision uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.roles[role] <= revision {
		delete(s.roles, role)
	}
}

func (s *ownerMarksState) snapshot() (map[string]ownerMarkWork, map[string]ownerMarkWork, map[string]uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	targets := make(map[string]ownerMarkWork, len(s.wakes)+len(s.answers)+len(s.woken))
	for session := range s.woken {
		targets[session] = ownerMarkWork{session: session, recovery: true}
	}
	for session, work := range s.answers {
		work.answer, work.recovery = false, true
		targets[session] = work
	}
	for session, work := range s.wakes {
		work.answer, work.recovery = false, true
		work.observed = mergeObserved(targets[session].observed, work.observed)
		targets[session] = work
	}
	return targets, maps.Clone(s.answers), maps.Clone(s.roles)
}

func (s *ownerMarksState) obsoleteAnswer(work ownerMarkWork, binding ownerMarkBinding) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer, owed := s.answers[work.session]
	return owed && answer.revision <= work.revision && answer.binding != (ownerMarkBinding{}) && answer.binding != binding
}

// MarkDecisionsOwed counts withheld owner wakes and none-waits answers, including wakes whose
// store-time lease read could not yet identify the holder.
func (e *Engine) MarkDecisionsOwed() int64 {
	if e.cfg.OwnerMarks == nil {
		return 0
	}
	e.ownerMarks.mu.Lock()
	defer e.ownerMarks.mu.Unlock()
	return int64(len(e.ownerMarks.wakes) + len(e.ownerMarks.answers) + len(e.ownerMarks.roles))
}

// AdoptMarksHistory makes the marks stream with this identity and leader-read creation time the
// current history. Work owed from another history stays owed without its position or its mark
// binding. Adopting the current history again changes nothing.
func (e *Engine) AdoptMarksHistory(streamID string, created time.Time) MarksHistory {
	if e.cfg.OwnerMarks == nil {
		return 0
	}
	return e.ownerMarks.adopt(streamID, created)
}

// ReconcileMarkLearned reads the mark at least through observed and reconciles waiting role mail.
// It ignores observed where history is not the current one.
func (e *Engine) ReconcileMarkLearned(ctx context.Context, sid string, history MarksHistory, observed native.MarkPosition) error {
	return e.reconcileOwnerEntry(ctx, ownerMarkWork{session: sid, history: history, observed: observed})
}

// ReconcileNoneWaits answers only after a fresh lease-bucket fence, complete current mail reads and,
// outside the named-only mode, a fresh answer of Dispatch for PublicProbeProject and for each project
// of a waiting message that no record names. It ignores observed where history is not the current one.
func (e *Engine) ReconcileNoneWaits(ctx context.Context, sid string, history MarksHistory, observed native.MarkPosition) error {
	return e.reconcileOwnerEntry(ctx, ownerMarkWork{session: sid, history: history, observed: observed, answer: true})
}

func (e *Engine) reconcileOwnerEntry(ctx context.Context, work ownerMarkWork) error {
	if e.cfg.OwnerMarks == nil {
		return nil
	}
	if !native.ValidNativeSessionID(work.session) || (work.observed.StreamID == "") != (work.observed.Seq == 0) {
		return &RequestError{Status: 400, Message: "owner reconciliation needs a session and a complete observed position"}
	}
	ctx, cancel := e.operation(ctx, 10*time.Second)
	defer cancel()
	started, err := e.serving(ctx)
	if err != nil {
		e.ownerMarks.owe(e.ownerMarks.begin(work))
		return err
	}
	return e.reconcileOwnerMark(ctx, started, work)
}

func (e *Engine) reconcileOwnerMarkOnStored(ctx context.Context, started generation.Result, role string) {
	if e.cfg.OwnerMarks == nil {
		return
	}
	bound := time.Second
	if deadline, ok := ctx.Deadline(); ok {
		bound = min(bound, time.Until(deadline)/2)
	}
	ctx, cancel := e.operation(ctx, bound)
	defer cancel()
	read, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
	if err != nil {
		e.ownerMarks.oweRole(role)
		return
	}
	record, err := read.Record()
	if err != nil {
		e.ownerMarks.oweRole(role)
		return
	}
	if active := record.Authority(); active != nil && active.Holder != nil {
		_ = e.reconcileOwnerMark(ctx, started, ownerMarkWork{session: active.Holder.Session})
	}
}

type publicReads struct {
	open     map[string]error
	sessions map[string]bool
}

func (e *Engine) passOwnerMarks(ctx context.Context, started generation.Result, reads *publicReads) (map[string]ownerMarkWork, error) {
	if e.cfg.OwnerMarks == nil {
		return nil, nil
	}
	targets, _, roles := e.ownerMarks.snapshot()
	var failures []error
	for _, role := range slices.Sorted(maps.Keys(roles)) {
		read, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		record, err := read.Record()
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if active := record.Authority(); active != nil && active.Holder != nil {
			sid := active.Holder.Session
			if _, exists := targets[sid]; !exists {
				targets[sid] = ownerMarkWork{session: sid, recovery: true}
			}
		}
		e.ownerMarks.settleRole(role, roles[role])
	}
	if list := e.cfg.OwnerMarks.ListRecoverySessions; list != nil {
		sessions, err := list(ctx)
		if err != nil {
			failures = append(failures, err)
		} else {
			for _, sid := range sessions {
				if _, exists := targets[sid]; !exists && native.ValidNativeSessionID(sid) {
					targets[sid] = ownerMarkWork{session: sid, recovery: true}
				}
			}
		}
	}
	failures = append(failures, e.decideOwners(ctx, started, targets, reads))
	return targets, errors.Join(failures...)
}

func (e *Engine) owedOwners(sessions map[string]bool) map[string]ownerMarkWork {
	targets, _, _ := e.ownerMarks.snapshot()
	maps.DeleteFunc(targets, func(sid string, _ ownerMarkWork) bool { return !sessions[sid] })
	for sid := range sessions {
		if _, exists := targets[sid]; !exists {
			targets[sid] = ownerMarkWork{session: sid, recovery: true}
		}
	}
	return targets
}

func (e *Engine) decideOwners(ctx context.Context, started generation.Result, targets map[string]ownerMarkWork, reads *publicReads) error {
	var failures []error
	decide := func(work ownerMarkWork) {
		unanswered, err := e.decideOwnerMark(ctx, started, work)
		if len(unanswered) == 0 || !errors.Is(err, ErrUnavailable) {
			failures = append(failures, err)
		}
		maps.Copy(reads.open, unanswered)
		if len(unanswered) > 0 {
			reads.sessions[work.session] = true
		}
	}
	for _, sid := range slices.Sorted(maps.Keys(targets)) {
		decide(targets[sid])
	}
	_, answers, _ := e.ownerMarks.snapshot()
	for _, sid := range slices.Sorted(maps.Keys(answers)) {
		work := answers[sid]
		work.answer, work.recovery = true, false
		decide(work)
	}
	return errors.Join(failures...)
}

func (e *Engine) readOwnerMark(ctx context.Context, work ownerMarkWork) (evidence jsstore.MarkEvidence, err error) {
	om := e.cfg.OwnerMarks
	if work.recovery {
		if om.ReadMarkForRecovery == nil {
			return jsstore.MarkEvidence{}, errors.New("roleservice: owner marks recovery reader is unavailable")
		}
		evidence, err = om.ReadMarkForRecovery(ctx, work.session, work.observed)
	} else {
		if om.ReadMark == nil {
			return jsstore.MarkEvidence{}, errors.New("roleservice: owner marks reader is unavailable")
		}
		mode := jsstore.MarkReadWithhold
		if work.answer {
			mode = jsstore.MarkReadCached
		}
		evidence, err = om.ReadMark(ctx, work.session, jsstore.MarkReadOptions{Mode: mode, Observed: work.observed})
	}
	if err != nil {
		return jsstore.MarkEvidence{}, err
	}
	if err := ctx.Err(); err != nil {
		return jsstore.MarkEvidence{}, err
	}
	if err := e.cfg.Attempt.Err(); err != nil {
		return jsstore.MarkEvidence{}, err
	}
	if e.ownerMarks.stale(work) {
		return jsstore.MarkEvidence{}, ErrUnavailable
	}
	return evidence, nil
}

func (e *Engine) reconcileOwnerMark(ctx context.Context, started generation.Result, work ownerMarkWork) error {
	_, err := e.decideOwnerMark(ctx, started, work)
	return err
}

func (e *Engine) decideOwnerMark(ctx context.Context, started generation.Result, work ownerMarkWork) (unanswered map[string]error, err error) {
	work = e.ownerMarks.begin(work)
	defer func() {
		if err != nil {
			e.ownerMarks.owe(work)
		}
	}()
	current, err := e.serving(ctx)
	if err != nil {
		return nil, err
	}
	if current.Copy.Token != started.Copy.Token {
		return nil, ErrUnavailable
	}
	evidence, err := e.readOwnerMark(ctx, work)
	if err != nil {
		return nil, err
	}
	if evidence.Record == nil {
		if !evidence.Absent || !work.recovery && evidence.Origin.Fence == 0 {
			return nil, ErrUnavailable
		}
		e.ownerMarks.settle(work, true, !work.recovery, true)
		return nil, nil
	}
	rec := *evidence.Record
	if rec.Ended != nil {
		e.ownerMarks.settle(work, true, true, true)
		return nil, nil
	}
	binding := markBinding(rec)
	if work.answer && work.binding != (ownerMarkBinding{}) && work.binding != binding {
		e.ownerMarks.settle(work, false, true, false)
		work.answer = false
	}
	if work.recovery && e.ownerMarks.obsoleteAnswer(work, binding) {
		e.ownerMarks.settle(work, false, true, false)
	}
	work.binding = binding
	om := e.cfg.OwnerMarks
	var order uint64
	var leaseStreamID string
	if work.answer {
		if om.PutRolesFence == nil || om.LeaseStreamID == nil {
			return nil, errors.New("roleservice: owner answer fence or lease identity is unavailable")
		}
		leaseStreamID, err = om.LeaseStreamID(ctx)
		if err != nil {
			return nil, err
		}
		order, err = om.PutRolesFence(ctx)
		if err != nil {
			return nil, err
		}
		if order == 0 || order > native.JSONSequenceMax {
			return nil, ErrUnavailable
		}
	}
	summary, err := e.scanOwnerWaiting(ctx, started.Copy.Body.Generation, work.session, order)
	if err != nil {
		return nil, err
	}
	if work.answer && e.cfg.IsPublicProject != nil {
		if _, err := e.cfg.IsPublicProject(ctx, PublicProbeProject); err != nil {
			summary.unanswered[PublicProbeProject] = err
		}
	}
	if work.answer && summary.unknownProject {
		return summary.unanswered, ErrUnavailable
	}
	ctx = e.retrying(ctx, retryWork{id: "owner-mark:" + strconv.FormatBool(work.answer) + ":" + work.session, run: func(ctx context.Context) error {
		retry := work
		retry.recovery = !retry.answer
		_ = e.reconcileOwnerMark(ctx, started, retry)
		return nil
	}}, false)
	if summary.oldest != nil {
		if err := e.emitOwnerWake(ctx, started, work, rec, *summary.oldest, summary.ackSequence); err != nil {
			wake := work
			wake.answer = false
			e.ownerMarks.owe(wake)
			return summary.unanswered, err
		}
		e.ownerMarks.settle(work, !summary.unknownWaiting, true, false)
		if summary.unknownWaiting {
			wake := work
			wake.answer = false
			e.ownerMarks.owe(wake)
		}
		return summary.unanswered, nil
	}
	if summary.unknownWaiting || len(summary.unanswered) > 0 {
		return summary.unanswered, ErrUnavailable
	}
	if work.answer {
		if err := e.emitOwnerNoneWaits(ctx, started, work, rec, order, leaseStreamID); err != nil {
			return nil, err
		}
	}
	e.ownerMarks.settle(work, true, work.answer, true)
	return nil, nil
}

func (e *Engine) wakeUnmatched(parent context.Context, started generation.Result, targets map[string]ownerMarkWork) error {
	if len(targets) == 0 {
		return nil
	}
	ctx, cancel := e.operation(parent, unmatchedWakeBound)
	defer cancel()
	current, err := e.serving(ctx)
	if err != nil {
		return err
	}
	if current.Copy.Token != started.Copy.Token {
		return ErrUnavailable
	}
	leases, err := e.cfg.Store.List(ctx, fmt.Sprintf("lease.%d.>", started.Copy.Body.Generation))
	if err != nil {
		return err
	}
	var failures []error
	held := make(map[string][]rolelease.Holder)
	for _, entry := range leases.Entries {
		if entry.Deleted {
			continue
		}
		lease, err := rolelease.DecodeLease(entry.Key, entry.Value)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if lease.Active != nil && lease.Active.Holder != nil {
			holder := *lease.Active.Holder
			held[holder.Session] = append(held[holder.Session], holder)
		}
	}
	for _, sid := range slices.Sorted(maps.Keys(targets)) {
		failures = append(failures, e.wakeUnmatchedOwner(ctx, started, targets[sid], held[sid], leases.LastSequence))
	}
	return errors.Join(failures...)
}

func (e *Engine) presenceExpired(ctx context.Context, session string, held []rolelease.Holder, now time.Time) (bool, error) {
	if e.cfg.OwnerMarks.ReadPresence == nil {
		return false, errors.New("roleservice: session presence reader is unavailable")
	}
	records, err := e.cfg.OwnerMarks.ReadPresence(ctx, session)
	if err != nil {
		return false, err
	}
	emptyID := false
	for _, entry := range records.Entries {
		if entry.Age(now) < rolelease.PresenceExpiry {
			return false, nil
		}
		emptyID = emptyID || entry.InstanceMissing
	}
	for _, holder := range held {
		if !emptyID && holder.ClientInstanceID == "" && now.Sub(time.Time(holder.ClaimedAt)) < rolelease.PresenceExpiry {
			return false, nil
		}
	}
	return true, nil
}

func (e *Engine) wakeUnmatchedOwner(ctx context.Context, started generation.Result, work ownerMarkWork, held []rolelease.Holder, ackSequence uint64) error {
	now := e.cfg.Clock.Now()
	expired, err := e.presenceExpired(ctx, work.session, held, now)
	if err != nil || !expired {
		return err
	}
	work.answer, work.recovery = false, true
	work = e.ownerMarks.begin(work)
	evidence, err := e.readOwnerMark(ctx, work)
	if err != nil {
		return err
	}
	if evidence.Record == nil {
		if !evidence.Absent {
			return ErrUnavailable
		}
		return nil
	}
	rec := *evidence.Record
	if rec.Ended != nil {
		return nil
	}
	key, err := e.ownerWakeKey(ctx)
	if err != nil {
		return err
	}
	lane, interval := native.OwnerWakePrefix+rec.Owner, e.ownerRestoreIntervalIndex(now)
	first, err := native.RoleUnmatchedWakeMsgID(key, work.session, lane, rec.N)
	if err != nil {
		return err
	}
	restore, err := native.RoleRestoreWakeMsgID(key, work.session, lane, rec.N, interval)
	if err != nil {
		return err
	}
	body, err := native.EncodeLaneMessage(native.LaneMessage{Wake: &native.RoleWake{Session: work.session, OldestWaitingAt: rec.MarkedAt}})
	if err != nil {
		return err
	}
	if err := e.right(ctx, started, ackSequence); err != nil {
		return err
	}
	stored, err := e.publishOwnerLane(ctx, work, lane, first, body)
	if errors.Is(err, rolelease.ErrAnswerLost) {
		e.ownerMarks.loseWake(first)
	}
	if err != nil {
		return err
	}
	if lost := e.ownerMarks.takeLostWake(first); lost || !stored.Duplicate {
		e.cfg.Logger.InfoContext(ctx, "woke a suspended session without a matching suspend record",
			"session", work.session, "owner", rec.Owner, "binding_generation", rec.BindingGeneration, "n", rec.N)
	}
	if e.ownerRestoreIntervalIndex(stored.StoredAt) >= interval {
		return nil
	}
	_, err = e.publishOwnerLane(ctx, work, lane, restore, body)
	return err
}

func (e *Engine) ownerWakeKey(ctx context.Context) ([]byte, error) {
	if e.cfg.OwnerMarks.WakeKey == nil {
		return nil, errors.New("roleservice: wake-key is unavailable")
	}
	return e.cfg.OwnerMarks.WakeKey(ctx)
}

type waitingRoleMail struct {
	storedAt time.Time
	sequence uint64
	digest   string
}

type ownerWaitingSummary struct {
	oldest         *waitingRoleMail
	unknownProject bool
	unknownWaiting bool
	unanswered     map[string]error
	ackSequence    uint64
}

func listingMeetsOrder(listing rolelease.Listing, order uint64) bool {
	if listing.LastSequence < order {
		return false
	}
	for _, entry := range listing.Entries {
		if entry.UpTo < order {
			return false
		}
	}
	return true
}

func (e *Engine) scanOwnerWaiting(ctx context.Context, gen uint64, sid string, order uint64) (ownerWaitingSummary, error) {
	leases, err := e.cfg.Store.List(ctx, fmt.Sprintf("lease.%d.>", gen))
	if err != nil {
		return ownerWaitingSummary{}, err
	}
	if !listingMeetsOrder(leases, order) {
		return ownerWaitingSummary{}, fmt.Errorf("%w: lease listing lags order %d", ErrUnavailable, order)
	}
	admissions, err := e.cfg.Store.List(ctx, fmt.Sprintf("adm.%d.*", gen))
	if err != nil {
		return ownerWaitingSummary{}, err
	}
	if !listingMeetsOrder(admissions, order) {
		return ownerWaitingSummary{}, fmt.Errorf("%w: admission listing lags order %d", ErrUnavailable, order)
	}
	held := make(map[string]*rolelease.Active)
	for _, entry := range leases.Entries {
		if entry.Deleted {
			continue
		}
		lease, err := rolelease.DecodeLease(entry.Key, entry.Value)
		if err != nil {
			return ownerWaitingSummary{}, err
		}
		if lease.Active != nil && lease.Active.Holder != nil && lease.Active.Holder.Session == sid {
			held[lease.Role] = lease.Active
		}
	}
	summary := ownerWaitingSummary{unanswered: make(map[string]error), ackSequence: max(order, leases.LastSequence, admissions.LastSequence)}
	recorded := make(map[string]rolelease.ApplicabilityState)
	recordState := func(project string) rolelease.ApplicabilityState {
		if _, found := recorded[project]; !found {
			recorded[project] = e.recordedApplicability(ctx, sid, project)
		}
		return recorded[project]
	}
	for role, active := range held {
		project, _ := contracts.ParseRoleClaimKey(role)
		if recordState(project) == rolelease.ApplicabilityUnknown {
			summary.unknownProject = true
		}
		for project := range active.Projects {
			if recordState(project) == rolelease.ApplicabilityUnknown {
				summary.unknownProject = true
			}
		}
	}
	seen := make(map[string]rolelease.ApplicabilityState)
	seenState := func(project string) rolelease.ApplicabilityState {
		if state, found := seen[project]; found {
			return state
		}
		state, err := e.seenByHolder(ctx, sid, project)
		if err != nil {
			summary.unanswered[project] = err
		}
		seen[project] = state
		return state
	}
	for _, entry := range admissions.Entries {
		if entry.Deleted {
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
		if err != nil {
			return ownerWaitingSummary{}, err
		}
		if record.Send == nil {
			continue
		}
		send := *record.Send
		active := held[send.Role]
		if active == nil || !sendWaitingForHolder(*active, send) {
			continue
		}
		switch seenState(send.Project) {
		case rolelease.ApplicabilityExcluded:
			continue
		case rolelease.ApplicabilityUnknown:
			summary.unknownWaiting = true
			summary.unknownProject = summary.unknownProject || recordState(send.Project) == rolelease.ApplicabilityUnknown
			continue
		}
		digest, err := rolelease.RecordDigest(send)
		if err != nil {
			return ownerWaitingSummary{}, err
		}
		oldest := summary.oldest
		if oldest == nil || send.Copy.StoredAt.Before(oldest.storedAt) || send.Copy.StoredAt.Equal(oldest.storedAt) && send.Copy.Sequence < oldest.sequence {
			summary.oldest = &waitingRoleMail{storedAt: send.Copy.StoredAt, sequence: send.Copy.Sequence, digest: digest.String()}
		}
	}
	return summary, nil
}

func sendWaitingForHolder(active rolelease.Active, send rolelease.SendRecord) bool {
	return send.State == rolelease.SendStored && pendingRoleMailCopy(send) && send.Copy.Sequence > 0 &&
		(send.Decision == nil || !send.Decision.Owed) && !rolelease.CopyDecided(active.Projects[send.Project], send.Copy.Sequence)
}

func (e *Engine) ownerRestoreIntervalIndex(at time.Time) uint64 {
	interval := e.cfg.OwnerMarks.RestoreInterval
	if interval == 0 {
		interval = defaultOwnerWakeRestoreInterval
	}
	return uint64(max(int64(0), at.Unix()) / int64(interval/time.Second))
}

func (e *Engine) emitOwnerWake(ctx context.Context, started generation.Result, work ownerMarkWork, rec native.MarkRecord, oldest waitingRoleMail, ackSequence uint64) error {
	interval := e.ownerRestoreIntervalIndex(e.cfg.Clock.Now())
	prior, found := e.ownerMarks.lastWoken(work.session)
	same := found && prior.binding == work.binding && prior.digest == oldest.digest
	if same && prior.interval >= interval {
		return nil
	}
	key, err := e.ownerWakeKey(ctx)
	if err != nil {
		return err
	}
	lane := native.OwnerWakePrefix + rec.Owner
	var id string
	if same {
		id, err = native.RoleRestoreWakeMsgID(key, work.session, lane, rec.N, interval)
	} else {
		id, err = native.RoleWakeMsgID(key, work.session, lane, rec.N, oldest.digest)
	}
	if err != nil {
		return err
	}
	body, err := native.EncodeLaneMessage(native.LaneMessage{Wake: &native.RoleWake{Session: work.session, OldestWaitingAt: oldest.storedAt}})
	if err != nil {
		return err
	}
	if err := e.right(ctx, started, ackSequence); err != nil {
		return err
	}
	stored, err := e.publishOwnerLane(ctx, work, lane, id, body)
	if err != nil {
		return err
	}
	if !same {
		interval = min(interval, e.ownerRestoreIntervalIndex(stored.StoredAt))
	}
	e.ownerMarks.setWoken(work, ownerWakeRecord{binding: work.binding, digest: oldest.digest, interval: interval})
	return nil
}

func (e *Engine) emitOwnerNoneWaits(ctx context.Context, started generation.Result, work ownerMarkWork, rec native.MarkRecord, order uint64, streamID string) error {
	currentID, err := e.cfg.OwnerMarks.LeaseStreamID(ctx)
	if err != nil {
		return err
	}
	if currentID != streamID {
		return ErrUnavailable
	}
	key, err := e.ownerWakeKey(ctx)
	if err != nil {
		return err
	}
	lane := native.OwnerWakePrefix + rec.Owner
	id, err := native.RoleNoneWaitsMsgID(key, work.session, lane, rec.N, order, streamID)
	if err != nil {
		return err
	}
	body, err := native.EncodeLaneMessage(native.LaneMessage{NoneWaits: &native.RoleNoneWaits{Session: work.session, N: rec.N, Order: order}})
	if err != nil {
		return err
	}
	if err := e.right(ctx, started, order); err != nil {
		return err
	}
	_, err = e.publishOwnerLane(ctx, work, lane, id, body)
	return err
}

func (e *Engine) publishOwnerLane(ctx context.Context, work ownerMarkWork, lane, id string, body []byte) (rolelease.Published, error) {
	if e.ownerMarks.stale(work) {
		return rolelease.Published{}, ErrUnavailable
	}
	publication := rolelease.NewPublish(rolelease.WriteRoleWake, lane, id, nil, body)
	ack, err := e.publish(ctx, e.cfg.Notifications, bus.Stream, publication)
	if err != nil {
		return rolelease.Published{}, err
	}
	if ack.Sequence == 0 {
		return rolelease.Published{}, rolelease.ErrCopyUnverified
	}
	if ack.Duplicate {
		stored, err := e.cfg.Notifications.Get(ctx, ack.Sequence)
		if err != nil {
			return rolelease.Published{}, err
		}
		if !rolelease.StoredAs(publication, stored, rolelease.NoticeStart{}) || stored.StreamID != ack.StreamID || stored.Sequence != ack.Sequence {
			return rolelease.Published{}, rolelease.ErrCopyUnverified
		}
		ack.StoredAt = stored.StoredAt
		return ack, nil
	}
	ack.StoredAt = e.cfg.Clock.Now()
	return ack, nil
}

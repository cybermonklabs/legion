package protocol

import (
	"cmp"
	"errors"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The head model of a context's records: the rule in force, by which each sourced head of a
// context's head subject applies or takes no effect at its own sequence (ApplyHead), and the
// follow state at an earlier source position, read from the head records stored after it
// (FollowStateAt, DecideAt).

// ApplyHead is the rule in force: the state of a context whose state was before (known false for a
// context no head has spoken for) once rec, stored at sequence seq, is decided, and whether rec
// took effect. The record in force is the newest sourced head whose newest change is not the change
// in force before it and that is no loss mark:
//
//   - a head of an earlier epoch than the newest head read of the context is a record from before
//     that restore, stored late by the source the restore removed: it takes no effect, and its
//     revision is no revision of the bucket as it stands;
//   - a creation record and a head that repeats the change in force (a confirmation, a witness
//     record, a collection record, or the same head a restore stores again) take no effect, though
//     the revision of the newest head read moves to theirs, unless the resolver gives the
//     registration in force another pair than the context's cut, which moves the cut to that pair,
//     or unknown, which makes the context lost;
//   - a head that carries lost, whatever its status, makes the context lost from its record on:
//     it is no change, so it applies none, and only a registration's commit, which writes a head
//     with no lost member, ends the loss, of a loss mark or of an unknown resolution alike;
//   - every other head takes effect: its status, its registration's cut, which is the pair the
//     resolver gives it (ContextRecord.Resolution) and never the head's own registration_seq, its
//     accepted set, its follows and its retirement, at seq; a registered one whose registration the
//     resolver gives unknown makes the context lost instead;
//   - a context a start found unknown until the record of its head's change (RetainedState)
//     takes no record but that one, which puts its head in force as for a context no head has
//     spoken for.
func ApplyHead(before ContextState, known bool, rec ContextRecord, seq uint64) (ContextState, bool) {
	if known && rec.Epoch < before.Epoch {
		return before, false
	}
	if known && before.UnknownUntil != "" {
		if rec.Head == nil || rec.Head.Change.ID != before.UnknownUntil {
			st := before
			st.Epoch, st.Revision = rec.Epoch, rec.Revision
			return st, false
		}
		before.UnknownUntil = ""
		return ApplyHead(before, false, rec, seq)
	}
	st := before
	st.Epoch, st.Revision = rec.Epoch, rec.Revision
	head := rec.Head
	switch {
	case head == nil:
		return st, false
	case head.Lost != "":
		if known && before.Status == StatusLost {
			return st, false
		}
		if !known {
			st = headState(before, rec, seq)
		}
		st.Status = StatusLost
		return st, true
	case known && before.Status == StatusLost && (head.Change.ID == before.Change || head.Change.Kind != listenerwire.CatchupChangeRegistration):
		return st, false
	case known && head.Change.ID == before.Change:
		if before.Status != listenerwire.FanoutContextStatusRegistered {
			return st, false
		}
		if rec.unresolved() {
			st.Status = StatusLost
			return st, true
		}
		if pair, ok := rec.resolvedPair(); ok && pair.Seq != before.Cut {
			st.Cut = pair.Seq
			return st, true
		}
		return st, false
	}
	st = headState(before, rec, seq)
	if st.Status == listenerwire.FanoutContextStatusRegistered && rec.unresolved() {
		st.Status = StatusLost
	}
	return st, true
}

// headState is the state the head of rec, stored at seq, puts in force over before: before's
// absence clock, and before's scope and topic texts where rec's adapter read none of them again.
func headState(before ContextState, rec ContextRecord, seq uint64) ContextState {
	head := rec.Head
	st := ContextState{
		Status:   listenerwire.FanoutContextStatus(head.Status),
		Change:   head.Change.ID,
		Cut:      seq,
		Revision: rec.Revision,
		Epoch:    rec.Epoch,
		Parts:    head.Parts,
		Scope:    before.Scope,
		Accepted: slices.Sorted(slices.Values(head.Registration.Accepted)),
		Follows:  slices.Sorted(slices.Values(head.Follows)),
		Absence:  before.Absence,
	}
	if pair, ok := rec.resolvedPair(); ok {
		st.Cut = pair.Seq
	}
	if st.Status == listenerwire.FanoutContextStatusRetired {
		st.RetiredSeq = seq
		if before.Status == listenerwire.FanoutContextStatusRetired && before.RetiredSeq != 0 {
			st.RetiredSeq = before.RetiredSeq
		}
	}
	if rec.Scope != nil {
		st.Scope = *rec.Scope
		st.Scope.Projects = slices.Clone(rec.Scope.Projects)
	}
	known := before.Texts()
	for _, digest := range st.Follows {
		if text, ok := rec.Texts[digest]; ok {
			st.Topics = append(st.Topics, text)
		} else if text, ok := known[digest]; ok {
			st.Topics = append(st.Topics, text)
		}
	}
	return st
}

// Texts is the text of each topic st follows, by its digest, or nil where st does not hold the
// text of every one.
func (st ContextState) Texts() map[string]string {
	if len(st.Topics) != len(st.Follows) {
		return nil
	}
	texts := make(map[string]string, len(st.Follows))
	for i, digest := range st.Follows {
		texts[digest] = st.Topics[i]
	}
	return texts
}

// FollowState is a context's follow state at a retained source position P (FollowStateAt).
type FollowState struct {
	// Known is false where the context's state at P is unknown: a source at P is copied nowhere for
	// it and counted context_lost.
	Known bool
	// Registered is whether the context was registered at P, and Scope its scope.
	Registered bool
	Scope      Scope
	// Followed is the digest of each topic whose state at P is known and followed, in ascending
	// order, and Texts the text of each digest the bucket holds.
	Followed []string
	Texts    map[string]string
	// UntouchedUnknown is whether a topic no record between P and a stale loss mark touches has no
	// known state at P.
	UntouchedUnknown bool
	// HydrationPending distinguishes missing mutable reads from a proved unknown historical state.
	HydrationPending bool
}

// Takes reports, for a source on subject at P, whether the follow state copies it to the context
// by a followed topic that holds it (TopicHolds), before its scope decides it, and whether the
// source's state is unknown for the context: it matches no topic followed at P whose text the
// bucket holds, while a topic followed at P has no text there, or a topic of unknown state may hold
// it.
func (f FollowState) Takes(subject string) (copied, unknown bool) {
	if f.HydrationPending {
		return false, false
	}
	if !f.Known {
		return false, true
	}
	if !f.Registered {
		return false, false
	}
	unread := false
	for _, digest := range f.Followed {
		text, ok := f.Texts[digest]
		if !ok {
			unread = true
			continue
		}
		if TopicHolds(text, subject) {
			return true, false
		}
	}
	return false, unread || f.UntouchedUnknown
}

// FollowStateAt is the follow state at position at of a context whose state in force is inForce
// (known false for a context no head has spoken for), read from later, the context's head records
// stored after at, in stream order. For each topic, the first record after at that touches it and
// takes effect gives its state through the record's flag "followed just before", or, where no
// such record follows, the state in force; the registration status is read the same way, through
// the first such record's status before. A record that takes no effect is skipped, and so is a
// loss mark. For a position before a loss mark, no before-image comes from a record at or after
// the mark: a topic no record between at and the mark touches has the state the mark holds when
// its lost is kept, and an unknown one when it is stale, and so has the registration status. A
// state read so is used only with the texts and the scope the records carry: a context whose
// scope no record or state holds is unknown at at.
//
// The change in force at at is not among later, so a record takes effect by its own form: the
// first record of each change takes effect, but a collection record, and a registration's head
// whose resolved pair (ContextRecord.Resolution) is at or before at, which repeats the registration
// in force there, its confirmation.
func FollowStateAt(at uint64, inForce ContextState, known bool, later []Source) FollowState {
	var effective []*listenerwire.CatchupContextHead
	var mark *listenerwire.CatchupContextHead
	texts := map[string]string{}
	maps.Copy(texts, inForce.Texts())
	var scope *Scope
	if known && inForce.Parts > 0 && inForce.Scope.Scope != "" {
		s := inForce.Scope
		scope = &s
	}
	seen := map[string]bool{}
	epoch := uint64(0)
	for _, src := range later {
		rec := src.Context
		if rec == nil || src.Seq <= at {
			continue
		}
		maps.Copy(texts, rec.Texts)
		if rec.Scope != nil && scope == nil {
			s := *rec.Scope
			scope = &s
		}
		if mark != nil || rec.Epoch < epoch {
			continue
		}
		epoch = rec.Epoch
		head := rec.Head
		switch {
		case head == nil:
			continue
		case head.Lost != "":
			mark = head
			continue
		case head.Collect != nil || seen[head.Change.ID]:
			continue
		}
		seen[head.Change.ID] = true
		if pair, ok := rec.resolvedPair(); ok && head.Change.Kind == listenerwire.CatchupChangeRegistration && pair.Seq <= at {
			continue
		}
		effective = append(effective, head)
	}
	f := FollowState{Known: true, Texts: texts}
	if scope != nil {
		f.Scope = *scope
	}
	switch {
	case len(effective) > 0:
		f.Registered = effective[0].StatusBefore == listenerwire.CatchupStatusRegistered
	case mark != nil && mark.Lost == listenerwire.CatchupLostKept:
		f.Registered = mark.Status == listenerwire.CatchupStatusRegistered
	case mark != nil:
		return FollowState{Texts: texts}
	case known && inForce.Status == StatusLost:
		return FollowState{Texts: texts}
	default:
		f.Registered = known && inForce.Status == listenerwire.FanoutContextStatusRegistered
	}
	touched := map[string]bool{}
	followed := map[string]bool{}
	for _, head := range effective {
		for _, touch := range head.Change.Topics {
			if touched[touch.Digest] {
				continue
			}
			touched[touch.Digest] = true
			if touch.B {
				followed[touch.Digest] = true
			}
		}
	}
	var base []string
	switch {
	case mark != nil && mark.Lost == listenerwire.CatchupLostStale:
		f.UntouchedUnknown = true
	case mark != nil:
		base = mark.Follows
	case known:
		base = inForce.Follows
	}
	for _, digest := range base {
		if !touched[digest] {
			followed[digest] = true
		}
	}
	f.Followed = slices.Sorted(maps.Keys(followed))
	if f.Registered && scope == nil {
		return FollowState{Texts: texts, HydrationPending: inForce.Unhydrated}
	}
	if f.Registered && inForce.Unhydrated {
		for _, digest := range f.Followed {
			if _, ok := texts[digest]; !ok {
				f.HydrationPending = true
				break
			}
		}
	}
	return f
}

// RetainedState is the state the core holds of a context from the first retained source after at,
// at a start below ENVOY_NOTIFICATIONS' first sequence (R6), with inForce, the state the head key's
// value puts in force, and later, the context's head records the stream holds after at. A head that
// has not changed within the stream's age, whose change no record of later names, is in force from
// the first retained source, its registration's cut and any retirement at at, so a record that
// repeats its change takes no effect. A head whose change a record of later names is unknown from
// the first retained source until that record (ContextState.UnknownUntil): the context is lost, is
// copied nothing and counted context_lost, takes no other record, and that record puts the head in
// force (ApplyHead). The newest head read is at the oldest epoch of later's records, so each of them
// is read in order.
func RetainedState(at uint64, inForce ContextState, later []Source) ContextState {
	st := inForce
	st.Cut = at
	if st.Status == listenerwire.FanoutContextStatusRetired {
		st.RetiredSeq = at
	}
	for _, src := range later {
		rec := src.Context
		if rec == nil || src.Seq <= at {
			continue
		}
		st.Epoch = min(st.Epoch, rec.Epoch)
		if rec.Head != nil && rec.Head.Change.ID == inForce.Change {
			st.Status, st.UnknownUntil = StatusLost, inForce.Change
		}
	}
	return st
}

// ErrDecidedByAuthority refuses DecideAt a repository's event: the authority at the event's own
// position decides it, which the backfill's authority read rebuilds from the records the stream
// keeps, not the follow state alone.
var ErrDecidedByAuthority = errors.New("protocol: a repository's event at an earlier position is decided by the authority at its own position")

// ErrHydrationPending leaves historical eligibility undecided until its mutable reads verify.
var ErrHydrationPending = errors.New("protocol: historical copy eligibility waits for verified context hydration")

// DecideAt decides src, a retained source the partition has passed, by the follow state at its
// position, as a rebuild decides it, and leaves the partition's state as it is: later are the head
// records of the partition's contexts stored after src, in stream order. Each context's state at
// src comes from FollowStateAt, from its records among later and its state in force. A copy goes to
// each context its class reaches whose state at src copies it and whose scope permits it, naming
// the contexts of its session it goes to, and owes no wake; each context whose state at src is
// unknown for src takes no copy and is named in Result.ContextLost, counted context_lost. A
// context, authority or own record copies nothing; a source the source check withholds
// (sourceWithheld) is withheld once, naming no context; a sender notice the decoder refuses and a
// message on a writer's lane its writer did not store (laneRefusal) are copied nowhere, named in
// Result.Unreadable; a repository's event, the merge-state copy among them, is refused with
// ErrDecidedByAuthority.
func (p *Partition) DecideAt(src Source, later []Source) (Result, error) {
	cls := Classify(src.Subject)
	result := Result{Source: src.Position(), Class: cls.Class}
	if cls.Class == ClassGitHub || cls.Class == ClassMergeState {
		return Result{}, ErrDecidedByAuthority
	}
	if cls.Class == ClassSenderNotice && p.sessionPartition(cls.Session) {
		if _, err := rolenotice.DecodeSenderNotice(src.Subject, src.Data); err != nil {
			result.Unreadable = err
			return result, nil
		}
	}
	if err := laneRefusal(src, cls); err != nil && p.sessionPartition(cls.Session) {
		result.Unreadable = err
		return result, nil
	}
	byContext := map[ContextKey][]Source{}
	for _, rec := range later {
		if c := Classify(rec.Subject); c.Class == ClassContextRecord && p.sessionPartition(c.Session) {
			key := ContextKey{Session: c.Session, Context: c.Context}
			byContext[key] = append(byContext[key], rec)
		}
	}
	keys := slices.Clone(p.order)
	for key := range byContext {
		if _, ok := p.state.Contexts[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b ContextKey) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Context, b.Context))
	})
	state := func(key ContextKey) FollowState {
		inForce, known := p.state.Contexts[key]
		return FollowStateAt(src.Seq, inForce, known, byContext[key])
	}
	var recipients []recipient
	hydrationPending := false
	take := func(key ContextKey, f FollowState, copied, unknown bool, project string, notice bool) {
		if f.HydrationPending {
			hydrationPending = true
			return
		}
		switch {
		case unknown:
			result.ContextLost = append(result.ContextLost, key)
		case copied && (notice || p.permitsScope(f.Scope, project, src.Subject, p.visibilityAt(project, src))):
			recipients = append(recipients, recipient{key: key, project: project})
		}
	}
	session := func(notice bool) {
		if !p.sessionPartition(cls.Session) {
			return
		}
		for _, key := range keys {
			if key.Session != cls.Session {
				continue
			}
			f := state(key)
			take(key, f, f.Registered, !f.Known, cls.Project, notice)
		}
	}
	switch cls.Class {
	case ClassAgentInput:
		if p.cfg.AgentInputAfter == nil {
			result.AgentInput = AgentInputBeforeCut
			break
		}
		if cut, ok := mapCut(*p.cfg.AgentInputAfter, src.StreamID, p.cfg.Recovery); !ok || src.Seq <= cut.Seq {
			result.AgentInput = AgentInputBeforeCut
			break
		}
		session(false)
	case ClassAgentInputMalformed:
		result.AgentInput = AgentInputMalformed
	case ClassDirect, ClassProjectlessDirect:
		session(false)
	case ClassSenderNotice:
		session(true)
	case ClassTopic:
		for _, key := range keys {
			f := state(key)
			copied, unknown := f.Takes(src.Subject)
			take(key, f, copied, unknown, cls.Project, false)
		}
	}
	if hydrationPending {
		return Result{}, ErrHydrationPending
	}
	if len(recipients) > 0 {
		if reason := p.sourceWithheld(src); reason != "" {
			result.Withheld = append(result.Withheld, sourceWithholding(src, reason))
			recipients = nil
		}
	}
	stamps := map[string][]string{}
	for _, r := range recipients {
		stamps[r.key.Session] = append(stamps[r.key.Session], r.key.Context)
	}
	for _, r := range recipients {
		mailbox, err := native.SessionMailboxSubject(r.key.Session, r.key.Context)
		if err != nil {
			return Result{}, err
		}
		result.Writes = append(result.Writes, Write{
			Kind: WriteCopy, Session: r.key.Session, Context: r.key.Context, Mailbox: mailbox,
			Source: src.Position(), OriginSubject: src.Subject, OriginProject: r.project,
			SessionContexts: stamps[r.key.Session],
		})
	}
	return result, nil
}

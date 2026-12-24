package marks

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// MarkInput is a mark as the partition decides it at its source position.
type MarkInput struct {
	// Source is the mark: its owner and session from its subject, the rest from its body.
	Source native.MarkSource
	// P is the mark's source position in ENVOY_NOTIFICATIONS.
	P native.MarkPosition
	// Term is the owner's term that a record written now carries.
	Term native.MarkTerm
	// MarkedAt is the stored time of the mark's source.
	MarkedAt time.Time
	// MarksOn is true where the setting is on, the start guard answered and the mark's owner, from
	// its subject, is in ENVOY_FANOUT_OWNER_LANES.
	MarksOn bool
	// Heads is what the reads of the session's live heads found, and HeadsAt the identity and last
	// sequence of KV_envoy_context_records under which they were read.
	Heads   Heads
	HeadsAt native.MarkPosition
	// OwnerEnd is the leader read of the owner's own end key end.<owner>.<sid>.
	OwnerEnd OwnerEnd
	// Pending is the session's pending view.
	Pending Pending
}

// Heads is what the reads of a session's live heads found: Authorities, NoLiveHeadConfirmed,
// HeadsUnknown or HeadsNotRead.
type Heads interface{ isHeads() }

// Authorities holds one authority for each live head.
type Authorities struct{ Live []Authority }

// NoLiveHeadConfirmed is a fenced leader listing that found no live head.
type NoLiveHeadConfirmed struct{}

// HeadsUnknown is a listing or head read that did not answer, answered from a leaderless member, or
// counted a live head the heads view lacks.
type HeadsUnknown struct{}

// HeadsNotRead is a session whose heads no read has listed yet.
type HeadsNotRead struct{}

func (Authorities) isHeads()         {}
func (NoLiveHeadConfirmed) isHeads() {}
func (HeadsUnknown) isHeads()        {}
func (HeadsNotRead) isHeads()        {}

// OwnerEnd is the leader read of the owner's end key: NoEndKey, EndKey, EndKeyUnknown or
// EndKeyNotRead.
type OwnerEnd interface{ isOwnerEnd() }

// NoEndKey is an end key the leader confirms absent.
type NoEndKey struct{}

// EndKey is the end key's value.
type EndKey struct{ native.MarkEnd }

// EndKeyUnknown is a read of the end key that did not answer.
type EndKeyUnknown struct{}

// EndKeyNotRead is an end key no read has made.
type EndKeyNotRead struct{}

func (NoEndKey) isOwnerEnd()      {}
func (EndKey) isOwnerEnd()        {}
func (EndKeyUnknown) isOwnerEnd() {}
func (EndKeyNotRead) isOwnerEnd() {}

// ReadSet is the reads a decision needs before it decides: ReadHeads, ReadOwnerEnd or ReadBoth.
type ReadSet int

const (
	ReadHeads ReadSet = iota + 1
	ReadOwnerEnd
	ReadBoth
)

// MarkDecision is ApplyMark's decision, exactly one of NeedReads, EndMThenRefuse, WriteEndedM,
// WritePendingEnd, Create, Retake, Raise, Take, Reanswer, AnswerStale, AnswerEnded, RefuseOff,
// RefuseNotOwner and NoAnswer.
type MarkDecision interface{ isMarkDecision() }

// NeedReads asks for What and decides nothing: the caller reads and decides again.
type NeedReads struct{ What ReadSet }

// EndMThenRefuse writes the standing record ended (m) at the revision the caller read, stores End
// on the owner's lane, then refuses the mark not_owner.
type EndMThenRefuse struct {
	Write native.MarkRecord
	End   native.EndAnswer
}

// WriteEndedM writes the written-back mark's record ended (m) at Revision, the written-back view's,
// which fences the deposed write, then refuses the mark not_owner.
type WriteEndedM struct {
	Write    native.MarkRecord
	Revision uint64
}

// WritePendingEnd writes the written-back mark's record ended by its owner's stored end at
// Revision, the written-back view's, and answers the mark Ended.
type WritePendingEnd struct {
	Write    native.MarkRecord
	Revision uint64
	Ended    native.MarkEndReport
}

// Create writes a first record, or one over a tombstone.
type Create struct{ Write native.MarkRecord }

// Retake writes a mark over a kept ended record, whose end moves into prior_ends.
type Retake struct{ Write native.MarkRecord }

// Raise writes a later N of the record's owner and binding over its standing record.
type Raise struct{ Write native.MarkRecord }

// Take writes a mark of the record's owner and a higher binding over its standing record, whose end
// (b) has not applied.
type Take struct{ Write native.MarkRecord }

// Reanswer answers the record's own N again and writes nothing.
type Reanswer struct{}

// AnswerStale answers a mark below the standing N.
type AnswerStale struct{ StandingN uint64 }

// AnswerEnded answers the mark ended.
type AnswerEnded struct{ Ended native.MarkEndReport }

// RefuseOff refuses the mark off.
type RefuseOff struct{}

// RefuseNotOwner refuses the mark not_owner.
type RefuseNotOwner struct{}

// NoAnswer sends no answer and writes nothing; the owner's retry of the same N decides the mark.
type NoAnswer struct{}

func (NeedReads) isMarkDecision()       {}
func (EndMThenRefuse) isMarkDecision()  {}
func (WriteEndedM) isMarkDecision()     {}
func (WritePendingEnd) isMarkDecision() {}
func (Create) isMarkDecision()          {}
func (Retake) isMarkDecision()          {}
func (Raise) isMarkDecision()           {}
func (Take) isMarkDecision()            {}
func (Reanswer) isMarkDecision()        {}
func (AnswerStale) isMarkDecision()     {}
func (AnswerEnded) isMarkDecision()     {}
func (RefuseOff) isMarkDecision()       {}
func (RefuseNotOwner) isMarkDecision()  {}
func (NoAnswer) isMarkDecision()        {}

// ApplyMark decides the mark in over cur. Marks off refuses off first; this process's own put in
// flight answers nothing until its outcome; a confirmed absence of live heads is decided before
// every other rule; and a written-back view whose N its owner's end key names is ended by that end.
// Otherwise the record decides: the record's own N answers again, an older N stale, an ended N or
// an older binding ended, a later N of its owner and binding raises it with no owner check, and a
// mark that takes the record (a first record, a retake of an ended one or a take by a newer binding
// of its owner) needs every live context to name its owner, and no end key of its binding at or
// above its N.
func ApplyMark(cur Current, in MarkInput) MarkDecision {
	if !in.MarksOn {
		return RefuseOff{}
	}
	if _, ok := in.Pending.(PendingOwnPut); ok {
		return NoAnswer{}
	}
	wb, pending := in.Pending.(PendingWrittenBack)
	pending = pending && !landed(cur, wb.Mark)
	p := classify(cur, in.Source)
	switch h := in.Heads.(type) {
	case NoLiveHeadConfirmed:
		return withNoLiveHead(cur, in, pending, wb)
	case HeadsUnknown:
		return NoAnswer{}
	case Authorities:
		if len(h.Live) > 0 {
			return withLiveHeads(cur, in, h.Live, p, pending, wb)
		}
	}
	if endNotRead(in.OwnerEnd) && (pending || p.takes()) {
		return NeedReads{What: ReadBoth}
	}
	return NeedReads{What: ReadHeads}
}

func withNoLiveHead(cur Current, in MarkInput, pending bool, wb PendingWrittenBack) MarkDecision {
	if r, ok := cur.(Record); ok && r.Ended == nil {
		rec := ended(r.MarkRecord, native.MarkEndCaseM, r.N, in.P, in.MarkedAt, in.HeadsAt)
		rec.Version, rec.Term = r.Version+1, in.Term
		answer := endAnswer(in.Source.Session, "", native.MarkEndCaseM, r.BindingGeneration, r.N)
		answer.Ended = &native.MarkEndReport{Case: native.MarkEndCaseM, N: r.N}
		return EndMThenRefuse{Write: rec, End: answer}
	}
	if !pending {
		return RefuseNotOwner{}
	}
	if d, ok := pendingEnd(cur, in, wb); ok {
		return d
	}
	rec := ended(pendingRecord(cur, wb.Mark, in.Term), native.MarkEndCaseM, wb.Mark.N, in.P, in.MarkedAt, in.HeadsAt)
	return WriteEndedM{Write: rec, Revision: wb.Revision}
}

func withLiveHeads(cur Current, in MarkInput, live []Authority, p plan, pending bool, wb PendingWrittenBack) MarkDecision {
	if pending {
		if d, ok := pendingEnd(cur, in, wb); ok {
			return d
		}
	}
	switch p.kind {
	case planReanswer:
		return Reanswer{}
	case planStale:
		return AnswerStale{StandingN: p.standingN}
	case planEnded:
		return AnswerEnded{Ended: p.ended}
	case planNotOwner:
		return RefuseNotOwner{}
	}
	src := in.Source
	switch e := in.OwnerEnd.(type) {
	case nil, EndKeyNotRead:
		return NeedReads{What: ReadOwnerEnd}
	case EndKeyUnknown:
		return NoAnswer{}
	case EndKey:
		if e.BindingGeneration == src.BindingGeneration && e.N >= src.N {
			return AnswerEnded{Ended: native.MarkEndReport{Case: e.Kind, N: e.N}}
		}
	}
	if p.kind != planRaise {
		if d := ownerCheck(src.Owner, live); d != nil {
			return d
		}
	}
	rec := markRecord(cur, in, live)
	switch p.kind {
	case planRaise:
		return Raise{Write: rec}
	case planTake:
		return Take{Write: rec}
	case planRetake:
		return Retake{Write: rec}
	}
	return Create{Write: rec}
}

// pendingEnd decides a written-back view whose N its owner's end key names: that end is written at
// the view's revision, so the deposed write cannot land. ok is false where the key names no such
// end.
func pendingEnd(cur Current, in MarkInput, wb PendingWrittenBack) (d MarkDecision, ok bool) {
	switch e := in.OwnerEnd.(type) {
	case nil, EndKeyNotRead:
		return NeedReads{What: ReadOwnerEnd}, true
	case EndKeyUnknown:
		return NoAnswer{}, true
	case EndKey:
		m := wb.Mark
		if m.Owner == in.Source.Owner && e.BindingGeneration == m.BindingGeneration && e.N == m.N {
			rec := ended(pendingRecord(cur, m, in.Term), e.Kind, e.N, in.P, in.MarkedAt, in.HeadsAt)
			return WritePendingEnd{Write: rec, Revision: wb.Revision, Ended: native.MarkEndReport{Case: e.Kind, N: e.N}}, true
		}
	}
	return nil, false
}

func endNotRead(e OwnerEnd) bool {
	switch e.(type) {
	case nil, EndKeyNotRead:
		return true
	}
	return false
}

// landed is whether cur shows the written-back mark m's deposed write landed: a record of m's owner
// at its N and binding, or at a later N.
func landed(cur Current, m native.MarkPending) bool {
	r, ok := cur.(Record)
	return ok && r.Owner == m.Owner && (r.N > m.N || r.N == m.N && r.BindingGeneration == m.BindingGeneration)
}

// ownerCheck refuses a mark that takes the record where a live context is void or names another
// owner or none, and answers nothing where, otherwise, one is unanswered.
func ownerCheck(owner string, live []Authority) MarkDecision {
	for _, a := range live {
		switch x := a.(type) {
		case Void:
			return RefuseNotOwner{}
		case Decoded:
			if x.Owner() != owner {
				return RefuseNotOwner{}
			}
		}
	}
	for _, a := range live {
		if _, ok := a.(Unanswered); ok {
			return NoAnswer{}
		}
	}
	return nil
}

func markRecord(cur Current, in MarkInput, live []Authority) native.MarkRecord {
	src := in.Source
	vis := Visibility(src.Owner, src.BindingGeneration, live)
	rec := native.MarkRecord{
		Owner: src.Owner, Actor: src.Actor, BindingGeneration: src.BindingGeneration, N: src.N, PublicationID: src.PublicationID,
		Lane: native.OwnerWakePrefix + src.Owner, Source: in.P, MarkedAt: in.MarkedAt, Host: src.Host, Title: src.Title,
		StoredVisibility: &vis, Version: nextVersion(cur), Term: in.Term,
	}
	if r, ok := cur.(Record); ok {
		rec.PriorEnds = r.PriorEnds
		if r.Ended != nil {
			rec.PriorEnds = withEntry(r.PriorEnds, endEntry(r.MarkRecord))
		}
	}
	return rec
}

type planKind int

const (
	planCreate planKind = iota
	planRetake
	planRaise
	planTake
	planReanswer
	planStale
	planEnded
	planNotOwner
)

// plan is what the record alone decides of a mark, before its reads.
type plan struct {
	kind      planKind
	standingN uint64
	ended     native.MarkEndReport
}

func (p plan) takes() bool {
	return p.kind <= planTake
}

func classify(cur Current, src native.MarkSource) plan {
	o, g, n := src.Owner, src.BindingGeneration, src.N
	switch c := cur.(type) {
	case Record:
		r := c.MarkRecord
		if r.Ended == nil {
			switch {
			case r.Owner != o:
				return plan{kind: planNotOwner}
			case g == r.BindingGeneration && n == r.N:
				return plan{kind: planReanswer}
			case g == r.BindingGeneration && n < r.N:
				return plan{kind: planStale, standingN: r.N}
			case g == r.BindingGeneration:
				return plan{kind: planRaise}
			case olderBinding(r, o, g):
				return plan{kind: planEnded, ended: olderEnd(r.PriorEnds, o, g, n)}
			case g > r.BindingGeneration:
				return plan{kind: planTake}
			}
			// Generation 0 names no binding that could have ended, so a binding-0 mark below a higher
			// binding of its owner is an older N of the standing mark.
			return plan{kind: planStale, standingN: r.N}
		}
		switch {
		case r.Owner == o && g == r.BindingGeneration && n <= r.Ended.N:
			return plan{kind: planEnded, ended: native.MarkEndReport{Case: r.Ended.Case, N: r.Ended.N}}
		case olderBinding(r, o, g):
			return plan{kind: planEnded, ended: olderEnd(r.PriorEnds, o, g, n)}
		}
		return plan{kind: planRetake}
	case Tombstone:
		t := c.MarkTombstone
		switch {
		case t.Owner == o && g == t.BindingGeneration && n <= t.N:
			return plan{kind: planEnded, ended: native.MarkEndReport{Case: t.Case, N: t.N}}
		case t.Owner == o && g > 0 && g < t.BindingGeneration:
			return plan{kind: planEnded, ended: olderEnd(nil, o, g, n)}
		}
	}
	return plan{kind: planCreate}
}

// olderBinding is whether binding g of owner o, above 0, is below rec's binding or below that of an
// earlier end of o that rec keeps: a new binding starts only after its agent's deletion, so g has
// ended.
func olderBinding(rec native.MarkRecord, o string, g uint64) bool {
	if g == 0 {
		return false
	}
	if rec.Owner == o && g < rec.BindingGeneration {
		return true
	}
	for _, e := range rec.PriorEnds {
		if e.Owner == o && g < e.BindingGeneration {
			return true
		}
	}
	return false
}

// olderEnd is how an older binding's mark of N n is answered ended: by its binding's newest kept
// end, or, where none is kept, with the unkept case at its own N.
func olderEnd(ends []native.MarkPriorEnd, o string, g, n uint64) native.MarkEndReport {
	for _, e := range slices.Backward(ends) {
		if e.Owner == o && e.BindingGeneration == g {
			return native.MarkEndReport{Case: e.Case, N: e.N}
		}
	}
	return native.MarkEndReport{Case: unkeptEndCase, N: n}
}

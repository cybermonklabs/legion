package marks

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// EndSource is where an end came from: OwnerKey, OperatorKey, Retire or OwnRetirement.
type EndSource interface{ isEndSource() }

// OwnerKey is the owner's end key end.<owner>.<sid>.
type OwnerKey struct {
	Owner string
	End   native.MarkEnd
}

// OperatorKey is the operator's end key end.<owner>.<sid>.op.
type OperatorKey struct {
	Owner string
	End   native.MarkEnd
}

// Retire is the move back's retire: an end (m) of the standing mark.
type Retire struct{}

// OwnRetirement is the session's own stored retirement of the mark's contexts: an end (c) of the
// standing mark.
type OwnRetirement struct{}

func (OwnerKey) isEndSource()      {}
func (OperatorKey) isEndSource()   {}
func (Retire) isEndSource()        {}
func (OwnRetirement) isEndSource() {}

// Wire is a stored context head's wire status: WireRegistered or WireRetired.
type Wire int

const (
	WireRegistered Wire = iota + 1
	WireRetired
)

// StoredHead is a session's stored context head as an end reads it, apart from the core's
// forwarding status: its revision, its raw wire status, whether it keeps a loss mark, and its
// authority.
type StoredHead struct {
	Context   string
	Revision  uint64
	Wire      Wire
	Lost      bool
	Authority Authority
}

// EndInput is an end as the partition applies it.
type EndInput struct {
	Session string
	Source  EndSource
	// At is the end's application time and Position the source position it applies at.
	At       time.Time
	Position native.MarkPosition
	// Term is the owner's term that a record written now carries.
	Term native.MarkTerm
	// Heads are the session's stored context heads, read under HeadsAt, KV_envoy_context_records'
	// identity and last sequence.
	Heads   []StoredHead
	HeadsAt native.MarkPosition
	Pending Pending
	// Answered is whether the end's answered key names this end key's sequence under
	// envoy_session_ends' current identity.
	Answered bool
}

// Retirement is a request to retire Context, whose head the end read at Revision.
type Retirement struct {
	Context  string
	Revision uint64
}

// EndDecision is ApplyEnd's decision: Wait or an EndAct.
type EndDecision interface{ isEndDecision() }

// Wait applies nothing: the end stays in the retry list.
type Wait struct{}

// EndAct is an end's application.
type EndAct struct {
	// Write is the record the end writes, nil where it writes none. Where EndsPending, the write
	// expects Revision, the written-back view's, and ends that view.
	Write       *native.MarkRecord
	Revision    uint64
	EndsPending bool
	// Answer is the end's answer, nil where it has none yet (AnswerAfterHeld) or none at all.
	Answer *native.EndAnswer
	// Requests are the retirements the end owes; Held, the unanswered contexts read again until
	// they answer, each of which could still be the end's.
	Requests []Retirement
	Held     []string
	// AnswerAfterHeld holds the answer of an end that ends no record until Held have answered.
	AnswerAfterHeld bool
}

func (Wait) isEndDecision()   {}
func (EndAct) isEndDecision() {}

// ApplyEnd decides the end in over cur. This process's put in flight and an unsettled copy hold
// every end; a written-back view holds every end but its mark's own and retire, which it applies
// at the view's revision. Otherwise an end of the record's owner and binding at or above its N ends
// it at once, whatever the authorities read; a replay owes again only the retirements its snapshot
// names; an older binding's end (b) applies beside the take that gave its record to a newer
// binding; and every other end writes nothing and answers the record's state.
func ApplyEnd(cur Current, in EndInput) EndDecision {
	switch p := in.Pending.(type) {
	case PendingOwnPut, ReconcileUnsettled:
		return Wait{}
	case PendingWrittenBack:
		if !landed(cur, p.Mark) {
			return underWriteBack(cur, in, p)
		}
	}
	r, ok := cur.(Record)
	e, named := endOf(in, r.MarkRecord, ok && r.Ended == nil)
	if !named {
		return EndAct{}
	}
	switch c := cur.(type) {
	case Record:
		if c.Ended == nil {
			return atStanding(cur, c.MarkRecord, in, e)
		}
		return atEnded(cur, c.MarkRecord, in, e)
	case Tombstone:
		a := e.reply(in.Session)
		a.Removed = &native.EndRemoved{BindingGeneration: c.BindingGeneration, N: c.N}
		return EndAct{Answer: a}
	}
	a := e.reply(in.Session)
	a.Absent = true
	return EndAct{Answer: a}
}

// end is an end as ApplyEnd weighs it: its case, the owner, binding and N it ends, and the key its
// answer echoes, empty for an end (c) or (m), which has none.
type end struct {
	endCase string
	owner   string
	binding uint64
	n       uint64
	key     string
}

// endOf is the end in names: an end key's own, or retire's end (m) and the own retirement's end
// (c) of rec, which name no end where rec is no standing mark.
func endOf(in EndInput, rec native.MarkRecord, standing bool) (e end, named bool) {
	switch s := in.Source.(type) {
	case OwnerKey:
		return keyed(s.Owner, s.End, endKeyName(s.Owner, in.Session, false)), true
	case OperatorKey:
		return keyed(s.Owner, s.End, endKeyName(s.Owner, in.Session, true)), true
	case Retire:
		return unkeyed(rec, native.MarkEndCaseM), standing
	case OwnRetirement:
		return unkeyed(rec, native.MarkEndCaseC), standing
	}
	return end{}, false
}

func keyed(owner string, k native.MarkEnd, key string) end {
	return end{endCase: k.Kind, owner: owner, binding: k.BindingGeneration, n: k.N, key: key}
}

func unkeyed(rec native.MarkRecord, endCase string) end {
	return end{endCase: endCase, owner: rec.Owner, binding: rec.BindingGeneration, n: rec.N}
}

func endKeyName(owner, sid string, operator bool) string {
	key := native.EndKeyPrefix + owner + "." + sid
	if operator {
		key += native.EndOperatorSuffix
	}
	return key
}

// reply is e's answer with no state yet: its echo of the request.
func (e end) reply(sid string) *native.EndAnswer {
	a := endAnswer(sid, e.key, e.endCase, e.binding, e.n)
	return &a
}

// underWriteBack decides an end under a written-back view whose deposed write has not landed:
// retire, and an end of the written-back mark's owner, binding and N, write the record ended at the
// view's revision, which fences the deposed write, and end the view; every other end waits.
func underWriteBack(cur Current, in EndInput, wb PendingWrittenBack) EndDecision {
	m := wb.Mark
	rec := pendingRecord(cur, m, in.Term)
	var e end
	switch in.Source.(type) {
	case OwnRetirement:
		return Wait{}
	case Retire:
		if r, ok := cur.(Record); ok && r.Ended == nil {
			rec = r.MarkRecord
		}
		e = unkeyed(rec, native.MarkEndCaseM)
	default:
		e, _ = endOf(in, rec, false)
		if e.owner != m.Owner || e.binding != m.BindingGeneration || e.n != m.N {
			return Wait{}
		}
	}
	act := endsRecord(cur, rec, in, e)
	act.Revision, act.EndsPending = wb.Revision, true
	return act
}

func atStanding(cur Current, r native.MarkRecord, in EndInput, e end) EndAct {
	mine := e.owner == r.Owner
	if mine && e.binding == r.BindingGeneration && e.n >= r.N {
		return endsRecord(cur, r, in, e)
	}
	beside := mine && e.endCase == native.MarkEndCaseB && e.binding < r.BindingGeneration
	if entry, ok := entryOf(r.PriorEnds, e); ok {
		if beside {
			return besideAnswer(r, in, e, entry.Snapshot)
		}
		return endedAct(in, e, native.MarkEndReport{Case: entry.Case, N: entry.N}, entry.Snapshot)
	}
	if beside {
		return besideTake(r, in, e)
	}
	stale := e.reply(in.Session)
	stale.Stale = &native.MarkStale{StandingN: r.N}
	if !mine || e.endCase != native.MarkEndCaseB {
		return EndAct{Answer: stale}
	}
	// An end (b) that ends no record still retires its binding's contexts.
	requests, held := owed(in, e, in.HeadsAt)
	switch {
	case len(held) > 0:
		return EndAct{Requests: requests, Held: held, AnswerAfterHeld: true}
	case len(requests) > 0:
		a := e.reply(in.Session)
		a.Standing = &native.EndStanding{N: r.N}
		return EndAct{Answer: a, Requests: requests}
	}
	return EndAct{Answer: stale}
}

// besideTake applies an older binding's end (b) to the standing mark that a take gave a newer
// binding before that end applied: the mark stands and keeps the end's entry, whose snapshot's
// contexts it owes the retirement of, and the end is answered as besideAnswer finds its binding's
// contexts. A replay whose entry is gone retires nothing.
func besideTake(r native.MarkRecord, in EndInput, e end) EndAct {
	act := besideAnswer(r, in, e, in.HeadsAt)
	if in.Answered {
		act.Requests = nil
		if act.Answer != nil {
			act.Held = nil
		}
		return act
	}
	w := r
	w.PriorEnds = withEntry(r.PriorEnds, native.MarkPriorEnd{Owner: e.owner, BindingGeneration: e.binding, Case: e.endCase, N: e.n, Snapshot: in.HeadsAt, At: in.At})
	w.Version, w.Term = r.Version+1, in.Term
	act.Write = &w
	return act
}

// besideAnswer is the answer of an older binding's end (b) beside a take, which ends no record:
// ended (b) where a decoded context of its binding stands within snap, with the retirements it owes
// and its unanswered contexts held; no answer while, with none decoded, an unanswered context could
// still be one, held on the end's retry list; and stale where neither stands.
func besideAnswer(r native.MarkRecord, in EndInput, e end, snap native.MarkPosition) EndAct {
	requests, held := owed(in, e, snap)
	switch {
	case len(requests) > 0:
		a := e.reply(in.Session)
		a.Ended = &native.MarkEndReport{Case: e.endCase, N: e.n}
		return EndAct{Answer: a, Requests: requests, Held: held}
	case len(held) > 0:
		return EndAct{Held: held, AnswerAfterHeld: true}
	}
	a := e.reply(in.Session)
	a.Stale = &native.MarkStale{StandingN: r.N}
	return EndAct{Answer: a}
}

// atEnded decides an end over an ended record: its own end is a replay, an end (b) at or above the
// N of an end (a) of its binding replaces that end, and an entry's end is a replay of that entry.
func atEnded(cur Current, r native.MarkRecord, in EndInput, e end) EndAct {
	x := r.Ended
	if e.owner == r.Owner && e.binding == r.BindingGeneration {
		switch {
		case e.endCase == x.Case && e.n == x.N:
			return endedAct(in, e, native.MarkEndReport{Case: x.Case, N: x.N}, x.Snapshot)
		case e.endCase == native.MarkEndCaseB && x.Case == native.MarkEndCaseA && e.n >= x.N:
			return endsRecord(cur, r, in, e)
		}
	}
	if entry, ok := entryOf(r.PriorEnds, e); ok {
		return endedAct(in, e, native.MarkEndReport{Case: entry.Case, N: entry.N}, entry.Snapshot)
	}
	a := e.reply(in.Session)
	a.Ended = &native.MarkEndReport{Case: x.Case, N: x.N}
	return EndAct{Answer: a}
}

// endsRecord writes rec, the record over cur, ended by e at its N over the heads' snapshot.
func endsRecord(cur Current, rec native.MarkRecord, in EndInput, e end) EndAct {
	w := ended(rec, e.endCase, e.n, in.Position, in.At, in.HeadsAt)
	w.Version, w.Term = nextVersion(cur), in.Term
	act := endedAct(in, e, native.MarkEndReport{Case: e.endCase, N: e.n}, in.HeadsAt)
	act.Write = &w
	return act
}

// endedAct answers e ended as report and owes, for an end (b), the retirements of its binding's
// contexts within snap.
func endedAct(in EndInput, e end, report native.MarkEndReport, snap native.MarkPosition) EndAct {
	a := e.reply(in.Session)
	a.Ended = &report
	act := EndAct{Answer: a}
	if e.endCase == native.MarkEndCaseB {
		act.Requests, act.Held = owed(in, e, snap)
	}
	return act
}

// entryOf is the entry of prior_ends that holds e, whose end applied before.
func entryOf(ends []native.MarkPriorEnd, e end) (native.MarkPriorEnd, bool) {
	for _, x := range ends {
		if x.Owner == e.owner && x.BindingGeneration == e.binding && x.Case == e.endCase && x.N == e.n {
			return x, true
		}
	}
	return native.MarkPriorEnd{}, false
}

// owed is what an end (b) of e's owner and binding owes over the stored heads within snap, the
// identity and last sequence of KV_envoy_context_records that its first application read, so a
// context registered after it is never retired: a retirement for each wire-registered context
// whose decoded authority names them, one that keeps Lost included, and a read again of each
// unanswered one, which could still name them. A void context names no binding.
func owed(in EndInput, e end, snap native.MarkPosition) (requests []Retirement, held []string) {
	for _, h := range in.Heads {
		if h.Wire != WireRegistered {
			continue
		}
		if in.HeadsAt.StreamID != snap.StreamID || h.Revision > snap.Seq {
			continue
		}
		switch a := h.Authority.(type) {
		case Decoded:
			if a.Owner() == e.owner && a.BindingGeneration() == e.binding {
				requests = append(requests, Retirement{Context: h.Context, Revision: h.Revision})
			}
		case Unanswered:
			held = append(held, h.Context)
		}
	}
	return requests, held
}

package reuse

import (
	"maps"
	"slices"
	"time"
)

// Answers gives the answer of now to a question. A question the set does not name is absent, and a
// nil set names none.
type Answers interface {
	Answer(Question) Answer
}

// AnswerMap is the answer set a map of questions gives.
type AnswerMap map[Question]Answer

// Answer implements Answers. A question the map does not name is absent.
func (m AnswerMap) Answer(q Question) Answer {
	if a, ok := m[q]; ok {
		return a
	}
	return Answer{Absent: true}
}

// Trust says whose records may be reused. A nil trust trusts no writer.
type Trust interface {
	Trusted(writer string) bool
}

// TrustedWriters is the trust a list of writers gives.
type TrustedWriters []string

// Trusted implements Trust.
func (w TrustedWriters) Trusted(writer string) bool {
	return slices.Contains(w, writer)
}

// FullRunMaxAge is how old the newest complete full run may be before a stored pass of a single
// test is refused. It bounds reuse of a test's pass alone: a module build, a pipeline stage and an
// analysis step name what they read, so no full run stands behind them.
const FullRunMaxAge = 8 * 24 * time.Hour

// Freshness is what the full runs say when the decision is made. Newest is the newest complete full
// run, zero when there is none.
type Freshness struct {
	Newest   time.Time
	Complete bool
	Now      time.Time
}

func (f Freshness) inside() bool {
	if !f.Complete || f.Newest.IsZero() || f.Now.IsZero() {
		return false
	}
	age := f.Now.Sub(f.Newest)
	return age >= 0 && age <= FullRunMaxAge
}

// Reason says why a unit reused a record or ran.
type Reason string

// The reasons a decision gives.
const (
	ReasonReused        Reason = "reused"
	ReasonNoRecord      Reason = "no record"
	ReasonIncomplete    Reason = "the record is not complete"
	ReasonAnswerDiffers Reason = "an answer differs"
	ReasonUntrusted     Reason = "the writer is not trusted"
	ReasonInvalidated   Reason = "the record is invalidated"
	ReasonOtherUnit     Reason = "the record is of another unit"
	ReasonUnreadable    Reason = "a record of the unit could not be read"
	ReasonNoFullRun     Reason = "no complete full run inside the limit"
)

// Request is everything a decision reads.
type Request struct {
	Unit      Unit
	Records   RecordSet
	Answers   Answers
	Trust     Trust
	Invalid   Invalidations
	Freshness Freshness
}

// RecordVerdict is what the decision made of one record. Question, Recorded and Now name the first
// question whose answer moved, and are set for ReasonAnswerDiffers alone.
type RecordVerdict struct {
	ID       RecordID  `json:"id"`
	Reason   Reason    `json:"reason"`
	Question *Question `json:"question,omitempty"`
	Recorded Answer    `json:"recorded,omitempty"`
	Now      Answer    `json:"now,omitempty"`
}

// Decision is what one unit does, and why. Record is the record reused, and nil when the unit runs.
// Verdicts holds one verdict for each record the decision considered, in store order.
type Decision struct {
	Unit     Unit            `json:"unit"`
	Reuse    bool            `json:"reuse"`
	Record   *Record         `json:"record,omitempty"`
	Reason   Reason          `json:"reason"`
	Verdicts []RecordVerdict `json:"verdicts,omitempty"`
}

// Decide reuses the first record of the unit that is complete, written by a trusted writer, not
// invalidated, and whose every recorded question has the same answer now. A stored pass of a test
// is refused while no complete full run is inside FullRunMaxAge. A record of another unit is passed
// by; a record the decision cannot read, whether the store said so or its content left its
// identity, runs the unit and examines no record.
//
// Decide copies the request into a snapshot before it calls back into the caller at all — the
// unit, the records, the invalidation list and the freshness — and reads the caller's request no
// more, so a Trust or an Answers that edits those values changes nothing the decision goes on to
// read. Resolving trust is itself a callback, so it comes after every copy: Decide asks the
// trust of each distinct writer exactly once, all of them before its first question, and judges
// by those answers alone. It cannot freeze a Trust that changes its own mind: a provider asked
// about one writer may move its answer for another, and the decision takes each writer's answer
// as it stood when that writer was asked, in record order. It does not copy the answers: it asks
// each question when it first needs the answer, not before, and remembers that answer for the
// rest of the decision. The unit a decision reports is the unit of the record it reused. A Trust
// or an Answers that is a non-nil interface holding a nil pointer is the caller's error: Decide
// calls its methods as they are, and one that cannot take a nil receiver panics.
func Decide(req Request) Decision {
	snap := snapshotOf(req)
	decision := Decision{Unit: snap.unit}
	if snap.unreadable || slices.ContainsFunc(snap.records, damaged) {
		decision.Reason = ReasonUnreadable
		return decision
	}
	if len(snap.records) == 0 {
		decision.Reason = ReasonNoRecord
		return decision
	}
	for i := range snap.records {
		verdict := judge(snap.records[i], snap)
		decision.Verdicts = append(decision.Verdicts, verdict)
		if verdict.Reason == ReasonReused {
			decision.Reuse = true
			decision.Record = &snap.records[i]
			decision.Reason = ReasonReused
			return decision
		}
	}
	decision.Reason = decision.Verdicts[0].Reason
	return decision
}

type snapshot struct {
	unit       Unit
	records    []Record
	unreadable bool
	answers    Answers
	trusted    map[string]bool
	invalid    Invalidations
	freshness  Freshness
}

func snapshotOf(req Request) snapshot {
	snap := snapshot{
		unit:       req.Unit.clone(),
		records:    clonedRecords(req.Records.Records()),
		unreadable: len(req.Records.Unreadable()) > 0,
		answers:    &askedOnce{from: req.Answers},
		invalid:    maps.Clone(req.Invalid),
		freshness:  req.Freshness,
	}
	snap.trusted = trustedWriters(req.Trust, snap.records)
	return snap
}

func trustedWriters(trust Trust, records []Record) map[string]bool {
	trusted := make(map[string]bool, len(records))
	for _, rec := range records {
		if _, asked := trusted[rec.Writer]; asked {
			continue
		}
		trusted[rec.Writer] = trust != nil && trust.Trusted(rec.Writer)
	}
	return trusted
}

func clonedRecords(records []Record) []Record {
	cloned := make([]Record, len(records))
	for i, rec := range records {
		cloned[i] = rec.clone()
	}
	return cloned
}

func damaged(rec Record) bool { return rec.Valid() != nil }

type askedOnce struct {
	from  Answers
	asked map[Question]Answer
}

func (a *askedOnce) Answer(q Question) Answer {
	if answer, ok := a.asked[q]; ok {
		return answer
	}
	answer := Answer{Absent: true}
	if a.from != nil {
		answer = a.from.Answer(q)
	}
	if a.asked == nil {
		a.asked = map[Question]Answer{}
	}
	a.asked[q] = answer
	return answer
}

func judge(rec Record, snap snapshot) RecordVerdict {
	verdict := RecordVerdict{ID: rec.ID}
	switch {
	case !sameUnit(rec.Unit, snap.unit):
		verdict.Reason = ReasonOtherUnit
	case !rec.Complete:
		verdict.Reason = ReasonIncomplete
	case needsAFullRun(rec) && !snap.freshness.inside():
		verdict.Reason = ReasonNoFullRun
	case !snap.trusted[rec.Writer]:
		verdict.Reason = ReasonUntrusted
	case snap.invalid.Has(rec.ID):
		verdict.Reason = ReasonInvalidated
	default:
		moved, now, differs := firstDifference(rec, snap)
		if !differs {
			verdict.Reason = ReasonReused
			break
		}
		question := moved.Question
		verdict.Reason = ReasonAnswerDiffers
		verdict.Question = &question
		verdict.Recorded = moved.Answer
		verdict.Now = now
	}
	return verdict
}

func needsAFullRun(rec Record) bool {
	return rec.Unit.Kind == UnitTest && rec.Result.Kind == ResultPass
}

func sameUnit(a, b Unit) bool {
	return a.Kind == b.Kind && slices.Equal(a.Name, b.Name)
}

func firstDifference(rec Record, snap snapshot) (Read, Answer, bool) {
	for _, read := range rec.Reads {
		if now := snap.answers.Answer(read.Question); !read.Answer.Equal(now) {
			return read, now, true
		}
	}
	return Read{}, Answer{}, false
}

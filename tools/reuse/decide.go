package reuse

import (
	"slices"
	"time"
)

// Answers gives the answer of now to a question. A question the set does not name is absent.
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

// Trust says whose records may be reused.
type Trust interface {
	Trusted(writer string) bool
}

// TrustedWriters is the trust a list of writers gives.
type TrustedWriters []string

// Trusted implements Trust.
func (w TrustedWriters) Trusted(writer string) bool {
	return slices.Contains(w, writer)
}

type everyWriter struct{}

func (everyWriter) Trusted(string) bool { return true }

// AllTrusted returns a trust that trusts every writer. It isolates the record rule from the trust
// gate, as the difference test against the proof does.
func AllTrusted() Trust { return everyWriter{} }

// FullRunMaxAge is how old the newest complete full run may be before a stored pass of a single
// unit is refused.
const FullRunMaxAge = 8 * 24 * time.Hour

// Freshness is what the full runs say when the decision is made. Newest is the newest complete full
// run, zero when there is none; MaxAge of zero means FullRunMaxAge.
type Freshness struct {
	Newest   time.Time
	Complete bool
	Now      time.Time
	MaxAge   time.Duration
}

// FreshRun returns the freshness of a run made beside a complete full run of the same moment.
func FreshRun(now time.Time) Freshness {
	return Freshness{Newest: now, Complete: true, Now: now}
}

func (f Freshness) inside() bool {
	if !f.Complete || f.Newest.IsZero() {
		return false
	}
	limit := f.MaxAge
	if limit == 0 {
		limit = FullRunMaxAge
	}
	return f.Now.Sub(f.Newest) <= limit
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
// invalidated, and whose every recorded question has the same answer now. A unit whose store holds
// a record it could not read runs, and so does one deciding while no complete full run is inside
// the limit: neither examines a record.
func Decide(req Request) Decision {
	decision := Decision{Unit: req.Unit}
	if !req.Freshness.inside() {
		decision.Reason = ReasonNoFullRun
		return decision
	}
	if len(req.Records.Unreadable()) > 0 {
		decision.Reason = ReasonUnreadable
		return decision
	}
	records := req.Records.Records()
	if len(records) == 0 {
		decision.Reason = ReasonNoRecord
		return decision
	}
	for _, rec := range records {
		verdict := judge(rec, req)
		decision.Verdicts = append(decision.Verdicts, verdict)
		if verdict.Reason == ReasonReused {
			reused := rec
			decision.Reuse = true
			decision.Record = &reused
			decision.Reason = ReasonReused
			return decision
		}
	}
	decision.Reason = decision.Verdicts[0].Reason
	return decision
}

func judge(rec Record, req Request) RecordVerdict {
	verdict := RecordVerdict{ID: rec.ID}
	switch {
	case !rec.Complete:
		verdict.Reason = ReasonIncomplete
	case !req.Trust.Trusted(rec.Writer):
		verdict.Reason = ReasonUntrusted
	case req.Invalid.Has(rec.ID):
		verdict.Reason = ReasonInvalidated
	default:
		for _, read := range rec.Reads {
			now := req.Answers.Answer(read.Question)
			if read.Answer.Equal(now) {
				continue
			}
			question := read.Question
			verdict.Reason = ReasonAnswerDiffers
			verdict.Question = &question
			verdict.Recorded = read.Answer
			verdict.Now = now
			return verdict
		}
		verdict.Reason = ReasonReused
	}
	return verdict
}

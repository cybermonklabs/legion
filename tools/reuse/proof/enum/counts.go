package enum

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/tools/reuse"
)

// The least number of cases a comparison needs, and of each class.
const (
	CaseFloor  = 10000
	ClassFloor = 1000
)

// RequiredClasses are the classes of case that each need ClassFloor cases.
var RequiredClasses = []string{"reused", "answer-differs", "incomplete", "no-record", "no-record-of-the-unit"}

// RequiredCombos are the combinations of which each must occur.
var RequiredCombos = []string{
	"several-records",
	"several-records-of-one-unit",
	"several-recorded-reads",
	"incomplete-before-holds",
	"stale-before-holds",
	"differ-at-the-first-read",
	"differ-at-a-middle-read",
	"differ-at-the-last-read",
	"match-first-of-several",
	"match-middle-of-several",
	"match-last-of-several",
	"two-holding-records-differ",
	"foreign-name-would-win",
	"foreign-name-of-the-same-length-would-win",
	"foreign-kind-would-win",
	"kind-test",
	"kind-module-build",
	"kind-pipeline-stage",
	"kind-analysis-step",
	"result-value",
	"result-failure",
	"no-record",
	"absent-answer",
	"absent-read-now-answered",
}

// RequiredReasons are the reasons a decision can give, each of which must occur.
var RequiredReasons = []reuse.Reason{
	reuse.ReasonReused,
	reuse.ReasonNoRecord,
	reuse.ReasonIncomplete,
	reuse.ReasonAnswerDiffers,
	reuse.ReasonUntrusted,
	reuse.ReasonInvalidated,
	reuse.ReasonOtherUnit,
	reuse.ReasonUnreadable,
	reuse.ReasonNoFullRun,
}

// ErrIncomplete says the cases that were made cannot settle whether the decision is right.
var ErrIncomplete = errors.New("incomplete")

// Counts is how many cases there were of each class, combination and reason. Each is read from the
// request the shipped decision receives, never from a label.
type Counts struct {
	Cases   int
	Classes map[string]int
	Combos  map[string]int
	Reasons map[reuse.Reason]int
	Fault   error
}

// NewCounts returns the counts of no case.
func NewCounts() *Counts {
	return &Counts{Classes: map[string]int{}, Combos: map[string]int{}, Reasons: map[reuse.Reason]int{}}
}

// Count adds the class and the combinations of one request.
func (c *Counts) Count(w *Walker, req reuse.Request) {
	c.Cases++
	c.Classes[w.class(req)]++
	for combo := range w.combos(req) {
		c.Combos[combo]++
	}
}

// Decided adds the reason one decision gave. Counts that never saw a decision reach no reason,
// and Check names every one of them.
func (c *Counts) Decided(decision reuse.Decision) {
	c.Reasons[decision.Reason]++
}

// Check fails with ErrIncomplete, naming every gap, when the counts miss a floor or a combination,
// or when a reason of a decision never occurred.
func (c *Counts) Check() error {
	var gaps []error
	if c.Cases < CaseFloor {
		gaps = append(gaps, fmt.Errorf("%w: %d cases, under the floor of %d", ErrIncomplete, c.Cases, CaseFloor))
	}
	for _, class := range RequiredClasses {
		if c.Classes[class] < ClassFloor {
			gaps = append(gaps, fmt.Errorf("%w: class %q has %d cases, under the floor of %d", ErrIncomplete, class, c.Classes[class], ClassFloor))
		}
	}
	for _, combo := range RequiredCombos {
		if c.Combos[combo] == 0 {
			gaps = append(gaps, fmt.Errorf("%w: combination %q never occurred", ErrIncomplete, combo))
		}
	}
	for _, reason := range RequiredReasons {
		if c.Reasons[reason] == 0 {
			gaps = append(gaps, fmt.Errorf("%w: reason %q never occurred", ErrIncomplete, reason))
		}
	}
	return errors.Join(gaps...)
}

func (w *Walker) class(req reuse.Request) string {
	if !w.readable(req) {
		return "unreadable"
	}
	own := slices.ContainsFunc(req.Records.Records(), func(rec reuse.Record) bool { return sameUnit(rec.Unit, req.Unit) })
	presented := w.presented(req)
	switch {
	case len(req.Records.Records()) == 0:
		return "no-record"
	case !own:
		return "no-record-of-the-unit"
	case len(presented) == 0:
		return "gated"
	case winner(req, presented) >= 0:
		return "reused"
	case slices.ContainsFunc(presented, func(rec reuse.Record) bool { return rec.Complete }):
		return "answer-differs"
	default:
		return "incomplete"
	}
}

func (w *Walker) combos(req reuse.Request) map[string]bool {
	found := map[string]bool{}
	if !w.readable(req) {
		return found
	}
	presented := w.presented(req)
	chosen := winner(req, presented)
	found["no-record"] = w.class(req) == "no-record"
	if rec, foreign := w.foreignWouldWin(req); foreign {
		switch {
		case rec.Unit.Kind != req.Unit.Kind:
			found["foreign-kind-would-win"] = true
		default:
			found["foreign-name-would-win"] = true
			found["foreign-name-of-the-same-length-would-win"] = len(rec.Unit.Name) == len(req.Unit.Name)
		}
	}
	runs := map[string]bool{}
	for i, rec := range presented {
		runs[rec.Run] = true
		found["kind-"+string(req.Unit.Kind)] = true
		found["result-"+string(rec.Result.Kind)] = true
		if chosen >= 0 && i > chosen {
			if rec.Complete && movedAt(req, rec) < 0 && rec.Result != presented[chosen].Result {
				found["two-holding-records-differ"] = true
			}
			continue
		}
		if len(rec.Reads) >= 2 {
			found["several-recorded-reads"] = true
		}
		for _, read := range rec.Reads {
			if read.Answer.Absent {
				found["absent-answer"] = true
				if token(answerNow(req, read.Question)) != "absent" {
					found["absent-read-now-answered"] = true
				}
			}
		}
		if at := movedAt(req, rec); at >= 0 {
			found["differ-at-"+position(at, len(rec.Reads), "the-first-read", "a-middle-read", "the-last-read")] = true
		}
		if chosen >= 0 && i < chosen {
			if rec.Complete {
				found["stale-before-holds"] = true
			} else {
				found["incomplete-before-holds"] = true
			}
		}
	}
	if len(presented) >= 2 {
		found["several-records"] = true
		if len(runs) == len(presented) {
			found["several-records-of-one-unit"] = true
		}
		if chosen >= 0 {
			found["match-"+position(chosen, len(presented), "first", "middle", "last")+"-of-several"] = true
		}
	}
	for combo, holds := range found {
		if !holds {
			delete(found, combo)
		}
	}
	return found
}

func (w *Walker) foreignWouldWin(req reuse.Request) (reuse.Record, bool) {
	for _, rec := range req.Records.Records() {
		if !w.eligibleApartFromUnit(req, rec) || !rec.Complete || movedAt(req, rec) >= 0 {
			continue
		}
		return rec, !sameUnit(rec.Unit, req.Unit)
	}
	return reuse.Record{}, false
}

func position(at, length int, first, middle, last string) string {
	switch at {
	case 0:
		return first
	case length - 1:
		return last
	default:
		return middle
	}
}

func winner(req reuse.Request, records []reuse.Record) int {
	return slices.IndexFunc(records, func(rec reuse.Record) bool { return rec.Complete && movedAt(req, rec) < 0 })
}

func movedAt(req reuse.Request, rec reuse.Record) int {
	return slices.IndexFunc(rec.Reads, func(read reuse.Read) bool {
		return token(read.Answer) != token(answerNow(req, read.Question))
	})
}

func answerNow(req reuse.Request, q reuse.Question) reuse.Answer {
	if a, ok := worldOf(req)[q]; ok {
		return a
	}
	return reuse.Answer{Absent: true}
}

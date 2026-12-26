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
var RequiredClasses = []string{classReused, classDiffers, classIncomplete, "no-record", "no-record-of-the-unit"}

// NoRecordSent is the class of a line that holds no record. The line does not say why it holds
// none; its request does.
const NoRecordSent = "no-record-sent"

const (
	classReused     = "reused"
	classDiffers    = "answer-differs"
	classIncomplete = "incomplete"
)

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

// RequiredReasons are the reasons a decision can give, each of which a comparison of the whole
// bound must have answered at least once.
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

// Counts is how many cases there were of each class and combination. Each is read from the
// request the shipped decision receives, never from a label.
type Counts struct {
	Cases   int
	Classes map[string]int
	Combos  map[string]int

	found map[string]bool
}

// NewCounts returns the counts of no case.
func NewCounts() *Counts {
	return &Counts{
		Classes: map[string]int{},
		Combos:  map[string]int{},
		found:   map[string]bool{},
	}
}

// Count adds the class and the combinations of one request.
func (c *Counts) Count(w *Walker, req reuse.Request) {
	c.Cases++
	class := w.Class(req)
	c.Classes[class]++
	clear(c.found)
	w.combos(req, class, c.found)
	for combo := range c.found {
		c.Combos[combo]++
	}
}

// CheckReasons fails with ErrIncomplete, naming each reason a comparison never answered. A
// comparison decides the requests of its partition, so the reasons are counted there and not here.
func CheckReasons(reasons map[reuse.Reason]int) error {
	var gaps []error
	for _, reason := range RequiredReasons {
		if reasons[reason] == 0 {
			gaps = append(gaps, fmt.Errorf("%w: reason %q never occurred", ErrIncomplete, reason))
		}
	}
	return errors.Join(gaps...)
}

// Check fails with ErrIncomplete, naming every gap, when the counts miss the floor of cases, the
// floor of a class, or a combination.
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
	return errors.Join(gaps...)
}

// Class is the class of case a request makes, read from the request alone and from no decision
// the shipped code gave it.
func (w *Walker) Class(req reuse.Request) string {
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
		return classReused
	case slices.ContainsFunc(presented, func(rec reuse.Record) bool { return rec.Complete }):
		return classDiffers
	default:
		return classIncomplete
	}
}

func (w *Walker) combos(req reuse.Request, class string, found map[string]bool) {
	if !w.readable(req) {
		return
	}
	presented := w.presented(req)
	chosen := winner(req, presented)
	found["no-record"] = class == "no-record"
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
				if !answerNow(req, read.Question).Absent {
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
		return !sameAnswer(read.Answer, answerNow(req, read.Question))
	})
}

func answerNow(req reuse.Request, q reuse.Question) reuse.Answer {
	if a, ok := worldOf(req)[q]; ok {
		return a
	}
	return reuse.Answer{Absent: true}
}

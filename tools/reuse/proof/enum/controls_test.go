package enum

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
)

var errAskedTheProof = errors.New("the comparison came to the proved rule")

func compareWith(t *testing.T, planted func(w *Walker, using *instruments)) error {
	t.Helper()
	walker, err := New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	using := instruments{line: walker.Line, decide: reuse.Decide}
	planted(walker, &using)
	_, err = walker.compare(using, WholeBound, nil, func([]string) ([]Outcome, error) { return nil, errAskedTheProof })
	return err
}

type byNameAlone struct {
	from  reuse.Answers
	asked map[string]reuse.Answer
}

func (b *byNameAlone) Answer(q reuse.Question) reuse.Answer {
	if answer, ok := b.asked[q.Name]; ok {
		return answer
	}
	answer := reuse.Answer{Absent: true}
	if b.from != nil {
		answer = b.from.Answer(q)
	}
	b.asked[q.Name] = answer
	return answer
}

type answersOneAsRecorded struct {
	reuse.Answers
	read reuse.Read
}

func (a *answersOneAsRecorded) Answer(q reuse.Question) reuse.Answer {
	switch {
	case q == a.read.Question:
		return a.read.Answer
	case a.Answers == nil:
		return reuse.Answer{Absent: true}
	default:
		return a.Answers.Answer(q)
	}
}

func overRecords(change func([]reuse.Record) []reuse.Record) func(reuse.Request) reuse.Decision {
	return func(req reuse.Request) reuse.Decision {
		records := req.Records.Records()
		unreadable := slices.ContainsFunc(records, func(rec reuse.Record) bool { return rec.Valid() != nil })
		if len(records) > 0 && !unreadable {
			req.Records = reuse.RecordSetFrom(change(records), req.Records.Unreadable())
		}
		return reuse.Decide(req)
	}
}

// TestTheComparisonRefusesAFaultyInstrument runs the comparison over the walk itself with one
// fault planted in what decides a request or in what renders it, the four changes to the decision
// the approved check names among them, and holds it to refusing the fault before it asks the
// proved rule anything, so a fault over which the proved rule and the decision would agree is
// refused with the rest.
func TestTheComparisonRefusesAFaultyInstrument(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]struct {
		in    func(w *Walker, using *instruments)
		names string
	}{
		"a decision that remembers an answer by the name of its question alone": {func(_ *Walker, using *instruments) {
			using.decide = func(req reuse.Request) reuse.Decision {
				req.Answers = &byNameAlone{from: req.Answers, asked: map[string]reuse.Answer{}}
				return reuse.Decide(req)
			}
		}, "verdict"},
		"a decision that reads only the first record": {func(_ *Walker, using *instruments) {
			using.decide = overRecords(func(records []reuse.Record) []reuse.Record { return records[:1] })
		}, "judged 1 of 2 records"},
		"a decision that reads only the last record": {func(_ *Walker, using *instruments) {
			using.decide = overRecords(func(records []reuse.Record) []reuse.Record { return records[len(records)-1:] })
		}, "the record at that place is"},
		"a decision that ignores which unit a record belongs to": {func(_ *Walker, using *instruments) {
			using.decide = func(req reuse.Request) reuse.Decision {
				unit := req.Unit
				if records := req.Records.Records(); len(records) > 0 {
					req.Unit = records[0].Unit
				}
				decision := reuse.Decide(req)
				decision.Unit = unit
				return decision
			}
		}, "is not one that may be reused"},
		"a decision that reuses a record with one different answer": {func(_ *Walker, using *instruments) {
			using.decide = func(req reuse.Request) reuse.Decision {
				if records := req.Records.Records(); len(records) > 0 {
					moved := slices.DeleteFunc(slices.Clone(records[0].Reads), func(read reuse.Read) bool {
						return sameAnswer(read.Answer, answerNow(req, read.Question))
					})
					if len(moved) == 1 {
						req.Answers = &answersOneAsRecorded{Answers: req.Answers, read: moved[0]}
					}
				}
				return reuse.Decide(req)
			}
		}, "is not one that may be reused"},
		"a line whose absent answer is a hash a record can carry": {func(_ *Walker, using *instruments) {
			line := using.line
			using.line = func(req reuse.Request) string { return strings.ReplaceAll(line(req), "="+presentAnswer, "=") }
		}, "is not the line of its request"},
		"a line that leaves out each record that is not complete": {func(w *Walker, using *instruments) {
			using.line = func(req reuse.Request) string {
				world, records, _ := strings.Cut(w.Line(req), "\t")
				sent := slices.DeleteFunc(strings.Split(records, ";"), func(rec string) bool { return strings.HasPrefix(rec, "0:") })
				return world + "\t" + strings.Join(sent, ";")
			}
		}, "is not the line of its request"},
		"a line that leaves out a record that is not complete where another one is": {func(w *Walker, using *instruments) {
			using.line = func(req reuse.Request) string {
				world, records, _ := strings.Cut(w.Line(req), "\t")
				all := strings.Split(records, ";")
				if slices.ContainsFunc(all, func(rec string) bool { return strings.HasPrefix(rec, "1:") }) {
					all = slices.DeleteFunc(all, func(rec string) bool { return strings.HasPrefix(rec, "0:") })
				}
				return world + "\t" + strings.Join(all, ";")
			}
		}, "is not the line of its request"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := compareWith(t, plant.in)
			if err == nil || errors.Is(err, errAskedTheProof) || !strings.Contains(err.Error(), plant.names) {
				t.Errorf("the comparison with %s gives %v, want a refusal that says %q before the proved rule is asked", name, err, plant.names)
			}
		})
	}
}

// TestAnAxisThatLosesAValueIsRefused holds the check of the axes to refusing a caller and a
// freshness each replaced by a copy of its neighbour, which leaves the size of its axis, and the
// count of the walk, as they were.
func TestAnAxisThatLosesAValueIsRefused(t *testing.T) {
	t.Parallel()
	walker, err := New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	if err := walker.checkAxes(axes{callers: callers, tierFreshnesses: tierFreshnesses}); err != nil {
		t.Fatalf("the axes of the bound: %v", err)
	}
	for at := range callers {
		planted := slices.Clone(callers)
		planted[at] = callers[(at+1)%len(callers)]
		err := walker.checkAxes(axes{callers: planted, tierFreshnesses: tierFreshnesses})
		if err == nil || !strings.Contains(err.Error(), "misbehaving callers hold") {
			t.Errorf("with caller %d replaced by a copy of another the axes give %v", at, err)
		}
	}
	err = walker.checkAxes(axes{callers: callers, tierFreshnesses: []freshness{oneRun, oneRun}})
	if err == nil || !strings.Contains(err.Error(), "tier freshness values hold") {
		t.Errorf("with one freshness twice the axes give %v", err)
	}
}

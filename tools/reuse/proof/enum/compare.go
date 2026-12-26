package enum

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/legion/tools/reuse"
)

// Outcome is what a decision does with a case: whether the unit reuses a record, and the result it
// takes, the result's kind included.
type Outcome struct {
	Reuse  bool   `json:"reuse"`
	Result string `json:"result,omitempty"`
}

// ErrDisagree says the shipped decision and the proved rule gave a case different outcomes.
var ErrDisagree = errors.New("the shipped decision and the proved rule disagree")

// Comparison is what a comparison saw. Requests is how many requests of its partition it decided
// and Walked how many the walk visited, which is every request of the bound whatever the
// partition. Reasons is how many requests each reason answered, counted from the decisions made.
// Classes is how many requests sent a line of each class, counted from the lines read back and
// never from the requests; a line that holds no record counts under NoRecordSent.
type Comparison struct {
	Requests int
	Walked   int
	Reasons  map[reuse.Reason]int
	Classes  map[string]int
	Proved   map[string]Outcome
}

type instruments struct {
	line   func(reuse.Request) string
	decide func(reuse.Request) reuse.Decision
}

type sighting struct {
	line    string
	outcome Outcome
}

// Parts is how many partitions of the bound a comparison is split into, each the work of one
// test of its own, so no one of them carries the whole walk.
const Parts = 12

// Part is one partition of the bound: the requests whose place in the walk, counted from one,
// leaves the remainder Index modulo Of. WholeBound is every request.
type Part struct {
	Index int
	Of    int
}

// WholeBound is the partition that holds every request of the bound.
var WholeBound = Part{Index: 1, Of: 1}

// PartOf returns the index-th of parts partitions, and fails for an index outside 1 to parts.
func PartOf(index, parts int) (Part, error) {
	if parts < 1 || index < 1 || index > parts {
		return Part{}, fmt.Errorf("part %d of %d is no partition of the bound: the count is one or more, and the index one of 1 to the count", index, parts)
	}
	return Part{Index: index, Of: parts}, nil
}

func (p Part) holds(at int) bool { return at%p.Of == p.Index%p.Of }

// Requests is how many requests of the declared bound fall to the part. The parts of a count
// hold Product requests between them, and no request falls to two.
func (p Part) Requests() int {
	held := Product / p.Of
	if Product%p.Of >= p.Index%p.Of && p.Index%p.Of != 0 {
		held++
	}
	return held
}

// Compare gives the requests of one partition of the bound to the shipped decision and fails with
// ErrDisagree on the first case the proved rule decides otherwise. An outcome in known is the
// proved rule's own, from an earlier comparison; the lines it does not hold go to prove in one
// batch, once each.
//
// The walk builds every request of the bound, because each tier is built in order and a request
// is what the tier before it leaves; the partition says which of them this comparison decides.
// It fails when the partition did not hold the number of requests it declares, so a walk that
// visits another number of requests than the bound declares cannot pass as a partition of it.
//
// Each line is read back and held to the request it was rendered from, and the class it gives to
// the class of that request, so a line that leaves out or changes what its request holds fails
// here, also where the proved rule and the decision would still agree over it. The reader of a line
// shares no code with its renderer, and the rules that leave a record out of a line are stated
// once more where a line is held to its request.
func (w *Walker) Compare(part Part, known map[string]Outcome, prove func(lines []string) ([]Outcome, error)) (Comparison, error) {
	return w.compare(instruments{line: w.Line, decide: reuse.Decide}, part, known, prove)
}

func (w *Walker) compare(using instruments, part Part, known map[string]Outcome, prove func(lines []string) ([]Outcome, error)) (Comparison, error) {
	if part.Of < 1 || part.Index < 1 || part.Index > part.Of {
		return Comparison{}, fmt.Errorf("part %d of %d is no partition of the bound", part.Index, part.Of)
	}
	unproved := map[sighting]string{}
	reasons := map[reuse.Reason]int{}
	classes := map[string]int{}
	inputs := map[string]lineInput{}
	var fault error
	at, decided := 0, 0
	walked, err := w.Walk(func(req reuse.Request) bool {
		at++
		if !part.holds(at) {
			return true
		}
		decided++
		line := using.line(req)
		early := ""
		if editsWhatItHandedOver(req) {
			early = w.Describe(req)
		}
		decision, err := w.decideBy(using.decide, req)
		describe := func() string {
			if early != "" {
				return early
			}
			return w.Describe(req)
		}
		if err != nil {
			fault = fmt.Errorf("%w\n%s", err, describe())
			return false
		}
		reasons[decision.Reason]++
		input, held := inputs[line]
		if !held {
			if input, err = readLine(line); err == nil {
				inputs[line] = input
			}
		}
		if err == nil {
			err = w.matches(input, req)
		}
		if err != nil {
			fault = fmt.Errorf("the line %q is not the line of its request: %w\n%s", line, err, describe())
			return false
		}
		classes[input.class]++
		outcome := outcomeOf(decision)
		if proved, answered := known[line]; answered {
			if outcome != proved {
				fault = disagree(line, outcome, proved, describe())
			}
			return fault == nil
		}
		if _, saw := unproved[sighting{line, outcome}]; !saw {
			unproved[sighting{line, outcome}] = describe()
		}
		return true
	})
	seen := Comparison{Requests: decided, Walked: walked, Reasons: reasons, Classes: classes}
	if err := errors.Join(err, w.failure(), fault); err != nil {
		return seen, err
	}
	if decided != part.Requests() {
		return seen, fmt.Errorf("part %d of %d held %d requests of the %d it declares, over a walk of %d",
			part.Index, part.Of, decided, part.Requests(), walked)
	}
	lines := map[string]bool{}
	for s := range unproved {
		lines[s.line] = true
	}
	asked := slices.Sorted(maps.Keys(lines))
	outcomes, err := prove(asked)
	if err != nil {
		return seen, err
	}
	if len(outcomes) != len(asked) {
		return seen, fmt.Errorf("the proved rule answered %d lines of %d", len(outcomes), len(asked))
	}
	proved := map[string]Outcome{}
	maps.Copy(proved, known)
	for i, line := range asked {
		proved[line] = outcomes[i]
	}
	for s, described := range unproved {
		if s.outcome != proved[s.line] {
			return seen, disagree(s.line, s.outcome, proved[s.line], described)
		}
	}
	seen.Proved = proved
	return seen, nil
}

func disagree(line string, shipped, proved Outcome, described string) error {
	return fmt.Errorf("%w: shipped %+v, proved %+v, line %q\n%s", ErrDisagree, shipped, proved, line, described)
}

func outcomeOf(decision reuse.Decision) Outcome {
	if decision.Record == nil {
		return Outcome{Reuse: decision.Reuse}
	}
	return Outcome{Reuse: decision.Reuse, Result: resultToken(decision.Record.Result)}
}

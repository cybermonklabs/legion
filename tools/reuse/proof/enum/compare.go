package enum

import (
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"sync"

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

// Comparison is what a comparison of the whole bound saw. Reasons is how many requests each
// reason answered, counted from the decisions the comparison already made.
type Comparison struct {
	Requests int
	Reasons  map[reuse.Reason]int
	Proved   map[string]Outcome
}

type sighting struct {
	line    string
	outcome Outcome
}

// Compare gives every request of the bound to the shipped decision and fails with ErrDisagree on
// the first case the proved rule decides otherwise. An outcome in known is the proved rule's own,
// from an earlier comparison; the lines it does not hold go to prove in one batch, once each.
//
// The shipped decision is nearly all of the work of a comparison, and it reads one request and
// nothing else the walk holds, so the requests are decided on every core the walk is given. The
// walk itself stays on one, because it builds what a request carries. A disagreement stops the
// walk, and every request already handed over is decided before Compare returns.
func (w *Walker) Compare(known map[string]Outcome, prove func(lines []string) ([]Outcome, error)) (Comparison, error) {
	unproved := map[sighting]string{}
	reasons := map[reuse.Reason]int{}
	var fault error
	var held sync.Mutex
	queue := make(chan reuse.Request, 1024)
	stop := make(chan struct{})
	var deciding sync.WaitGroup
	for range max(runtime.GOMAXPROCS(0), 1) {
		deciding.Add(1)
		go func() {
			defer deciding.Done()
			for req := range queue {
				line := w.Line(req)
				early := ""
				if editsWhatItHandedOver(req) {
					early = w.Describe(req)
				}
				decision, err := w.Decide(req)
				describe := func() string {
					if early != "" {
						return early
					}
					return w.Describe(req)
				}
				held.Lock()
				switch {
				case fault != nil:
				case err != nil:
					fault = fmt.Errorf("%w\n%s", err, describe())
					close(stop)
				default:
					reasons[decision.Reason]++
					outcome := outcomeOf(decision)
					proved, answered := known[line]
					switch {
					case answered && outcome != proved:
						fault = disagree(line, outcome, proved, describe())
						close(stop)
					case answered:
					default:
						if _, saw := unproved[sighting{line, outcome}]; !saw {
							unproved[sighting{line, outcome}] = describe()
						}
					}
				}
				held.Unlock()
			}
		}()
	}
	requests, err := w.Walk(func(req reuse.Request) bool {
		select {
		case queue <- req:
			return true
		case <-stop:
			return false
		}
	})
	close(queue)
	deciding.Wait()
	seen := Comparison{Requests: requests, Reasons: reasons}
	if err := errors.Join(err, w.failure(), fault); err != nil {
		return seen, err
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

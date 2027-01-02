//go:build testhooks

package mergewindow

import "github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"

type windowHooks struct {
	judgedOnly bool
	// factReads is how many times the pass read the replay facts of a pull request (FactReads).
	factReads int
}

func (h windowHooks) runBeforePublishBaseSettled(published *bool) {
	if h.judgedOnly {
		*published = false
	}
}

func (h *windowHooks) countFactRead() { h.factReads++ }

// Evaluate is the window's judgement of s, with a in place of the conflict worker.
func Evaluate(s Snapshot, a Answers) Evaluation { return newWindow(s).evaluate(a) }

// Needed is the union of conflict questions of the possible readings of the snapshot.
func Needed(s Snapshot) []conflicts.Question { return newWindow(s).needed() }

func (w *window) needed() []conflicts.Question {
	var needed []conflicts.Question
	seen := map[conflicts.Question]bool{}
	for _, g := range w.subjectSets() {
		for _, q := range g.questions {
			if !seen[q] {
				seen[q] = true
				needed = append(needed, q)
			}
		}
	}
	return needed
}

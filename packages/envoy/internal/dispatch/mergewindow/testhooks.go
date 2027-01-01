//go:build testhooks

package mergewindow

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"

type windowHooks struct {
	judgedOnly bool
}

func (h windowHooks) runBeforePublishBaseSettled(published *bool) {
	if h.judgedOnly {
		*published = false
	}
}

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

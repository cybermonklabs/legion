//go:build !testhooks

package mergewindow

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"

func Evaluate(s Snapshot, a Answers) Evaluation { return newWindow(s).evaluate(a) }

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

//go:build testhooks

package mergewindow

import (
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type windowHooks struct {
	judgedOnly bool
	factReads  int
}

func (h windowHooks) runBeforePublishBaseSettled(published *bool) {
	if h.judgedOnly {
		*published = false
	}
}

func (h *windowHooks) countFactRead() { h.factReads++ }

// Evaluate is the window's judgement of s, with a in place of the conflict worker.
func Evaluate(s Snapshot, a Answers) Evaluation {
	ref := newWindow(s)
	ref.probeWorld = 1
	want := ref.evaluate(a)
	got := newWindow(s)
	got.probeWorld = 2
	ev := got.evaluate(a)
	if want.Judgement != ev.Judgement || !reflect.DeepEqual(want.Heads, ev.Heads) || !reflect.DeepEqual(want.Admissions, ev.Admissions) {
		panic(fmt.Sprintf("PROBE-DIFF against=2\nold heads %+v\nnew heads %+v\nprs %+v", want.Heads, ev.Heads, s.PullRequests))
	}
	return ev
}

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

package mergewindow_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// deadlineError is the answer the conflict worker gives a question it had not answered by its
// request's deadline (conflicts.Request).
func deadlineError(q conflicts.Question) conflicts.Answer {
	return conflicts.Answer{Question: q, Verdict: conflicts.VerdictError, Files: []string{}, Method: conflicts.MethodVersion,
		Error: "the worker had not answered this question by 2026-12-22T23:18:37Z, 5s before the request's deadline 2026-12-22T23:18:42Z"}
}

// A pass asks its questions subject by subject in the order the window may admit them: the ready
// pull requests first, by delivery rank, then the rest. Of a pass the worker answers only part of
// by its deadline, every question past the cut having the deadline's error, each subject with every
// answer has the verdict a pass with every answer gives it, and each subject with a question past
// the cut is neither free nor admitted: an unanswered question never reads as no conflict. So a
// pass cut short judges the subjects the merge bot takes first, as a whole pass would, and no other.
func TestAPassCutAtItsDeadlineJudgesItsFirstSubjectsAsAWholePassDoes(t *testing.T) {
	t.Parallel()
	const ready, notReady = 20, 20
	var prs []mergewindow.PullRequest
	// The higher a pull request's number, the higher its rank, so number order is not ask order.
	for n := 1; n <= ready+notReady; n++ {
		place := ready + notReady + 1 - n
		if n <= notReady {
			prs = append(prs, pull(n, issueAt("ACME", place), changesRequested))
			continue
		}
		prs = append(prs, pull(n, issueAt("ACME", place)))
	}
	s := window(prs...)
	edges := []edge{
		{headOf(35), headOf(38)}, {headOf(26), headOf(40)}, {headOf(22), headOf(39)},
		{headOf(3), headOf(36)}, {headOf(10), headOf(21)}, {headOf(17), headOf(40)},
	}
	whole := answer(s, edges...)
	wholeEval := mergewindow.Evaluate(s, whole)
	needed := mergewindow.Needed(s)

	// Ask order: every ready subject's questions before any other's, each subject's together, and
	// subjects by rank, the highest first.
	var subjects []string
	for _, q := range needed {
		if len(subjects) == 0 || subjects[len(subjects)-1] != q.Head {
			if slices.Contains(subjects, q.Head) {
				t.Fatalf("the questions of %s are not together in the order a pass asks them", q.Head)
			}
			subjects = append(subjects, q.Head)
		}
	}
	var want []string
	for n := ready + notReady - 1; n > notReady; n-- {
		want = append(want, headOf(n))
	}
	for n := notReady; n >= 1; n-- {
		want = append(want, headOf(n))
	}
	if !slices.Equal(subjects, want) {
		t.Fatalf("subjects in the order a pass asks them:\n  got:  %v\n  want: %v", subjects, want)
	}

	readyQuestions := slices.IndexFunc(needed, func(q conflicts.Question) bool { return q.Head == headOf(notReady) })
	for _, cut := range []int{0, 1, 10, readyQuestions, 64, readyQuestions + 7, 300, len(needed) - 1, len(needed)} {
		cutAnswers := mergewindow.Answers{}
		unanswered := map[string]bool{}
		for k, q := range needed {
			a := whole[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}]
			if k >= cut {
				a = deadlineError(q)
				unanswered[q.Head] = true
			}
			cutAnswers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = a
		}
		cutEval := mergewindow.Evaluate(s, cutAnswers)
		for n := 1; n <= ready+notReady; n++ {
			_, got := verdictOf(t, cutEval.Heads, n)
			_, full := verdictOf(t, wholeEval.Heads, n)
			if !unanswered[headOf(n)] {
				if !reflect.DeepEqual(got, full) {
					t.Fatalf("cut at %d of %d questions: #%d, every question of which was answered, is %+v, want the whole pass's %+v", cut, len(needed), n, got, full)
				}
				continue
			}
			if got.Kind == mergewindow.Free || got.Kind == mergewindow.ConflictsWithBase {
				t.Fatalf("cut at %d of %d questions: #%d, a question of which has the deadline's error, is %v, want neither free nor a base conflict", cut, len(needed), n, got.Kind)
			}
		}
		for _, a := range cutEval.Admissions {
			if unanswered[a.Head] {
				t.Fatalf("cut at %d of %d questions: #%d is admitted while a question of its head has the deadline's error", cut, len(needed), a.Number)
			}
			if !slices.ContainsFunc(wholeEval.Admissions, func(w mergewindow.Admission) bool { return w.Number == a.Number && w.Kind == a.Kind }) {
				t.Fatalf("cut at %d of %d questions: admits #%d as %v, which the whole pass does not", cut, len(needed), a.Number, a.Kind)
			}
		}
		if cut >= readyQuestions {
			for n := notReady + 1; n <= ready+notReady; n++ {
				if _, got := verdictOf(t, cutEval.Heads, n); got.Kind == mergewindow.NotJudged {
					t.Fatalf("cut at %d of %d questions, past every ready subject's: ready #%d is Not judged", cut, len(needed), n)
				}
			}
		}
	}
}

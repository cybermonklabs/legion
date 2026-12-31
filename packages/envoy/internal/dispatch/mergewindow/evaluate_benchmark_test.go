package mergewindow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// passWindowOpen and passWindowConflictEvery are the shape of the verdict tests' 700-pull-request
// fixture (verdict_time_test.go): that many open pull requests, two of which conflict where their
// numbers agree modulo the second.
const (
	passWindowOpen          = 700
	passWindowConflictEvery = 50
)

// passWindowSnapshot is a snapshot shaped as that fixture: open pull requests #1-#700, each at a
// head of its own on branch b<n> into main, approved there by a writer, its required check passed
// at that head, at its issue's board place n; and the conflict worker's answer to each question
// the window needs, a conflict where the two heads' numbers agree modulo passWindowConflictEvery
// and clean otherwise.
func passWindowSnapshot() (Snapshot, Answers) {
	s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: fmt.Sprintf("%040x", 0), RequiredChecks: []string{"ci-ok"}}
	number := map[string]int{}
	for n := 1; n <= passWindowOpen; n++ {
		head := fmt.Sprintf("%040x", n)
		number[head] = n
		own := deliveryrank.Base{Issue: fmt.Sprintf("ACME-%d", n), Project: "ACME", Board: fmt.Sprintf("%04d", n)}
		s.PullRequests = append(s.PullRequests, PullRequest{
			Number: n, Head: head, FactsHead: head, HeadRef: fmt.Sprintf("b%d", n), BaseRef: "main",
			Approvals: []Approval{{Reviewer: "alice", Commit: head}}, ChecksHead: head, PassedChecks: []string{"ci-ok"},
			StackKnown: true, Mergeable: MergeableYes,
			Rank: DeliveryRank{Known: true, HasIssue: true, IssueKey: own.Issue, Project: own.Project, Ranked: deliveryrank.Ranked{Own: own, Effective: own}},
		})
	}
	a := Answers{}
	for _, q := range newWindow(s).needed() {
		answer := conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
		if number[q.Head]%passWindowConflictEvery == number[q.Protected]%passWindowConflictEvery {
			answer.Verdict, answer.Files = conflicts.VerdictConflict, []string{"s.txt"}
		}
		a[ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = answer
	}
	return s, a
}

// BenchmarkPassWindow is the window work of one evaluator pass over that snapshot, as the
// evaluator does it (Evaluator.ask, window.evaluate): build the window, ask it its questions
// (subjectSets), and evaluate it with the worker's answers.
func BenchmarkPassWindow(b *testing.B) {
	s, a := passWindowSnapshot()
	if n := len(a); n != passWindowOpen*(passWindowOpen-1)/2 {
		b.Fatalf("the window asks %d questions, want %d", n, passWindowOpen*(passWindowOpen-1)/2)
	}
	e := &Evaluator{}
	e.memo(s.Repo, s.BaseSHA).answers = a
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		w := newWindow(s)
		var cost passCost
		answers, complete := e.ask(ctx, s.Repo, "", time.Time{}, w, &cost)
		if !complete || len(answers) != len(a) || cost.questions != 0 || cost.answered != len(a) {
			b.Fatalf("warm ask: %d answers, %d new questions, complete %t, counts %d/%d", len(answers), cost.questions, complete, cost.answered, cost.failed)
		}
		w.evaluate(answers)
	}
}

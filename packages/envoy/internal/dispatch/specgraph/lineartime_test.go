package specgraph

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	growthStep  = 16
	linearSlack = 3
)

func growsLinearly(t *testing.T, what string, full int, prepare func(size int) func()) {
	t.Helper()
	small := full / growthStep
	timed := func(label string, call func()) time.Duration {
		took := make(chan time.Duration, 1)
		go func() { took <- cputest.OnThread(call) }()
		return testwait.Receive(t, label, took)
	}
	smalls := func() func() {
		calls := make([]func(), growthStep)
		for i := range calls {
			calls[i] = prepare(small)
		}
		return func() {
			for _, call := range calls {
				call()
			}
		}
	}
	before, after := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	for round := 0; round < 3 && (round == 0 || after > linearSlack*before); round++ {
		before = min(before, timed(fmt.Sprintf("%s, %d calls at %d", what, growthStep, small), smalls()))
		after = min(after, timed(fmt.Sprintf("%s at %d", what, full), prepare(full)))
	}
	verdict := fmt.Sprintf("%s took %s of CPU for %d calls at %d and %s for one call at %d, %.2f times", what, before, growthStep, small, after, full, float64(after)/float64(before))
	if after > linearSlack*before {
		t.Errorf("%s; work whose steps grow with the input takes at most %d times", verdict, linearSlack)
		return
	}
	t.Log(verdict)
}

func longID(start string, i int) string {
	return start + strings.Repeat("x", 512) + fmt.Sprintf("-k%05dk", i)
}

// If this test fails because it is brittle, delete it.
func TestTheRefusalsOfALargeTreeTakeTimeThatGrowsWithTheTree(t *testing.T) {
	t.Parallel()
	const full = 16000
	checks := func(n int, claim string) []Check {
		all := make([]Check, n)
		for i := range all {
			all[i] = checkStateCheck
			all[i].ID, all[i].Claim = longID("a-check", i), claim
		}
		return all
	}
	terms := func(n int) []Term {
		var all []Term
		for i := range n {
			id := fmt.Sprintf("term-k%05dk", i)
			all = append(all, Term{ID: id, Name: id, Definition: "-"})
		}
		return all
	}
	pairs := func(n int) []Statement {
		var all []Statement
		for i := range n / 2 {
			a, b := longID("a-loop", 2*i), longID("a-loop", 2*i+1)
			all = append(all, Statement{ID: a, Kind: KindBehavior, Parent: b, Text: checkStateLeaf.Text},
				Statement{ID: b, Kind: KindBehavior, Parent: a, Text: checkStateLeaf.Text})
		}
		return all
	}
	for _, row := range []struct {
		name  string
		tree  func(n int) Tree
		nodes func(n int) int
		rule  string
		first string
	}{
		{"a problem of each check", func(n int) Tree {
			return Tree{Statements: []Statement{checkStateTop, checkStateLeaf}, Checks: checks(n, "-")}
		}, func(n int) int { return n }, "no-claim", longID("a-check", 0)},
		{"a problem of each term beside as many checks", func(n int) Tree {
			return Tree{Statements: []Statement{checkStateTop, checkStateLeaf}, Checks: checks(n, checkStateCheck.Claim), Terms: terms(n)}
		}, func(n int) int { return n + 2 }, "bad-term", longID("a-check", 0)},
		{"a loop of each pair of statements", func(n int) Tree { return Tree{Statements: pairs(n)} },
			func(n int) int { return n }, "loop", longID("a-loop", 0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refused map[string]string
			growsLinearly(t, "the refusals", full, func(n int) func() {
				tree := row.tree(n)
				return func() { refused = refusals(tree) }
			})
			if len(refused) < row.nodes(full) || refused[row.first] != row.rule {
				t.Errorf("the rules refuse %d checks and statements, %s by %q; want %d or more, that one by %q", len(refused), quoted(row.first), refused[row.first], row.nodes(full), row.rule)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDerivationOverALongHistoryTakesTimeThatGrowsWithTheHistory(t *testing.T) {
	t.Parallel()
	const full = 16000
	var states []CheckState
	var err error
	var last string
	growsLinearly(t, "the derivation over a long history", full, func(n int) func() {
		s := newCheckCase(t)
		c1 := s.history.Commits[0]
		from := c1.ID
		for i := range n {
			id := longID("c", i)
			s.history.Commits = append(s.history.Commits, FixtureCommit{ID: id, Parent: from, Files: c1.Files})
			s.Ties[id] = s.Ties[c1.ID]
			at := checkStateRun.Add(time.Duration(10+2*i) * time.Minute)
			s.Results = append(s.Results, checkRun(id, OutcomePass, at), caughtFault(id, at.Add(time.Minute)))
			from = id
		}
		s.Subject.Commit = from
		in := s.input()
		return func() { _, states, err = deriveChecks(in); last = from }
	})
	want := CheckState{ID: checkStateCheck.ID, State: CheckTrue, Reason: reasonPassed, From: longID("c", full-1)}
	if err != nil || len(states) != 1 || states[0] != want || last != want.From {
		t.Errorf("the derivation over %d commits gives %d states (%v), want the one state true from the last commit", full, len(states), err)
	}
}

package mergewindow_test

import (
	"fmt"
	"math/rand"
	randv2 "math/rand/v2"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type capReadiness uint8

const (
	capReady capReadiness = iota
	capCheckNotPassed
	capChangesRequested
	capNoApproval
	capOwnersUnread
	capReviewsUnread
	capStateUnread
	capDraftStateUnread
	capReadinessCount
)

func (r capReadiness) apply(p *mergewindow.PullRequest) {
	switch r {
	case capCheckNotPassed:
		p.PassedChecks = nil
	case capChangesRequested:
		changesRequested(p)
	case capNoApproval:
		p.Approvals = nil
	case capOwnersUnread:
		p.Unread = []string{mergewindow.UnreadCodeOwners}
	case capReviewsUnread:
		p.Unread = []string{mergewindow.UnreadReviews}
	case capStateUnread:
		p.Unread = []string{mergewindow.UnreadState}
	case capDraftStateUnread:
		p.Draft, p.Unread = true, []string{mergewindow.UnreadState}
	}
}

type capSample struct {
	stack, other    []capReadiness
	stackRank, rank []int
	lower, upper    capReadiness
	lowerRank       int
	upperRank       int
	limit, occupied int
	edges           []edge
}

func (c capSample) snapshot(override map[int]capReadiness) mergewindow.Snapshot {
	with := func(n int, r capReadiness) func(*mergewindow.PullRequest) {
		if value, ok := override[n]; ok {
			r = value
		}
		return r.apply
	}
	var prs []mergewindow.PullRequest
	base := "main"
	for k, r := range c.stack {
		n := k + 1
		edits := []func(*mergewindow.PullRequest){with(n, r)}
		if len(c.stack) > 1 {
			edits = append(edits, layerOf(5, base))
		}
		prs = append(prs, pull(n, issueAt("ACME", c.stackRank[k]), edits...))
		base = fmt.Sprintf("b%d", n)
	}
	for k, r := range c.other {
		n := 11 + k
		prs = append(prs, pull(n, issueAt("ACME", c.rank[k]), with(n, r)))
	}
	prs = append(prs,
		pull(21, issueAt("ACME", c.lowerRank), layerOf(9, "main"), with(21, c.lower)),
		pull(22, issueAt("ACME", c.upperRank), layerOf(9, "b21"), with(22, c.upper)),
	)
	var entries []mergewindow.QueueEntry
	if c.occupied != 0 {
		entries = inQueue(90)
	}
	return capped(c.limit, entries, prs...)
}

type capOutcome uint8

const (
	capPass capOutcome = 1 << iota
	capWait
	capNeither
)

func capEffect(v mergewindow.VerdictKind) capOutcome {
	switch v {
	case mergewindow.Free, mergewindow.ConflictsWithBase, mergewindow.Queued:
		return capPass
	case mergewindow.WaitsForCap, mergewindow.WaitsForLayer:
		return capWait
	default:
		return capNeither
	}
}

func capOutcomes(s mergewindow.Snapshot, edges []edge) map[int]capOutcome {
	out := map[int]capOutcome{}
	for _, h := range evaluate(s, edges...).Heads {
		for _, p := range h.PullRequests {
			out[p.Number] = capEffect(p.Kind)
		}
	}
	return out
}

type capOracle struct {
	verdicts, depends, passes, waits, wrongPass, wrongWait int
}

// check compares a read with concrete snapshots, not with the cap's own model of possibilities.
func (o *capOracle) check(t *testing.T, trial, n int, got, completions capOutcome) {
	t.Helper()
	o.verdicts++
	if completions&(completions-1) != 0 {
		o.depends++
	}
	if completions&capPass != 0 {
		o.passes++
	}
	if completions&capWait != 0 {
		o.waits++
	}
	if got == capPass && completions != capPass {
		o.wrongPass++
		if o.wrongPass <= 3 {
			t.Errorf("trial %d: #%d passed, but the completions have outcomes %03b", trial, n, completions)
		}
	}
	if got == capWait && completions&capPass != 0 {
		o.wrongWait++
		if o.wrongWait <= 3 {
			t.Errorf("trial %d: #%d waits, but a completion passed (outcomes %03b)", trial, n, completions)
		}
	}
}

func (o capOracle) report(t *testing.T, dependent bool) {
	t.Helper()
	if o.verdicts == 0 || o.passes == 0 || o.waits == 0 || dependent && o.depends == 0 {
		t.Fatalf("UNKNOWN: the check did not exercise both outcomes and the required dependence: %+v", o)
	}
	t.Logf("%d verdicts, %d depend on an unread fact, %d wrong passes, %d wrong waits", o.verdicts, o.depends, o.wrongPass, o.wrongWait)
}

func TestQueueCapCompletionInvariant(t *testing.T) {
	t.Parallel()
	t.Run("stacks and holders", func(t *testing.T) {
		// Preserve the review probe's legacy random stream, including its variable loop bounds.
		r := rand.New(rand.NewSource(2331))
		var oracle capOracle
		for iter := range 20000 {
			var c capSample
			for k := 0; k < 1+r.Intn(3); k++ {
				c.stack = append(c.stack, capReadiness(r.Intn(int(capReadinessCount))))
				c.stackRank = append(c.stackRank, 1+r.Intn(60))
			}
			for k := 0; k < 1+r.Intn(3); k++ {
				c.other = append(c.other, capReadiness(r.Intn(int(capReadinessCount))))
				c.rank = append(c.rank, 1+r.Intn(60))
			}
			c.lower, c.lowerRank = capReadiness(r.Intn(2)), 1+r.Intn(60)
			c.upper, c.upperRank = capReadiness(r.Intn(int(capReadinessCount))), 1+r.Intn(60)
			c.limit, c.occupied = 1+r.Intn(3), r.Intn(2)
			numbers := []int{21, 22}
			for k := range c.stack {
				numbers = append(numbers, k+1)
			}
			for k := range c.other {
				numbers = append(numbers, 11+k)
			}
			for _, a := range numbers {
				for _, b := range numbers {
					if a < b && r.Intn(5) == 0 {
						c.edges = append(c.edges, conflictEdges(headOf(a), headOf(b))...)
					}
				}
			}
			s := c.snapshot(nil)
			var unread []int
			for _, p := range s.PullRequests {
				// The existing rule leaves a draft out even when its state was not read.
				if len(p.Unread) != 0 && !p.Draft {
					unread = append(unread, p.Number)
				}
			}
			if len(unread) == 0 || len(unread) > 4 {
				continue
			}
			var possible [23]capOutcome
			for mask := range 1 << len(unread) {
				override := make(map[int]capReadiness, len(unread))
				for i, n := range unread {
					override[n] = capChangesRequested
					if mask&(1<<i) != 0 {
						override[n] = capReady
					}
				}
				out := capOutcomes(c.snapshot(override), c.edges)
				for _, n := range numbers {
					if kind, ok := out[n]; ok {
						possible[n] |= kind
					} else {
						possible[n] |= capNeither
					}
				}
			}
			for n, got := range capOutcomes(s, c.edges) {
				oracle.check(t, iter, n, got, possible[n])
			}
		}
		oracle.report(t, true)
	})
	for _, scenario := range []string{"equal ranks", "recorded entries", "moving heads", "unread ranks"} {
		t.Run(scenario, func(t *testing.T) {
			r := randv2.New(randv2.NewPCG(19019, 92841))
			var oracle capOracle
			for iter := range 500 {
				read, completions := capCompletionSnapshots(r, scenario)
				const subject = 10
				got := capOutcomes(read, nil)[subject]
				var want capOutcome
				for _, completed := range completions {
					outcome := capOutcomes(completed, nil)[subject]
					if outcome == 0 {
						t.Fatalf("UNKNOWN: %s trial %d omitted #%d from a completion", scenario, iter, subject)
					}
					want |= outcome
				}
				if got == 0 || want == 0 {
					t.Fatalf("UNKNOWN: %s trial %d did not compare #%d", scenario, iter, subject)
				}
				oracle.check(t, iter, subject, got, want)
			}
			oracle.report(t, scenario != "recorded entries")
		})
	}
}

// capCompletionSnapshots varies cases the stack sampler does not generate. Its subject #10 is
// not itself a queued or moving member. Each branch varies cap pressure and uses read facts in
// its completions, including unchanged controls where the extra place fits or is counted.
func capCompletionSnapshots(r *randv2.Rand, scenario string) (mergewindow.Snapshot, []mergewindow.Snapshot) {
	owners := capOwnersUnread.apply
	low := r.IntN(2) == 0
	rank := 15 + r.IntN(50)
	known := func(n int) mergewindow.PullRequest { return pull(n, issueAt("ACME", rank)) }
	switch scenario {
	case "equal ranks":
		early := time.Unix(1+int64(r.IntN(1000)), 0)
		limit := 1 + r.IntN(2)
		subject := pull(10, noIssue, approvedAt(early.Add(time.Hour)))
		return capped(limit, nil, subject, pull(11, noIssue, approvedAt(early), owners)),
			[]mergewindow.Snapshot{
				capped(limit, nil, subject, pull(11, noIssue, approvedAt(early))),
				capped(limit, nil, subject, pull(11, noIssue, changesRequested)),
			}
	case "recorded entries":
		limit := 1 + r.IntN(2)
		read := capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadQueue, mergewindow.UnreadCodeOwners}
		}), known(10))
		return read, []mergewindow.Snapshot{
			capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), queued), known(10)),
			capped(limit, nil, pull(5, issueAt("ACME", 5)), known(10)),
		}
	case "moving heads":
		limit := 2 + r.IntN(2)
		moving := func() mergewindow.PullRequest {
			return pull(7, issueAt("ACME", 5), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} })
		}
		if low {
			return capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), capStateUnread.apply), known(10)),
				[]mergewindow.Snapshot{
					capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7))), known(10)),
					capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), func(p *mergewindow.PullRequest) { p.Draft = true }), known(10)),
				}
		}
		return capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), owners), known(10)),
			[]mergewindow.Snapshot{
				capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7))), known(10)),
				capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), changesRequested), known(10)),
			}
	case "unread ranks":
		limit := 1 + r.IntN(3)
		snapshot := func(upperRank mergewindow.DeliveryRank, edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			return capped(limit, nil, pull(1, issueAt("ACME", rank+10), layerOf(5, "main")),
				pull(2, upperRank, layerOf(5, "b1")), known(10), pull(11, issueAt("ACME", rank+5), edit))
		}
		read := snapshot(mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}, owners)
		var completions []mergewindow.Snapshot
		for _, place := range []int{1, 100} {
			for _, readiness := range []capReadiness{capReady, capChangesRequested} {
				completions = append(completions, snapshot(issueAt("ACME", place), readiness.apply))
			}
		}
		return read, completions
	}
	panic("unknown queue cap fixture")
}

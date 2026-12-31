package mergewindow_test

import (
	"math/rand"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
		failedChecks(p)
	case capChangesRequested:
		changesRequested(p)
	case capNoApproval:
		reviewRequired(p)
	case capOwnersUnread:
		unreadChecks(p)
	case capReviewsUnread:
		unreadReview(p)
	case capStateUnread:
		p.Unread = []string{mergewindow.UnreadState}
	case capDraftStateUnread:
		p.Draft, p.Unread = true, []string{mergewindow.UnreadState}
	}
}

func (r capReadiness) completions() []capReadiness {
	switch r {
	case capOwnersUnread:
		return []capReadiness{capCheckNotPassed, capReady}
	case capReviewsUnread, capStateUnread:
		return []capReadiness{capChangesRequested, capReady}
	}
	return nil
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

func (c capSample) readiness() map[int]capReadiness {
	out := map[int]capReadiness{21: c.lower, 22: c.upper}
	for k, r := range c.stack {
		out[k+1] = r
	}
	for k, r := range c.other {
		out[11+k] = r
	}
	return out
}

func (c capSample) snapshot(override map[int]capReadiness) mergewindow.Snapshot {
	with := func(n int, r capReadiness) func(*mergewindow.PullRequest) {
		if value, ok := override[n]; ok {
			r = value
		}
		return r.apply
	}
	prs := make([]mergewindow.PullRequest, 0, len(c.stack)+len(c.other)+2)
	base := "main"
	for k, r := range c.stack {
		n := k + 1
		p := pull(n, issueAt("ACME", c.stackRank[k]), with(n, r))
		if len(c.stack) > 1 {
			layerOf(5, base)(&p)
		}
		prs = append(prs, p)
		base = p.HeadRef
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
	capUnread
)

func capEffect(v mergewindow.VerdictKind) capOutcome {
	switch v {
	case mergewindow.Free, mergewindow.ConflictsWithBase, mergewindow.Queued:
		return capPass
	case mergewindow.WaitsForCap, mergewindow.WaitsForLayer:
		return capWait
	case mergewindow.NotJudged:
		return capUnread
	default:
		return capNeither
	}
}

func capOutcomes(e mergewindow.Evaluation, out map[int]capOutcome) map[int]capOutcome {
	clear(out)
	for _, h := range e.Heads {
		for _, p := range h.PullRequests {
			out[p.Number] = capEffect(p.Kind)
		}
	}
	return out
}

func capEvaluate(s mergewindow.Snapshot, edges []edge, answers mergewindow.Answers) mergewindow.Evaluation {
	clear(answers)
	conflictFiles := []string{"s.txt"}
	for _, q := range mergewindow.Needed(s) {
		verdict, files := conflicts.VerdictClean, []string{}
		if slices.Contains(edges, edge{q.Head, q.Protected}) {
			verdict, files = conflicts.VerdictConflict, conflictFiles
		}
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] =
			conflicts.Answer{Question: q, Verdict: verdict, Files: files, Method: conflicts.MethodVersion}
	}
	return mergewindow.Evaluate(s, answers)
}

type capOracle struct {
	verdicts, depends, passes, waits, wrongPass, wrongWait, needlessUnread int
}

func (o *capOracle) check(t *testing.T, trial, n int, got, completions capOutcome, requireJudged bool) {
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
	if requireJudged && got == capUnread && (completions == capPass || completions == capWait) {
		o.needlessUnread++
		if o.needlessUnread <= 3 {
			t.Errorf("trial %d: #%d is Not judged, but the completions agree (outcome %03b)", trial, n, completions)
		}
	}
}

func (o capOracle) report(t *testing.T, dependent bool) {
	t.Helper()
	if o.verdicts == 0 || o.passes == 0 || o.waits == 0 || dependent && o.depends == 0 {
		t.Fatalf("UNKNOWN: the check did not exercise both outcomes and the required dependence: %+v", o)
	}
	t.Logf("%d verdicts, %d depend on an unread fact, %d wrong passes, %d wrong waits, %d needless Not judged", o.verdicts, o.depends, o.wrongPass, o.wrongWait, o.needlessUnread)
}

type capTrial struct {
	iter          int
	sample        capSample
	read          mergewindow.Snapshot
	numbers       []int
	unread        []int
	got, possible [23]capOutcome
	judged        chan struct{}
}

func (d *capTrial) judge(answers mergewindow.Answers, out map[int]capOutcome) {
	for n, kind := range capOutcomes(capEvaluate(d.read, d.sample.edges, answers), out) {
		d.got[n] = kind
	}
	kinds := d.sample.readiness()
	override := make(map[int]capReadiness, len(d.unread))
	for mask := range 1 << len(d.unread) {
		for bit, n := range d.unread {
			override[n] = kinds[n].completions()[mask>>bit&1]
		}
		capOutcomes(capEvaluate(d.sample.snapshot(override), d.sample.edges, answers), out)
		for _, n := range d.numbers {
			if kind, ok := out[n]; ok {
				d.possible[n] |= kind
			} else {
				d.possible[n] |= capNeither
			}
		}
	}
}

type capChoices struct {
	picks, widths []int
	read          int
}

func (c *capChoices) intN(n int) int {
	if c.read == len(c.picks) {
		c.picks, c.widths = append(c.picks, 0), append(c.widths, n)
	}
	pick := c.picks[c.read]
	c.read++
	return pick
}

func (c *capChoices) next() bool {
	for k := c.read - 1; k >= 0; k-- {
		c.picks[k]++
		if c.picks[k] < c.widths[k] {
			c.picks, c.widths, c.read = c.picks[:k+1], c.widths[:k+1], 0
			return true
		}
	}
	return false
}

func capJudge(trials []capTrial) *sync.WaitGroup {
	var next atomic.Int64
	judges := new(sync.WaitGroup)
	for range runtime.GOMAXPROCS(0) {
		judges.Go(func() {
			answers, out := make(mergewindow.Answers), make(map[int]capOutcome)
			for k := next.Add(1) - 1; k < int64(len(trials)); k = next.Add(1) - 1 {
				trials[k].judge(answers, out)
				close(trials[k].judged)
			}
		})
	}
	return judges
}

func TestQueueCapCompletionInvariant(t *testing.T) {
	t.Parallel()
	t.Run("stacks and holders", func(t *testing.T) {
		r := rand.New(rand.NewSource(2331))
		const draws = 20000
		var trials []capTrial
		for iter := range draws {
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
			unread := make([]int, 0, 4)
			kinds := c.readiness()
			for n, r := range kinds {
				if r.completions() != nil {
					unread = append(unread, n)
				}
			}
			if len(unread) == 0 || len(unread) > 4 {
				continue
			}
			trials = append(trials, capTrial{iter: iter, sample: c, read: s, numbers: numbers, unread: unread, judged: make(chan struct{})})
		}
		judges := capJudge(trials)
		var oracle capOracle
		var evaluatedWorlds int
		for k := range trials {
			d := &trials[k]
			<-d.judged
			evaluatedWorlds += 1 << len(d.unread)
			for n, kind := range d.got {
				if kind == 0 {
					continue
				}
				if kind == capPass && d.possible[n] != capPass && oracle.wrongPass < 3 {
					t.Logf("trial %d snapshot: %+v", d.iter, d.sample)
				}
				oracle.check(t, d.iter, n, kind, d.possible[n], false)
			}
		}
		judges.Wait()
		oracle.report(t, true)
		t.Logf("evaluated %d eligible partial inputs from %d draws and evaluated %d completions", len(trials), draws, evaluatedWorlds)
	})
	for _, cases := range []struct {
		scenario string
		inputs   int
	}{
		{"equal ranks", 2}, {"recorded entries", 100}, {"moving heads", 200}, {"unread ranks", 150}, {"two unread ranks", 100},
		{"impossible heads", 102}, {"rank-only candidates", 100}, {"unread queue place", 100}, {"unread stack", 100},
	} {
		scenario := cases.scenario
		t.Run(scenario, func(t *testing.T) {
			var choices capChoices
			var oracle capOracle
			out := make(map[int]capOutcome)
			iter := 0
			for ; ; iter++ {
				read, completions := capCompletionSnapshots(&choices, scenario)
				const subject = 10
				var edges []edge
				if scenario == "two unread ranks" {
					edges = []edge{{"h11", "h90"}, {"h13", "h90"}}
				}
				if scenario == "unread queue place" && read.QueueCap == 2 {
					edges = []edge{{"h10", "h11"}}
				}
				got := capOutcomes(evaluate(read, edges...), out)[subject]
				var want capOutcome
				for _, completed := range completions {
					outcome := capOutcomes(evaluate(completed, edges...), out)[subject]
					if outcome == 0 {
						t.Fatalf("UNKNOWN: %s trial %d omitted #%d from a completion", scenario, iter, subject)
					}
					want |= outcome
				}
				if got == 0 || want == 0 {
					t.Fatalf("UNKNOWN: %s trial %d did not compare #%d", scenario, iter, subject)
				}
				requireJudged := scenario == "recorded entries" || scenario == "impossible heads" || scenario == "rank-only candidates"
				oracle.check(t, iter, subject, got, want, requireJudged)
				if scenario == "unread queue place" && want&(want-1) != 0 && got != capUnread {
					t.Fatalf("trial %d: verdict %03b must be Not judged when queue readings disagree (%03b)", iter, got, want)
				}
				if !choices.next() {
					break
				}
			}
			if iter+1 != cases.inputs {
				t.Fatalf("UNKNOWN: %s enumerated %d inputs, want %d", scenario, iter+1, cases.inputs)
			}
			oracle.report(t, scenario != "recorded entries" && scenario != "impossible heads" && scenario != "rank-only candidates")
		})
	}
}

func capCompletionSnapshots(c *capChoices, scenario string) (mergewindow.Snapshot, []mergewindow.Snapshot) {
	owners := capOwnersUnread.apply
	low := func() bool { return c.intN(2) == 0 }
	var rank int
	drawRank := func() { rank = 15 + c.intN(50) }
	known := func(n int) mergewindow.PullRequest { return pull(n, issueAt("ACME", rank)) }
	switch scenario {
	case "equal ranks":
		limit := 1 + c.intN(2)
		subject := pull(10, noIssue)
		return capped(limit, nil, subject, pull(9, noIssue, owners)),
			[]mergewindow.Snapshot{
				capped(limit, nil, subject, pull(9, noIssue)),
				capped(limit, nil, subject, pull(9, noIssue, failedChecks)),
			}
	case "recorded entries":
		limit := 1 + c.intN(2)
		drawRank()
		read := capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), func(p *mergewindow.PullRequest) {
			p.Unread = []string{mergewindow.UnreadQueue}
			unreadChecks(p)
		}), known(10))
		return read, []mergewindow.Snapshot{
			capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), queued), known(10)),
			capped(limit, inQueue(5), pull(5, issueAt("ACME", 5), changesRequested), known(10)),
		}
	case "moving heads":
		limit := 2 + c.intN(2)
		drawRank()
		moving := func() mergewindow.PullRequest {
			return pull(7, issueAt("ACME", 5), func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} })
		}
		if low() {
			return capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), capStateUnread.apply), known(10)),
				[]mergewindow.Snapshot{
					capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7))), known(10)),
					capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), func(p *mergewindow.PullRequest) { p.Draft = true }), known(10)),
				}
		}
		return capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), owners), known(10)),
			[]mergewindow.Snapshot{
				capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7))), known(10)),
				capped(limit, nil, moving(), pull(8, issueAt("ACME", 6), atHead(headOf(7)), failedChecks), known(10)),
			}
	case "unread ranks":
		limit := 1 + c.intN(3)
		drawRank()
		snapshot := func(upperRank mergewindow.DeliveryRank, edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			return capped(limit, nil, pull(1, issueAt("ACME", rank+10), layerOf(5, "main")),
				pull(2, upperRank, layerOf(5, "b1")), known(10), pull(11, issueAt("ACME", rank+5), edit))
		}
		read := snapshot(mergewindow.DeliveryRank{Unread: "the Dispatch issue of #2"}, owners)
		var completions []mergewindow.Snapshot
		for _, place := range []int{1, rank, 100} {
			for _, readiness := range []capReadiness{capReady, capChangesRequested} {
				completions = append(completions, snapshot(issueAt("ACME", place), readiness.apply))
			}
		}
		return read, completions
	case "two unread ranks":
		entries := inQueue(90)
		limit := 3 + c.intN(2)
		drawRank()
		snapshot := func(a, b mergewindow.DeliveryRank, edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			return capped(limit, entries,
				pull(90, issueAt("ACME", 1), queued),
				pull(10, issueAt("ACME", rank), layerOf(5, "main")),
				pull(11, a, layerOf(5, "b10")),
				pull(12, issueAt("ACME", rank), layerOf(6, "main")),
				pull(13, b, layerOf(6, "b12")),
				pull(14, issueAt("ACME", rank-1), edit),
			)
		}
		read := snapshot(mergewindow.DeliveryRank{Unread: "the Dispatch issue of #11"},
			mergewindow.DeliveryRank{Unread: "the Dispatch issue of #13"}, owners)
		var completions []mergewindow.Snapshot
		for _, a := range []int{rank - 2, rank + 1} {
			for _, b := range []int{rank - 2, rank + 1} {
				for _, state := range []capReadiness{capReady, capChangesRequested} {
					completions = append(completions, snapshot(issueAt("ACME", a), issueAt("ACME", b), state.apply))
				}
			}
		}
		return read, completions
	case "impossible heads":
		limit := 1 + c.intN(2)
		if low() {
			unread := mergewindow.DeliveryRank{Unread: "the Dispatch issue of #12"}
			return capBlockedRankSnapshot(limit, 10, unread, owners), []mergewindow.Snapshot{
				capBlockedRankSnapshot(limit, 10, issueAt("ACME", 1), capReady.apply),
				capBlockedRankSnapshot(limit, 10, issueAt("ACME", 100), changesRequested),
			}
		}
		drawRank()
		snapshot := func(edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			prs := []mergewindow.PullRequest{
				pull(1, issueAt("ACME", 5), layerOf(9, "main"), capNoApproval.apply),
				pull(9, issueAt("ACME", rank-1)),
				known(10),
			}
			for n := 11; n <= 15; n++ {
				prs = append(prs, pull(n, issueAt("ACME", n), layerOf(9, "b1"), edit))
			}
			return capped(limit, nil, prs...)
		}
		return snapshot(owners), []mergewindow.Snapshot{snapshot(capReady.apply), snapshot(changesRequested)}
	case "rank-only candidates":
		limit := 1
		drawRank()
		if low() {
			limit = 3
		}
		snapshot := func(lender mergewindow.DeliveryRank) mergewindow.Snapshot {
			return capped(limit, nil,
				pull(30, issueAt("ACME", rank-1), layerOf(7, "main")),
				pull(31, lender, layerOf(7, "b30")),
				known(10),
			)
		}
		return snapshot(mergewindow.DeliveryRank{Unread: "the Dispatch issue of #31"}), []mergewindow.Snapshot{
			snapshot(issueAt("ACME", 1)), snapshot(issueAt("ACME", 100)),
		}
	case "unread queue place":
		limit := 2
		var entries []mergewindow.QueueEntry
		drawRank()
		if low() {
			limit, entries = 1, inQueue(90)
		}
		snapshot := func(edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			s := capped(limit, entries, pull(10, issueAt("ACME", rank), failedChecks, edit),
				pull(11, issueAt("ACME", rank-1)))
			s.Admission = mergewindow.RequireHeadCIOK
			return s
		}
		return snapshot(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadQueue} }), []mergewindow.Snapshot{
			snapshot(func(*mergewindow.PullRequest) {}), snapshot(queued),
		}
	case "unread stack":
		limit := 2
		drawRank()
		if low() {
			limit = 3
		}
		snapshot := func(edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
			return capped(limit, nil, known(10),
				pull(12, issueAt("ACME", rank+10), layerOf(9, "main")),
				pull(11, issueAt("ACME", rank-1), layerOf(9, "b12"), edit))
		}
		return snapshot(func(p *mergewindow.PullRequest) { p.Unread = []string{mergewindow.UnreadStack} }), []mergewindow.Snapshot{
			snapshot(capReady.apply), snapshot(func(p *mergewindow.PullRequest) { p.Stack = nil }),
		}
	}
	panic("unknown queue cap fixture")
}

func capBlockedRankSnapshot(limit, subject int, lender mergewindow.DeliveryRank, edit func(*mergewindow.PullRequest)) mergewindow.Snapshot {
	prs := []mergewindow.PullRequest{
		pull(1, issueAt("ACME", 10), layerOf(9, "main"), capNoApproval.apply),
		pull(11, issueAt("ACME", 15), layerOf(9, "b1")),
		pull(12, lender, layerOf(9, "b11")),
		pull(21, issueAt("ACME", 40)),
		pull(subject, issueAt("ACME", 50)),
	}
	for n := 31; n <= 34; n++ {
		prs = append(prs, pull(n, issueAt("ACME", 60+n), edit))
	}
	return capped(limit, nil, prs...)
}

func TestReplayCostAtTwoHundredHeads(t *testing.T) {
	const count = 200
	prs := make([]mergewindow.PullRequest, 0, count)
	var edges []edge
	for n := 1; n <= count; n++ {
		var edit []func(*mergewindow.PullRequest)
		if n%2 == 0 {
			edit = append(edit, capReviewsUnread.apply)
		}
		prs = append(prs, pull(n, issueAt("ACME", n), edit...))
		if n > 1 {
			edges = append(edges, conflictEdges(headOf(n-1), headOf(n))...)
		}
	}
	s := window(prs...)
	a := answer(s, edges...)
	// The limit is CPU time on the thread that runs Evaluate, which runs on one goroutine. Other
	// work on the runner's CPUs makes the wall clock slower, but it does not add to this time.
	const limit = 500 * time.Millisecond
	best := time.Duration(1<<63 - 1)
	for range 3 {
		heads := 0
		took := cputest.OnThread(func() { heads = len(mergewindow.Evaluate(s, a).Heads) })
		best = min(best, took)
		if heads != count {
			t.Fatalf("judged %d heads, want %d", heads, count)
		}
		if best < limit {
			break
		}
		if best > 2*limit {
			break
		}
	}
	t.Logf("%d heads: Evaluate used %s of CPU time on its thread (limit %s)", count, best, limit)
	if best >= limit {
		t.Errorf("evaluating %d heads uses %s or more of CPU time", count, limit)
	}
}

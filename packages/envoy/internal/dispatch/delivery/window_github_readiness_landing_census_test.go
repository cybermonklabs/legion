package delivery

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

// landingCensusRig runs the readiness repair of acme/widgets on a fake clock and counts the requests
// GitHub receives: charged, the installation token's GraphQL queries and REST reads, and total, those
// and the token requests. It uses only what main 81a9b210 has, so the same file measures either build.
type landingCensusRig struct {
	r       *WindowReconcile
	fake    *windowTestGitHub
	clk     *clocktest.Fake
	in      *Intake
	start   time.Time
	numbers []int
	base    string
	pushes  int
	charged atomic.Int64
	total   atomic.Int64
	// batches counts the readiness batches GitHub received: queries that read pull requests by
	// alias with their check rollups.
	batches atomic.Int64
}

// startLandingCensusRig reads numbers at the base "base", answered MERGEABLE, and, where landing,
// stages them in a merge bot staging that passed, so each is a landing pull request.
func startLandingCensusRig(t *testing.T, landing bool, numbers ...int) *landingCensusRig {
	t.Helper()
	clk := clocktest.New(windowTestStart)
	r, fake := newReadinessTestReconcileWithClock(t, clk)
	for _, n := range numbers {
		if n != 7 {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		}
	}
	rig := &landingCensusRig{r: r, fake: fake, clk: clk, numbers: numbers, base: "base",
		in: &Intake{pool: r.pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"},
			heldDurable: heldDurable{tuning: tuningFor(t)}}}
	rig.answer(func(int) string { return "MERGEABLE" })
	primeReadiness(t, r)
	if !rig.answered(t) {
		t.Fatalf("control: the first read stored no MERGEABLE answer at base for %v", numbers)
	}
	if landing {
		rig.stage(t, numbers...)
	}
	fake.mu.Lock()
	fake.recordRequest = func(req *http.Request) {
		rig.total.Add(1)
		if !strings.HasPrefix(req.URL.Path, "/app/") && !strings.HasSuffix(req.URL.Path, "/installation") {
			rig.charged.Add(1)
		}
	}
	fake.readinessQueryTime = func(_, query string) {
		if strings.Contains(query, "p0:pullRequest") && strings.Contains(query, "readinessHead:statusCheckRollup") {
			rig.batches.Add(1)
		}
	}
	fake.mu.Unlock()
	rig.start = clk.Now()
	return rig
}

func landingCensusPull(number int, head, mergeable, base string) map[string]any {
	p := windowTestPull(number, "main")
	p["headRefOid"] = head
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
	p["reviewDecision"], p["mergeable"] = "APPROVED", mergeable
	p["statusCheckRollup"] = nil
	p["potentialMergeCommit"] = map[string]any{
		"oid":               "test-merge-" + head,
		"parents":           map[string]any{"nodes": []any{map[string]any{"oid": base}, map[string]any{"oid": head}}},
		"statusCheckRollup": nil,
	}
	return p
}

// answer has GitHub answer each of the rig's pull requests at its head row's head and the rig's base.
func (rig *landingCensusRig) answer(mergeable func(number int) string) {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	rig.fake.base = rig.base
	rig.fake.pulls = nil
	for _, n := range rig.numbers {
		head := fmt.Sprintf("head-%d", n)
		if held, ok := rig.fake.direct[n]; ok {
			head, _ = held["headRefOid"].(string)
		}
		p := landingCensusPull(n, head, mergeable(n), rig.base)
		rig.fake.direct[n] = p
		rig.fake.pulls = append(rig.fake.pulls, p)
	}
}

func (rig *landingCensusRig) answerAll(mergeable string) {
	rig.answer(func(int) string { return mergeable })
}

// answerOlder has GitHub answer each of the rig's pull requests MERGEABLE with a test merge of its
// head on merge, an older commit of the default branch, and tip as the branch's tip.
func (rig *landingCensusRig) answerOlder(tip, merge string) {
	rig.answerAll("MERGEABLE")
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	for _, n := range rig.numbers {
		p := rig.fake.direct[n]
		p["baseRef"] = map[string]any{"target": map[string]any{"oid": tip}}
		p["potentialMergeCommit"].(map[string]any)["parents"] = map[string]any{"nodes": []any{
			map[string]any{"oid": merge}, map[string]any{"oid": p["headRefOid"]}}}
	}
}

// stage puts numbers, at their heads head-<number>, in a merge bot staging that passed.
func (rig *landingCensusRig) stage(t *testing.T, numbers ...int) {
	t.Helper()
	members := make([]string, len(numbers))
	for i, n := range numbers {
		members[i] = fmt.Sprintf(`{"number":%d,"head":"head-%d"}`, n, n)
	}
	if _, err := rig.r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), $1, $2::jsonb, '[]', 'passed')`,
		rig.base, "["+strings.Join(members, ",")+"]"); err != nil {
		t.Fatal(err)
	}
}

// pushBase moves the default branch from the rig's base to after, as GitHub's push event does.
func (rig *landingCensusRig) pushBase(t *testing.T, after string) {
	t.Helper()
	rig.pushes++
	push := windowBodyEnvelope(t, fmt.Sprintf("landing-census-push-%d", rig.pushes), "push.branch.main", "push",
		windowPushBody(rig.base, after, "unrelated.txt"))
	if _, failed := rig.in.route(t.Context(), nil, push); len(failed) != 0 {
		t.Fatalf("route the push of %s: %v", after, failed)
	}
	var stored string
	if err := rig.r.pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = 'acme/widgets'`).Scan(&stored); err != nil || stored != after {
		t.Fatalf("control: after the push of %s the repository's base is %q (%v)", after, stored, err)
	}
	rig.base = after
}

func (rig *landingCensusRig) reads() int {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	total := 0
	for _, n := range rig.numbers {
		total += rig.fake.initialReads[n]
	}
	return total
}

func (rig *landingCensusRig) readsOf(number int) int {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	return rig.fake.initialReads[number]
}

// answered is whether the stored facts of every pull request of the rig hold GitHub's MERGEABLE
// answer at the rig's base, read after the last event that made them unread.
func (rig *landingCensusRig) answered(t *testing.T) bool {
	t.Helper()
	var held int
	if err := rig.r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts
		where repo = 'acme/widgets' and number = any($1) and github_readiness->>'conflict' = 'MERGEABLE' and github_readiness->>'base' = $2
			and coalesce(github_readiness_invalidated_at < (github_readiness->>'read_at')::timestamptz, true)`,
		rig.numbers, rig.base).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held == len(rig.numbers)
}

// plant sends GitHub one query of the rig's own: the control that a census which counts more
// requests on one side is seen.
func (rig *landingCensusRig) plant(t *testing.T) {
	t.Helper()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rig.r.query(t.Context(), repo, `query($owner:String!,$name:String!){repository(owner:$owner,name:$name){nameWithOwner}rateLimit{cost}}`,
		windowPullVariables{Owner: "acme", Name: "widgets"}, &windowDirectRead{}, &windowPassCost{})
}

type landingCensusPath struct {
	name     string
	landing  bool
	numbers  []int
	span     time.Duration
	answerAt time.Duration
	script   func(t *testing.T, rig *landingCensusRig, at time.Duration)
	// charged and total are the most requests the path may cost.
	charged, total int64
	// reads, where set, are the times the path must read at: main's, where the head must send the
	// reads main sends at main's times. The census marks such a path for the comparison of the times.
	reads []time.Duration
}

type landingCensusRun struct {
	charged, total int64
	wakes          int
	reads          []time.Duration
	stored         time.Duration
}

// runLandingCensusPath runs the path's script at 0 and then, each windowWakeGap up to its span, its
// script and one run of the readiness repair, as a repair that a wake runs every windowWakeGap.
func runLandingCensusPath(t *testing.T, p landingCensusPath) landingCensusRun {
	t.Helper()
	rig := startLandingCensusRig(t, p.landing, p.numbers...)
	charged, total := rig.charged.Load(), rig.total.Load()
	if p.script != nil {
		p.script(t, rig, 0)
	}
	reads := rig.reads()
	run := landingCensusRun{stored: -1}
	for at := windowWakeGap; at <= p.span; at += windowWakeGap {
		rig.clk.Set(rig.start.Add(at))
		if p.script != nil {
			p.script(t, rig, at)
		}
		_, _ = rig.r.refreshGitHubReadiness(t.Context())
		run.wakes++
		if now := rig.reads(); now > reads {
			run.reads = append(run.reads, at)
			reads = now
		}
		if run.stored < 0 && p.answerAt > 0 && at >= p.answerAt && rig.answered(t) {
			run.stored = at
		}
	}
	if os.Getenv("REQUEST_CENSUS_PLANT") != "" {
		rig.plant(t)
	}
	run.charged, run.total = rig.charged.Load()-charged, rig.total.Load()-total
	return run
}

// landingPushScript pushes the default branch from base to base-2 at 0, where GitHub answers
// UNKNOWN, and answers MERGEABLE from answerAt (never where zero), at the first wake from then.
func landingPushScript(answerAt time.Duration) func(*testing.T, *landingCensusRig, time.Duration) {
	return func(t *testing.T, rig *landingCensusRig, at time.Duration) {
		switch {
		case at == 0:
			rig.pushBase(t, "base-2")
			rig.answerAll("UNKNOWN")
		case answerAt > 0 && at >= answerAt && at-windowWakeGap < answerAt:
			rig.answerAll("MERGEABLE")
		}
	}
}

// TestLandingReadRequestsPerPath counts the requests GitHub receives from the readiness repair, woken
// every windowWakeGap, on each path: landing pull requests after a push to the default branch while
// GitHub computes their merge or answers at an older commit, and pull requests whose read GitHub
// leaves out or fails. charged counts the installation token's GraphQL queries and REST reads, total
// those and the token requests. It also measures how long after GitHub's answer the stored facts
// hold it, and, on a path that sets reads, the times it reads at. With REQUEST_CENSUS_OUT set it
// appends each count, the wakes it ran, the reads and each delay to that file instead of checking
// them, over a wider grid of answer times, so the same test measures any build; REQUEST_CENSUS_PLANT
// adds one query of its own to each path.
func TestLandingReadRequestsPerPath(t *testing.T) {
	t.Parallel()
	out := os.Getenv("REQUEST_CENSUS_OUT")
	omitted := func(answerAt time.Duration) func(*testing.T, *landingCensusRig, time.Duration) {
		return func(t *testing.T, rig *landingCensusRig, at time.Duration) {
			switch {
			case at == 0:
				rig.fake.mu.Lock()
				rig.fake.omitDirect = map[int]bool{7: true}
				rig.fake.mu.Unlock()
				invalidateReadinessTest(t, rig.r, 7)
			case answerAt > 0 && at == answerAt:
				rig.fake.mu.Lock()
				rig.fake.omitDirect = nil
				rig.fake.mu.Unlock()
			}
		}
	}
	failed := func(t *testing.T, rig *landingCensusRig, at time.Duration) {
		if at == 0 {
			rig.fake.mu.Lock()
			rig.fake.nodeRefused, rig.fake.refuseInternal = map[int]string{7: "."}, true
			rig.fake.mu.Unlock()
			invalidateReadinessTest(t, rig.r, 7)
		}
	}
	for _, p := range []landingCensusPath{
		{name: "a base push with 3 landing pull requests answered from 60 s", landing: true, numbers: []int{7, 8, 9},
			span: 2 * time.Minute, answerAt: time.Minute, script: landingPushScript(time.Minute), charged: 12, total: 12},
		{name: "a landing pull request GitHub answers 3 s after the base push", landing: true, numbers: []int{7},
			span: 30 * time.Second, answerAt: 3 * time.Second, script: landingPushScript(3 * time.Second), charged: 4, total: 4,
			reads: []time.Duration{2 * time.Second, 4 * time.Second}},
		{name: "a landing pull request after a second base push at 60 s, answered from 100 s", landing: true, numbers: []int{7},
			span: 150 * time.Second, answerAt: 100 * time.Second, charged: 22, total: 22,
			script: func(t *testing.T, rig *landingCensusRig, at time.Duration) {
				switch at {
				case 0:
					rig.pushBase(t, "base-2")
					rig.answerAll("UNKNOWN")
				case time.Minute:
					rig.pushBase(t, "base-3")
					rig.answerAll("UNKNOWN")
				case 100 * time.Second:
					rig.answerAll("MERGEABLE")
				}
			}},
		{name: "a landing pull request GitHub never answers, over 3 min", landing: true, numbers: []int{7},
			span: 3 * time.Minute, script: landingPushScript(0), charged: 14, total: 14},
		{name: "2 landing pull requests unknown from 2 s and 4 s, answered from 6 s", landing: true, numbers: []int{7, 8},
			span: 40 * time.Second, answerAt: 6 * time.Second, charged: 6, total: 6,
			script: func(t *testing.T, rig *landingCensusRig, at time.Duration) {
				switch at {
				case 0:
					rig.pushBase(t, "base-2")
					rig.answer(func(n int) string {
						if n == 7 {
							return "MERGEABLE"
						}
						return "UNKNOWN"
					})
				case 4 * time.Second:
					rig.answerAll("UNKNOWN")
					invalidateReadinessTest(t, rig.r, 7)
				case 6 * time.Second:
					rig.answerAll("MERGEABLE")
				}
			}},
		{name: "a landing pull request whose readiness sweep at 70 s stores unknown while it waits, over 200 s", landing: true, numbers: []int{7},
			span: 200 * time.Second, charged: 20, total: 20,
			script: func(t *testing.T, rig *landingCensusRig, at time.Duration) {
				landingPushScript(0)(t, rig, at)
				if at == 70*time.Second {
					lists := rig.readsOf(7)
					_ = rig.r.sweepGitHubReadiness(t.Context())
					if rig.readsOf(7) == lists {
						t.Fatalf("control: the sweep at %s did not read #7", at)
					}
				}
			}},
		{name: "a landing pull request GitHub answers with a test merge behind the tip until 40 s, then at the tip", landing: true,
			numbers: []int{7}, span: 2 * time.Minute, answerAt: 40 * time.Second, charged: 17, total: 17,
			script: func(t *testing.T, rig *landingCensusRig, at time.Duration) {
				switch at {
				case 0:
					rig.pushBase(t, "base-2")
					rig.answerOlder("base-2", "base")
				case 40 * time.Second:
					rig.answerAll("MERGEABLE")
				}
			}},
		{name: "a pull request whose alias GitHub omits, over 10 min of wakes, answered from 3 min", numbers: []int{7},
			span: 10 * time.Minute, answerAt: 3 * time.Minute, charged: 8, total: 8, script: omitted(3 * time.Minute)},
		{name: "a pull request whose alias GitHub fails, never answered, over 10 min of wakes", numbers: []int{7},
			span: 10 * time.Minute, charged: 10, total: 10, script: failed},
		{name: "a pull request whose alias GitHub omits, never answered, over 1 hour of wakes every 2 s", numbers: []int{7},
			span: time.Hour, charged: 20, total: 20, script: omitted(0)},
		{name: "a pull request whose alias GitHub fails, never answered, over 1 hour of wakes every 2 s", numbers: []int{7},
			span: time.Hour, charged: 20, total: 20, script: failed},
	} {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			run := runLandingCensusPath(t, p)
			want := int(p.span / windowWakeGap)
			if out != "" {
				appendLandingCensus(t, out, fmt.Sprintf("path=%s\tcharged=%d\ttotal=%d\twakes=%d\twant_wakes=%d\tstored_at=%s\tsame_reads=%t\treads=%v",
					p.name, run.charged, run.total, run.wakes, want, landingCensusSeconds(run.stored), p.reads != nil, run.reads))
				return
			}
			if run.wakes != want {
				t.Fatalf("control: the path ran %d wakes; want %d", run.wakes, want)
			}
			if run.charged > p.charged || run.total > p.total {
				t.Errorf("GitHub received %d charged requests and %d in all, with reads at %v; want at most %d and %d",
					run.charged, run.total, run.reads, p.charged, p.total)
			}
			if p.reads != nil && !slices.Equal(run.reads, p.reads) {
				t.Errorf("the repair read at %v; want main's reads at %v", run.reads, p.reads)
			}
			if p.answerAt > 0 && (run.stored < 0 || run.stored > p.answerAt+time.Minute) {
				t.Errorf("GitHub's answer from %s was stored at %s; want it within a minute", p.answerAt, run.stored)
			}
		})
	}
	grid := []time.Duration{14 * time.Second, 46 * time.Second, 76 * time.Second}
	if out != "" {
		grid = nil
		for at := 4 * time.Second; at <= 80*time.Second; at += 4 * time.Second {
			grid = append(grid, at)
		}
	}
	for _, answerAt := range grid {
		t.Run(fmt.Sprintf("a landing pull request answered from %s", answerAt), func(t *testing.T) {
			t.Parallel()
			run := runLandingCensusPath(t, landingCensusPath{landing: true, numbers: []int{7}, span: answerAt + 70*time.Second,
				answerAt: answerAt, script: landingPushScript(answerAt)})
			lag := run.stored - answerAt
			if out != "" {
				if run.stored < 0 {
					lag = -1
				}
				appendLandingCensus(t, out, fmt.Sprintf("delay\tanswer_from=%d\tstored_at=%s\tlag=%s",
					int(answerAt.Seconds()), landingCensusSeconds(run.stored), landingCensusSeconds(lag)))
				return
			}
			if run.stored < 0 || lag > time.Minute {
				t.Errorf("GitHub's answer from %s was stored at %s; want it within a minute", answerAt, run.stored)
			}
		})
	}
}

// landingCensusSeconds writes d in whole seconds, and "-" for a time that never came (negative).
func landingCensusSeconds(d time.Duration) string {
	if d < 0 {
		return "-"
	}
	return fmt.Sprint(int(d.Seconds()))
}

func appendLandingCensus(t *testing.T, out, line string) {
	t.Helper()
	f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, line); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

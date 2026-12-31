package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func landingTestPull(number int, mergeable, base string) map[string]any {
	head := fmt.Sprintf("head-%d", number)
	p := windowTestPull(number, "main")
	p["baseRef"] = map[string]any{"target": map[string]any{"oid": base}}
	p["reviewDecision"], p["mergeable"] = "APPROVED", mergeable
	p["statusCheckRollup"] = nil
	p["potentialMergeCommit"] = map[string]any{
		"oid": "test-merge-" + head, "parents": map[string]any{"nodes": []any{map[string]any{"oid": base}, map[string]any{"oid": head}}},
		"statusCheckRollup": nil,
	}
	return p
}

func (rig *readinessRunTest) answerLanding(numbers []int, mergeable, base string) {
	rig.answerLandingEach(numbers, func(int) string { return mergeable }, base)
}

func (rig *readinessRunTest) answerLandingEach(numbers []int, mergeable func(int) string, base string) {
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	rig.fake.base = base
	rig.fake.pulls = nil
	for _, n := range numbers {
		p := landingTestPull(n, mergeable(n), base)
		rig.fake.direct[n] = p
		rig.fake.pulls = append(rig.fake.pulls, p)
	}
}

func (rig *readinessRunTest) landingAnswered(t *testing.T, numbers []int, base string) bool {
	t.Helper()
	var answered int
	if err := rig.r.pool.QueryRow(t.Context(), `select count(*) from pull_request_window_facts
		where repo = 'acme/widgets' and number = any($1) and github_readiness->>'conflict' = $2 and github_readiness->>'base' = $3`,
		numbers, "MERGEABLE", base).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	return answered == len(numbers)
}

type landingSchedule struct {
	landing    int
	span       time.Duration
	answerFrom time.Duration
	movesAgain time.Duration
	census     time.Duration
	plant      bool
	script     func(t *testing.T, rig *readinessRunTest, numbers []int, base string, at time.Duration)
}

type landingRun struct {
	reads    []time.Duration
	queries  int
	charged  int
	total    int
	wakes    int
	answered time.Duration
}

func runLandingSchedule(t *testing.T, s landingSchedule) landingRun {
	t.Helper()
	rig := startReadinessRun(t, "APPROVED", true, false)
	numbers := []int{7}
	for n := 8; n < 7+s.landing; n++ {
		seedWindowHead(t, t.Context(), rig.r.pool, "acme/widgets", n, "main")
		numbers = append(numbers, n)
	}
	members := make([]map[string]any, len(numbers))
	for i, n := range numbers {
		members[i] = map[string]any{"number": n, "head": fmt.Sprintf("head-%d", n)}
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base', $1, '[]', 'passed')`, encoded); err != nil {
		t.Fatal(err)
	}
	rig.answerLanding(numbers, "MERGEABLE", "base")
	for range 3 {
		rig.advance(t, windowWakeGap)
	}
	var queries, rest atomic.Int32
	rig.fake.mu.Lock()
	rig.fake.beforeQuery = func() { queries.Add(1) }
	rig.fake.reply = func(_ http.ResponseWriter, path, _ string) bool {
		if path != "/graphql" && !strings.HasPrefix(path, "/app/") && !strings.HasSuffix(path, "/installation") {
			rest.Add(1)
		}
		return false
	}
	rig.fake.mu.Unlock()
	base := "base-2"
	rig.answerLanding(numbers, "UNKNOWN", base)
	rig.pushBase(t, "landing-push", "base", base)
	charged := func() int { return int(queries.Load() + rest.Load()) }
	readiness := func() int { return int(rig.reads.Load() + rig.lightReads.Load() + rig.lists.Load()) }
	byNumber := func() int { return int(rig.reads.Load() + rig.lightReads.Load()) }
	spent, asked, total, read := charged(), readiness(), int(rig.fake.requests.Load()), byNumber()
	run := landingRun{answered: -1}
	for at := windowWakeGap; at <= s.span; at += windowWakeGap {
		if s.movesAgain > 0 && at == s.movesAgain {
			rig.answerLanding(numbers, "UNKNOWN", "base-3")
			rig.pushBase(t, "landing-push-again", base, "base-3")
			base = "base-3"
		}
		if s.script != nil {
			s.script(t, rig, numbers, base, at)
		}
		if at == s.answerFrom {
			rig.answerLanding(numbers, "MERGEABLE", base)
		}
		if s.census > 0 && at == s.census {
			lists := rig.lists.Load()
			if err := rig.r.sweepGitHubReadiness(t.Context()); err != nil {
				t.Fatalf("the census at %s: %v", at, err)
			}
			if rig.lists.Load() == lists {
				t.Fatalf("control: the census at %s listed no pull request", at)
			}
			read = byNumber()
		}
		rig.advance(t, windowWakeGap)
		run.wakes++
		if now := byNumber(); now > read {
			run.reads = append(run.reads, at)
			read = now
		}
		if run.answered < 0 && s.answerFrom > 0 && at >= s.answerFrom && rig.landingAnswered(t, numbers, base) {
			run.answered = at
		}
	}
	if s.plant {
		repo, err := settingRepo("acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = rig.r.query(t.Context(), repo, `query($owner:String!,$name:String!){repository(owner:$owner,name:$name){nameWithOwner p0:pullRequest(number:7){number readinessHead:statusCheckRollup{state}}}}`,
			windowPullVariables{Owner: "acme", Name: "widgets"}, &windowDirectRead{}, &windowPassCost{})
	}
	run.queries, run.charged, run.total = readiness()-asked, charged()-spent, int(rig.fake.requests.Load())-total
	return run
}

// TestALandingPullWaitsLongerForEachUnknownMergeability: once GitHub has answered unknown for a
// landing pull request's merge at the base it holds, the readiness repair reads it again 15 s
// after the read, then 30 s, then every 60 s, and makes no other read. A move of the default branch
// is read at once, and the waits start again from 15 s. A census that answers unknown counts as
// one of the reads.
func TestALandingPullWaitsLongerForEachUnknownMergeability(t *testing.T) {
	t.Parallel()
	for _, s := range []struct {
		name       string
		schedule   landingSchedule
		gaps, then []time.Duration
	}{
		{"one push", landingSchedule{landing: 1, span: 3 * time.Minute}, []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, time.Minute}, nil},
		{"a second push at 40 s", landingSchedule{landing: 1, span: 100 * time.Second, movesAgain: 40 * time.Second}, []time.Duration{15 * time.Second}, []time.Duration{15 * time.Second, 30 * time.Second}},
		{"a census at 70 s", landingSchedule{landing: 1, span: 200 * time.Second, census: 70 * time.Second}, []time.Duration{15 * time.Second, 30 * time.Second}, []time.Duration{time.Minute, time.Minute}},
	} {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			run := runLandingSchedule(t, s.schedule)
			if run.wakes != int(s.schedule.span/windowWakeGap) {
				t.Fatalf("control: the schedule ran %d wakes; want %d", run.wakes, s.schedule.span/windowWakeGap)
			}
			if len(run.reads) == 0 || run.reads[0] > 2*windowWakeGap {
				t.Fatalf("the reads after the push came at %v; want the first within %s", run.reads, 2*windowWakeGap)
			}
			first, after := run.reads, []time.Duration(nil)
			if split := max(s.schedule.movesAgain, s.schedule.census); split > 0 {
				i := slices.IndexFunc(run.reads, func(at time.Duration) bool { return at >= split })
				if i < 0 {
					i = len(run.reads)
				}
				first, after = run.reads[:i], run.reads[i:]
				if s.schedule.census > 0 {
					after = append([]time.Duration{s.schedule.census}, after...)
				} else if len(after) == 0 || after[0] > split+2*windowWakeGap {
					t.Fatalf("the reads came at %v; want one within %s of the second push at %s", run.reads, 2*windowWakeGap, split)
				}
			}
			requireGaps := func(reads, gaps []time.Duration, since string) {
				t.Helper()
				if len(reads) != len(gaps)+1 {
					t.Fatalf("the reads came at %v; want %d %s", run.reads, len(gaps)+1, since)
				}
				for i, want := range gaps {
					if gap := reads[i+1] - reads[i]; gap < want-3*time.Second || gap > want+3*time.Second {
						t.Fatalf("the reads came at %v: %s, read %d came %s after the one before; want %s", run.reads, since, i+2, gap, want)
					}
				}
			}
			requireGaps(first, s.gaps, "after the first push")
			if s.then != nil {
				requireGaps(after, s.then, "after the second push or the census, which counts as one")
			}
		})
	}
}

// TestALandingPullWithUnknownMergeabilityIsReadAtOnceWhenItStartsToLand: unknown mergeability
// stored while a pull request does not land holds no wait; once it lands, the repair reads it at
// once, then 15 s and 30 s later.
func TestALandingPullWithUnknownMergeabilityIsReadAtOnceWhenItStartsToLand(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, false)
	rig.answerLanding([]int{7}, "UNKNOWN", "base")
	rig.editPull(t, "landing-edit-before-staging")
	for range 20 {
		rig.advance(t, windowWakeGap)
	}
	var count int
	var conflict string
	if err := rig.r.pool.QueryRow(t.Context(), `select coalesce((github_readiness_fence->>'landing_unknown')::int, 0),
		coalesce(github_readiness->>'conflict', '') from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&count, &conflict); err != nil {
		t.Fatal(err)
	}
	if count != 0 || conflict != "UNKNOWN" {
		t.Fatalf("control: before staging the evidence holds %q with a landing count of %d; want UNKNOWN and 0", conflict, count)
	}
	if _, err := rig.r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
		values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base', jsonb_build_array(jsonb_build_object('number', 7, 'head', 'head-7')), '[]', 'passed')`); err != nil {
		t.Fatal(err)
	}
	byNumber := func() int { return int(rig.reads.Load() + rig.lightReads.Load()) }
	read := byNumber()
	var reads []time.Duration
	for at := windowWakeGap; at <= 80*time.Second; at += windowWakeGap {
		rig.advance(t, windowWakeGap)
		if now := byNumber(); now > read {
			reads, read = append(reads, at), now
		}
	}
	if len(reads) != 3 || reads[0] > 2*windowWakeGap {
		t.Fatalf("after staging the reads came at %v; want one within %s, then two more", reads, 2*windowWakeGap)
	}
	for i, want := range []time.Duration{15 * time.Second, 30 * time.Second} {
		if gap := reads[i+1] - reads[i]; gap < want-3*time.Second || gap > want+3*time.Second {
			t.Fatalf("after staging the reads came at %v: read %d came %s after the one before; want %s", reads, i+2, gap, want)
		}
	}
}

// TestANewLandingHeadIsReadAtOnce: the waits after unknown answers belong to the head GitHub
// answered for. A landing pull whose head changed since that answer, with no event that marks its
// evidence stale, is due at once.
func TestANewLandingHeadIsReadAtOnce(t *testing.T) {
	t.Parallel()
	rig := startReadinessRun(t, "APPROVED", true, false)
	stage := func(head string) {
		t.Helper()
		if _, err := rig.r.pool.Exec(t.Context(), `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, verdict)
			values ('acme/widgets', gen_random_uuid(), gen_random_uuid(), 'base', jsonb_build_array(jsonb_build_object('number', 7, 'head', $1::text)), '[]', 'passed')`, head); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		tag, err := rig.r.pool.Exec(t.Context(), sql)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %v (%d rows); want one row changed", sql, err, tag.RowsAffected())
		}
	}
	due := func() time.Duration {
		t.Helper()
		at, err := rig.r.nextGitHubReadinessDeadline(t.Context(), []string{"acme/widgets"})
		if err != nil || at.IsZero() {
			t.Fatalf("read the next readiness deadline: %v (%v)", at, err)
		}
		return at.Sub(rig.r.clock.Now())
	}
	stage("head-7")
	rig.answerLanding([]int{7}, "MERGEABLE", "base")
	for range 3 {
		rig.advance(t, windowWakeGap)
	}
	rig.answerLanding([]int{7}, "UNKNOWN", "base-2")
	rig.pushBase(t, "landing-push", "base", "base-2")
	unknown := func() bool {
		o := rig.observation(t)
		return o != nil && o.Conflict == "UNKNOWN" && o.Base == "base-2"
	}
	for range 2 {
		if !unknown() {
			rig.advance(t, windowWakeGap)
		}
	}
	if !unknown() {
		t.Fatalf("control: the reads within two wakes of the push stored %+v; want unknown mergeability at base-2", rig.observation(t))
	}
	if wait := due(); wait <= 2*windowWakeGap {
		t.Fatalf("control: the read after an unknown answer is due in %s; want the 15 s wait", wait)
	}
	exec(`update pull_request_heads set head_sha = 'head-7b' where lower(repo) = 'acme/widgets' and number = 7`)
	exec(`update merge_bot_stagings set members = jsonb_build_array(jsonb_build_object('number', 7, 'head', 'head-7b')) where repo = 'acme/widgets'`)
	if wait := due(); wait > windowWakeGap {
		t.Fatalf("a landing pull whose head changed since its unknown answer is due in %s; want at once", wait)
	}
}

// TestLandingReadRequestsPerPath counts the requests GitHub receives for landing pull requests
// after a push to the default branch: three answered from the first minute, one after a second
// push, one never answered, two whose unknown answers start 2 s apart, an edit of #7 making it
// unknown at 4 s, both answered from 6 s, and one never answered with a census at 70 s. charged
// counts the installation token's GraphQL queries and REST reads, total every request GitHub
// received. It also measures how long after GitHub's answer the stored evidence holds every
// landing pull's answer. With REQUEST_CENSUS_OUT set it appends each count, the wakes it ran and
// each delay to that file instead of checking them, over a wider grid of answer times, so the same
// test measures any build; REQUEST_CENSUS_PLANT adds one query of its own to each path.
func TestLandingReadRequestsPerPath(t *testing.T) {
	t.Parallel()
	out := os.Getenv("REQUEST_CENSUS_OUT")
	staggered := func(t *testing.T, rig *readinessRunTest, numbers []int, base string, at time.Duration) {
		switch at {
		case windowWakeGap:
			rig.answerLandingEach(numbers, func(n int) string {
				if n == 7 {
					return "MERGEABLE"
				}
				return "UNKNOWN"
			}, base)
		case 2 * windowWakeGap:
			rig.answerLanding(numbers, "UNKNOWN", base)
			rig.editPull(t, "landing-edit")
		}
	}
	for _, p := range []struct {
		name                    string
		schedule                landingSchedule
		queries, charged, total int
	}{
		{"a base push with 3 landing pull requests answered from 60 s", landingSchedule{landing: 3, span: 2 * time.Minute, answerFrom: time.Minute}, 5, 8, 8},
		{"a landing pull request after a second base push at 60 s, answered from 100 s", landingSchedule{landing: 1, span: 150 * time.Second, answerFrom: 100 * time.Second, movesAgain: time.Minute}, 8, 12, 12},
		{"a landing pull request GitHub never answers", landingSchedule{landing: 1, span: 3 * time.Minute}, 6, 10, 10},
		{"2 landing pull requests unknown from 2 s and 4 s, answered from 6 s", landingSchedule{landing: 2, span: 40 * time.Second, answerFrom: 6 * time.Second, script: staggered}, 3, 6, 6},
		{"a landing pull request with a census at 70 s that answers unknown", landingSchedule{landing: 1, span: 200 * time.Second, census: 70 * time.Second}, 7, 14, 14},
	} {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			p.schedule.plant = os.Getenv("REQUEST_CENSUS_PLANT") != ""
			run := runLandingSchedule(t, p.schedule)
			if out != "" {
				appendLandingCensus(t, out, fmt.Sprintf("row=33\tpath=%s\tcharged=%d\ttotal=%d\tanswered_at=%s\twakes=%d\treads=%v", p.name, run.charged, run.total, run.answered, run.wakes, run.reads))
				return
			}
			if run.wakes != int(p.schedule.span/windowWakeGap) {
				t.Fatalf("control: the schedule ran %d wakes; want %d", run.wakes, p.schedule.span/windowWakeGap)
			}
			if run.queries > p.queries || run.charged > p.charged || run.total > p.total {
				t.Fatalf("GitHub received %d readiness queries, %d charged requests and %d in all, the reads at %v; want at most %d, %d and %d", run.queries, run.charged, run.total, run.reads, p.queries, p.charged, p.total)
			}
			if p.schedule.answerFrom > 0 && (run.answered < 0 || run.answered > p.schedule.answerFrom+time.Minute+2*windowWakeGap) {
				t.Fatalf("the answer from %s was stored at %s; want it within a minute", p.schedule.answerFrom, run.answered)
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
	for _, answerFrom := range grid {
		t.Run(fmt.Sprintf("answered from %s", answerFrom), func(t *testing.T) {
			t.Parallel()
			run := runLandingSchedule(t, landingSchedule{landing: 1, span: answerFrom + 70*time.Second, answerFrom: answerFrom})
			lag := run.answered - answerFrom
			if out != "" {
				appendLandingCensus(t, out, fmt.Sprintf("delay\tanswer_from=%d\tanswered_at=%d\tlag=%d", int(answerFrom.Seconds()), int(run.answered.Seconds()), int(lag.Seconds())))
				return
			}
			if run.answered < 0 || lag > time.Minute+2*windowWakeGap {
				t.Fatalf("GitHub's answer from %s was stored at %s; want it within a minute", answerFrom, run.answered)
			}
		})
	}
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

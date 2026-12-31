package delivery

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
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
	rig.fake.mu.Lock()
	defer rig.fake.mu.Unlock()
	rig.fake.base = base
	rig.fake.pulls = nil
	for _, n := range numbers {
		p := landingTestPull(n, mergeable, base)
		rig.fake.direct[n] = p
		rig.fake.pulls = append(rig.fake.pulls, p)
	}
}

type landingSchedule struct {
	landing    int
	span       time.Duration
	answerFrom time.Duration
	movesAgain time.Duration
	plant      bool
}

type landingRun struct {
	reads    []time.Duration
	charged  int
	total    int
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
	base := "base-2"
	rig.answerLanding(numbers, "UNKNOWN", base)
	rig.pushBase(t, "landing-push", "base", base)
	queries := func() int { return int(rig.reads.Load() + rig.lightReads.Load() + rig.lists.Load()) }
	byNumber := func() int { return int(rig.reads.Load() + rig.lightReads.Load()) }
	charged, total, read := queries(), int(rig.fake.requests.Load()), byNumber()
	run := landingRun{answered: -1}
	for at := windowWakeGap; at <= s.span; at += windowWakeGap {
		if s.movesAgain > 0 && at == s.movesAgain {
			rig.answerLanding(numbers, "UNKNOWN", "base-3")
			rig.pushBase(t, "landing-push-again", base, "base-3")
			base = "base-3"
		}
		if at == s.answerFrom {
			rig.answerLanding(numbers, "MERGEABLE", base)
		}
		rig.advance(t, windowWakeGap)
		if now := byNumber(); now > read {
			run.reads = append(run.reads, at)
			read = now
		}
		if run.answered < 0 && s.answerFrom > 0 && at >= s.answerFrom {
			if o := rig.observation(t); o != nil && o.Conflict == "MERGEABLE" && o.Base == base {
				run.answered = at
			}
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
	run.charged, run.total = queries()-charged, int(rig.fake.requests.Load())-total
	return run
}

// TestALandingPullWaitsLongerForEachUnknownMergeability: once GitHub has answered unknown for a
// landing pull request's merge at the base it holds, the readiness repair reads it again 15 s
// after the read, then 30 s, then every 60 s. A move of the default branch is read at once, and
// the waits start again from 15 s.
func TestALandingPullWaitsLongerForEachUnknownMergeability(t *testing.T) {
	t.Parallel()
	for _, s := range []struct {
		name       string
		schedule   landingSchedule
		gaps, then []time.Duration
	}{
		{"one push", landingSchedule{landing: 1, span: 3 * time.Minute}, []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, time.Minute}, nil},
		{"a second push at 40 s", landingSchedule{landing: 1, span: 100 * time.Second, movesAgain: 40 * time.Second}, []time.Duration{15 * time.Second}, []time.Duration{15 * time.Second, 30 * time.Second}},
	} {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			run := runLandingSchedule(t, s.schedule)
			if len(run.reads) == 0 || run.reads[0] > 2*windowWakeGap {
				t.Fatalf("the reads after the push came at %v; want the first within %s", run.reads, 2*windowWakeGap)
			}
			first, after := run.reads, []time.Duration(nil)
			if s.schedule.movesAgain > 0 {
				i := slices.IndexFunc(run.reads, func(at time.Duration) bool { return at >= s.schedule.movesAgain })
				if i < 0 || run.reads[i] > s.schedule.movesAgain+2*windowWakeGap {
					t.Fatalf("the reads came at %v; want one within %s of the second push at %s", run.reads, 2*windowWakeGap, s.schedule.movesAgain)
				}
				first, after = run.reads[:i], run.reads[i:]
			}
			requireGaps := func(reads, gaps []time.Duration, since string) {
				t.Helper()
				if len(reads) < len(gaps)+1 {
					t.Fatalf("the reads came at %v; want at least %d %s", run.reads, len(gaps)+1, since)
				}
				for i, want := range gaps {
					if gap := reads[i+1] - reads[i]; gap < want-3*time.Second || gap > want+3*time.Second {
						t.Fatalf("the reads came at %v: %s, read %d came %s after the one before; want %s", run.reads, since, i+2, gap, want)
					}
				}
			}
			requireGaps(first, s.gaps, "after the first push")
			if s.then != nil {
				requireGaps(after, s.then, "after the second push")
			}
		})
	}
}

// TestLandingReadRequestsPerPath counts the requests GitHub receives for landing pull requests
// after a push to the default branch: three answered from the first minute, one after a second
// push, and one never answered. It also measures how long after GitHub's answer the stored
// evidence holds it. With REQUEST_CENSUS_OUT set it appends each count and delay to that file
// instead of checking them, over a wider grid of answer times, so the same test measures any
// build; REQUEST_CENSUS_PLANT adds one request of its own to each path.
func TestLandingReadRequestsPerPath(t *testing.T) {
	t.Parallel()
	out := os.Getenv("REQUEST_CENSUS_OUT")
	for _, p := range []struct {
		name     string
		schedule landingSchedule
		charged  int
	}{
		{"a base push with 3 landing pull requests answered from 60 s", landingSchedule{landing: 3, span: 2 * time.Minute, answerFrom: time.Minute}, 5},
		{"a landing pull request after a second base push at 60 s, answered from 100 s", landingSchedule{landing: 1, span: 150 * time.Second, answerFrom: 100 * time.Second, movesAgain: time.Minute}, 8},
		{"a landing pull request GitHub never answers", landingSchedule{landing: 1, span: 3 * time.Minute}, 6},
	} {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			p.schedule.plant = os.Getenv("REQUEST_CENSUS_PLANT") != ""
			run := runLandingSchedule(t, p.schedule)
			if out != "" {
				appendLandingCensus(t, out, fmt.Sprintf("row=33\tpath=%s\tcharged=%d\ttotal=%d\tanswered_at=%s\treads=%v", p.name, run.charged, run.total, run.answered, run.reads))
				return
			}
			if run.charged > p.charged {
				t.Fatalf("GitHub received %d queries (%d requests in all), the reads at %v; want at most %d queries", run.charged, run.total, run.reads, p.charged)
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

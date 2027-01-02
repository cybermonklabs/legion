package delivery

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// landingRepairRun is what one run of the readiness repair did: how many reads of each pull request
// of the rig GitHub answered, whether GitHub received any request, and the time the run asked to run
// again, after the rig's start (negative where it asked for none).
type landingRepairRun struct {
	reads map[int]int
	asked bool
	next  time.Duration
}

// runAt runs the readiness repair once at the rig's start plus at.
func (rig *landingCensusRig) runAt(t *testing.T, at time.Duration) landingRepairRun {
	t.Helper()
	rig.clk.Set(rig.start.Add(at))
	before := make(map[int]int, len(rig.numbers))
	for _, n := range rig.numbers {
		before[n] = rig.readsOf(n)
	}
	total := rig.total.Load()
	next, err := rig.r.refreshGitHubReadiness(t.Context())
	if err != nil {
		t.Logf("the readiness repair at %s: %v", at, err)
	}
	run := landingRepairRun{reads: make(map[int]int, len(rig.numbers)), asked: rig.total.Load() != total, next: -1}
	for _, n := range rig.numbers {
		run.reads[n] = rig.readsOf(n) - before[n]
	}
	if !next.IsZero() {
		run.next = next.Sub(rig.start)
	}
	return run
}

// followWaits runs the readiness repair at at, then a second before and at each time it asks for,
// once for each wait of want. Each run at an asked time must read number and ask for the next wait of
// want after it, and no run a second before may send GitHub a request. It answers the time of the
// last run, whose asked time it does not check.
func (rig *landingCensusRig) followWaits(t *testing.T, number int, at time.Duration, want []time.Duration) time.Duration {
	t.Helper()
	run := rig.runAt(t, at)
	for i := 0; ; i++ {
		if run.reads[number] == 0 {
			t.Fatalf("the readiness repair at %s did not read #%d (waits %v)", at, number, want[:i])
		}
		if i == len(want) {
			return at
		}
		if run.next != at+want[i] {
			t.Fatalf("after its read %d of #%d, at %s, the readiness repair asked to run again at %s; want %s, the waits %v",
				i+1, number, at, run.next, at+want[i], want)
		}
		if early := rig.runAt(t, run.next-time.Second); early.asked {
			t.Fatalf("a run of the readiness repair at %s, a second before the time it asked for, sent GitHub a request (reads %v)",
				run.next-time.Second, early.reads)
		}
		at = run.next
		run = rig.runAt(t, at)
	}
}

// moveHead moves number to head, in its head row, in the staging that lands it, and at GitHub.
func (rig *landingCensusRig) moveHead(t *testing.T, number int, head string) {
	t.Helper()
	if _, err := rig.r.pool.Exec(t.Context(), `update pull_request_heads set head_sha = $2
		where lower(repo) = 'acme/widgets' and number = $1`, number, head); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.r.pool.Exec(t.Context(), `update merge_bot_stagings set members = (
			select jsonb_agg(case when (m->>'number')::int = $1 then jsonb_set(m, '{head}', to_jsonb($2::text)) else m end)
			from jsonb_array_elements(members) m)
		where repo = 'acme/widgets' and ended_at is null`, number, head); err != nil {
		t.Fatal(err)
	}
	rig.fake.mu.Lock()
	rig.fake.direct[number] = landingCensusPull(number, head, "UNKNOWN", rig.base)
	rig.fake.mu.Unlock()
}

func (rig *landingCensusRig) conflict(t *testing.T, number int) string {
	t.Helper()
	var conflict string
	if err := rig.r.pool.QueryRow(t.Context(), `select coalesce(github_readiness->>'conflict', '') from pull_request_window_facts
		where repo = 'acme/widgets' and number = $1`, number).Scan(&conflict); err != nil {
		t.Fatal(err)
	}
	return conflict
}

// landingWaits is the readiness repair's waits, in order, after reads in a row that leave a landing
// pull request owed: the wake gap, doubling to a minute.
var landingWaits = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
	time.Minute, time.Minute}

// A landing pull request (a member of a staging that passed, at the head it lands, into the default
// branch) whose conflict result GitHub has not computed after a push to that branch is read again 2 s
// after the read that got UNKNOWN, then 4, 8, 16 and 32 s, then every minute, and not before. A
// second move of the default branch, also one away and back to the commit of the last read, starts
// the waits again at 2 s.
//
// Fails where a landing pull request whose conflict result is UNKNOWN is due at each run of the
// repair, and each run that reads it asks to run again after windowWakeGap: GitHub is asked about it
// every 2 seconds until it answers. Fails too where the waits start at 15 s.
func TestALandingPullRequestGitHubAnswersUnknownIsReadAgainAfter2SecondsDoublingTo1Minute(t *testing.T) {
	t.Parallel()
	rig := startLandingCensusRig(t, true, 7)
	rig.pushBase(t, "base-2")
	rig.answerAll("UNKNOWN")
	at := rig.followWaits(t, 7, 0, landingWaits)
	at += 5 * time.Second
	rig.pushBase(t, "base-3")
	rig.answerAll("UNKNOWN")
	at = rig.followWaits(t, 7, at, landingWaits[:3])
	at += 5 * time.Second
	rig.pushBase(t, "base-away")
	rig.pushBase(t, "base-3")
	rig.answerAll("UNKNOWN")
	rig.followWaits(t, 7, at, landingWaits[:2])
}

// An UNKNOWN conflict result stored before the pull request starts to land holds no landing wait:
// the repair reads the new landing pull request at once, then waits 2 s and 4 s.
//
// Fails where a landing pull request whose conflict result is UNKNOWN is read at each run of the
// repair, which asks to run again after windowWakeGap, or where the waits start at 15 s.
func TestAnUnknownConflictResultStoredBeforeAPullRequestLandsHoldsNoLandingWait(t *testing.T) {
	t.Parallel()
	rig := startLandingCensusRig(t, false, 7)
	rig.answerAll("UNKNOWN")
	invalidateReadinessTest(t, rig.r, 7)
	if run := rig.runAt(t, 0); run.reads[7] == 0 || rig.conflict(t, 7) != "UNKNOWN" {
		t.Fatalf("setup: the repair read #7 %d times and stored the conflict result %q; want one read that stores UNKNOWN",
			run.reads[7], rig.conflict(t, 7))
	}
	rig.stage(t, 7)
	rig.followWaits(t, 7, time.Second, landingWaits[:2])
}

// A landing pull request that waits for GitHub's conflict result is read at once at a new head, and
// the waits start again at 2 s.
//
// Fails where a landing pull request whose conflict result is UNKNOWN is read at each run of the
// repair, which asks to run again after windowWakeGap, or where the waits start at 15 s.
func TestALandingPullRequestsNewHeadIsReadAtOnceAndWaits2Seconds(t *testing.T) {
	t.Parallel()
	rig := startLandingCensusRig(t, true, 7)
	rig.pushBase(t, "base-2")
	rig.answerAll("UNKNOWN")
	at := rig.followWaits(t, 7, 0, landingWaits[:3])
	at += time.Second
	rig.moveHead(t, 7, "head-7b")
	rig.followWaits(t, 7, at, landingWaits[:1])
	var head string
	if err := rig.r.pool.QueryRow(t.Context(), `select github_readiness->>'head' from pull_request_window_facts
		where repo = 'acme/widgets' and number = 7`).Scan(&head); err != nil || head != "head-7b" {
		t.Fatalf("the read at the new head stored head %q (%v); want head-7b", head, err)
	}
}

// A landing pull request that GitHub answers at an older commit of the default branch than the one
// the window knows, as where GitHub's answer lags a push or its test merge lags the tip it read, is
// owed another read, and waits for it as one whose conflict result is unknown: 2 s after that read,
// doubling to a minute. A move of the default branch makes it due at once and starts the waits again;
// GitHub's answer at the new commit ends them.
//
// Fails where such a pull request is read at each run of the repair, which asks to run again after
// windowWakeGap, or where the repair waits a minute after each read (windowReadinessRetryAfter).
func TestALandingPullRequestGitHubAnswersAtAnOlderBaseIsReadAgainAfter2SecondsDoublingTo1Minute(t *testing.T) {
	t.Parallel()
	for name, behind := range map[string]bool{"an older tip": false, "a test merge behind the tip": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := startLandingCensusRig(t, true, 7)
			older := func(merge string) {
				tip := merge
				if behind {
					tip = rig.base
				}
				rig.answerOlder(tip, merge)
			}
			rig.pushBase(t, "base-2")
			older("base")
			at := rig.followWaits(t, 7, 0, landingWaits[:6])
			var stored struct {
				conflict, base string
				behind         bool
			}
			if err := rig.r.pool.QueryRow(t.Context(), `select github_readiness->>'conflict', github_readiness->>'base',
					coalesce((github_readiness->>'base_behind_read')::boolean, false)
				from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&stored.conflict, &stored.base, &stored.behind); err != nil ||
				stored.conflict != "MERGEABLE" || stored.base != "base" || stored.behind != behind {
				t.Fatalf("the reads stored %+v (%v); want MERGEABLE at base, behind the tip read %t", stored, err, behind)
			}
			at += 5 * time.Second
			rig.pushBase(t, "base-3")
			older("base-2")
			at = rig.followWaits(t, 7, at, landingWaits[:2])
			rig.answerAll("MERGEABLE")
			at += landingWaits[2]
			if run := rig.runAt(t, at); run.reads[7] == 0 || !rig.answered(t) {
				t.Fatalf("the repair at %s read #7 %d times and stored no answer at base-3", at, run.reads[7])
			}
			if run := rig.runAt(t, at+landingWaits[0]); run.asked || run.next >= 0 {
				t.Fatalf("after the answer at base-3 the repair at %s sent GitHub a request (%t) or asked to run again at %s",
					at+landingWaits[0], run.asked, run.next)
			}
		})
	}
}

// A landing pull request whose read stores nothing, as where an invalidation comes during the read,
// keeps no count of reads to wait by, so the repair runs again after windowWakeGap, as for any
// landing pull request it read before the waits, not after windowReadinessRetryAfter.
//
// Fails where the repair waits windowReadinessRetryAfter after a run that left a landing pull request
// due: its landing waits that long for the next read.
func TestALandingPullRequestWhoseReadStoresNothingIsReadAgainAfterTheWakeGap(t *testing.T) {
	t.Parallel()
	rig := startLandingCensusRig(t, true, 7)
	rig.pushBase(t, "base-2")
	rig.answerAll("UNKNOWN")
	var once sync.Once
	var invalidated error
	rig.fake.mu.Lock()
	count := rig.fake.readinessQueryTime
	rig.fake.readinessQueryTime = func(repo, query string) {
		count(repo, query)
		if strings.Contains(query, "p0:pullRequest") && strings.Contains(query, "readinessHead:statusCheckRollup") {
			once.Do(func() {
				_, invalidated = rig.r.pool.Exec(t.Context(), `update pull_request_window_facts set github_readiness_invalidated_at = clock_timestamp()
					where repo = 'acme/widgets' and number = 7`)
			})
		}
	}
	rig.fake.mu.Unlock()
	run := rig.runAt(t, 0)
	if invalidated != nil {
		t.Fatal(invalidated)
	}
	if run.reads[7] == 0 || rig.conflict(t, 7) != "MERGEABLE" {
		t.Fatalf("setup: the repair read #7 %d times and stored the conflict result %q; want a read that stores nothing",
			run.reads[7], rig.conflict(t, 7))
	}
	if run.next != windowWakeGap {
		t.Fatalf("after a read of the landing #7 that stored nothing the repair asked to run again at %s; want %s", run.next, windowWakeGap)
	}
	if run := rig.runAt(t, windowWakeGap); run.reads[7] == 0 || rig.conflict(t, 7) != "UNKNOWN" {
		t.Fatalf("the repair at %s read #7 %d times and stored the conflict result %q; want a read that stores UNKNOWN",
			windowWakeGap, run.reads[7], rig.conflict(t, 7))
	}
}

// A pull request whose alias GitHub leaves out of the readiness batch, or answers with an error, is
// read again 30 s after that attempt, then twice as long after each such attempt in a row at the
// same head, up to 10 minutes, and not before. An invalidation newer than the attempt makes it due at
// once, and a stored answer starts the waits again.
//
// Fails where such a pull request stays due to each run of the repair: with a wake every 2 seconds
// GitHub is asked about it every 2 seconds.
func TestAPullRequestGitHubLeavesUnansweredIsReadAgainAfter30SecondsDoublingTo10Minutes(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]func(g *windowTestGitHub, on bool){
		"omitted alias": func(g *windowTestGitHub, on bool) {
			g.omitDirect = nil
			if on {
				g.omitDirect = map[int]bool{7: true}
			}
		},
		"failed alias": func(g *windowTestGitHub, on bool) {
			g.nodeRefused, g.refuseInternal = nil, on
			if on {
				g.nodeRefused = map[int]string{7: "."}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := startLandingCensusRig(t, false, 7)
			leave := func(on bool) {
				rig.fake.mu.Lock()
				fault(rig.fake, on)
				rig.fake.mu.Unlock()
			}
			leave(true)
			invalidateReadinessTest(t, rig.r, 7)
			at := rig.followWaits(t, 7, 0, []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
				8 * time.Minute, 10 * time.Minute, 10 * time.Minute})
			at += time.Minute
			invalidateReadinessTest(t, rig.r, 7)
			if run := rig.runAt(t, at); run.reads[7] == 0 {
				t.Fatalf("the repair at %s did not read #7 after an invalidation newer than its attempt", at)
			}
			leave(false)
			at += time.Second
			invalidateReadinessTest(t, rig.r, 7)
			if run := rig.runAt(t, at); run.reads[7] == 0 || !rig.answered(t) {
				t.Fatalf("setup: the repair at %s read #7 %d times and stored no answer", at, run.reads[7])
			}
			leave(true)
			invalidateReadinessTest(t, rig.r, 7)
			rig.followWaits(t, 7, at+time.Second, []time.Duration{30 * time.Second})
		})
	}
}

// A landing pull request that waits for GitHub's conflict result takes a spare place in a batch the
// repair sends anyway for another pull request, and its next wait counts from that read.
//
// Fails where a landing pull request whose conflict result is UNKNOWN is read at each run of the
// repair, which asks to run again after windowWakeGap, or where the waits start at 15 s.
func TestAWaitingLandingPullRequestRidesInABatchTheRepairSendsAnyway(t *testing.T) {
	t.Parallel()
	rig := startLandingCensusRig(t, false, 7, 8)
	rig.stage(t, 7)
	rig.pushBase(t, "base-2")
	rig.answer(func(n int) string {
		if n == 7 {
			return "UNKNOWN"
		}
		return "MERGEABLE"
	})
	if run := rig.runAt(t, 0); run.reads[7] == 0 || run.next != landingWaits[0] {
		t.Fatalf("the repair read #7 %d times after the push and asked to run again at %s; want a read and %s",
			run.reads[7], run.next, landingWaits[0])
	}
	batches := rig.batches.Load()
	invalidateReadinessTest(t, rig.r, 8)
	run := rig.runAt(t, time.Second)
	if run.reads[7] != 1 || run.reads[8] != 1 || rig.batches.Load()-batches != 1 {
		t.Fatalf("the repair at 1s read #7 %d times and #8 %d times in %d readiness batches; want one read of each in one batch",
			run.reads[7], run.reads[8], rig.batches.Load()-batches)
	}
	if want := time.Second + landingWaits[1]; run.next != want {
		t.Fatalf("after #7 rode in #8's batch at 1s the repair asked to run again at %s; want %s", run.next, want)
	}
	if got := rig.conflict(t, 7) + " " + rig.conflict(t, 8); got != "UNKNOWN MERGEABLE" {
		t.Fatalf("the batch stored the conflict results %s; want UNKNOWN MERGEABLE", got)
	}
}

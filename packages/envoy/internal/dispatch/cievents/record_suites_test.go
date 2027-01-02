package cievents

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func wholeSuite(t *testing.T, pool *store.Pool, seq *sequence, id, run int64, sha, name string) {
	t.Helper()
	applyEach(t, pool, newTestAttempt(run, 1, id, sha, stamp(10)).delivery(t, seq.take()),
		runDelivery(t, id*10, id, sha, name, stamp(20), stamp(30), seq.take()),
		newTestSuite(id, sha, 1, stamp(40)).delivery(t, seq.take()))
}

// A gap touches the names of its own suite and every name the record does not hold at the head,
// never a name of another suite (plan D5): (a) a run of suite S with no S stored; (b) a GitHub
// Actions suite with no workflow run; (c) attempts 1 and 3 with no 2; (d) all held, whole; with S
// not stored, (e) its newest attempt running reads suite_running and (f) its newest attempt
// completed reads suite_missing (D15's running count). Mutants: a gap touching every name of the
// head (lint, of a whole suite, is touched; fails); any completed attempt read as the newest (fails
// (e)).
func TestAGapTouchesOnlyTheNamesOfItsSuite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		feed   func(t *testing.T, pool *store.Pool, seq *sequence, sha string)
		reason string
	}{
		{"(a) a run's suite not stored", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, runDelivery(t, 80011, 8001, sha, "build", stamp(20), stamp(30), seq.take()))
		}, GapSuiteRunning},
		{"(b) an Actions suite with no workflow run", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, runDelivery(t, 80011, 8001, sha, "build", stamp(20), stamp(30), seq.take()),
				newTestSuite(8001, sha, 1, stamp(40)).delivery(t, seq.take()))
		}, GapNoWorkflowRun},
		{"(c) attempts 1 and 3", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, newTestAttempt(9011, 1, 8001, sha, stamp(10)).delivery(t, seq.take()),
				newTestAttempt(9011, 3, 8001, sha, stamp(11)).delivery(t, seq.take()),
				runDelivery(t, 80011, 8001, sha, "build", stamp(20), stamp(30), seq.take()),
				newTestSuite(8001, sha, 1, stamp(40)).delivery(t, seq.take()))
			insertJob(t, pool, 80011, 9011, 3, sha)
		}, GapAttemptMissing},
		{"(d) all held", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			wholeSuite(t, pool, seq, 8001, 9011, sha, "build")
		}, ""},
		{"(e) a run's suite not stored, its newest attempt running", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			two := newTestAttempt(9011, 2, 8001, sha, stamp(12))
			two.status, two.conclusion = "in_progress", nil
			applyEach(t, pool, newTestAttempt(9011, 1, 8001, sha, stamp(10)).delivery(t, seq.take()), two.delivery(t, seq.take()),
				runDelivery(t, 80011, 8001, sha, "build", stamp(20), stamp(30), seq.take()))
		}, GapSuiteRunning},
		{"(f) a run's suite not stored, its newest attempt completed", func(t *testing.T, pool *store.Pool, seq *sequence, sha string) {
			applyEach(t, pool, newTestAttempt(9011, 1, 8001, sha, stamp(10)).delivery(t, seq.take()),
				runDelivery(t, 80011, 8001, sha, "build", stamp(20), stamp(30), seq.take()))
		}, GapSuiteMissing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, _ := testPool(t)
			var seq sequence
			sha := strings.Repeat("1", 40)
			wholeSuite(t, pool, &seq, 8002, 9012, sha, "lint")
			row.feed(t, pool, &seq, sha)
			head := readHead(t, pool, testRepo, sha)
			if row.reason == "" {
				if !head.Whole() {
					t.Fatalf("the head = %s, want whole", gapText(head))
				}
				return
			}
			if len(head.Missing) != 1 || head.Missing[0].Reason != row.reason || head.Missing[0].SuiteID != 8001 {
				t.Fatalf("the head's gaps = %s, want one %s of suite 8001", gapText(head), row.reason)
			}
			for name, touched := range map[string]bool{"build": true, "never-held": true, "lint": false} {
				if _, got := head.Touched(name); got != touched {
					t.Errorf("Touched(%q) = %t, want %t", name, got, touched)
				}
			}
		})
	}
}

// GitHub makes a suite on every push for each App that may write checks, queued until that App adds
// a run. A `requested` delivery of App 5341305's suite (queued, count 0, no run) at a head whose
// Actions suite is whole leaves the head whole; once a check run of that suite is stored, the suite
// reads suite_running. An Actions suite held queued with no run reads suite_running. Mutant: every
// held suite that is not current a gap (the other App's queued suite makes the head not whole;
// fails).
func TestAQueuedSuiteThatNoRunNamesIsNoGap(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("a", 40)
	wholeSuite(t, pool, &seq, 8002, 9012, sha, "lint")
	requested := func(s testSuite) Message {
		return deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
			"action": "requested", "check_suite": s.object(t), "repository": testRepository("main"),
		}), seq.take())
	}
	other := testSuite{id: 8070, sha: sha, app: 5341305, status: "queued", count: 0, updated: stamp(50)}
	applyEach(t, pool, requested(other))
	head := readHead(t, pool, testRepo, sha)
	if _, held := suiteOf(head, 8070); !held || !head.Whole() {
		t.Fatalf("another App's queued suite with no run: held %t, gaps %s; want held and the head whole", held, gapText(head))
	}
	applyEach(t, pool, runDelivery(t, 80701, 8070, sha, "envoy check", stamp(60), stamp(70), seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if gaps := gapsOf(head, GapSuiteRunning); len(gaps) != 1 || gaps[0].SuiteID != 8070 {
		t.Fatalf("the queued suite once a run of it is stored = gaps %s; want suite 8070 running", gapText(head))
	}
	actions := testSuite{id: 8071, sha: sha, app: testApp, status: "queued", count: 0, updated: stamp(80)}
	applyEach(t, pool, requested(actions))
	head = readHead(t, pool, testRepo, sha)
	if !slices.ContainsFunc(gapsOf(head, GapSuiteRunning), func(g Gap) bool { return g.SuiteID == 8071 }) {
		t.Fatalf("an Actions suite held queued with no run = gaps %s; want suite 8071 running", gapText(head))
	}
}

// A held suite completed by attempt 1 reads suite_running while attempt 2 runs, and suite_missing
// once attempt 2's workflow run is stored completed: its completion is then owed, not running
// (plan D15: the backfill's gate counts suite_running heads apart). Mutant: the reason fixed at
// suite_running (fails once attempt 2 completed).
func TestAHeldSuiteRunsWhileItsReRunRunsAndIsMissingOnceTheReRunCompleted(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("b", 40)
	wholeSuite(t, pool, &seq, 8090, 9090, sha, "build")
	two := newTestAttempt(9090, 2, 8090, sha, stamp(50))
	two.status, two.conclusion = "in_progress", nil
	applyEach(t, pool, two.delivery(t, seq.take()))
	head := readHead(t, pool, testRepo, sha)
	if gaps := gapsOf(head, GapSuiteRunning); len(gaps) != 1 || gaps[0].SuiteID != 8090 {
		t.Fatalf("attempt 2 running = gaps %s; want suite 8090 running", gapText(head))
	}
	two.status, two.conclusion, two.updated = "completed", "success", stamp(200)
	applyEach(t, pool, two.delivery(t, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if gaps := gapsOf(head, GapSuiteMissing); len(gaps) != 1 || gaps[0].SuiteID != 8090 || len(gapsOf(head, GapSuiteRunning)) != 0 {
		t.Fatalf("attempt 2 completed, its suite's completion not stored = gaps %s; want suite 8090 missing", gapText(head))
	}
}

// The record asks the store's functions only about a suite that its first attempt and its runs do not prove complete, and each suite
// reads as the functions answer for it.
func TestEachSuiteReadsCompleteAsTheStoresFunctionsAnswer(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(850)
	w.openHead(testRepo, 850, sha)
	rows := []struct {
		name           string
		attempts, runs int
		latest         int
		completed      int16
		updated        time.Time
		current, short bool
	}{
		{"no attempt", 0, 2, 2, 0, mins(5), true, false},
		{"no attempt, a run missing", 0, 1, 2, 0, mins(5), true, true},
		{"no attempt, no run counted", 0, 0, 0, 0, mins(5), true, false},
		{"the first attempt", 1, 2, 2, 1, mins(5), true, false},
		{"the first attempt, a run missing", 1, 1, 2, 1, mins(5), true, true},
		{"the second attempt", 2, 2, 1, 2, mins(25), true, false},
		{"the second attempt, a run missing", 2, 2, 2, 2, mins(25), true, true},
		{"the first attempt's completion, the second started", 2, 2, 2, 1, mins(5), false, false},
	}
	for i, row := range rows {
		id := int64(8500 + i)
		for attempt := 1; attempt <= row.attempts; attempt++ {
			w.attempt(attemptSeed{run: id, attempt: attempt, suite: id, sha: sha, status: "completed", startedAt: new(mins(20 * (attempt - 1))),
				updatedAt: mins(20*attempt - 10), firstStored: mins(20 * attempt)})
		}
		for run := range row.runs {
			w.doneRun(id*10+int64(run), id, sha, testApp, mins(1))
			if row.attempts > 0 {
				w.job(id*10+int64(run), id, min(run+1, row.attempts), sha, "completed", mins(1))
			}
		}
		w.doneSuite(id, sha, row.latest, row.completed, row.updated)
	}
	w.suite(suiteSeed{id: 8599, sha: sha, stub: true, firstStored: mins(5)})
	head := readHead(t, w.pool, testRepo, sha)
	if len(head.Suites) != len(rows) {
		t.Fatalf("the head reads %d suites, want %d and no stub", len(head.Suites), len(rows))
	}
	for i, row := range rows {
		var current, short bool
		if err := w.pool.QueryRow(t.Context(), `select ci_suite_current(check_suite_id, updated_at, completed_attempt),
			ci_suite_current(check_suite_id, updated_at, completed_attempt) and ci_suite_short(check_suite_id, latest_check_runs_count)
			from ci_check_suites where check_suite_id = $1`, 8500+i).Scan(&current, &short); err != nil {
			t.Fatal(err)
		}
		if current != row.current || short != row.short {
			t.Errorf("%s: the functions answer current %t and short %t, want %t and %t", row.name, current, short, row.current, row.short)
		}
		if suite := head.Suites[i]; suite.Current != current || suite.Short != short {
			t.Errorf("%s: the suite reads current %t and short %t, want the functions' %t and %t", row.name, suite.Current, suite.Short, current, short)
		}
	}
}

// A completed suite is short while the record holds fewer check runs of its newest attempt than its
// latest_check_runs_count, counted by check-run id (plan D5, decision 5). (a) Count 48, 47 runs of
// attempt 1: short; the 48th: whole. From GitHub's answers (the fixtures): (b) the full re-run
// 136214116973, every run of its three attempts held, attempt 3's 38 placed by job rows: whole; the
// same less one attempt-3 run whose name an earlier attempt also used: short; the same with no job
// rows: short. (c) The partial re-run 136193127280: attempt 2's 20 held and placed: whole; of
// attempt 2 only the one job that ran again held and placed: short. (d) 136221886086, its 6
// cancelled and 3 skipped runs held: whole; less one skipped: short. (e) The jj matrix suite, 8
// legs: whole. Mutants: the count rule dropped (fails (a)); names counted (the run of a name attempt
// 1 also used is not missed; fails (b)).
func TestASuiteShortOfItsLatestRunsCountLeavesItsNamesTouched(t *testing.T) {
	t.Parallel()
	t.Run("(a) count 48, 47 held", func(t *testing.T) {
		t.Parallel()
		pool, _ := testPool(t)
		var seq sequence
		sha := strings.Repeat("2", 40)
		applyEach(t, pool, newTestAttempt(9020, 1, 8020, sha, stamp(10)).delivery(t, seq.take()))
		for i := range 47 {
			applyEach(t, pool, runDelivery(t, int64(802000+i), 8020, sha, fmt.Sprintf("job %d", i), stamp(20), stamp(30), seq.take()))
		}
		applyEach(t, pool, newTestSuite(8020, sha, 48, stamp(40)).delivery(t, seq.take()))
		head := readHead(t, pool, testRepo, sha)
		if gaps := gapsOf(head, GapSuiteShort); len(gaps) != 1 || !mustSuite(t, head, 8020).Short {
			t.Fatalf("47 of 48 held: gaps %s, want one suite_short", gapText(head))
		}
		if _, touched := head.Touched("job 3"); !touched {
			t.Error("a short suite leaves its names untouched")
		}
		applyEach(t, pool, runDelivery(t, 802047, 8020, sha, "job 47", stamp(20), stamp(30), seq.take()))
		if head := readHead(t, pool, testRepo, sha); !head.Whole() {
			t.Errorf("48 of 48 held: %s, want whole", gapText(head))
		}
	})
	full := loadSuiteFixture(t, "suite-full-rerun-136214116973.json")
	partial := loadSuiteFixture(t, "suite-partial-rerun-136193127280.json")
	cancelled := loadSuiteFixture(t, "suite-cancelled-skipped-136221886086.json")
	matrix := loadSuiteFixture(t, "suite-matrix-fixed-name-jj-135917780615.json")
	reusedName := func(t *testing.T) int64 {
		latest := full.latestIDs(t)
		for _, run := range full.all {
			if slices.Contains(latest, number(t, run["id"])) {
				continue
			}
			for _, newer := range latest {
				if full.runName(t, newer) == run["name"] {
					return newer
				}
			}
		}
		t.Fatal("no run of the newest attempt shares a name with an earlier one")
		return 0
	}
	ranAgain := func(t *testing.T) int64 {
		for _, run := range partial.latest {
			if run["name"] == "test-arm64 (3)" {
				return number(t, run["id"])
			}
		}
		t.Fatal("no run of the partial re-run is test-arm64 (3)")
		return 0
	}
	skipped := func(t *testing.T) int64 {
		for _, run := range cancelled.all {
			if run["conclusion"] == "skipped" {
				return number(t, run["id"])
			}
		}
		t.Fatal("no skipped run")
		return 0
	}
	for _, row := range []struct {
		name  string
		f     suiteFixture
		how   func(t *testing.T) fed
		short bool
	}{
		{"(b) full re-run, all held and placed", full, func(t *testing.T) fed { return fed{attempts: 3, place: inLatest(full, t, 3)} }, false},
		{"(b) full re-run, less a reused name", full, func(t *testing.T) fed {
			less := reusedName(t)
			return fed{attempts: 3, place: inLatest(full, t, 3), runs: func(id int64) bool { return id != less }}
		}, true},
		{"(b) full re-run, no job rows", full, func(t *testing.T) fed { return fed{attempts: 3} }, true},
		{"(c) partial re-run, attempt 2's 20 placed", partial, func(t *testing.T) fed { return fed{attempts: 2, place: inLatest(partial, t, 2)} }, false},
		{"(c) partial re-run, only the job that ran again", partial, func(t *testing.T) fed {
			again, latest := ranAgain(t), partial.latestIDs(t)
			return fed{attempts: 2, place: inLatest(partial, t, 2), runs: func(id int64) bool { return id == again || !slices.Contains(latest, id) }}
		}, true},
		{"(d) cancelled and skipped, all held", cancelled, func(t *testing.T) fed { return fed{attempts: 1} }, false},
		{"(d) cancelled and skipped, less one skipped", cancelled, func(t *testing.T) fed {
			less := skipped(t)
			return fed{attempts: 1, runs: func(id int64) bool { return id != less }}
		}, true},
		{"(e) jj matrix, 8 legs", matrix, func(t *testing.T) fed { return fed{attempts: 1} }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, _ := testPool(t)
			var seq sequence
			sha := strings.Repeat("3", 40)
			feedFixture(t, pool, row.f, sha, row.how(t), &seq)
			head := readHead(t, pool, testRepo, sha)
			suite := mustSuite(t, head, row.f.id(t))
			if got := suite.Short; got != row.short || (len(gapsOf(head, GapSuiteShort)) == 1) != row.short {
				t.Errorf("Short = %t, gaps %s; want short %t", got, gapText(head), row.short)
			}
			if !row.short && !head.Whole() {
				t.Errorf("the head = %s, want whole", gapText(head))
			}
		})
	}
}

// A re-run suite counts only the check runs placed in its newest attempt (decision 5): (a) an
// attempt-1 suite counts every held run; (b) an attempt-2 suite (136210303757) with every run of
// both attempts held and none placed: short; (c) the same with listed_attempt 2 on the 9 runs its
// filter=latest listing names: whole; (d) with job rows placing them instead: whole; (e) a run
// placed in attempt 2 by its job row but not held: short. Mutants: every held run counted (fails
// (b)); the listing's placement ignored (fails (c)).
func TestARerunSuiteCountsOnlyTheRunsPlacedInItsNewestAttempt(t *testing.T) {
	t.Parallel()
	failed := loadSuiteFixture(t, "suite-failed-rerun-136210303757.json")
	for _, row := range []struct {
		name  string
		feed  func(t *testing.T, pool *store.Pool, sha string, seq *sequence)
		short bool
	}{
		{"(a) attempt 1 counts every held run", func(t *testing.T, pool *store.Pool, sha string, seq *sequence) {
			applyEach(t, pool, newTestAttempt(9030, 1, 8030, sha, stamp(10)).delivery(t, seq.take()),
				runDelivery(t, 80301, 8030, sha, "a", stamp(20), stamp(30), seq.take()),
				runDelivery(t, 80302, 8030, sha, "b", stamp(20), stamp(30), seq.take()),
				newTestSuite(8030, sha, 2, stamp(40)).delivery(t, seq.take()))
		}, false},
		{"(b) attempt 2, nothing placed", func(t *testing.T, pool *store.Pool, sha string, seq *sequence) {
			feedFixture(t, pool, failed, sha, fed{attempts: 2}, seq)
		}, true},
		{"(c) attempt 2, the listing placing its 9", func(t *testing.T, pool *store.Pool, sha string, seq *sequence) {
			feedFixture(t, pool, failed, sha, fed{attempts: 2}, seq)
			for _, id := range failed.latestIDs(t) {
				listRun(t, pool, id, 2)
			}
		}, false},
		{"(d) attempt 2, job rows placing its 9", func(t *testing.T, pool *store.Pool, sha string, seq *sequence) {
			feedFixture(t, pool, failed, sha, fed{attempts: 2, place: inLatest(failed, t, 2)}, seq)
		}, false},
		{"(e) a run placed in attempt 2 but not held", func(t *testing.T, pool *store.Pool, sha string, seq *sequence) {
			missing := failed.latestIDs(t)[0]
			feedFixture(t, pool, failed, sha, fed{attempts: 2, place: inLatest(failed, t, 2), runs: func(id int64) bool { return id != missing }}, seq)
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, _ := testPool(t)
			var seq sequence
			sha := strings.Repeat("4", 40)
			row.feed(t, pool, sha, &seq)
			head := readHead(t, pool, testRepo, sha)
			if len(head.Suites) != 1 {
				t.Fatalf("the head holds suites %+v, want one", head.Suites)
			}
			if got := head.Suites[0].Short; got != row.short {
				t.Errorf("Short = %t (gaps %s), want %t", got, gapText(head), row.short)
			}
		})
	}
}

func placedRuns(t *testing.T, pool *store.Pool, seq *sequence, suite, run, first int64, n, attempt int, sha string, started, completed time.Time) {
	t.Helper()
	for i := range n {
		id := first + int64(i)
		applyEach(t, pool, runDelivery(t, id, suite, sha, fmt.Sprintf("job %d", id), started, completed, seq.take()))
		insertJob(t, pool, id, run, attempt, sha)
	}
}

// A suite completed by an older attempt reads as running (red team round 4, R4-1): attempt 1's
// completion (count 46, updated_at before attempt 2's run_started_at) held, attempt 2's 45 runs
// placed: not current, Short false and no short gap; attempt 2's completion (count 45, updated_at
// after its start) stored: whole. Mutant: the old completion counted (short against 46; fails).
func TestASuiteCompletedByAnOlderAttemptReadsAsRunning(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("5", 40)
	applyEach(t, pool, newTestAttempt(9040, 1, 8040, sha, stamp(10)).delivery(t, seq.take()),
		newTestSuite(8040, sha, 46, stamp(100)).delivery(t, seq.take()),
		newTestAttempt(9040, 2, 8040, sha, stamp(200)).delivery(t, seq.take()))
	placedRuns(t, pool, &seq, 8040, 9040, 804000, 45, 2, sha, stamp(210), stamp(220))
	head := readHead(t, pool, testRepo, sha)
	suite := mustSuite(t, head, 8040)
	if suite.Current || suite.Short || len(gapsOf(head, GapSuiteShort)) != 0 {
		t.Fatalf("attempt 1's completion = current %t, short %t, gaps %s; want running, not short", suite.Current, suite.Short, gapText(head))
	}
	applyEach(t, pool, newTestSuite(8040, sha, 45, stamp(300)).delivery(t, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 8040); !suite.Current || !head.Whole() {
		t.Errorf("attempt 2's completion = current %t, gaps %s; want current and whole", suite.Current, gapText(head))
	}
}

// A completion in the second the re-run started is ordered by the lane (red team round 5, V7-5 (a)):
// attempt 1's completion stored at updated_at S, then attempt 2's workflow_run with run_started_at
// S: the suite reads as running; a need-2 answer then stored with updated_at S is current
// (completed_attempt 2) and counted. Mutant: updated_at at or after run_started_at alone (the earlier
// completion reads current; fails).
func TestACompletionInTheSecondTheReRunStartedIsOrderedByTheLane(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("6", 40)
	s := stamp(100)
	applyEach(t, pool, newTestAttempt(9050, 1, 8050, sha, stamp(10)).delivery(t, seq.take()),
		newTestSuite(8050, sha, 2, s).delivery(t, seq.take()),
		newTestAttempt(9050, 2, 8050, sha, s).delivery(t, seq.take()))
	placedRuns(t, pool, &seq, 8050, 9050, 805000, 2, 2, sha, s, s)
	head := readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 8050); suite.Current || suite.CompletedAttempt != 1 {
		t.Fatalf("attempt 1's completion at attempt 2's start = current %t, completed attempt %d; want running, 1", suite.Current, suite.CompletedAttempt)
	}
	applyEach(t, pool, newTestSuite(8050, sha, 2, s).answer(t, "2", stamp(150), seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 8050); !suite.Current || suite.CompletedAttempt != 2 || !head.Whole() {
		t.Errorf("the need-2 answer at S = current %t, completed attempt %d, gaps %s; want current, 2, whole",
			suite.Current, suite.CompletedAttempt, gapText(head))
	}
}

// A null run start is ordered by the lane (V7-5 (b)): attempt 1's completion (count 45) stored, then
// attempt 2 with no run_started_at, 45 of its 46 jobs placed and completed: the suite reads as
// running, never whole against 45; attempt 2's completion (count 46) stored after: short until the
// 46th run. Mutant: a null start counted as current (whole with a run missing; fails).
func TestANullRunStartIsOrderedByTheLane(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("7", 40)
	two := newTestAttempt(9060, 2, 8060, sha, time.Time{})
	two.updated, two.status, two.conclusion = stamp(150), "in_progress", nil
	applyEach(t, pool, newTestAttempt(9060, 1, 8060, sha, stamp(10)).delivery(t, seq.take()),
		newTestSuite(8060, sha, 45, stamp(100)).delivery(t, seq.take()), two.delivery(t, seq.take()))
	placedRuns(t, pool, &seq, 8060, 9060, 806000, 45, 2, sha, stamp(160), stamp(170))
	head := readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 8060); suite.Current || suite.Short {
		t.Fatalf("attempt 1's completion with attempt 2's start unknown = current %t, short %t; want running", suite.Current, suite.Short)
	}
	if gaps := gapsOf(head, GapSuiteRunning); head.Whole() || len(gaps) != 1 || gaps[0].SuiteID != 8060 {
		t.Fatalf("a suite completed by an earlier attempt = gaps %s; want suite 8060 running, not whole", gapText(head))
	}
	if _, touched := head.Touched("job 806000"); !touched {
		t.Error("a running suite leaves its names untouched")
	}
	applyEach(t, pool, newTestSuite(8060, sha, 46, stamp(400)).delivery(t, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 8060); !suite.Current || !suite.Short {
		t.Fatalf("attempt 2's completion with 45 of 46 = current %t, short %t; want current and short", suite.Current, suite.Short)
	}
	placedRuns(t, pool, &seq, 8060, 9060, 806045, 1, 2, sha, stamp(160), stamp(170))
	if head := ownRecord(readHead(t, pool, testRepo, sha)); !head.Whole() {
		t.Errorf("46 of 46: %s, want whole", gapText(head))
	}
}

// An ordinary reorder within one second is not a current completion (red team round 6): attempt 2's
// workflow_run (run_started_at S) is delivered before attempt 1's check_suite completed (updated_at
// S), so completed_attempt is 2, but attempt 2's runs, placed, start at S+1: the completion is not
// current and the suite reads as running; attempt 2's completion (updated_at S+40) then is current.
// Mutant: lane order alone (counted against attempt 1's count; fails).
func TestAnOrdinaryReorderInOneSecondIsNotACurrentCompletion(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("8", 40)
	s := stamp(100)
	two := newTestAttempt(9070, 2, 8070, sha, s)
	two.status, two.conclusion = "in_progress", nil
	applyEach(t, pool, newTestAttempt(9070, 1, 8070, sha, stamp(10)).delivery(t, seq.take()), two.delivery(t, seq.take()),
		newTestSuite(8070, sha, 3, s).delivery(t, seq.take()))
	placedRuns(t, pool, &seq, 8070, 9070, 807000, 3, 2, sha, s.Add(time.Second), s.Add(30*time.Second))
	head := readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 8070); suite.CompletedAttempt != 2 || suite.Current {
		t.Fatalf("attempt 1's completion stored after attempt 2 = completed attempt %d, current %t; want 2 and not current", suite.CompletedAttempt, suite.Current)
	}
	applyEach(t, pool, newTestSuite(8070, sha, 3, s.Add(40*time.Second)).delivery(t, seq.take()))
	head = readHead(t, pool, testRepo, sha)
	if suite := mustSuite(t, head, 8070); !suite.Current || !head.Whole() {
		t.Errorf("attempt 2's completion = current %t, gaps %s; want current and whole", suite.Current, gapText(head))
	}
}

// Attempts join their suite by their own check_suite_id (V7-5 (c)): workflow run 9's attempt 1
// names suite A and its attempt 2 suite B: A's newest attempt is 1 and its completion current; B's
// is 2, and B, whose attempt 1 the record holds under A, reads whole. Attempt 2 alone under a suite
// C whose attempt 1 the record holds nowhere still reads attempt_missing (plan D5). GitHub giving an
// attempt a suite of its own is unobserved. Mutants: attempts joined by run id (A's newest is 2 and
// A reads as running; fails); the cross-suite check removed (B reads attempt_missing; fails).
func TestAttemptsJoinTheirSuiteByTheirOwnSuiteID(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("9", 40)
	applyEach(t, pool, newTestAttempt(9, 1, 8081, sha, stamp(10)).delivery(t, seq.take()),
		newTestAttempt(9, 2, 8082, sha, stamp(200)).delivery(t, seq.take()),
		runDelivery(t, 80811, 8081, sha, "a", stamp(20), stamp(30), seq.take()),
		runDelivery(t, 80821, 8082, sha, "b", stamp(210), stamp(220), seq.take()),
		newTestSuite(8081, sha, 1, stamp(100)).delivery(t, seq.take()),
		newTestSuite(8082, sha, 1, stamp(300)).delivery(t, seq.take()))
	insertJob(t, pool, 80821, 9, 2, sha)
	head := readHead(t, pool, testRepo, sha)
	a, b := mustSuite(t, head, 8081), mustSuite(t, head, 8082)
	if a.NewestAttempt != 1 || !a.Current || b.NewestAttempt != 2 {
		t.Errorf("suite A = newest %d, current %t; B = newest %d; want 1, true and 2", a.NewestAttempt, a.Current, b.NewestAttempt)
	}
	if !head.Whole() {
		t.Errorf("A and B with run 9's attempts 1 and 2 = gaps %s; want whole", gapText(head))
	}

	alone := strings.Repeat("8", 40)
	applyEach(t, pool, newTestAttempt(10, 2, 8083, alone, stamp(200)).delivery(t, seq.take()),
		runDelivery(t, 80831, 8083, alone, "c", stamp(210), stamp(220), seq.take()),
		newTestSuite(8083, alone, 1, stamp(300)).delivery(t, seq.take()))
	insertJob(t, pool, 80831, 10, 2, alone)
	head = readHead(t, pool, testRepo, alone)
	if gaps := gapsOf(head, GapAttemptMissing); len(gaps) != 1 || gaps[0].SuiteID != 8083 {
		t.Errorf("attempt 2 alone under suite C = gaps %s; want C's attempt_missing", gapText(head))
	}
}

// A repair answer of a suite or a workflow run the intake parked counts as a read of it (plan D6,
// D7): RecordParkedRead writes the suite's read_at with read_status 0, and the attempt's the answer
// names, or the run's newest attempt where it names none.
func TestAParkedRepairAnswerIsRecordedAsAReadOfItsSuiteOrAttempt(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	sha := strings.Repeat("0", 40)
	applyEach(t, pool, newTestAttempt(9090, 1, 8090, sha, stamp(10)).delivery(t, seq.take()),
		newTestAttempt(9090, 2, 8090, sha, stamp(20)).delivery(t, seq.take()),
		newTestSuite(8090, sha, 1, stamp(40)).delivery(t, seq.take()))
	recordParked(t, pool, contracts.CIRepair{Repair: true, Kind: contracts.GithubCheckSuite, Repo: testRepo, ObjectID: 8090,
		Reason: contracts.RepairOverdue, ReadAt: stamp(50), Phase: contracts.RepairPhaseObject}, stamp(51))
	recordParked(t, pool, contracts.CIRepair{Repair: true, Kind: contracts.GithubWorkflowRun, Repo: testRepo, ObjectID: 9090,
		Reason: contracts.RepairOverdue, ReadAt: stamp(60), Phase: contracts.RepairPhaseObject}, stamp(61))
	recordParked(t, pool, contracts.CIRepair{Repair: true, Kind: contracts.GithubWorkflowRun, Repo: testRepo, ObjectID: 9090, Attempt: 1,
		Reason: contracts.RepairOverdue, ReadAt: stamp(70), Phase: contracts.RepairPhaseObject}, stamp(71))
	for _, check := range []struct {
		query string
		want  time.Time
	}{
		{`select read_at, read_status from ci_check_suites where check_suite_id = 8090`, stamp(50)},
		{`select read_at, read_status from ci_workflow_runs where run_id = 9090 and run_attempt = 2`, stamp(60)},
		{`select read_at, read_status from ci_workflow_runs where run_id = 9090 and run_attempt = 1`, stamp(70)},
	} {
		var readAt *time.Time
		var status *int32
		if err := pool.QueryRow(t.Context(), check.query).Scan(&readAt, &status); err != nil {
			t.Fatal(err)
		}
		if !sameTime(readAt, check.want) || status == nil || *status != 0 {
			t.Errorf("%s = %s, %v; want %s, 0", check.query, timeText(readAt), deref(status), check.want)
		}
	}
}

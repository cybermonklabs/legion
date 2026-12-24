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

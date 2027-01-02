package cievents

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each head of one read keeps its own rows and gaps, whichever table they come from, and more heads send no more statements.
// A seeded row without a source time counts as made before the lane's activation.
func TestAReadOfManyHeadsAnswersEachAsAReadOfItAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activatedLongAgo(t, database.Pool)
	w := &world{t: t, pool: database.Pool}
	seq := &sequence{}
	const otherRepo = "octo-org/other"
	start := mins(0)

	whole := headSHA(801)
	wholeSuite(t, w.pool, seq, 8010, 9010, whole, "build")
	w.run(runRow{ID: 8020, Repo: otherRepo, RepositoryID: 77, HeadSHA: whole, runState: runState{CheckSuiteID: 8021, Status: "in_progress"},
		FirstDeliveryAt: &start, LastDeliveryAt: &start})
	running := headSHA(803)
	w.openRun(8031, 8030, running, testApp, start)
	gone := headSHA(804)
	w.run(runRow{ID: 8041, HeadSHA: gone, Stub: true, Gone: true, FirstStoredAt: start})
	w.attempt(attemptSeed{run: 9040, attempt: 1, suite: 8040, sha: gone, status: "completed", startedAt: &start, updatedAt: start, firstStored: start})
	w.job(8041, 9040, 1, gone, "completed", start)
	behind := headSHA(805)
	insertPullRequest(t, w.pool, 805, behind, "open")
	statusAt(t, w.pool, behind, "ci/behind", 8050, time.Now(), seq.take())
	insertLaneGap(t, w.pool, time.Now().Add(time.Hour))
	merged := headSHA(806)
	statusAt(t, w.pool, merged, "ci/merged", 8060, time.Now(), seq.take())
	gaveUp := headSHA(807)
	w.openHead(testRepo, 807, gaveUp)
	w.statusMarker(gaveUp, "ci/gave-up", mins(0))
	w.readStatus(gaveUp, "ci/gave-up", mins(1), 502)
	uncopied := headSHA(808)
	w.exec(`insert into ci_receipt_debts
		(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
		values ($1, $2, $3, 'status', 0, 'ci/required', 0, 'missing-status', $4, 10, now())`, testRepo, testRepoID, uncopied, testEpoch)
	replaced := headSHA(809)
	w.exec(`insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
		values (1, $1, $2, now(), 'check_run', 'replaced')`, testRepo, replaced)

	rows := []struct {
		name     string
		ref      HeadRef
		runs     []int64
		statuses []string
		gaps     []string
	}{
		{"an unknown head", HeadRef{testRepo, headSHA(899)}, nil, nil, nil},
		{"a replaced head", HeadRef{testRepo, replaced}, nil, nil, []string{GapHeadBeforeActivation}},
		{"a head with an uncopied status", HeadRef{testRepo, uncopied}, nil, nil, []string{GapCICopyNotApplied}},
		{"a head whose repair gave up", HeadRef{testRepo, gaveUp}, nil, nil,
			[]string{GapBeforeActivation, GapHeadBeforeActivation, GapBodyOmitted, GapRepairGaveUp}},
		{"a head of no open pull request", HeadRef{testRepo, merged}, nil, []string{"ci/merged"}, nil},
		{"an open head behind a lane gap", HeadRef{testRepo, behind}, nil, []string{"ci/behind"}, []string{GapStatusBeforeLaneGap}},
		{"a head with a gone run", HeadRef{testRepo, gone}, nil, nil, []string{GapGone}},
		{"a head with a running suite", HeadRef{testRepo, running}, []int64{8031}, nil,
			[]string{GapBeforeActivation, GapHeadBeforeActivation, GapSuiteRunning}},
		{"a whole head", HeadRef{testRepo, whole}, []int64{80100}, nil, nil},
		{"the same commit in another repository", HeadRef{otherRepo, whole}, []int64{8020}, nil,
			[]string{GapBeforeActivation, GapHeadBeforeActivation, GapSuiteRunning}},
		{"a whole head under another spelling", HeadRef{strings.ToUpper(testRepo), whole}, []int64{80100}, nil, nil},
		{"a whole head asked for again", HeadRef{testRepo, whole}, []int64{80100}, nil, nil},
	}
	refs := make([]HeadRef, len(rows))
	for i, row := range rows {
		refs[i] = row.ref
	}
	counter := &storetest.StatementCounter{}
	reader := StoreReader{Queryer: storetest.TracedStore(t, database, counter).Pool}
	read := func(refs []HeadRef) ([]Head, int64) {
		t.Helper()
		before := counter.Count()
		heads, err := reader.ReadHeads(t.Context(), refs)
		if err != nil || len(heads) != len(refs) {
			t.Fatalf("the read of %d heads answers %d: %v", len(refs), len(heads), err)
		}
		return heads, counter.Count() - before
	}

	heads, sent := read(refs)
	for i, row := range rows {
		var runs []int64
		for _, run := range heads[i].Runs {
			runs = append(runs, run.ID)
		}
		var statuses []string
		for _, status := range heads[i].Statuses {
			statuses = append(statuses, status.Context)
		}
		var gaps []string
		for _, gap := range heads[i].Missing {
			gaps = append(gaps, gap.Reason)
		}
		slices.Sort(gaps)
		if want := slices.Sorted(slices.Values(row.gaps)); !slices.Equal(runs, row.runs) || !slices.Equal(statuses, row.statuses) || !slices.Equal(gaps, want) {
			t.Errorf("%s: runs %v, statuses %v, gaps %v; want %v, %v, %v", row.name, runs, statuses, gaps, row.runs, row.statuses, want)
		}
		if alone := readHead(t, w.pool, row.ref.Repo, row.ref.SHA); !reflect.DeepEqual(heads[i], alone) {
			t.Errorf("%s: read with others\n%+v\nalone\n%+v", row.name, heads[i], alone)
		}
	}
	if _, twice := read(slices.Concat(refs, refs, refs)); twice != sent {
		t.Errorf("three times the heads sent %d statements, want the %d of one time", twice, sent)
	}
	if _, none := read(nil); none != 0 {
		t.Errorf("a read of no head sent %d statements, want none", none)
	}
}

// Each of two heads has a completed suite of two jobs. The failed one is stored after a read has the runs and before it has the
// suites.
func TestAFailedJobStoredDuringAReadLeavesNoHeadWholeWithoutIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := database.Pool
	activatedLongAgo(t, pool)
	seq := &sequence{}
	var refs []HeadRef
	for suite := int64(8101); suite <= 8102; suite++ {
		sha := headSHA(int(suite))
		applyEach(t, pool, newTestAttempt(suite+1000, 1, suite, sha, stamp(10)).delivery(t, seq.take()),
			runDelivery(t, suite*10, suite, sha, "build", stamp(20), stamp(30), seq.take()),
			newTestSuite(suite, sha, 2, stamp(40)).delivery(t, seq.take()))
		refs = append(refs, HeadRef{testRepo, sha})
	}
	read := func(reader StoreReader) []Head {
		t.Helper()
		heads, err := reader.ReadHeads(t.Context(), refs)
		if err != nil {
			t.Fatal(err)
		}
		return heads
	}
	between := storetest.NewCommitBetweenReads(headRows)
	between.Arm(func() {
		for i, ref := range refs {
			suite := int64(8101 + i)
			failed := testRun{id: suite*10 + 1, suite: suite, sha: ref.SHA, repo: testRepo}
			applyEach(t, pool, delivery(t, recorded(t, "completed", failed, func(_, checkRun map[string]any) {
				checkRun["name"], checkRun["status"], checkRun["conclusion"] = "test", "completed", "failure"
				checkRun["started_at"], checkRun["completed_at"] = githubTime(stamp(20)), githubTime(stamp(35))
			}), seq.take()))
		}
	})

	before := read(StoreReader{Queryer: pool})
	during := read(StoreReader{Queryer: storetest.TracedStore(t, database, between).Pool})
	after := read(StoreReader{Queryer: pool})
	if !between.Fired() {
		t.Fatal("no statement read the runs, so nothing was stored during the read")
	}
	for i := range refs {
		if before[i].Whole() || len(before[i].Runs) != 1 || !after[i].Whole() || len(after[i].Runs) != 2 {
			t.Fatalf("head %d: before %+v, after %+v; want one job of two, then a whole suite", i, before[i], after[i])
		}
		if !reflect.DeepEqual(during[i], before[i]) {
			t.Errorf("head %d: read during the write\n%+v\nwant what stood before it\n%+v", i, during[i], before[i])
		}
	}
}

func TestOnlyACommitReadADayAfterItsProofAsksWhichRepairsGaveUp(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activatedLongAgo(t, database.Pool)
	w := &world{t: t, pool: database.Pool}
	recorder := &storetest.StatementRecorder{}
	reader := StoreReader{Queryer: storetest.TracedStore(t, database, recorder).Pool}
	asks := func() (count int) {
		for _, sql := range recorder.Statements() {
			if strings.Contains(sql, "ci_repair_needs") {
				count++
			}
		}
		return count
	}
	now := time.Now()
	for i, row := range []struct {
		name          string
		first         time.Duration
		read, gapIsIt bool
		gaveUp        bool
	}{
		{name: "an hour old and never read", first: time.Hour},
		{name: "an hour old and read", first: time.Hour, read: true},
		{name: "more than a day old and never read", first: 25 * time.Hour},
		{name: "more than a day old and read", first: 25 * time.Hour, read: true, gaveUp: true},
		{name: "an hour old, in doubt for a gap more than a day old, and read", first: time.Hour, read: true, gapIsIt: true, gaveUp: true},
	} {
		sha, first := headSHA(8600+i), now.Add(-row.first)
		w.openHead(testRepo, 8600+i, sha)
		if row.gapIsIt {
			statusAt(t, w.pool, sha, "ci/owed", 86, first, 1)
			w.exec(`update ci_commit_statuses set first_stored_at = $2, newer_at = null, status_read_at = null where head_sha = $1`, sha, first)
			insertLaneGap(t, w.pool, now.Add(-25*time.Hour))
		} else {
			w.statusMarker(sha, "ci/owed", first)
		}
		if row.read {
			w.readStatus(sha, "ci/owed", first.Add(time.Minute), 502)
		}
		before, want := asks(), 0
		if row.gaveUp {
			want = 1
		}
		heads, err := reader.ReadHeads(t.Context(), []HeadRef{{testRepo, headSHA(8699)}, {testRepo, sha}})
		if err != nil {
			t.Fatalf("read the commit %s: %v", row.name, err)
		}
		if asked := asks() - before; asked != want {
			t.Errorf("the read of a commit %s asked the view of the needs %d times, want %d", row.name, asked, want)
		}
		gaveUp := slices.ContainsFunc(heads[1].Missing, func(gap Gap) bool { return gap.Reason == GapRepairGaveUp && gap.Name == "ci/owed" })
		if gaveUp != row.gaveUp {
			t.Errorf("a commit %s reads the gap of a repair that gave up: %t, want %t; its gaps are %+v", row.name, gaveUp, row.gaveUp, heads[1].Missing)
		}
	}
}

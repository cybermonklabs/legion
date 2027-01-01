package cievents

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const otherApp = 9999

func headSHA(n int) string { return fmt.Sprintf("%040x", 0xa000000+n) }

func (w *world) openRun(id, suite int64, sha string, app int64, first time.Time) {
	w.t.Helper()
	w.run(runRow{ID: id, HeadSHA: sha, runState: runState{AppID: app, AppSlug: "app", CheckSuiteID: suite, Status: "in_progress",
		StartedAt: &first}, FirstDeliveryAt: &first, LastDeliveryAt: &first})
}

func (w *world) doneRun(id, suite int64, sha string, app int64, at time.Time) {
	w.t.Helper()
	w.run(runRow{ID: id, HeadSHA: sha, runState: runState{AppID: app, AppSlug: "app", CheckSuiteID: suite, Status: "completed",
		Conclusion: "success", StartedAt: &at, CompletedAt: &at}, FirstDeliveryAt: &at, LastDeliveryAt: &at})
}

func (w *world) doneSuite(id int64, sha string, latest int, attempt int16, at time.Time) {
	w.t.Helper()
	w.suite(suiteSeed{id: id, sha: sha, status: "completed", conclusion: "success", latest: latest, updatedAt: at,
		completedAttempt: new(attempt), firstStored: at, firstDelivery: &at, lastDeliv: &at})
}

// A run in progress for two hours, its suite and its workflow run not completed, at a head that
// takes another lane message every 5 minutes, is never read: nothing proves its end owed and the
// head is never quiet. Mutant: need 9 at a head that is not quiet (a read at 12 minutes; fails).
func TestALongRunningJobIsNeverRead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(1)
	w.openHead(testRepo, 1, sha)
	w.suite(suiteSeed{id: 501, sha: sha, status: "in_progress", updatedAt: mins(0), firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
	w.attempt(attemptSeed{run: 601, attempt: 1, suite: 501, sha: sha, status: "in_progress", startedAt: new(mins(0)), updatedAt: mins(0),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
	w.openRun(1, 501, sha, testApp, mins(1))
	for k := 1; k <= 24; k++ {
		w.doneRun(int64(100+k), 501, sha, testApp, mins(5*k))
		w.wantDue(mins(5 * k).Add(time.Minute))
	}
}

// A run still open after its suite's completion was delivered is read by need 1 once the grace G
// has passed, and after an unchanged answer not again until the doubling wait; once the run
// completes it is owed nothing. Mutant: no grace (read at the proof; fails).
func TestARunStillOpenAfterItsSuiteCompletedIsReadOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(2)
	w.openHead(testRepo, 2, sha)
	w.openRun(2, 502, sha, testApp, mins(0))
	w.doneSuite(502, sha, 1, 1, mins(30))
	w.wantDue(mins(31))
	w.wantDue(mins(32), "check_run 2 need 1")
	w.readRun(2, mins(33), 200)
	w.wantDue(mins(42))
	w.wantDue(mins(43), "check_run 2 need 1")
	w.exec(`update ci_check_runs set status = 'completed', conclusion = 'success' where check_run_id = 2`)
	w.wantDue(mins(200))
}

// A run still open after its suite's newest workflow-run attempt was delivered completed is read by
// need 1 at that delivery plus G. Mutant: the workflow run not a proof (no read until need 9's wait;
// fails).
func TestARunStillOpenAfterItsWorkflowRunCompletedIsReadOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(3)
	w.openHead(testRepo, 3, sha)
	w.suite(suiteSeed{id: 503, sha: sha, status: "in_progress", updatedAt: mins(0), firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
	w.openRun(3, 503, sha, testApp, mins(1))
	w.attempt(attemptSeed{run: 603, attempt: 1, suite: 503, sha: sha, status: "completed", startedAt: new(mins(0)), updatedAt: mins(20),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(20))})
	w.wantDue(mins(21))
	w.wantDue(mins(22), "check_run 3 need 1", "check_suite 503 need 2")
}

// A suite stored completed only by a repair answer proves its 30 open runs owed: each is read by
// need 1 at the answer's read time plus G, all in one pass. The runs' last deliveries came 5 minutes
// before, so the head is not quiet. Mutant: only deliveries count as proof (the runs wait for
// need 9, one a pass; fails).
func TestARepairAnswerShowingCompletionIsAProof(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(4)
	w.openHead(testRepo, 4, sha)
	var want []string
	for id := int64(1); id <= 30; id++ {
		w.run(runRow{ID: 400 + id, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: 504, Status: "in_progress",
			StartedAt: new(mins(0))}, FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(25))})
		want = append(want, fmt.Sprintf("check_run %d need 1", 400+id))
	}
	w.suite(suiteSeed{id: 504, sha: sha, status: "completed", conclusion: "success", latest: 30, updatedAt: mins(29),
		completedAttempt: new(int16(1)), firstStored: mins(30), readAt: new(mins(29)), readStatus: new(int32(200))})
	w.wantDue(mins(30))
	w.wantDue(mins(31), want...)
}

// A run first stored by a backfill answer has no delivery time: its first stored time is its first
// time, so its suite's later completed delivery proves it owed. Mutant: no fall-back to
// first_stored_at (never read; fails).
func TestARowFirstStoredByTheBackfillIsProvedByItsFirstStoredTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(5)
	w.openHead(testRepo, 5, sha)
	w.run(runRow{ID: 5, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: 505, Status: "in_progress"},
		FirstStoredAt: mins(10), ReadAt: new(mins(9)), ReadStatus: new(int32(200))})
	w.doneSuite(505, sha, 1, 1, mins(20))
	w.wantDue(mins(22), "check_run 5 need 1")
}

// A re-run's open runs are not read on the earlier attempt's completion: the suite's completion
// (updated at 10 minutes) is older than its newest attempt's start (20), so it proves nothing, even
// where GitHub delivered it again after the runs' first deliveries (at 30). Mutant: need 1 from a
// completion that is not current (the runs read at 32 minutes; fails).
func TestAReRunsOpenRunsAreNotReadOnTheEarlierAttemptsCompletion(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(6)
	w.openHead(testRepo, 6, sha)
	w.suite(suiteSeed{id: 506, sha: sha, status: "completed", conclusion: "success", latest: 2, updatedAt: mins(10),
		completedAttempt: new(int16(1)), firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(30))})
	w.attempt(attemptSeed{run: 606, attempt: 1, suite: 506, sha: sha, status: "completed", startedAt: new(mins(0)), updatedAt: mins(10),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(10))})
	w.attempt(attemptSeed{run: 606, attempt: 2, suite: 506, sha: sha, status: "in_progress", startedAt: new(mins(20)), updatedAt: mins(20),
		firstStored: mins(20), firstDelivery: new(mins(20)), lastDeliv: new(mins(20))})
	w.openRun(61, 506, sha, testApp, mins(21))
	w.openRun(62, 506, sha, testApp, mins(21))
	w.wantDue(mins(30))
	for _, read := range w.due(mins(120)) {
		if strings.HasPrefix(read, "check_run") {
			t.Errorf("at 120 minutes the pass reads %s, an open run of the re-run against the earlier attempt's completion", read)
		}
	}
}

// At a quiet head, an open run nothing proves owed is read by need 9 at its own last delivery plus
// G and W, then on a wait that doubles from the time between its origin and its last read; 24 hours
// after its origin, with a read since, it gives up and is read no more, and the run's name reads the
// repair_gave_up gap. The wait is at most 6 hours.
// Mutants: the origin from the
// head's last delivery; repair answers counted as deliveries (each fails on a time).
func TestAQuietHeadsOpenRunIsReadOnADoublingWaitAndGivesUpAt24Hours(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(7)
	w.openHead(testRepo, 7, sha)
	w.openRun(7, 507, sha, otherApp, mins(0))
	for _, at := range []int{12, 24, 48, 96, 192, 384, 744, 1104} {
		w.wantDue(mins(at - 1))
		w.wantDue(mins(at), "check_run 7 need 9")
		w.readRun(7, mins(at), 200)
	}
	w.wantDue(mins(1440))
	w.wantDue(mins(1600))
	head, err := Read(t.Context(), w.pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(head.Missing, Gap{SuiteID: 507, Name: "job 7", Reason: GapRepairGaveUp}) {
		t.Errorf("after the give-up the head's gaps are %+v, want the %s gap of job 7 of suite 507", head.Missing, GapRepairGaveUp)
	}
}

// A give-up is a change of the head's record that no message writes: the repair_gave_up gap
// appears once 24 hours pass. The step's first pass after a need gave up owes the check states of
// the pull request whose head that is, once; a pass before it owes nothing, and a later pass owes
// it no more. Mutant: the give-up only logged (no mark; fails).
func TestAGiveUpOwesItsHeadsCheckStatesOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(31)
	w.issue("GVUP-1")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 31, $2, 'open', 'GVUP-1')`, testRepo, sha)
	w.openRun(31, 531, sha, otherApp, mins(0))
	for _, at := range []int{12, 24, 48, 96, 192, 384, 744, 1104} {
		w.readRun(31, mins(at), 200)
	}
	step := w.step()
	before := w.owed("GVUP-1")
	for _, pass := range []struct {
		at   int
		want int
	}{{60, 0}, {1500, 1}, {1600, 0}} {
		if err := step.noteGaveUp(t.Context(), mins(pass.at)); err != nil {
			t.Fatal(err)
		}
		after := w.owed("GVUP-1")
		if got := after - before; got != pass.want {
			t.Errorf("the pass at %d minutes owed GVUP-1 %d times, want %d", pass.at, got, pass.want)
		}
		before = after
	}
}

// oweHead owes the check states of the open pull request whose head the sha is and of the open
// pull request whose former head it is: a gap at a former head changes that pull request's states
// too. Mutant: the former heads left out (GVUP-4 gains nothing; fails).
func TestOweHeadOwesThePullRequestsOfAHeadAndOfAFormerHead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(41)
	w.issue("GVUP-3")
	w.issue("GVUP-4")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 41, $2, 'open', 'GVUP-3')`, testRepo, sha)
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 42, $2, 'open', 'GVUP-4')`, testRepo, headSHA(42))
	w.formerHead(testRepo, 42, sha)
	three, four := w.owed("GVUP-3"), w.owed("GVUP-4")
	if err := oweHead(t.Context(), w.pool, testRepo, sha); err != nil {
		t.Fatal(err)
	}
	if got3, got4 := w.owed("GVUP-3")-three, w.owed("GVUP-4")-four; got3 != 1 || got4 != 1 {
		t.Fatalf("oweHead owed GVUP-3 %d and GVUP-4 %d times, want 1 and 1", got3, got4)
	}
}

// A need whose first read comes more than 24 hours after its origin gives up the moment it is read:
// its give-up time is already past. Here a run's head becomes an open pull request's head 30 hours
// after its suite completed; it is read once, and the next pass logs its give-up and owes its head's
// check states, once, though passes ran just before. Mutant: a give-up found by its time after the
// previous pass's start (no owe, no log; fails).
func TestARunFirstReadADayAfterItsProofIsLoggedAndOwedOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(61)
	w.issue("GVUP-61")
	w.openRun(611, 6100, sha, testApp, mins(-10))
	w.doneSuite(6100, sha, 1, 1, mins(0))
	var logged strings.Builder
	step := w.step()
	step.Logger = slog.New(slog.NewJSONHandler(&logged, nil))
	for _, at := range []int{1780, 1790} {
		if err := step.noteGaveUp(t.Context(), mins(at)); err != nil {
			t.Fatal(err)
		}
	}
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 61, $2, 'open', 'GVUP-61')`, testRepo, sha)
	w.readRun(611, mins(1801), 200)
	before := w.owed("GVUP-61")
	for _, pass := range []struct{ at, want int }{{1802, 1}, {1810, 0}} {
		if err := step.noteGaveUp(t.Context(), mins(pass.at)); err != nil {
			t.Fatal(err)
		}
		after := w.owed("GVUP-61")
		if got := after - before; got != pass.want {
			t.Errorf("the pass at %d minutes owed GVUP-61 %d times, want %d", pass.at, got, pass.want)
		}
		before = after
	}
	if n := strings.Count(logged.String(), `"msg":"dispatch ci repair: gave up"`); n != 1 {
		t.Errorf("the step logged %d give-ups, want 1:\n%s", n, logged.String())
	}
}

// One status context given up at two heads of one repository is two give-ups: each head's pull
// request is owed, and the gauge counts two. Mutant: the head left out of a give-up's key (one owe,
// gauge 1; fails).
func TestOneContextGivenUpAtTwoHeadsIsOwedAtBoth(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, n := range []int{71, 72} {
		w.issue(fmt.Sprintf("GVUP-%d", n))
		w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, $2, $3, 'open', $4)`,
			testRepo, n, headSHA(n), fmt.Sprintf("GVUP-%d", n))
		w.statusMarker(headSHA(n), "ci/marked", mins(0))
		w.readStatus(headSHA(n), "ci/marked", mins(1), 502)
	}
	step := w.step()
	if err := step.noteGaveUp(t.Context(), mins(1430)); err != nil {
		t.Fatal(err)
	}
	before := map[string]int{"GVUP-71": w.owed("GVUP-71"), "GVUP-72": w.owed("GVUP-72")}
	if err := step.noteGaveUp(t.Context(), mins(1450)); err != nil {
		t.Fatal(err)
	}
	for key, was := range before {
		if got := w.owed(key) - was; got != 1 {
			t.Errorf("the pass after the give-ups owed %s %d times, want 1", key, got)
		}
	}
	total := int64(0)
	for _, sample := range step.gaveUp {
		total += sample.Value
	}
	if total != 2 {
		t.Errorf("the gave-up gauge counts %d objects, want 2: %+v", total, step.gaveUp)
	}
}

// A pass whose owe of a give-up fails leaves that give-up new: the next pass owes it. Mutant: the
// pass marks its give-ups seen before its owes succeed (the next pass owes nothing; fails).
func TestAGiveUpWhoseOweFailedIsOwedByTheNextPass(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(81)
	w.issue("GVUP-81")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 81, $2, 'open', 'GVUP-81')`, testRepo, sha)
	w.openRun(811, 8110, sha, otherApp, mins(0))
	for _, at := range []int{12, 24, 48, 96, 192, 384, 744, 1104} {
		w.readRun(811, mins(at), 200)
	}
	step := w.step()
	if err := step.noteGaveUp(t.Context(), mins(1430)); err != nil {
		t.Fatal(err)
	}
	w.exec(`create function gvup_refuse() returns trigger language plpgsql as $$ begin raise exception 'the test refuses the mark'; end $$`)
	w.exec(`create trigger gvup_refuse before insert on check_states_owed for each row execute function gvup_refuse()`)
	if err := step.noteGaveUp(t.Context(), mins(1450)); err == nil {
		t.Fatal("the pass whose owe the store refused answered no error")
	}
	w.exec(`drop trigger gvup_refuse on check_states_owed`)
	before := w.owed("GVUP-81")
	if err := step.noteGaveUp(t.Context(), mins(1460)); err != nil {
		t.Fatal(err)
	}
	if got := w.owed("GVUP-81") - before; got != 1 {
		t.Errorf("the pass after the failed owe owed GVUP-81 %d times, want 1", got)
	}
}

// Receipt changes schedule both the current and former pull request heads.
func TestMarkOwedOwesThePullRequestsOfAHeadAndOfAFormerHead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(41)
	w.issue("GVUP-3")
	w.issue("GVUP-4")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 41, $2, 'open', 'GVUP-3')`, testRepo, sha)
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 42, $2, 'open', 'GVUP-4')`, testRepo, headSHA(42))
	w.formerHead(testRepo, 42, sha)
	three, four := w.owed("GVUP-3"), w.owed("GVUP-4")
	ctx := t.Context()
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := MarkOwed(ctx, tx, []Applied{{Repo: testRepo, SHA: sha, Changed: true}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got3, got4 := w.owed("GVUP-3")-three, w.owed("GVUP-4")-four; got3 != 1 || got4 != 1 {
		t.Fatalf("MarkOwed owed GVUP-3 %d and GVUP-4 %d times, want 1 and 1", got3, got4)
	}
}

func (w *world) readStatus(sha, context string, readAt time.Time, status int32) {
	w.t.Helper()
	w.exec(`update ci_commit_statuses set read_at = $3, read_status = $4, read_phase = 'object',
		last_message_at = greatest(last_message_at, $3) where head_sha = $1 and context = $2`, sha, context, readAt, status)
}

func (w *world) issue(key string) {
	w.t.Helper()
	w.exec(`insert into projects (key, name, default_assignee) values ('GVUP', 'GVUP', 'alice') on conflict do nothing`)
	w.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'GVUP', split_part($1, '-', 2)::integer, $1, 'todo', '{"kind":"system","id":"test"}', $1)`, key)
}

func (w *world) owed(key string) int {
	w.t.Helper()
	var n int
	if err := w.pool.QueryRow(w.t.Context(), `select count(*) from check_states_owed where issue_key = $1`, key).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// Fifty queued runs at one quiet head give one need-9 read a pass, those never read first, so each
// pass reads another. Mutant: every candidate of the head read in one pass (fails).
func TestFiftyQueuedRunsAtOneQuietHeadGiveOneReadPerPass(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(8)
	w.openHead(testRepo, 8, sha)
	for id := int64(1); id <= 50; id++ {
		w.openRun(800+id, 508, sha, otherApp, mins(0))
	}
	read := map[string]bool{}
	for pass := range 50 {
		at := mins(12 + pass)
		got := w.due(at)
		if len(got) != 1 {
			t.Fatalf("pass %d reads %v, want one need-9 read", pass, got)
		}
		if read[got[0]] {
			t.Fatalf("pass %d reads %s again while others are never read", pass, got[0])
		}
		read[got[0]] = true
		var id int64
		fmt.Sscanf(got[0], "check_run %d", &id)
		w.readRun(id, at, 200)
	}
}

// At one quiet head: a gone run, a run whose need gave up, an open run of another App and a GitHub
// Actions suite the record lacks. The suite, which can hold the listener's settlement, is read
// first; the other App's run in the pass after; the gone and given-up runs never. Mutant: the
// oldest first (the other App's run takes the first pass; fails).
func TestAGoneOrGivenUpObjectNeverHoldsTheQuietHeadsSlotAndHoldersGoFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(9)
	w.openHead(testRepo, 9, sha)
	w.run(runRow{ID: 91, HeadSHA: sha, runState: runState{AppID: otherApp, CheckSuiteID: 591, Status: "in_progress"},
		FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(0)), Gone: true, ReadAt: new(mins(5)), ReadStatus: new(int32(404))})
	w.openRun(92, 592, sha, otherApp, mins(0))
	w.readRun(92, mins(100), 200)
	w.openRun(93, 593, sha, otherApp, mins(0))
	w.doneRun(94, 594, sha, testApp, mins(5))
	w.wantDue(mins(1500), "check_suite 594 need 9")
	w.exec(`insert into ci_check_suites (check_suite_id, repo, head_sha, stub, first_stored_at, last_message_at, read_at,
		read_status, read_phase, stream_seq, stream_epoch, delivery)
		values (594, $1, $2, true, $3, $3, $3, 502, 'object', 900, $4, 'repair')`, testRepo, sha, mins(1500), testEpoch)
	w.wantDue(mins(1501), "check_run 93 need 9")
}

// Need 9 reaches an open pull request's current head, a merged pull request's final head, a merge-
// group head and a default-branch push head (one object each), and never a former head of an open
// pull request (merge-group head or not), a push head of another branch, a merge-group head stored 31
// days before, or a merge-group head with a delivery inside W. Mutants: either kind dropped; former
// heads or every push head included (each fails).
func TestTheQuietHeadFallbackReachesItsHeadKindsAndNoFormerHead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	heads := map[string]string{}
	for i, name := range []string{"open", "merged", "group", "push", "former", "branch", "old", "busy"} {
		heads[name] = headSHA(100 + i)
		w.openRun(int64(1000+i), int64(2000+i), heads[name], otherApp, mins(0))
	}
	w.openHead(testRepo, 10, heads["open"])
	w.mergedHead(testRepo, 11, heads["merged"], mins(0))
	w.openHead(testRepo, 12, headSHA(199))
	w.formerHead(testRepo, 12, heads["former"])
	workflows := 0
	workflow := func(name, event string, onDefault bool, stored time.Time) {
		workflows++
		w.attempt(attemptSeed{run: int64(3000 + workflows), attempt: 1, suite: 4000, sha: heads[name],
			status: "completed", event: event, onDefault: onDefault, updatedAt: stored, firstStored: stored})
	}
	workflow("group", "merge_group", false, mins(0))
	workflow("push", "push", true, mins(0))
	workflow("former", "merge_group", false, mins(0))
	workflow("branch", "push", false, mins(0))
	workflow("old", "merge_group", false, time.Now().Add(-31*24*time.Hour))
	workflow("busy", "merge_group", false, mins(0))
	w.doneRun(1999, 2999, heads["busy"], otherApp, mins(55))
	w.wantDue(mins(60), "check_run 1000 need 9", "check_run 1001 need 9", "check_run 1002 need 9", "check_run 1003 need 9")
}

// Need 10 reads the newest attempt held open while the suite's current completion is that attempt's,
// at a head no pull request names, once the grace passes; not where the suite is not completed, nor
// where its completion is the earlier attempt's. Mutants: the proof dropped; the current-completion
// test dropped; need 10 held to the askable heads (each fails).
func TestNeedTenReadsTheAttemptHeldOpenAfterItsSuiteCompletedByIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(10)
	w.attempt(attemptSeed{run: 9, attempt: 1, suite: 510, sha: sha, status: "completed", startedAt: new(mins(0)), updatedAt: mins(5),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(5))})
	w.attempt(attemptSeed{run: 9, attempt: 2, suite: 510, sha: sha, status: "in_progress", startedAt: new(mins(10)), updatedAt: mins(10),
		firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(10))})
	w.doneSuite(510, sha, 1, 2, mins(20))
	w.wantDue(mins(21))
	w.wantDue(mins(22), "workflow_run 9/2 need 10")

	old := headSHA(11)
	w.attempt(attemptSeed{run: 19, attempt: 1, suite: 511, sha: old, status: "completed", startedAt: new(mins(0)), updatedAt: mins(5),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(5))})
	w.attempt(attemptSeed{run: 19, attempt: 2, suite: 511, sha: old, status: "in_progress", startedAt: new(mins(10)), updatedAt: mins(10),
		firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(10))})
	w.doneSuite(511, old, 1, 1, mins(5))
	for _, read := range w.due(mins(60)) {
		if strings.Contains(read, "19/2") {
			t.Errorf("the pass reads %s against attempt 1's completion, which is not current", read)
		}
	}
}

// A completed suite holding fewer runs than its latest_check_runs_count is listed with its newest
// attempt; one that is not short is never listed; a re-run suite whose runs no job row or listing
// places is short, and is whole once a listing placed them. Mutants: every held run counted (the
// re-run never listed); the listing's placement ignored (listed again; each fails).
func TestAShortSuiteIsListedAndOneThatIsNotShortIsNeverListed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	short, whole, rerun := headSHA(20), headSHA(21), headSHA(22)
	for i, sha := range []string{short, whole, rerun} {
		w.openHead(testRepo, 20+i, sha)
	}
	w.doneRun(201, 520, short, testApp, mins(0))
	w.doneRun(202, 520, short, testApp, mins(0))
	w.doneSuite(520, short, 3, 1, mins(10))
	w.doneRun(211, 521, whole, testApp, mins(0))
	w.doneSuite(521, whole, 1, 1, mins(10))
	w.attempt(attemptSeed{run: 622, attempt: 1, suite: 522, sha: rerun, status: "completed", startedAt: new(mins(0)), updatedAt: mins(5),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(5))})
	w.attempt(attemptSeed{run: 622, attempt: 2, suite: 522, sha: rerun, status: "completed", startedAt: new(mins(6)), updatedAt: mins(9),
		firstStored: mins(6), firstDelivery: new(mins(6)), lastDeliv: new(mins(9))})
	w.doneRun(221, 522, rerun, testApp, mins(1))
	w.doneRun(222, 522, rerun, testApp, mins(7))
	w.doneSuite(522, rerun, 1, 2, mins(10))
	w.wantDue(mins(11))
	w.wantDue(mins(12), "suite_runs 520/1 need 3", "suite_runs 522/2 need 3")
	w.exec(`update ci_check_runs set listed_attempt = 2, read_at = $1, read_status = 200 where check_run_id = 222`, mins(13))
	w.wantDue(mins(100), "suite_runs 520/1 need 3")
}

// The head record distinguishes a run whose attempt is unknown from one placed
// by a workflow job; neither should be silently put in the newest attempt.
func TestARunNothingPlacesStaysOutOfTheNewestAttempt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(23)
	w.openHead(testRepo, 23, sha)
	w.attempt(attemptSeed{run: 623, attempt: 2, suite: 523, sha: sha, status: "completed", startedAt: new(mins(6)), updatedAt: mins(9),
		firstStored: mins(6), firstDelivery: new(mins(6)), lastDeliv: new(mins(9))})
	w.doneRun(231, 523, sha, testApp, mins(1))
	w.doneRun(232, 523, sha, testApp, mins(7))
	w.job(232, 623, 2, sha, "completed", mins(7))
	w.doneSuite(523, sha, 1, 2, mins(10))
	head, err := Read(w.t.Context(), w.pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if head.Placed[231] == 2 || head.Placed[232] != 2 {
		t.Errorf("placement = %v; want 231 not placed in attempt 2 and 232 placed by its job row", head.Placed)
	}
}

// A GitHub Actions suite the record lacks that a held run names is read by need 2 once its newest
// attempt's workflow run is stored completed; a suite no held run names is never read, whatever its
// workflow run says. Mutant: suites read from workflow runs alone (fails).
func TestAMissingActionsSuiteIsReadOnceItsWorkflowRunCompletedAndASuiteWithNoRunNever(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(30)
	w.openHead(testRepo, 30, sha)
	w.doneRun(301, 530, sha, testApp, mins(0))
	w.attempt(attemptSeed{run: 630, attempt: 1, suite: 530, sha: sha, status: "completed", startedAt: new(mins(0)), updatedAt: mins(10),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(10))})
	w.attempt(attemptSeed{run: 631, attempt: 1, suite: 531, sha: sha, status: "completed", startedAt: new(mins(0)), updatedAt: mins(10),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(10))})
	w.wantDue(mins(11))
	w.wantDue(mins(12), "check_suite 530 need 2")
}

// A completed GitHub Actions suite with no workflow run owes the run its held runs' html_url names
// (need 8), and a workflow run with attempts 1 and 3 owes attempt 2 (need 7).
func TestAMissingWorkflowRunAndAMissingAttemptAreReadByTheirIDs(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(40)
	w.openHead(testRepo, 40, sha)
	w.run(runRow{ID: 401, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: 540, Status: "completed", Conclusion: "success",
		HTMLURL: "https://github.com/" + testRepo + "/actions/runs/777/job/401"}, FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(0))})
	w.doneSuite(540, sha, 1, 1, mins(10))
	w.attempt(attemptSeed{run: 641, attempt: 1, suite: 541, sha: sha, status: "completed", startedAt: new(mins(0)), updatedAt: mins(5),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(5))})
	w.attempt(attemptSeed{run: 641, attempt: 3, suite: 541, sha: sha, status: "completed", startedAt: new(mins(20)), updatedAt: mins(25),
		firstStored: mins(20), firstDelivery: new(mins(20)), lastDeliv: new(mins(25))})
	w.wantDue(mins(22), "workflow_run 641/2 need 7", "workflow_run 777 need 8")
}

// A run, a suite and a status context stored from a marker are each read at once (need 5), as is an
// unresolved run (need 4), at the time that unsettled it; a completed job whose check run the record
// lacks is read by the job's id after G_job (need 6), and a queued job proves nothing.
func TestMarkersUnresolvedRunsAndCompletedJobsAreOwedTheirReads(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(50)
	w.openHead(testRepo, 50, sha)
	w.run(runRow{ID: 501, HeadSHA: sha, BodyOmitted: true, FirstDeliveryAt: new(mins(10)), LastDeliveryAt: new(mins(10))})
	w.suite(suiteSeed{id: 550, sha: sha, status: "in_progress", updatedAt: mins(10), firstStored: mins(10), firstDelivery: new(mins(10)),
		lastDeliv: new(mins(10)), bodyOmitted: true})
	w.statusMarker(sha, "ci/marked", mins(10))
	w.run(runRow{ID: 502, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: 551, Status: "completed", Conclusion: "failure"},
		FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(10)), Unresolved: true, UnresolvedAt: new(mins(10))})
	w.job(503, 650, 1, sha, "completed", mins(10))
	w.job(504, 650, 1, sha, "queued", mins(10))
	w.wantDue(mins(10), "check_run 501 need 5", "check_suite 550 need 5", "status 0 ci/marked need 5", "check_run 502 need 4")
	w.wantDue(mins(12), "check_run 501 need 5", "check_suite 550 need 5", "status 0 ci/marked need 5", "check_run 502 need 4",
		"check_run 503 need 6")
}

// A failed read never moves a completion's proof time (plan ledger rows 15, 19, 20). Attempt 1's
// suite completes at T0; a re-run's attempt 2 completes at T1 = T0 + 30 h, its check_suite delivery
// lost and its workflow_run delivered; need 2 reads the suite, 200, completed by attempt 2, so need
// 3 owes the listing from T1; then page 1 answers 502, which the suite records as its newest read.
// Need 3's origin stays T1's read, it has not given up, and it is due at its read plus
// max(W, read − origin). Mutant: the proof time taken from the newest read whatever its status
// (origin T0, given up at once; fails).
func TestAFailedListingPageKeepsTheCompletionsProofTime(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	w := &world{t: t, pool: pool}
	sha := headSHA(91)
	w.openHead(testRepo, 91, sha)
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(30 * time.Hour)
	var seq sequence
	publishedAt := func(msg Message, when time.Time) Message {
		msg.PublishedAt = when
		return msg
	}
	one := newTestAttempt(9101, 1, 9100, sha, t0.Add(-10*time.Minute))
	applyEach(t, pool, publishedAt(one.delivery(t, seq.take()), t0.Add(-time.Minute)))
	suite := newTestSuite(9100, sha, 2, t0)
	applyEach(t, pool, publishedAt(suite.delivery(t, seq.take()), t0))
	two := newTestAttempt(9101, 2, 9100, sha, t1.Add(-time.Hour))
	two.updated = t1
	applyEach(t, pool, publishedAt(two.delivery(t, seq.take()), t1))
	suite.count, suite.updated = 3, t1
	read := t1.Add(5 * time.Minute)
	applyEach(t, pool, publishedAt(suite.answer(t, "2", read, seq.take()), read))
	failed := read.Add(5 * time.Minute)
	applyEach(t, pool, publishedAt(repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckSuite, Repo: testRepo, ObjectID: 9100, Need: "3", HeadSHA: sha, Attempt: 2,
		Reason: contracts.RepairOverdue, BoundaryEpoch: testEpoch, ReadAt: failed, Status: 502, Phase: contracts.RepairPhaseObject,
	}, seq.take()), failed))
	var origin time.Time
	var gaveUp *time.Time
	if err := pool.QueryRow(t.Context(), `select origin, gave_up_at from ci_repair_needs where need = 3 and object_id = 9100`).Scan(&origin, &gaveUp); err != nil {
		t.Fatalf("need 3 of suite 9100: %v", err)
	}
	if !origin.Equal(read) || gaveUp != nil && !gaveUp.After(failed) {
		t.Fatalf("need 3's origin %s, gave up at %v; want the 200 read %s and a give-up after the failed page %s", origin, gaveUp, read, failed)
	}
	due := failed.Add(10 * time.Minute)
	if got := w.due(due.Add(-time.Second)); slices.Contains(got, "suite_runs 9100/2 need 3") {
		t.Errorf("need 3 is due before its read plus W: %v", got)
	}
	if got := w.due(due.Add(time.Second)); !slices.Contains(got, "suite_runs 9100/2 need 3") {
		t.Errorf("need 3 is not due at its read plus W: %v", got)
	}
}

// A status context is keyed by its repository, commit and context: every status object's id is 0,
// so the same context marked at two heads of one repository is two objects, and one pass reads
// both. Mutant: the commit left out of a status's key (one read; fails).
func TestOneContextMarkedAtTwoHeadsIsReadAtBoth(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, n := range []int{51, 52} {
		w.openHead(testRepo, n, headSHA(n))
		w.statusMarker(headSHA(n), "ci/marked", mins(10))
	}
	w.wantDue(mins(10), "status 0 ci/marked need 5", "status 0 ci/marked need 5")
}

func (w *world) statusMarker(sha, context string, at time.Time) {
	w.t.Helper()
	w.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, body_omitted, first_stored_at, last_delivery_at,
		last_message_at, stream_seq, stream_epoch, delivery) values ($1, $2, $3, $4, true, $5, $5, $5, 1, $6, 'marker')`,
		testRepo, testRepoID, sha, context, at, testEpoch)
}

// An object owed under two needs is read once a pass, under its earliest due need. Mutant: one read
// a need (two reads of the run; fails).
func TestAnObjectMatchingTwoNeedsIsReadOncePerPass(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(60)
	w.openHead(testRepo, 60, sha)
	w.run(runRow{ID: 601, HeadSHA: sha, runState: runState{AppID: testApp, CheckSuiteID: 560, Status: "in_progress"},
		FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(0)), Unresolved: true, UnresolvedAt: new(mins(20))})
	w.doneSuite(560, sha, 1, 1, mins(10))
	got := w.due(mins(30))
	if !slices.Equal(got, []string{"check_run 601 need 1"}) {
		t.Errorf("a run owed under needs 1 and 4 is read as %v in one pass, want once under need 1 (due at 12 minutes)", got)
	}
}

// Only heads someone can still ask about are repaired by needs 1 to 8: a head no open or recently
// merged pull request names, or one merged 31 days ago, owes nothing however its runs stand.
func TestOnlyHeadsSomeoneCanAskAboutAreRepaired(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	stray, old := headSHA(70), headSHA(71)
	w.mergedHead(testRepo, 71, old, time.Now().Add(-31*24*time.Hour))
	for i, sha := range []string{stray, old} {
		w.openRun(int64(701+i), int64(570+i), sha, testApp, mins(0))
		w.doneSuite(int64(570+i), sha, 1, 1, mins(10))
	}
	w.wantDue(mins(100))
}

// At a quiet head, a GitHub Actions run held open is not need 9's object while its workflow run or
// its job is held open: the open workflow run is read instead, before the other App's open run. A
// run whose suite holds no workflow run and whose job is open is left out the same way. Mutant:
// Actions runs left in (an Actions run read first; fails).
func TestAnActionsRunWhoseWorkflowRunIsStillOpenIsNotTheQuietHeadsObject(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(90)
	w.openHead(testRepo, 90, sha)
	for _, suite := range []int64{591, 598} {
		w.suite(suiteSeed{id: suite, sha: sha, status: "in_progress", updatedAt: mins(0), firstStored: mins(0),
			firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
	}
	w.attempt(attemptSeed{run: 691, attempt: 1, suite: 591, sha: sha, status: "in_progress", startedAt: new(mins(0)), updatedAt: mins(0),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
	w.openRun(902, 591, sha, testApp, mins(0))
	w.openRun(903, 591, sha, testApp, mins(0))
	w.openRun(905, 598, sha, testApp, mins(0))
	w.job(905, 698, 1, sha, "in_progress", mins(0))
	w.suite(suiteSeed{id: 599, app: otherApp, sha: sha, status: "in_progress", updatedAt: mins(0), firstStored: mins(0),
		firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
	w.openRun(904, 599, sha, otherApp, mins(0))
	w.wantDue(mins(60), "workflow_run 691/1 need 9")
}

// A GitHub Actions suite lost with its workflow run, named by a held run, at a quiet head is need
// 9's object, read before the open run of another App. Mutant: the lacking suite left out of need 9
// (the other App's run read; fails).
func TestASuiteLostWithItsWorkflowRunIsReadAtTheQuietHead(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(91)
	w.openHead(testRepo, 91, sha)
	w.doneRun(911, 593, sha, testApp, mins(0))
	w.openRun(912, 594, sha, otherApp, mins(0))
	w.wantDue(mins(11))
	w.wantDue(mins(12), "check_suite 593 need 9")
}

// A re-run is not listed against its earlier attempt's completion: attempt 1's completion is held,
// attempt 2 has started and its runs have completed, placed by their jobs. No listing and no suite
// read while attempt 2's completion is not stored; once attempt 2's workflow run is stored completed
// and its suite's completion withheld, one read of the suite (need 2), and no listing. Mutants: need
// 3 from the old completion (a listing; fails); need 2 left out (no suite read; fails).
func TestAReRunIsNotListedAgainstTheEarlierAttemptsCompletion(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(92)
	w.openHead(testRepo, 92, sha)
	w.attempt(attemptSeed{run: 695, attempt: 1, suite: 595, sha: sha, status: "completed", startedAt: new(mins(0)), updatedAt: mins(5),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(5))})
	w.doneSuite(595, sha, 46, 1, mins(5))
	w.attempt(attemptSeed{run: 695, attempt: 2, suite: 595, sha: sha, status: "in_progress", startedAt: new(mins(10)), updatedAt: mins(10),
		firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(10))})
	for i := int64(0); i < 45; i++ {
		w.doneRun(9200+i, 595, sha, testApp, mins(20))
		w.job(9200+i, 695, 2, sha, "completed", mins(20))
	}
	for _, read := range w.due(mins(29)) {
		if strings.HasPrefix(read, "suite_runs") || strings.HasPrefix(read, "check_suite") {
			t.Errorf("before attempt 2's completion the pass reads %s", read)
		}
	}
	w.exec(`update ci_workflow_runs set status = 'completed', conclusion = 'success', updated_at = $1, last_delivery_at = $1
		where run_id = 695 and run_attempt = 2`, mins(30))
	w.wantDue(mins(32), "check_suite 595 need 2")
}

// A run that keeps changing is read once for each delivery that unsettles it: its read settles the
// need, and a later unsettling delivery makes it owed again at once. Mutant: the origin kept at the
// first unsettling (the second waits the doubling; fails).
func TestARunThatKeepsChangingIsReadOnceForEachDeliveryThatUnsettlesIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	sha := headSHA(93)
	w.openHead(testRepo, 93, sha)
	w.run(runRow{ID: 931, HeadSHA: sha, runState: runState{AppID: otherApp, CheckSuiteID: 596, Status: "completed", Conclusion: "failure"},
		FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(10)), Unresolved: true, UnresolvedAt: new(mins(10))})
	w.wantDue(mins(10), "check_run 931 need 4")
	w.readRun(931, mins(11), 200)
	w.wantDue(mins(12))
	w.exec(`update ci_check_runs set unresolved_at = $1, last_delivery_at = $1 where check_run_id = 931`, mins(13))
	w.wantDue(mins(13), "check_run 931 need 4")
}

// Nothing is lost, and a pass may send 40 requests of an installation: its lookup, its token, one an
// object and a listing's pages, never-read needs first, in due order. A read that does not fit leaves its
// place to the next one. The lookup, the token, a short suite's listing of 3 pages, never read and due
// first, and 33 of 99 unresolved runs never read take 38. Another listing of 3 pages is next and does not
// fit in the 2 that are left, so it waits, and the two runs due after it take them. The other runs wait,
// with 3 unresolved runs read before, due earlier than any of them. Mutants: a listing counted as one
// request, with 2 requests left, is started and cut (fails); needs read before put first (fails).
func TestTheBudgetSpendsOnePerPageAndPutsNewNeedsFirst(t *testing.T) {
	t.Parallel()
	const room = 40
	rig := newNeedsRig(t)
	sha := headSHA(80)
	rig.openHead(testRepo, 80, sha)
	rig.doneRun(8000, 880, sha, otherApp, mins(0))
	rig.doneSuite(880, sha, 250, 1, mins(0))
	rig.doneRun(8001, 882, sha, otherApp, mins(41))
	rig.doneSuite(882, sha, 250, 1, mins(41).Add(30*time.Second))
	failed := func(id int64, unsettled int) runRow {
		return runRow{ID: id, HeadSHA: sha, runState: runState{AppID: otherApp, CheckSuiteID: 881, Status: "completed", Conclusion: "failure"},
			FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(0)), Unresolved: true, UnresolvedAt: new(mins(unsettled))}
	}
	var want []string
	for page := 1; page <= 3; page++ {
		runs := make([]string, min(100, 250-(page-1)*100))
		for i := range runs {
			runs[i] = runJSON(int64(8000+(page-1)*100+i), 880, otherApp, sha, "completed", "success", mins(0))
		}
		key := fmt.Sprintf("GET /repos/%s/check-suites/880/check-runs?filter=latest&page=%d&per_page=100", testRepo, page)
		rig.set(key, needAnswer{status: 200, body: listingJSON(runs...), next: (page + 1) % 4})
		want = append(want, key)
	}
	for i := 1; i <= 99; i++ {
		rig.run(failed(int64(9100+i), 10+i))
		if i <= 35 {
			want = append(want, runRead(int64(9100+i)))
		}
	}
	for i := 1; i <= 3; i++ {
		run := failed(int64(9200+i), 0)
		run.ReadAt, run.ReadStatus = new(mins(1)), new(int32(200))
		rig.run(run)
	}
	rig.step.ReadsPerPass = room
	got := rig.passAt(mins(300), time.Minute)
	if !slices.Equal(got, want) {
		t.Errorf("the pass read\n%s\nwant the listing's 3 pages and the first 35 runs, and not the listing of 3 pages that comes when 2 requests are left:\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	sent := 0
	for _, r := range rig.github.Requests() {
		if r.Path != "/rate_limit" {
			sent++
		}
	}
	if sent != room {
		t.Errorf("the pass sent %d requests, want the lookup, the token, 3 pages and 35 runs", sent)
	}
}

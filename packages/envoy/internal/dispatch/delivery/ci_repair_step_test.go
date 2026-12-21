package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The repair step end to end (plan W2-E4 Step 1): GitHub's deliveries reach the record through the
// intake, the step reads what a later event proves owed from the stand-in, and its answers reach
// the record through the intake too. Which needs a record owes and when is held by cievents'
// view tests (repair_needs_test.go); these hold what a pass does with them.

// owedRun is the scenario of the step's tests of one read: run 7 of suite 70 still in progress
// after suite 70's completed delivery, at an open pull request's head. It answers the rig with its
// intake running, the intake's stop, and the suite's delivery time.
func owedRun(t *testing.T) (*repairRig, time.Time, func()) {
	t.Helper()
	rig := newRepairRig(t)
	sha := repairSHA(7)
	rig.openHead(7, sha)
	_, stop := rig.start()
	now := time.Now().UTC()
	rig.deliver(contracts.GithubCheckRun, "run-7-created", runSeed{id: 7, suite: 70, sha: sha, status: "in_progress", at: now}.delivery("created"))
	proof := rig.deliver(contracts.GithubCheckSuite, "suite-70-completed",
		suiteSeed{id: 70, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: now}.delivery("completed"))
	rig.set(runRead(7), http.StatusOK, runSeed{id: 7, suite: 70, sha: sha, status: "completed", conclusion: "success", at: now}.json())
	return rig, proof, stop
}

// A run still open after its suite's completed delivery is read once, by its id, at the proof plus
// G, and the answer reaches the record through the lane: the run reads completed, and the next pass
// reads nothing. Mutant: no grace (a read at the proof; fails).
func TestARunStillOpenAfterItsSuiteCompletedIsReadOnceThroughTheLane(t *testing.T) {
	t.Parallel()
	rig, proof, _ := owedRun(t)
	rig.pass(proof.Add(time.Minute))
	if reads := rig.paths(); len(reads) != 0 {
		t.Fatalf("a pass 1 minute after the proof read %v, want nothing before the grace of 2 minutes", reads)
	}
	rig.pass(proof.Add(3 * time.Minute))
	if reads := rig.paths(); !slices.Equal(reads, []string{runRead(7)}) {
		t.Fatalf("the pass after the grace read %v, want the one read of run 7", reads)
	}
	if run := rig.storedRun(7); run.status != "completed" || run.readStatus == nil || *run.readStatus != 200 {
		t.Errorf("after the answer is applied run 7 is %+v, want completed with read status 200", run)
	}
	rig.pass(proof.Add(time.Hour))
	if reads := rig.paths(); len(reads) != 1 {
		t.Errorf("after the run completed a later pass read %v, want no read beyond the first", reads)
	}
}

// Each of the step's GitHub calls, the token mint included, counts under caller kind ci_repair on
// its client's counter, and the stand-in sees the same kind. Mutant: the caller left off (the calls
// count under ""; fails).
func TestTheRepairsCallsCountUnderCIRepair(t *testing.T) {
	t.Parallel()
	rig, proof, _ := owedRun(t)
	rig.pass(proof.Add(3 * time.Minute))
	callers := rig.callers()
	if len(callers) == 0 || slices.ContainsFunc(callers, func(c string) bool { return c != cievents.RepairCaller }) {
		t.Errorf("the step's client counted its calls under %v, want every one under %s", callers, cievents.RepairCaller)
	}
	if n := rig.gh.CountCaller(githubtest.CheckRuns, cievents.RepairCaller); n != 1 {
		t.Errorf("the stand-in counted %d check-run reads under %s, want 1 (%s)", n, cievents.RepairCaller, rig.gh.Summary())
	}
}

// Every request of the step's client, the token mint and the installation lookup included, carries
// the User-Agent envoy-dispatch-ci-repair, so a stand-in tells its reads from the settler's. The
// census row ci_repair (cmd/dispatch) holds that the server's step is built with it. Mutant:
// WithUserAgent left off the client's token mint (the mint carries Go's default; fails).
func TestTheRepairStepsRequestsCarryItsOwnUserAgent(t *testing.T) {
	t.Parallel()
	rig, proof, _ := owedRun(t)
	rig.pass(proof.Add(3 * time.Minute))
	requests := rig.gh.Requests()
	if len(requests) < 3 {
		t.Fatalf("the stand-in took %d requests, want the installation lookup, the token mint and the read", len(requests))
	}
	for _, r := range requests {
		if r.UserAgent != repairUserAgent {
			t.Errorf("%s %s carried User-Agent %q, want %q", r.Method, r.Path, r.UserAgent, repairUserAgent)
		}
	}
}

// The step writes no table: with the intake stopped, a pass reads the run and publishes the answer
// on the CI lane, and the run's row is as it was until the intake applies the answer. Mutant: the
// step writes the row itself (the row changes before the intake runs; fails).
func TestARepairIsWrittenOnlyThroughTheLane(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(8)
	rig.openHead(8, sha)
	_, stop := rig.start()
	now := time.Now().UTC()
	rig.deliver(contracts.GithubCheckRun, "run-8-created", runSeed{id: 8, suite: 80, sha: sha, status: "in_progress", at: now}.delivery("created"))
	proof := rig.deliver(contracts.GithubCheckSuite, "suite-80-completed",
		suiteSeed{id: 80, sha: sha, status: "completed", conclusion: "success", latest: 1, updated: now}.delivery("completed"))
	rig.set(runRead(8), http.StatusOK, runSeed{id: 8, suite: 80, sha: sha, status: "completed", conclusion: "success", at: now}.json())
	stop()
	before := rig.storedRun(8)
	rig.clock.set(proof.Add(3 * time.Minute))
	rig.step.Run(context.Background(), time.Now().Add(time.Minute))
	if after := rig.storedRun(8); after.status != before.status || after.readStatus != nil || after.stub {
		t.Fatalf("with the intake stopped the pass changed run 8 from %+v to %+v, want no write of its own", before, after)
	}
	if messages := rig.repairMessages(); len(messages) != 1 {
		t.Fatalf("the pass published %d repair messages, want the one answer", len(messages))
	}
	rig.start()
	rig.settle()
	if run := rig.storedRun(8); run.status != "completed" {
		t.Errorf("after the intake applied the answer run 8 is %+v, want completed", run)
	}
}

// The step reads only the one named object a need owes: run 9 by its id, never the head's runs,
// the suite's runs or another head's objects. Mutants: a step that lists the head's check runs; one
// that reads every open head (each a read beyond run 9; fails).
func TestTheRepairReadsOnlyTheOneNamedObject(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha, other := repairSHA(9), repairSHA(10)
	rig.openHead(9, sha)
	rig.openHead(10, other)
	rig.start()
	now := time.Now().UTC()
	rig.deliver(contracts.GithubCheckRun, "run-9-created", runSeed{id: 9, suite: 90, sha: sha, status: "in_progress", at: now}.delivery("created"))
	rig.deliver(contracts.GithubCheckRun, "run-91-completed",
		runSeed{id: 91, suite: 90, sha: sha, status: "completed", conclusion: "success", at: now}.delivery("completed"))
	rig.deliver(contracts.GithubCheckRun, "run-10-completed",
		runSeed{id: 10, suite: 100, sha: other, status: "completed", conclusion: "success", at: now}.delivery("completed"))
	rig.deliver(contracts.GithubCheckSuite, "suite-100-completed",
		suiteSeed{id: 100, sha: other, status: "completed", conclusion: "success", latest: 1, updated: now}.delivery("completed"))
	proof := rig.deliver(contracts.GithubCheckSuite, "suite-90-completed",
		suiteSeed{id: 90, sha: sha, status: "completed", conclusion: "success", latest: 2, updated: now}.delivery("completed"))
	rig.set(runRead(9), http.StatusOK, runSeed{id: 9, suite: 90, sha: sha, status: "completed", conclusion: "success", at: now}.json())
	rig.pass(proof.Add(3 * time.Minute))
	if reads := rig.paths(); !slices.Equal(reads, []string{runRead(9)}) {
		t.Errorf("the pass read %v, want only run 9 by its id", reads)
	}
}

// A completed job whose check run the record lacks is read by the job's id (need 6). GitHub's 403
// leaves a stub of run 77 with read status 403, and the next read waits W; GitHub's 404 then makes
// the stub gone: no read after it, and its gap touches the suite its job's workflow run names.
// Mutant: an answer with no row dropped (no stub; run 77 read every pass; fails).
func TestA403OrA404ForAJobsMissingRunIsRecordedOnItsStub(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(77)
	rig.openHead(77, sha)
	rig.start()
	now := time.Now().UTC()
	rig.deliver(contracts.GithubWorkflowRun, "run-770-1", attemptSeed{run: 770, suite: 700, attempt: 1, sha: sha, status: "completed",
		conclusion: "success", started: now, updated: now}.delivery("completed"))
	job := rig.deliver(contracts.GithubWorkflowJob, "job-77", jobDelivery(77, 770, 1, sha, "completed", now))
	rig.set(runRead(77), http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)
	rig.pass(job.Add(3 * time.Minute))
	if stub := rig.storedRun(77); !stub.held || !stub.stub || stub.readStatus == nil || *stub.readStatus != 403 {
		t.Fatalf("after GitHub's 403 run 77 is %+v, want a stub with read status 403", stub)
	}
	rig.pass(job.Add(5 * time.Minute))
	if reads := rig.paths(); len(reads) != 1 {
		t.Fatalf("2 minutes after the 403 the pass read %v, want the one read: the next waits W", reads)
	}
	rig.set(runRead(77), http.StatusNotFound, `{"message":"Not Found"}`)
	rig.pass(job.Add(14 * time.Minute))
	if stub := rig.storedRun(77); !stub.stub || !stub.gone {
		t.Fatalf("after GitHub's 404 run 77 is %+v, want a gone stub", stub)
	}
	rig.pass(job.Add(48 * time.Hour))
	if reads := rig.paths(); len(reads) != 2 {
		t.Errorf("after the 404 a later pass read %v, want no read of a gone run", reads)
	}
	if reasons := gapReasons(rig.head(sha), 700); !slices.Contains(reasons, cievents.GapGone) {
		t.Errorf("the head's gaps of suite 700 are %v, want the gone run's", reasons)
	}
}

// A stub takes a later delivery whole: run 77's 403 stub, then GitHub's check_run created (queued)
// of 77: the row is queued, no stub, its read facts kept, and Head.Runs holds it; before the
// delivery Head.Runs held no stub. Mutants: the stub compared with the delivery (the delivery
// dropped as older; fails); stubs handed to the reader (fails).
func TestAStubTakesALaterQueuedDeliveryWhole(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(78)
	rig.openHead(78, sha)
	rig.start()
	now := time.Now().UTC()
	job := rig.deliver(contracts.GithubWorkflowJob, "job-78", jobDelivery(78, 780, 1, sha, "completed", now))
	rig.set(runRead(78), http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)
	rig.pass(job.Add(3 * time.Minute))
	stub := rig.storedRun(78)
	if !stub.stub || len(rig.head(sha).Runs) != 0 {
		t.Fatalf("after the 403 run 78 is %+v and the head reads %d runs, want a stub the reader leaves out", stub, len(rig.head(sha).Runs))
	}
	rig.deliver(contracts.GithubCheckRun, "run-78-created", runSeed{id: 78, suite: 780, sha: sha, status: "queued", at: now}.delivery("created"))
	run := rig.storedRun(78)
	if run.stub || run.status != "queued" || run.readStatus == nil || *run.readStatus != 403 || !run.readAt.Equal(*stub.readAt) {
		t.Errorf("after the queued delivery run 78 is %+v, want queued, no stub, read status 403 kept", run)
	}
	if runs := rig.head(sha).Runs; len(runs) != 1 || runs[0].ID != 78 {
		t.Errorf("the head reads runs %+v, want run 78", runs)
	}
}

// A GitHub Actions suite the record lacks, named by a held run and whose workflow run is stored
// completed, is read by need 2. GitHub's 403 leaves a stub of the suite with read status 403, and
// the next read waits; GitHub's 404 makes it gone, read no more, and its names stay unread (the
// suite's gone gap). Mutant: an answer with no row dropped (the suite read every pass; fails).
func TestA403OrA404ForALackingSuiteIsRecordedOnItsStub(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(79)
	rig.openHead(79, sha)
	rig.start()
	now := time.Now().UTC()
	rig.deliver(contracts.GithubCheckRun, "run-79-completed",
		runSeed{id: 79, suite: 790, app: actionsAppID, sha: sha, status: "completed", conclusion: "success", at: now}.delivery("completed"))
	proof := rig.deliver(contracts.GithubWorkflowRun, "run-7900-1", attemptSeed{run: 7900, suite: 790, attempt: 1, sha: sha,
		status: "completed", conclusion: "success", started: now, updated: now}.delivery("completed"))
	rig.set(suiteRead(790), http.StatusForbidden, `{"message":"Resource not accessible by integration"}`)
	rig.pass(proof.Add(3 * time.Minute))
	if stub := rig.storedSuite(790); !stub.stub || stub.readStatus == nil || *stub.readStatus != 403 {
		t.Fatalf("after GitHub's 403 suite 790 is %+v, want a stub with read status 403", stub)
	}
	rig.pass(proof.Add(5 * time.Minute))
	if reads := rig.paths(); len(reads) != 1 {
		t.Fatalf("2 minutes after the 403 the pass read %v, want the one read", reads)
	}
	rig.set(suiteRead(790), http.StatusNotFound, `{"message":"Not Found"}`)
	rig.pass(proof.Add(14 * time.Minute))
	if stub := rig.storedSuite(790); !stub.stub || !stub.gone {
		t.Fatalf("after GitHub's 404 suite 790 is %+v, want a gone stub", stub)
	}
	rig.pass(proof.Add(48 * time.Hour))
	if reads := rig.paths(); len(reads) != 2 {
		t.Errorf("after the 404 a later pass read %v, want no read of a gone suite", reads)
	}
	head := rig.head(sha)
	if gap, touched := head.Touched("job-79"); !touched || !slices.Contains(gapReasons(head, 790), cievents.GapGone) {
		t.Errorf("job-79 is touched %t (%+v) with gaps %v of suite 790, want the gone suite's gap", touched, gap, gapReasons(head, 790))
	}
}

// A 404 GitHub gives while minting the token is a failed read, never gone: the run's read is
// recorded with status 404 at the token phase, it is not gone, and it is read again after the wait.
// Mutant: the token's 404 taken as the object's (the run gone; fails).
func TestATokenMint404IsAFailedReadNotGone(t *testing.T) {
	t.Parallel()
	rig, proof, _ := owedRun(t)
	rig.refuseInstallation()
	rig.pass(proof.Add(3 * time.Minute))
	run := rig.storedRun(7)
	if run.gone || run.readStatus == nil || *run.readStatus != 404 || run.status != "in_progress" {
		t.Errorf("after the token mint's 404 run 7 is %+v, want in progress, read status 404 and not gone", run)
	}
	var phase string
	if err := rig.pool.QueryRow(context.Background(), `select coalesce(read_phase, '') from ci_check_runs where check_run_id = 7`).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase != contracts.RepairPhaseToken {
		t.Errorf("the read's phase is %q, want %q", phase, contracts.RepairPhaseToken)
	}
}

// An answer that changes nothing is recorded, and the next read of the need waits twice as long as
// the last: W from the read where the read came sooner than W after the origin, else the time from
// origin to read. Mutant: the wait not doubled (a read 10 minutes after the second; fails).
func TestAnUnchangedAnswerIsRecordedAndTheNextReadWaitsTwiceAsLong(t *testing.T) {
	t.Parallel()
	rig, proof, _ := owedRun(t)
	now := time.Now().UTC()
	rig.set(runRead(7), http.StatusOK, runSeed{id: 7, suite: 70, sha: repairSHA(7), status: "in_progress", at: now}.json())
	reads := func() int { return len(rig.paths()) }
	for _, step := range []struct {
		at   time.Duration
		want int
	}{
		{3 * time.Minute, 1}, {12 * time.Minute, 1}, {13 * time.Minute, 2}, {25 * time.Minute, 2}, {27 * time.Minute, 3},
	} {
		rig.pass(proof.Add(step.at))
		if got := reads(); got != step.want {
			t.Fatalf("at the proof plus %s the step had read %d times, want %d", step.at, got, step.want)
		}
	}
	if run := rig.storedRun(7); run.readStatus == nil || *run.readStatus != 200 || run.status != "in_progress" {
		t.Errorf("run 7 is %+v, want in progress with its unchanged answer's read status 200", run)
	}
}

// The answers counter counts each applied repair answer under its need: an answer equal to the
// record nothing_new, a changing one changed, a 502 failed; a need-3 listing counts each listed run
// as listed and its result once, from its last message (V7-3): 120 runs listed, 119 held and one
// missing, count listed 120 and changed 1. An applied replay message counts nothing: it reaches the
// handlers as the delivery it stands for, with no repair answer. Mutants: each listed run counted as
// an answer (nothing_new 119; fails); the listing's result left empty (the listing counted nowhere;
// fails); every applied message counted, a delivery or a replay with no answer as nothing_new (fails).
func TestRepairAnswersAreCountedByNeedAndResult(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(120)
	rig.openHead(120, sha)
	rig.start()
	now := time.Now().UTC()
	for id := int64(1); id <= 119; id++ {
		rig.publishDelivery(contracts.GithubCheckRun, fmt.Sprintf("run-%d", 1200+id),
			runSeed{id: 1200 + id, suite: 1200, sha: sha, status: "completed", conclusion: "success", at: now}.delivery("completed"))
	}
	proof := rig.deliver(contracts.GithubCheckSuite, "suite-1200-completed",
		suiteSeed{id: 1200, sha: sha, status: "completed", conclusion: "success", latest: 120, updated: now}.delivery("completed"))
	page := func(from, to int64) string {
		var runs []string
		for id := from; id <= to; id++ {
			runs = append(runs, runSeed{id: 1200 + id, suite: 1200, sha: sha, status: "completed", conclusion: "success", at: now}.json())
		}
		return fmt.Sprintf(`{"total_count":120,"check_runs":[%s]}`, strings.Join(runs, ","))
	}
	rig.set(listingPage(1200, 1), http.StatusOK, page(1, 100))
	rig.set(listingPage(1200, 2), http.StatusOK, page(101, 120))
	rig.pass(proof.Add(3 * time.Minute))
	if listed, changed, nothing := rig.answerCount("3", "listed"), rig.answerCount("3", "changed"), rig.answerCount("3", "nothing_new"); listed != "120" ||
		changed != "1" || nothing != "" {
		t.Errorf("the listing counted listed %q, changed %q and nothing_new %q under need 3, want 120, 1 and none", listed, changed, nothing)
	}
	messages := rig.repairMessages()
	if last := messages[len(messages)-1]; string(last["listing_result"]) != `"changed"` {
		t.Errorf("the listing's last message holds listing_result %s, want changed", last["listing_result"])
	}

	other := repairSHA(121)
	rig.openHead(121, other)
	open := runSeed{id: 2301, suite: 2300, sha: other, status: "in_progress", at: now}
	rig.deliver(contracts.GithubCheckRun, "run-2301", open.delivery("created"))
	rig.deliver(contracts.GithubCheckRun, "run-2302", runSeed{id: 2302, suite: 2300, sha: other, status: "in_progress", at: now}.delivery("created"))
	rig.deliver(contracts.GithubCheckRun, "run-2303", runSeed{id: 2303, suite: 2300, sha: other, status: "in_progress", at: now}.delivery("created"))
	proof = rig.deliver(contracts.GithubCheckSuite, "suite-2300-completed",
		suiteSeed{id: 2300, sha: other, status: "completed", conclusion: "success", latest: 3, updated: now}.delivery("completed"))
	rig.set(runRead(2301), http.StatusOK, open.json())
	rig.set(runRead(2302), http.StatusOK, runSeed{id: 2302, suite: 2300, sha: other, status: "completed", conclusion: "success", at: now}.json())
	rig.set(runRead(2303), http.StatusBadGateway, `{"message":"Server Error"}`)
	rig.pass(proof.Add(3 * time.Minute))
	for result, want := range map[string]string{"nothing_new": "1", "changed": "1", "failed": "1"} {
		if got := rig.answerCount("1", result); got != want {
			t.Errorf("need 1 counted %s %q, want %s", result, got, want)
		}
	}

	// A replay of a delivery the record never applied (run 2399's), so its claim is new and the
	// intake applies it: a replay of an applied delivery is refused as a duplicate and counts nothing
	// whatever the counter does.
	fresh := runSeed{id: 2399, suite: 2300, sha: other, status: "queued", at: now}
	envelope := ciEnvelope(contracts.GithubCheckRun, "run-2399", fresh.delivery("created"))
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := cievents.ReplayEnvelope(envelope.Topic, data, rig.streamEpoch(), 1, now)
	if err != nil {
		t.Fatalf("make the replay: %v", err)
	}
	before := rig.metric("envoy_dispatch_ci_repair_answers_total")
	rig.awaitAckFloor(rig.publish(replay))
	if run := rig.storedRun(2399); !run.held || run.status != "queued" {
		t.Fatalf("the replay of run 2399's delivery left %+v, want the run stored queued", run)
	}
	if after := rig.metric("envoy_dispatch_ci_repair_answers_total"); after != before {
		t.Errorf("an applied replay moved the answers counter from\n%s\nto\n%s", before, after)
	}
}

// A listing whose publish fails throughout (the stream refuses every new message) counts need 3
// failed once, from the step, since no last message reaches the intake, and the need stays owed.
// Mutant: nothing counted (fails).
func TestAListingWhosePublishFailsIsCountedFailedOnce(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(130)
	rig.openHead(130, sha)
	rig.start()
	now := time.Now().UTC()
	rig.deliver(contracts.GithubCheckRun, "run-1401",
		runSeed{id: 1401, suite: 1400, sha: sha, status: "completed", conclusion: "success", at: now}.delivery("completed"))
	proof := rig.deliver(contracts.GithubCheckSuite, "suite-1400-completed",
		suiteSeed{id: 1400, sha: sha, status: "completed", conclusion: "success", latest: 2, updated: now}.delivery("completed"))
	rig.set(listingPage(1400, 1), http.StatusOK, fmt.Sprintf(`{"total_count":2,"check_runs":[%s,%s]}`,
		runSeed{id: 1401, suite: 1400, sha: sha, status: "completed", conclusion: "success", at: now}.json(),
		runSeed{id: 1402, suite: 1400, sha: sha, status: "completed", conclusion: "success", at: now}.json()))
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.MaxMsgs, config.Discard = int64(info.State.Msgs), natsgo.DiscardNew
	if _, err := rig.js.UpdateStream(&config); err != nil {
		t.Fatalf("close the stream to new messages: %v", err)
	}
	rig.pass(proof.Add(3 * time.Minute))
	if failed := rig.answerCount("3", "failed"); failed != "1" {
		t.Errorf("a listing whose publish failed counted need 3 failed %q, want 1", failed)
	}
	if run := rig.storedRun(1402); run.held {
		t.Errorf("run 1402 is held (%+v) though its answer never reached the lane", run)
	}
}

// A pass sends at most its request budget to GitHub, each request counted as it is sent, the
// installation lookup and the token mint among them. Suite 1500's stored count says one page, but
// GitHub's page 1 says 250 runs: with a budget of 3 the pass sends the lookup, the mint and page 1,
// and never page 2; the cut listing publishes nothing, so the suite stays owed. Mutant: the budget
// kept on the estimate alone (the listing sends its three pages; fails).
func TestAPassSendsNoMoreGitHubRequestsThanItsBudget(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(150)
	rig.openHead(150, sha)
	rig.start()
	now := time.Now().UTC()
	rig.deliver(contracts.GithubCheckRun, "run-1501",
		runSeed{id: 1501, suite: 1500, sha: sha, status: "completed", conclusion: "success", at: now}.delivery("completed"))
	proof := rig.deliver(contracts.GithubCheckSuite, "suite-1500-completed",
		suiteSeed{id: 1500, sha: sha, status: "completed", conclusion: "success", latest: 100, updated: now}.delivery("completed"))
	page := func(from, to int64) string {
		var runs []string
		for id := from; id <= to; id++ {
			runs = append(runs, runSeed{id: 1500 + id, suite: 1500, sha: sha, status: "completed", conclusion: "success", at: now}.json())
		}
		return fmt.Sprintf(`{"total_count":250,"check_runs":[%s]}`, strings.Join(runs, ","))
	}
	rig.set(listingPage(1500, 1), http.StatusOK, page(1, 100))
	rig.set(listingPage(1500, 2), http.StatusOK, page(101, 200))
	rig.set(listingPage(1500, 3), http.StatusOK, page(201, 250))
	rig.step.ReadsPerPass = 3
	rig.pass(proof.Add(3 * time.Minute))
	if sent := rig.gh.Requests(); len(sent) == 0 || len(sent) > 3 {
		t.Errorf("the pass sent GitHub %d requests, want at most its budget of 3: %v", len(sent), rig.paths())
	}
	if messages := rig.repairMessages(); len(messages) != 0 {
		t.Errorf("the cut listing published %d messages, want none, so the suite stays owed", len(messages))
	}
}

// A listing whose page 1 answers 200 with no runs still records a read: it publishes the suite's
// read, 200 with no body, as its last message, whose result is nothing_new, so need 3 waits and can
// give up rather than being read on every pass. Mutant: an empty listing publishes nothing (no
// message; fails).
func TestAnEmptyListingRecordsTheSuitesRead(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	sha := repairSHA(160)
	rig.openHead(160, sha)
	rig.start()
	now := time.Now().UTC()
	proof := rig.deliver(contracts.GithubCheckSuite, "suite-1600-completed",
		suiteSeed{id: 1600, sha: sha, status: "completed", conclusion: "success", latest: 2, updated: now}.delivery("completed"))
	rig.set(listingPage(1600, 1), http.StatusOK, `{"total_count":0,"check_runs":[]}`)
	rig.pass(proof.Add(3 * time.Minute))
	messages := rig.repairMessages()
	if len(messages) != 1 {
		t.Fatalf("the empty listing published %d messages, want the suite's read", len(messages))
	}
	read := messages[0]
	if string(read["kind"]) != `"check_suite"` || string(read["status"]) != "200" || len(read["body"]) != 0 ||
		string(read["listing_result"]) != `"nothing_new"` {
		t.Errorf("the empty listing published %v, want the suite's read: 200, no body, listing_result nothing_new", read)
	}
	if got := rig.answerCount("3", "nothing_new"); got != "1" {
		t.Errorf("need 3 counted nothing_new %q, want 1", got)
	}
}

// With the intake behind, a need whose proof is still in the stream is not read: the cutoff is the
// oldest message the intake has not committed, or the newest it fetched, so the step reads nothing a
// message that may answer it waits behind. With the intake stuck (messages pending and no commit
// for 2 minutes) it reads nothing at all, whatever its fetched message says. Mutants: the cutoff
// taken as now (the run read while its answer waits; fails); the stuck test dropped (a read with the
// intake stuck; fails).
//
// The step's grace is 1 second here, so the run is due while the intake's last commit is recent.
func TestAnIntakeThatIsBehindOrStuckRepairsNothingStillInTheStream(t *testing.T) {
	t.Parallel()
	rig, _, stop := owedRun(t)
	rig.step = rig.stepWith(cievents.Waits{W: 10 * time.Minute, G: time.Second, GJob: time.Second}, metrics.New())
	stop()
	later := rig.publishDelivery(contracts.GithubCheckRun, "run-7-completed",
		runSeed{id: 7, suite: 70, sha: repairSHA(7), status: "completed", conclusion: "success", at: time.Now().UTC()}.delivery("completed"))
	time.Sleep(1100 * time.Millisecond)
	rig.clock.set(time.Now().UTC())
	rig.step.Run(context.Background(), time.Now().Add(time.Minute))
	if reads := rig.paths(); len(reads) != 0 {
		t.Errorf("with a message pending behind a stopped intake the pass read %v, want nothing", reads)
	}
	// The intake's last fetched message is now, after the run fell due, and its last commit an hour
	// before: only the stuck test keeps the step from reading.
	now := time.Now().UTC()
	rig.position(0, now, now.Add(-time.Hour))
	rig.clock.set(now)
	rig.step.Run(context.Background(), time.Now().Add(time.Minute))
	if reads := rig.paths(); len(reads) != 0 {
		t.Errorf("with the intake stuck an hour the pass read %v, want nothing", reads)
	}
	rig.start()
	rig.awaitAckFloor(later)
	rig.pass(time.Now().Add(time.Hour))
	if reads := rig.paths(); len(reads) != 0 {
		t.Errorf("once the pending delivery completed run 7 the pass read %v, want nothing", reads)
	}
}

// position sets worker's row of dispatch-ci's position: the newest message it fetched published at
// fetched, its last commit at committed, no message open.
func (rig *repairRig) position(worker int, fetched, committed time.Time) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(rig.t.Context(), `insert into ci_event_positions (durable, worker, last_applied_seq,
			last_applied_published_at, last_commit_at, fetched_published_at, fetched_seq, stream_epoch)
		select durable, $2, last_applied_seq, $3, $4, $3, last_applied_seq, stream_epoch from ci_event_positions
		where durable = $1 and worker = 0
		on conflict (durable, worker) do update set fetched_published_at = excluded.fetched_published_at,
			last_commit_at = excluded.last_commit_at, oldest_open_published_at = null`,
		bus.DispatchCIDurable, worker, fetched, committed); err != nil {
		rig.t.Fatalf("set worker %d's position: %v", worker, err)
	}
}

// Two objects at quiet heads that give up in one pass: the gauge reads 2 in that pass and the next,
// with one log line each; a new step (a restart) logs each at most once more. Mutant: a log every
// pass (two lines each; fails).
func TestTheGaveUpGaugeAndOneLogPerObject(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	rig.start()
	now := time.Now().UTC()
	var origin time.Time
	for i, id := range []int64{1501, 1601} {
		sha := repairSHA(150 + i)
		rig.openHead(150+i, sha)
		seed := runSeed{id: id, suite: id * 10, app: otherRepairAppID, sha: sha, status: "in_progress", at: now}
		origin = rig.deliver(contracts.GithubCheckRun, fmt.Sprintf("run-%d", id), seed.delivery("created"))
		rig.set(runRead(id), http.StatusOK, seed.json())
	}
	rig.pass(origin.Add(13 * time.Minute))
	if reads := rig.paths(); len(reads) != 2 {
		t.Fatalf("the quiet heads' first pass read %v, want one read at each head", reads)
	}
	gauge := func() string {
		return rig.metricValue("envoy_dispatch_ci_repair_gave_up_objects", `can_hold="false"`, `head_open="true"`)
	}
	rig.pass(origin.Add(24*time.Hour + time.Minute))
	rig.pass(origin.Add(24*time.Hour + 2*time.Minute))
	if got := gauge(); got != "2" {
		t.Errorf("after both gave up the gauge reads %q, want 2", got)
	}
	if lines := rig.gaveUpLogs(); len(lines) != 2 {
		t.Errorf("two passes after the give-up the step logged %v, want one line each", lines)
	}
	restarted := rig.newStep(metrics.New())
	rig.clock.set(origin.Add(24*time.Hour + 3*time.Minute))
	restarted.Run(context.Background(), time.Now().Add(time.Minute))
	if lines := rig.gaveUpLogs(); len(lines) > 4 {
		t.Errorf("after a restart the step logged %v, want at most one more line each", lines)
	}
}

// The delivery reconcile's pass runs the CI repair before its settings gate: with no delivery
// settings stored, a pass reads the owed run, and its answer reaches the record. Mutant: the repair
// run after the settings gate (the pass returns first; no read; fails).
func TestTheDeliveryReconcileRunsTheRepairWithNoDeliverySettings(t *testing.T) {
	t.Parallel()
	rig, proof, _ := owedRun(t)
	if _, err := GetSettings(t.Context(), rig.pool); !errors.Is(err, ErrNoSettings) {
		t.Fatalf("the rig's database holds delivery settings (%v), want none", err)
	}
	rig.clock.set(proof.Add(3 * time.Minute))
	NewReconcile(rig.pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).WithCIRepair(rig.step).
		runOnce(t.Context())
	rig.settle()
	if reads := rig.paths(); !slices.Equal(reads, []string{runRead(7)}) {
		t.Fatalf("the reconcile's pass read %v, want the owed run 7", reads)
	}
	if run := rig.storedRun(7); run.status != "completed" {
		t.Errorf("after the pass run 7 is %+v, want completed", run)
	}
}

// A worker of the intake that holds no uncommitted message does not hold the cutoff back, however
// old the last message it fetched: with a message pending, worker 0 fetching now and committing now,
// and worker 1 idle since an hour before the proof, the pass reads the owed run. Mutant: the cutoff
// taken from every worker's fetched message (worker 1's; nothing read; fails).
func TestAnIdleWorkerDoesNotHoldBackTheCutoff(t *testing.T) {
	t.Parallel()
	rig, proof, stop := owedRun(t)
	stop()
	rig.publishDelivery(contracts.GithubCheckRun, "run-8-created",
		runSeed{id: 8, suite: 80, sha: repairSHA(8), status: "in_progress", at: time.Now().UTC()}.delivery("created"))
	at := proof.Add(3 * time.Minute)
	rig.position(1, proof.Add(-time.Hour), at)
	rig.position(0, at, at)
	rig.clock.set(at)
	rig.step.Run(context.Background(), time.Now().Add(time.Minute))
	if reads := rig.paths(); !slices.Equal(reads, []string{runRead(7)}) {
		t.Errorf("with an idle worker the pass read %v, want the owed run 7", reads)
	}
}

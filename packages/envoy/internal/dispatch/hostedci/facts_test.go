package hostedci

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

func readerCaller(t *testing.T) Caller {
	t.Helper()
	grant := exampleGrant()
	grant["read"] = []any{exampleRepo}
	grants, err := ParseGrants(grantsJSON(t, grant))
	if err != nil {
		t.Fatal(err)
	}
	return Caller{Grant: grants[0], Repository: exampleRepo, RepositoryID: "2000001", RunID: "39999999", RunAttempt: "1"}
}

func runRequest() FactsRequest {
	return FactsRequest{Repository: exampleRepo, Workflow: ".github/workflows/envoy.yaml", Ref: "refs/heads/main", RunID: 30000001, RunAttempt: 1}
}

func jobRequest(jobID int64) FactsRequest {
	request := runRequest()
	request.JobID = &jobID
	return request
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// copyOf builds one copy on the CI copy stream for a test table's row.
type copyOf func(*testing.T) []byte

func run(id, attempt int64, status, conclusion string) copyOf {
	return runStarted(id, attempt, status, conclusion, "2026-12-30T10:00:00Z")
}

// runStarted is run with the run_started_at GitHub names, nil for none.
func runStarted(id, attempt int64, status, conclusion string, started any) copyOf {
	return func(t *testing.T) []byte {
		body := exampleRun(id, attempt, status, conclusion)
		body["run_started_at"] = started
		return runMessage(t, "r-"+status+conclusion+itoa(id)+"-"+itoa(attempt)+"-"+startedName(started), exampleRepo, body)
	}
}

func startedName(started any) string {
	if s, ok := started.(string); ok {
		return s
	}
	return "none"
}

func job(id, runID, attempt int64, status, conclusion string) copyOf {
	return func(t *testing.T) []byte {
		return jobMessage(t, "j-"+status+conclusion+itoa(id)+"-"+itoa(runID)+"-"+itoa(attempt), exampleRepo, exampleJob(id, runID, attempt, status, conclusion))
	}
}

// leftOut is the marker the listener stores of a job delivery of repository whose body it left out.
func leftOut(repository string) copyOf {
	return func(t *testing.T) []byte {
		return omittedMessage(t, contracts.GithubWorkflowJob, "omitted-"+repository, repository, exampleJob(40000099, 30000001, 1, "completed", "success"))
	}
}

// Each row's run is 30000001, attempt 1, of example-org/example-repo, whose run_started_at is 10:00
// (morning), and each row also stores a run 30000009 of that repository, so the repository is
// served. The coverage starts an hour before the run unless the row says otherwise; each copy is
// published a second after the one before, from morning on.
func TestReadFactsAnswersEachStateAndReason(t *testing.T) {
	t.Parallel()
	covered := morning.Add(-time.Hour)
	late := morning.Add(30 * time.Minute)
	after := morning.Add(10 * time.Minute)
	before := morning.Add(-30 * time.Minute)
	type gap struct {
		to     time.Time
		closed bool
	}
	secondAttempt := func() FactsRequest { r := runRequest(); r.RunAttempt = 2; return r }
	for _, row := range []struct {
		name       string
		copies     []copyOf
		coverage   *time.Time
		broken     bool // an older release wrote the position after this release's last write
		uncovered  bool // the position holds no coverage start
		gaps       []gap
		parked     []parked
		request    FactsRequest
		state      string
		reason     string
		conclusion string
		complete   bool
	}{
		{name: "a completed run", copies: []copyOf{run(30000001, 1, "completed", "success")},
			request: runRequest(), state: StateTerminal, conclusion: "success", complete: true},
		{name: "a completed run after a stream loss", copies: []copyOf{run(30000001, 1, "completed", "failure")},
			gaps: []gap{{to: after}}, request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a completed run that began before the coverage", copies: []copyOf{run(30000001, 1, "completed", "success")}, coverage: &late,
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "no copy of the run", request: runRequest(), state: StateUnknown, reason: ReasonNotSeen},
		{name: "a run of another workflow", copies: []copyOf{run(30000001, 1, "completed", "success")},
			request: func() FactsRequest { r := runRequest(); r.Workflow = ".github/workflows/runbook.yaml"; return r }(), state: StateUnknown, reason: ReasonMismatch, complete: true},
		{name: "a run on another branch", copies: []copyOf{run(30000001, 1, "completed", "success")},
			request: func() FactsRequest { r := runRequest(); r.Ref = "refs/heads/release"; return r }(), state: StateUnknown, reason: ReasonMismatch, complete: true},
		{name: "two completed copies that disagree", copies: []copyOf{run(30000001, 1, "completed", "success"), run(30000001, 1, "completed", "failure")},
			request: runRequest(), state: StateUnknown, reason: ReasonConflict, complete: true},
		{name: "a newer attempt is stored", copies: []copyOf{run(30000001, 1, "completed", "success"), run(30000001, 2, "queued", "")},
			request: runRequest(), state: StateUnknown, reason: ReasonAttemptChanged, complete: true},
		{name: "a covered run in progress", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			request: runRequest(), state: StatePending, complete: true},
		{name: "a run whose start GitHub does not name", copies: []copyOf{runStarted(30000001, 1, "completed", "success", nil)},
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a completed run after an older release applied copies", copies: []copyOf{run(30000001, 1, "completed", "success")}, broken: true,
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a completed run while the position holds no coverage", copies: []copyOf{run(30000001, 1, "completed", "success")}, uncovered: true,
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a stream loss", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			gaps: []gap{{to: after}}, request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a closed stream loss", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			gaps: []gap{{to: after, closed: true}}, request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a loss before it began", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			gaps: []gap{{to: before}}, request: runRequest(), state: StatePending, complete: true},
		{name: "a run in progress after a left-out body of its repository", copies: []copyOf{run(30000001, 1, "in_progress", ""), leftOut(exampleRepo)},
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a left-out body of its repository named in another case",
			copies:  []copyOf{run(30000001, 1, "in_progress", ""), leftOut("Example-Org/Example-Repo")},
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a left-out body of another repository", copies: []copyOf{run(30000001, 1, "in_progress", ""), leftOut(otherRepo)},
			request: runRequest(), state: StatePending, complete: true},
		{name: "a run in progress after an undecodable copy of another repository", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			parked:  []parked{{reason: "undecodable", kind: contracts.GithubWorkflowJob, subject: copySubject(otherRepo, contracts.GithubWorkflowJob), payload: "{not json", at: after}},
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a poisoned run copy", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			parked:  []parked{{reason: "poison", kind: contracts.GithubWorkflowRun, subject: copySubject(otherRepo, contracts.GithubWorkflowRun), payload: "{}", at: after}},
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a copy parked before it began", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			parked:  []parked{{reason: "poison", kind: contracts.GithubWorkflowRun, subject: copySubject(otherRepo, contracts.GithubWorkflowRun), payload: "{}", at: before}},
			request: runRequest(), state: StatePending, complete: true},
		{name: "a run in progress after a parked copy of a check run", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			parked:  []parked{{reason: "poison", kind: contracts.GithubCheckRun, subject: copySubject(exampleRepo, contracts.GithubCheckRun), payload: "{}", at: after}},
			request: runRequest(), state: StatePending, complete: true},
		{name: "a run in progress after a parked message of another stream", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			parked:  []parked{{reason: "poison", kind: contracts.GithubWorkflowRun, subject: "notifications.github.example-org.example-repo.ci.workflow_run.completed", payload: "{}", at: after}},
			request: runRequest(), state: StatePending, complete: true},
		{name: "a rerun whose copies name the attempt before's start", coverage: &after,
			copies:  []copyOf{run(30000001, 1, "completed", "failure"), runStarted(30000001, 2, "completed", "success", "2026-12-30T10:00:00Z")},
			request: secondAttempt(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a rerun whose copies name its own start", coverage: &after,
			copies:  []copyOf{run(30000001, 1, "completed", "failure"), runStarted(30000001, 2, "completed", "success", "2026-12-30T10:20:00Z")},
			request: secondAttempt(), state: StateTerminal, conclusion: "success", complete: true},
		{name: "a rerun whose own start comes after a copy that named the attempt before's", coverage: &after,
			copies: []copyOf{run(30000001, 1, "completed", "failure"), runStarted(30000001, 2, "in_progress", "", "2026-12-30T10:00:00Z"),
				runStarted(30000001, 2, "completed", "success", "2026-12-30T10:20:00Z")},
			request: secondAttempt(), state: StateTerminal, conclusion: "success", complete: true},
		{name: "a completed job of the run", copies: []copyOf{run(30000001, 1, "in_progress", ""), job(40000001, 30000001, 1, "completed", "success")},
			request: jobRequest(40000001), state: StateTerminal, conclusion: "success", complete: true},
		{name: "a job in progress", copies: []copyOf{run(30000001, 1, "in_progress", ""), job(40000001, 30000001, 1, "in_progress", "")},
			request: jobRequest(40000001), state: StatePending, complete: true},
		{name: "a job of another run", copies: []copyOf{run(30000001, 1, "completed", "success"), job(40000001, 30000002, 1, "completed", "success")},
			request: jobRequest(40000001), state: StateUnknown, reason: ReasonJobNotInRun, complete: true},
		{name: "a job of another attempt", copies: []copyOf{run(30000001, 1, "completed", "success"), job(40000001, 30000001, 2, "completed", "success")},
			request: jobRequest(40000001), state: StateUnknown, reason: ReasonJobNotInRun, complete: true},
		{name: "no copy of a job of a completed run", copies: []copyOf{run(30000001, 1, "completed", "success")},
			request: jobRequest(40000001), state: StateUnknown, reason: ReasonNotSeen, complete: true},
		{name: "no copy yet of a job of a running run", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			request: jobRequest(40000001), state: StatePending, complete: true},
		{name: "no copy of a job after a stream loss", copies: []copyOf{run(30000001, 1, "in_progress", "")},
			gaps: []gap{{to: after}}, request: jobRequest(40000001), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a completed job after a stream loss", copies: []copyOf{run(30000001, 1, "in_progress", ""), job(40000001, 30000001, 1, "completed", "success")},
			gaps: []gap{{to: after}}, request: jobRequest(40000001), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a job whose completed copies disagree", copies: []copyOf{run(30000001, 1, "in_progress", ""),
			job(40000001, 30000001, 1, "completed", "success"), job(40000001, 30000001, 1, "completed", "failure")},
			request: jobRequest(40000001), state: StateUnknown, reason: ReasonConflict, complete: true},
		{name: "a completed job of a run that no copy names", copies: []copyOf{job(40000001, 30000001, 1, "completed", "success")},
			request: jobRequest(40000001), state: StateUnknown, reason: ReasonNotSeen},
		{name: "a completed job of an attempt that a newer one replaced", copies: []copyOf{run(30000001, 1, "completed", "failure"),
			job(40000001, 30000001, 1, "completed", "failure"), run(30000001, 2, "queued", "")},
			request: jobRequest(40000001), state: StateUnknown, reason: ReasonAttemptChanged, complete: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openPool(t)
			messages := []seeded{at(run(30000009, 1, "in_progress", "")(t), morning)}
			for i, message := range row.copies {
				messages = append(messages, at(message(t), morning.Add(time.Duration(i+1)*time.Second)))
			}
			seed(t, db, messages...)
			since := covered
			if row.coverage != nil {
				since = *row.coverage
			}
			cover(t, db, since)
			if row.broken {
				breakCoverage(t, db)
			}
			if row.uncovered {
				uncover(t, db)
			}
			for _, lost := range row.gaps {
				addGap(t, db, lost.to.Add(-time.Minute), lost.to, lost.closed)
			}
			for i, row := range row.parked {
				park(t, db, row, uint64(9000+i))
			}
			facts, err := ReadFacts(t.Context(), db, readerCaller(t), row.request, clock.Real())
			if err != nil {
				t.Fatal(err)
			}
			if facts.State != row.state || facts.Reason != row.reason {
				t.Fatalf("ReadFacts = %s/%s, want %s/%s (%+v)", facts.State, facts.Reason, row.state, row.reason, facts)
			}
			if facts.Coverage.Complete != row.complete {
				t.Errorf("coverage complete = %v, want %v", facts.Coverage.Complete, row.complete)
			}
			if row.state != StateTerminal {
				return
			}
			conclusion := facts.Run.Conclusion
			if row.request.JobID != nil {
				if facts.Job == nil {
					t.Fatal("a terminal job answer holds no job")
				}
				conclusion = facts.Job.Conclusion
			}
			if conclusion != row.conclusion {
				t.Errorf("the terminal answer's conclusion is %q, want %q", conclusion, row.conclusion)
			}
		})
	}
}

func TestReadFactsDescribesTheRunTheJobAndTheCoverage(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	covered := morning.Add(-time.Hour)
	cover(t, db, covered)
	seed(t, db,
		at(runMessage(t, "d-first", exampleRepo, exampleRun(30000001, 1, "in_progress", "")), morning.Add(time.Second)),
		at(runMessage(t, "d-done", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(2*time.Second)),
		at(jobMessage(t, "d-job", exampleRepo, exampleJob(40000001, 30000001, 1, "completed", "success")), morning.Add(3*time.Second)),
	)
	facts, err := ReadFacts(t.Context(), db, readerCaller(t), jobRequest(40000001), clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	run := facts.Run
	if run == nil || run.ID != 30000001 || run.Attempt != 1 || run.WorkflowPath != ".github/workflows/envoy.yaml" || run.HeadBranch != "main" ||
		run.HeadSHA != exampleSHA || run.Event != "push" || run.Status != "completed" || run.Conclusion != "success" ||
		run.DeliveryID != "d-done" || run.EventAt == nil || !run.EventAt.Equal(morning.Add(5*time.Minute)) ||
		!run.ReceivedAt.Equal(morning.Add(time.Second)) || run.NewestAttempt != 1 {
		t.Errorf("the run is %+v", run)
	}
	job := facts.Job
	if job == nil || job.ID != 40000001 || job.RunID != 30000001 || job.RunAttempt != 1 || job.HeadSHA != exampleSHA ||
		job.Status != "completed" || job.Conclusion != "success" || job.DeliveryID != "d-job" || job.EventAt == nil ||
		!job.EventAt.Equal(morning.Add(4*time.Minute)) || !job.ReceivedAt.Equal(morning.Add(3*time.Second)) {
		t.Errorf("the job is %+v", job)
	}
	if facts.Coverage.Since == nil || !facts.Coverage.Since.Equal(covered) || facts.Coverage.Through == nil ||
		!facts.Coverage.Through.Equal(morning.Add(time.Hour)) || !facts.Coverage.Complete {
		t.Errorf("the coverage is %+v, want since %s through %s", facts.Coverage, covered, morning.Add(time.Hour))
	}
}

func TestReadFactsWaitsForTheRunToComplete(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	cover(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-running", exampleRepo, exampleRun(30000001, 1, "in_progress", "")), morning))
	completed := at(runMessage(t, "d-done", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(time.Minute))
	done := make(chan error, 1)
	go func() {
		time.Sleep(700 * time.Millisecond)
		done <- applyCopies(t.Context(), db, completed)
	}()
	request := runRequest()
	request.WaitSeconds = 8
	started := time.Now()
	facts, err := ReadFacts(t.Context(), db, readerCaller(t), request, clock.Real())
	if applied := <-done; applied != nil {
		t.Fatal(applied)
	}
	if err != nil {
		t.Fatal(err)
	}
	if facts.State != StateTerminal || facts.Run.Conclusion != "success" {
		t.Fatalf("ReadFacts = %+v, want the completed run", facts)
	}
	if waited := time.Since(started); waited >= 8*time.Second {
		t.Errorf("ReadFacts answered after %s, the whole wait", waited)
	}
}

func TestReadFactsAnswersPendingWhenTheWaitEnds(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	cover(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-running", exampleRepo, exampleRun(30000001, 1, "in_progress", "")), morning))
	request := runRequest()
	request.WaitSeconds = 1
	started := time.Now()
	facts, err := ReadFacts(t.Context(), db, readerCaller(t), request, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	if facts.State != StatePending {
		t.Fatalf("ReadFacts = %+v, want pending", facts)
	}
	if waited := time.Since(started); waited < time.Second || waited > 5*time.Second {
		t.Errorf("ReadFacts answered after %s, want about the one-second wait", waited)
	}
}

func TestReadFactsRefusesARepositoryOutsideTheGrantsReadList(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	cover(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-done", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning))
	request := runRequest()
	request.Repository = otherRepo
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), request, clock.Real()); !errors.Is(err, ErrRepositoryRefused) {
		t.Fatalf("ReadFacts = %v, want ErrRepositoryRefused", err)
	}
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); err != nil {
		t.Fatalf("control: ReadFacts of the read repository = %v", err)
	}
}

// A granted repository is served once the CI copy lane has stored a run of it: before the lane
// stores any run (as before copies are turned on), and for a granted repository no stored run
// names, the facts are refused, and the job reads GitHub.
func TestReadFactsRefusesAGrantedRepositoryNoStoredRunNames(t *testing.T) {
	t.Parallel()
	grant := exampleGrant()
	grant["read"] = []any{exampleRepo, sessionsRepo}
	grants, err := ParseGrants(grantsJSON(t, grant))
	if err != nil {
		t.Fatal(err)
	}
	caller := Caller{Grant: grants[0], Repository: exampleRepo, RepositoryID: "2000001", RunID: "39999999", RunAttempt: "1"}
	unread := openPool(t)
	if _, err := ReadFacts(t.Context(), unread, caller, runRequest(), clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Errorf("ReadFacts before the lane stored any run = %v, want ErrNotServed", err)
	}
	db := openPool(t)
	cover(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-other", exampleRepo, exampleRun(30000009, 1, "in_progress", "")), morning))
	request := runRequest()
	request.Repository = sessionsRepo
	if _, err := ReadFacts(t.Context(), db, caller, request, clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Errorf("ReadFacts of a granted repository no stored run names = %v, want ErrNotServed", err)
	}
	facts, err := ReadFacts(t.Context(), db, caller, runRequest(), clock.Real())
	if err != nil || facts.State != StateUnknown || facts.Reason != ReasonNotSeen {
		t.Fatalf("control: ReadFacts of a served repository's unseen run = %+v, %v; want unknown/not_seen", facts, err)
	}
}

// A repository GitHub names in another case than the lower case the grant uses is not served: a
// stored run under that other name says nothing of the asked name's runs.
func TestReadFactsRefusesARepositoryOnlyStoredUnderAnotherCase(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	cover(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-upper", "Example-Org/example-repo", exampleRun(30000001, 1, "completed", "success")), morning))
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Fatalf("ReadFacts of a repository stored only as Example-Org/example-repo = %v, want ErrNotServed", err)
	}
	seed(t, db, at(runMessage(t, "d-lower", exampleRepo, exampleRun(30000009, 1, "in_progress", "")), morning.Add(time.Second)))
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); err != nil {
		t.Fatalf("control: ReadFacts once a run names it in lower case = %v", err)
	}
}

// A caller whose token names its own repository in another case than the lower case it asks for is
// refused that repository's facts, however many runs of it the lane stored.
func TestReadFactsRefusesTheCallersRepositoryItsTokenNamesInAnotherCase(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	cover(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-done", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning))
	caller := readerCaller(t)
	caller.NamedRepository = "Example-Org/example-repo"
	if _, err := ReadFacts(t.Context(), db, caller, runRequest(), clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Fatalf("ReadFacts for a caller whose token names %s = %v, want ErrNotServed", caller.NamedRepository, err)
	}
	caller.NamedRepository = exampleRepo
	if facts, err := ReadFacts(t.Context(), db, caller, runRequest(), clock.Real()); err != nil || facts.State != StateTerminal {
		t.Fatalf("control: ReadFacts for a caller whose token names %s = %+v, %v; want the terminal run", exampleRepo, facts, err)
	}
}

// A run GitHub answered gone, and a stub the lane keeps for a read with no stored answer, are not
// the run's facts.
func TestReadFactsTakesNoGoneRunOrStub(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	cover(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-done", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning))
	if facts, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); err != nil || facts.State != StateTerminal {
		t.Fatalf("control: ReadFacts of the stored run = %+v, %v; want terminal", facts, err)
	}
	if _, err := db.Exec(t.Context(), `update ci_workflow_runs set gone = true where run_id = 30000001`); err != nil {
		t.Fatal(err)
	}
	if facts, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); err != nil || facts.Reason != ReasonNotSeen {
		t.Fatalf("ReadFacts of a gone run = %+v, %v; want unknown/not_seen", facts, err)
	}
	if _, err := db.Exec(t.Context(), `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at,
			stream_seq, stream_epoch, delivery, stub) values (30000002, 1, $1, $2, $3, $3, 0, 0, '', true)`, exampleRepo, exampleSHA, morning); err != nil {
		t.Fatal(err)
	}
	request := runRequest()
	request.RunID = 30000002
	if facts, err := ReadFacts(t.Context(), db, readerCaller(t), request, clock.Real()); err != nil || facts.Reason != ReasonNotSeen {
		t.Fatalf("ReadFacts of a stub = %+v, %v; want unknown/not_seen", facts, err)
	}
}

func TestFactsRequestCheckRefusesEachMalformedRequest(t *testing.T) {
	t.Parallel()
	zero := int64(0)
	for name, change := range map[string]func(*FactsRequest){
		"an upper-case repository":   func(r *FactsRequest) { r.Repository = "Example-Org/example-repo" },
		"no repository":              func(r *FactsRequest) { r.Repository = "" },
		"a workflow outside the dir": func(r *FactsRequest) { r.Workflow = "envoy.yaml" },
		"a short ref":                func(r *FactsRequest) { r.Ref = "main" },
		"a tag ref":                  func(r *FactsRequest) { r.Ref = "refs/tags/v1" },
		"no run":                     func(r *FactsRequest) { r.RunID = 0 },
		"no attempt":                 func(r *FactsRequest) { r.RunAttempt = 0 },
		"a zero job":                 func(r *FactsRequest) { r.JobID = &zero },
		"a wait past ten seconds":    func(r *FactsRequest) { r.WaitSeconds = 11 },
		"a negative wait":            func(r *FactsRequest) { r.WaitSeconds = -1 },
	} {
		request := runRequest()
		change(&request)
		var refusal *InputError
		if err := request.Check(); !errors.As(err, &refusal) {
			t.Errorf("%s: Check = %v, want an *InputError", name, err)
		}
	}
	if err := jobRequest(40000001).Check(); err != nil {
		t.Errorf("control: Check of a job request = %v", err)
	}
}

package hostedci

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/topology"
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

type holeSeed struct {
	repo   string
	at     time.Time
	reason string
}

func TestReadFactsAnswersEachStateAndReason(t *testing.T) {
	t.Parallel()
	covered := morning.Add(-time.Hour)
	late := morning.Add(30 * time.Minute)
	run := func(id, attempt int64, status, conclusion string) func(*testing.T) []byte {
		return func(t *testing.T) []byte {
			return runMessage(t, "r-"+status+conclusion+itoa(id)+"-"+itoa(attempt), exampleRepo, exampleRun(id, attempt, status, conclusion))
		}
	}
	job := func(id, runID, attempt int64, status, conclusion string) func(*testing.T) []byte {
		return func(t *testing.T) []byte {
			return jobMessage(t, "j-"+status+conclusion+itoa(id)+"-"+itoa(runID)+"-"+itoa(attempt), exampleRepo, exampleJob(id, runID, attempt, status, conclusion))
		}
	}
	for _, row := range []struct {
		name       string
		messages   []func(*testing.T) []byte
		coverage   *time.Time
		holes      []holeSeed
		request    FactsRequest
		state      string
		reason     string
		conclusion string
		complete   bool
	}{
		{name: "a completed run", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success")}, coverage: &covered,
			request: runRequest(), state: StateTerminal, conclusion: "success", complete: true},
		{name: "a completed run after a stream loss", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "failure")}, coverage: &covered,
			holes: []holeSeed{{"*", morning.Add(time.Minute), "stream_loss"}}, request: runRequest(), state: StateTerminal, conclusion: "failure"},
		{name: "no delivery of the run", coverage: &covered, request: runRequest(), state: StateUnknown, reason: ReasonNotSeen},
		{name: "a run of another workflow", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success")}, coverage: &covered,
			request: func() FactsRequest { r := runRequest(); r.Workflow = ".github/workflows/runbook.yaml"; return r }(), state: StateUnknown, reason: ReasonMismatch, complete: true},
		{name: "a run on another branch", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success")}, coverage: &covered,
			request: func() FactsRequest { r := runRequest(); r.Ref = "refs/heads/release"; return r }(), state: StateUnknown, reason: ReasonMismatch, complete: true},
		{name: "two completed deliveries that disagree", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success"), run(30000001, 1, "completed", "failure")},
			coverage: &covered, request: runRequest(), state: StateUnknown, reason: ReasonConflict, complete: true},
		{name: "a newer attempt is stored", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success"), run(30000001, 2, "queued", "")},
			coverage: &covered, request: runRequest(), state: StateUnknown, reason: ReasonAttemptChanged, complete: true},
		{name: "a covered run in progress", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")}, coverage: &covered,
			request: runRequest(), state: StatePending, complete: true},
		{name: "a run in progress that began before its repository was first served", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")},
			coverage: &covered, holes: []holeSeed{{exampleRepo, late, "enrolled"}}, request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress that began after its repository was first served", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")},
			coverage: &covered, holes: []holeSeed{{exampleRepo, morning.Add(-30 * time.Minute), "enrolled"}}, request: runRequest(), state: StatePending, complete: true},
		{name: "a run in progress that began before the coverage", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")}, coverage: &late,
			request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after a stream loss", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")}, coverage: &covered,
			holes: []holeSeed{{"*", morning.Add(10 * time.Minute), "stream_loss"}}, request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after an omitted body of its repository", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")}, coverage: &covered,
			holes: []holeSeed{{exampleRepo, morning.Add(10 * time.Minute), "body_omitted"}}, request: runRequest(), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a run in progress after an omitted body of another repository", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")}, coverage: &covered,
			holes: []holeSeed{{"example-org/other-repo", morning.Add(10 * time.Minute), "body_omitted"}}, request: runRequest(), state: StatePending, complete: true},
		{name: "a run in progress after a loss before it began", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")}, coverage: &covered,
			holes: []holeSeed{{"*", morning.Add(-30 * time.Minute), "stream_loss"}}, request: runRequest(), state: StatePending, complete: true},
		{name: "a completed job of the run", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", ""), job(40000001, 30000001, 1, "completed", "success")},
			coverage: &covered, request: jobRequest(40000001), state: StateTerminal, conclusion: "success", complete: true},
		{name: "a job in progress", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", ""), job(40000001, 30000001, 1, "in_progress", "")},
			coverage: &covered, request: jobRequest(40000001), state: StatePending, complete: true},
		{name: "a job of another run", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success"), job(40000001, 30000002, 1, "completed", "success")},
			coverage: &covered, request: jobRequest(40000001), state: StateUnknown, reason: ReasonJobNotInRun, complete: true},
		{name: "a job of another attempt", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success"), job(40000001, 30000001, 2, "completed", "success")},
			coverage: &covered, request: jobRequest(40000001), state: StateUnknown, reason: ReasonJobNotInRun, complete: true},
		{name: "no delivery of a job of a completed run", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "success")},
			coverage: &covered, request: jobRequest(40000001), state: StateUnknown, reason: ReasonNotSeen, complete: true},
		{name: "no delivery yet of a job of a running run", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")},
			coverage: &covered, request: jobRequest(40000001), state: StatePending, complete: true},
		{name: "no delivery of a job after a stream loss", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", "")}, coverage: &covered,
			holes: []holeSeed{{"*", morning.Add(10 * time.Minute), "stream_loss"}}, request: jobRequest(40000001), state: StateUnknown, reason: ReasonOutsideCoverage},
		{name: "a job whose completed deliveries disagree", messages: []func(*testing.T) []byte{run(30000001, 1, "in_progress", ""),
			job(40000001, 30000001, 1, "completed", "success"), job(40000001, 30000001, 1, "completed", "failure")},
			coverage: &covered, request: jobRequest(40000001), state: StateUnknown, reason: ReasonConflict, complete: true},
		{name: "a completed job of a run that no delivery names", messages: []func(*testing.T) []byte{job(40000001, 30000001, 1, "completed", "success")},
			coverage: &covered, request: jobRequest(40000001), state: StateUnknown, reason: ReasonNotSeen},
		{name: "a completed job of an attempt that a newer one replaced", messages: []func(*testing.T) []byte{run(30000001, 1, "completed", "failure"),
			job(40000001, 30000001, 1, "completed", "failure"), run(30000001, 2, "queued", "")},
			coverage: &covered, request: jobRequest(40000001), state: StateUnknown, reason: ReasonAttemptChanged, complete: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openPool(t)
			var messages []seeded
			for i, message := range row.messages {
				messages = append(messages, at(message(t), morning.Add(time.Duration(i+1)*time.Second)))
			}
			seed(t, db, messages...)
			if row.coverage != nil {
				coverSince(t, db, *row.coverage)
			}
			for i, hole := range row.holes {
				addHole(t, db, hole.repo, hole.at, hole.reason, uint64(9000+i))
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

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestReadFactsDescribesTheRunAndTheCoverage(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	covered := morning.Add(-time.Hour)
	coverSince(t, db, covered)
	seed(t, db,
		at(runMessage(t, "d-first", exampleRepo, exampleRun(30000001, 1, "in_progress", "")), morning.Add(time.Second)),
		at(runMessage(t, "d-done", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(2*time.Second)),
	)
	facts, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real())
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
	if facts.Coverage.Since == nil || !facts.Coverage.Since.Equal(covered) || facts.Coverage.Through == nil || !facts.Coverage.Complete {
		t.Errorf("the coverage is %+v, want since %s", facts.Coverage, covered)
	}
}

func TestReadFactsWaitsForTheRunToComplete(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	coverSince(t, db, morning.Add(-time.Hour))
	seed(t, db, at(runMessage(t, "d-running", exampleRepo, exampleRun(30000001, 1, "in_progress", "")), morning))
	completed := at(runMessage(t, "d-done", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(time.Minute))
	done := make(chan error, 1)
	go func() {
		time.Sleep(700 * time.Millisecond)
		done <- applyMessage(t.Context(), db, completed)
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
	coverSince(t, db, morning.Add(-time.Hour))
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
	coverSince(t, db, morning.Add(-time.Hour))
	request := runRequest()
	request.Repository = "example-org/other-repo"
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), request, clock.Real()); !errors.Is(err, ErrRepositoryRefused) {
		t.Fatalf("ReadFacts = %v, want ErrRepositoryRefused", err)
	}
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); err != nil {
		t.Fatalf("control: ReadFacts of the read repository = %v", err)
	}
}

func TestReadFactsRefusesAGrantedRepositoryTheDurablesFilterDoesNotName(t *testing.T) {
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
		t.Errorf("ReadFacts before the worker read the durable = %v, want ErrNotServed", err)
	}
	db := openPool(t)
	coverSince(t, db, morning.Add(-time.Hour))
	firstServed := morning.Add(-time.Minute)
	addHole(t, db, exampleRepo, firstServed, "enrolled", 7)
	request := runRequest()
	request.Repository = sessionsRepo
	if _, err := ReadFacts(t.Context(), db, caller, request, clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Errorf("ReadFacts of a granted repository the filter does not name = %v, want ErrNotServed", err)
	}
	facts, err := ReadFacts(t.Context(), db, caller, runRequest(), clock.Real())
	if err != nil {
		t.Fatalf("control: ReadFacts of the served repository = %v", err)
	}
	if facts.Coverage.Since == nil || !facts.Coverage.Since.Equal(firstServed) {
		t.Errorf("the served repository's coverage begins %v, want when the worker first served it, %s", facts.Coverage.Since, firstServed)
	}
}

// A repository that grants read and the filter names is served only once the worker has copied a
// delivery of it under exactly its lower-case name: until then nothing shows that GitHub names it
// as the filter matches, and a repository GitHub names in another case is published on subjects the
// filter never matches, so its runs would read as unseen under coverage.
func TestReadFactsRefusesAServedRepositoryNoCopiedDeliveryNamesExactly(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	if _, err := db.Exec(t.Context(), `insert into hosted_ci_coverage (durable, consumer_created, covered_since, applied_through, applied_seq, served, named, updated_at)
		values ($1, $2, $2, $2, 0, $3, '{}', $2)`, topology.HostedCIDurable, morning.Add(-time.Hour), []string{exampleRepo}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real()); !errors.Is(err, ErrNotServed) {
		t.Fatalf("ReadFacts of a served repository no copied delivery names = %v, want ErrNotServed", err)
	}
	if _, err := db.Exec(t.Context(), `update hosted_ci_coverage set named = $2 where durable = $1`, topology.HostedCIDurable, []string{exampleRepo}); err != nil {
		t.Fatal(err)
	}
	facts, err := ReadFacts(t.Context(), db, readerCaller(t), runRequest(), clock.Real())
	if err != nil || facts.State != StateUnknown || facts.Reason != ReasonNotSeen {
		t.Fatalf("control: ReadFacts once a copied delivery names it = %+v, %v; want unknown/not_seen", facts, err)
	}
}

// A caller whose token names its own repository in another case than the lower case the filter
// matches is refused that repository's facts, however the worker serves it: its runs are published
// on subjects the filter never matches.
func TestReadFactsRefusesTheCallersRepositoryItsTokenNamesInAnotherCase(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	coverSince(t, db, morning.Add(-time.Hour))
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

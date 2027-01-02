package verification

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	headA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headB  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	other  = "cccccccccccccccccccccccccccccccccccccccc"
	issue  = "ACME-1"
	repo   = "acme/widgets"
	number = 7
)

var daemon = model.Actor{Kind: "session", ID: "legion-daemon:ACME", Proven: true}

type fakeReader struct {
	gateOpen     bool
	gateReads    int
	checks       []Check
	plan         *workflowstore.Plan
	steps        []workflowstore.StepRead
	taskRuns     bool
	attestations []workflowstore.Attestation
	workflow     *workflowstore.TaskWorkflow
	fail         string
	reads        map[string]int
}

func (f *fakeReader) err(read string) error {
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[read]++
	if f.fail == read {
		return errors.New("read " + read + " failed")
	}
	return nil
}

func (f *fakeReader) DesignGateOpen(context.Context, string) (bool, error) {
	f.gateReads++
	return f.gateOpen, f.err("design gate")
}

func (f *fakeReader) Checks(context.Context, string, PR) ([]Check, error) {
	return f.checks, f.err("checks")
}

func (f *fakeReader) LegionPR(_ context.Context, issueKey string, pr PR, steps []workflowstore.StepRead) (bool, error) {
	return f.taskRuns || workflowstore.LegionPROf(steps, issueKey, pr.Repo, pr.Number, pr.HeadRef), f.err("legion")
}

func (f *fakeReader) Steps(context.Context, string) ([]workflowstore.StepRead, error) {
	return f.steps, f.err("steps")
}

func (f *fakeReader) Attestations(context.Context, string) ([]workflowstore.Attestation, error) {
	return f.attestations, f.err("attestations")
}

func (f *fakeReader) TaskWorkflow(context.Context, string) (*workflowstore.TaskWorkflow, error) {
	if f.workflow == nil {
		return &workflowstore.TaskWorkflow{Plan: f.plan}, f.err("task workflow")
	}
	return f.workflow, f.err("task workflow")
}

func needs(ids ...string) *[]string {
	return &ids
}

func attesters(list ...workflowstore.PlanAttester) *[]workflowstore.PlanAttester {
	return &list
}

func pull() *workflowstore.StepPullRequest {
	return &workflowstore.StepPullRequest{Repo: repo, Number: number}
}

func run(task string, place int, role string) workflowstore.StepRead {
	id := task + "." + strconv.Itoa(place)
	return workflowstore.StepRead{Step: workflowstore.Step{ID: "step-" + id, Task: task, Place: place, Kind: workflowstore.StepKindStep, Role: role,
		Generation: 1, PullRequest: pull(), MadeBy: daemon, Session: "session-" + id}}
}

func pass(task string, place int, head string) workflowstore.Attestation {
	return workflowstore.Attestation{Issue: issue, Generation: 1, Task: task, Attester: task, Place: place, PullRequest: pull(),
		Step: "step-" + task + "." + strconv.Itoa(place), SourceHead: other, ReadHead: head, Verdict: workflowstore.VerdictPass, Writer: daemon,
		WrittenAt: time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)}
}

func accepted(head string, by model.Actor) workflowstore.StepRead {
	return workflowstore.StepRead{Step: workflowstore.Step{ID: "accept-1", Kind: workflowstore.StepKindStep, Role: workflowstore.RoleAcceptance,
		Generation: 1, PullRequest: pull(), Result: workflowstore.ResultPassed, EndCommit: head, MadeBy: by, Session: "session-accept"}}
}

func withoutAcceptance(r *fakeReader) {
	r.steps = slices.DeleteFunc(r.steps, func(step workflowstore.StepRead) bool { return step.Role == workflowstore.RoleAcceptance })
}

func agentPass(id, head string) Check {
	return Check{ID: id, Pass: true, State: "yes", Results: []CheckResult{{ID: "result-" + id, Commit: head,
		Source: "session s1 (tester)", Detail: "pass"}}}
}

func legionReader() *fakeReader {
	return &fakeReader{
		gateOpen: true,
		checks:   []Check{agentPass("k1", headA)},
		plan: &workflowstore.Plan{ID: "plan-1", Issue: issue, Generation: 1, Tasks: []workflowstore.PlanTask{
			{ID: "base", Needs: needs(), Attesters: attesters(workflowstore.PlanAttester{Task: "base", Place: 2})},
			{ID: "impl", Needs: needs("base"), Attesters: attesters(workflowstore.PlanAttester{Task: "impl", Place: 2})},
			{ID: "later", Needs: needs("impl")},
		}},
		steps:        []workflowstore.StepRead{run("impl", 1, "implementer"), run("impl", 2, "tester"), run("base", 2, "tester"), accepted(headA, daemon)},
		attestations: []workflowstore.Attestation{pass("impl", 2, headA), pass("base", 2, headA)},
	}
}

func decide(t *testing.T, r Reader, head string) Decision {
	t.Helper()
	return decideOn(t, r, head, "legion/"+issue)
}

func decideOn(t *testing.T, r Reader, head, headRef string) Decision {
	t.Helper()
	d, err := Decide(t.Context(), r, issue, PR{Repo: repo, Number: number, Head: head, HeadRef: headRef})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	return d
}

func missingDetails(d Decision) []string {
	details := []string{}
	for _, item := range d.Missing {
		details = append(details, item.Kind+": "+item.Detail)
	}
	return details
}

func wantMissing(t *testing.T, d Decision, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := missingDetails(d); !reflect.DeepEqual(got, want) || d.Pass != (len(want) == 0) {
		t.Fatalf("Decide: pass=%t missing=%q, want pass=%t missing=%q", d.Pass, got, len(want) == 0, want)
	}
}

func TestDecidePassesALegionPRWithEveryRecordAtItsHead(t *testing.T) {
	t.Parallel()
	d := decide(t, legionReader(), headA)
	wantMissing(t, d)
	if !d.LegionPR {
		t.Fatalf("Decide: legion_pr=false, want true")
	}
	want := []Record{
		{Kind: KindDesignGate, ID: issue, Commit: headA, Source: "the design gate the daemon published", Detail: "open"},
		{Kind: KindCheck, ID: "k1/result-k1", ResultID: "result-k1", Commit: headA, Source: "session s1 (tester)", Detail: "pass"},
		{Kind: KindAttestation, ID: "base/base.2", Commit: headA, Source: "session session-base.2 (step step-base.2)", Detail: "task base, step 2 of task base, pass"},
		{Kind: KindAttestation, ID: "impl/impl.2", Commit: headA, Source: "session session-impl.2 (step step-impl.2)", Detail: "task impl, step 2 of task impl, pass"},
		{Kind: KindAcceptance, ID: "accept-1", Commit: headA, Source: "session legion-daemon:ACME, acting through session-accept", Detail: "role acceptance, passed"},
	}
	if !reflect.DeepEqual(d.Counted, want) {
		t.Fatalf("Decide counted %+v\nwant %+v", d.Counted, want)
	}
}

func TestDecideRefusesALegionPRWhoseDesignGateIsClosed(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.gateOpen = false
	wantMissing(t, decide(t, r, headA), "design_gate: the design gate of ACME-1 is not open")
}

func TestDecideReadsNoDesignGateOffLegion(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.gateOpen = false
	r.steps = []workflowstore.StepRead{accepted(headA, model.Actor{Kind: "user", ID: "owner@example.com"})}
	d := decideOn(t, r, headA, "feature/widgets")
	wantMissing(t, d)
	if r.gateReads != 0 || d.LegionPR {
		t.Fatalf("Decide off Legion read the design gate %d times (legion_pr=%t), want none", r.gateReads, d.LegionPR)
	}
}

func TestDecideRefusesACheckThatFailedAtTheHead(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.checks = append(r.checks, Check{ID: "k2", State: "no", Reason: "failed"}, Check{ID: "k3"})
	wantMissing(t, decide(t, r, headA), "check: k2 reads no (failed) at aaaaaaaaaa", "check: k3 has no state at aaaaaaaaaa")
}

func TestDecideCountsNoRecordOfAnotherCommit(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.checks = []Check{{ID: "k1", State: "no", Reason: "no_result"}}
	d := decide(t, r, headB)
	wantMissing(t, d,
		"check: k1 reads no (no_result) at bbbbbbbbbb",
		"attestation: task base: step 2 of task base has no attestation record at bbbbbbbbbb",
		"attestation: task impl: step 2 of task impl has no attestation record at bbbbbbbbbb",
		"acceptance: the acceptance of #7 is at aaaaaaaaaa, not at bbbbbbbbbb")
}

// TestDecideRequiresEveryAttesterOfEveryCarriedTask carries needs two deep: impl, the only task a run
// names for the pull request, needs mid, which needs base, so base's attester must attest at the head
// though no run of base names the pull request and impl does not need base directly.
func TestDecideRequiresEveryAttesterOfEveryCarriedTask(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.plan.Tasks = []workflowstore.PlanTask{
		{ID: "base", Needs: needs(), Attesters: attesters(workflowstore.PlanAttester{Task: "base", Place: 2})},
		{ID: "mid", Needs: needs("base"), Attesters: attesters(workflowstore.PlanAttester{Task: "mid", Place: 2})},
		{ID: "impl", Needs: needs("mid"), Attesters: attesters(workflowstore.PlanAttester{Task: "impl", Place: 2})},
	}
	r.steps = []workflowstore.StepRead{run("impl", 1, "implementer"), run("impl", 2, "tester"), accepted(headA, daemon)}
	r.attestations = []workflowstore.Attestation{pass("impl", 2, headA), pass("mid", 2, headA)}
	wantMissing(t, decide(t, r, headA), "attestation: task base: step 2 of task base has no attestation record at aaaaaaaaaa")
	r.attestations = append(r.attestations, pass("base", 2, headA))
	wantMissing(t, decide(t, r, headA))
}

func TestDecideRefusesALegionPRWhosePlanRecordsNoAttesters(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.plan.Tasks[1].Attesters = nil
	wantMissing(t, decide(t, r, headA), "attestation: the plan records no attesters for task impl")
}

func TestDecideRefusesALegionPRThatNoRunNames(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.steps = nil
	wantMissing(t, decide(t, r, headA), "attestation: no run of plan generation 1 names #7", "acceptance: no acceptance names #7")
}

func TestDecideTakesTheNewestAttestationOfEachAttester(t *testing.T) {
	t.Parallel()
	r := legionReader()
	failed := pass("impl", 2, headA)
	failed.Verdict, failed.WrittenAt = workflowstore.VerdictFail, failed.WrittenAt.Add(time.Minute)
	read := pass("base", 2, headA)
	read.Verdict, read.Attempt = workflowstore.VerdictRead, 1
	r.attestations = append(r.attestations, failed, read)
	wantMissing(t, decide(t, r, headA),
		"attestation: task base: step 2 of task base attested read at aaaaaaaaaa",
		"attestation: task impl: step 2 of task impl attested fail at aaaaaaaaaa")
}

func TestDecideCountsNoAttestationOfAnotherPullRequestOrGeneration(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.attestations[1].PullRequest = &workflowstore.StepPullRequest{Repo: repo, Number: number + 1}
	r.attestations[0].Generation = 2
	wantMissing(t, decide(t, r, headA),
		"attestation: task base: step 2 of task base has no attestation record at aaaaaaaaaa",
		"attestation: task impl: step 2 of task impl has no attestation record at aaaaaaaaaa")
}

func TestDecideComparesALegacyAttestationsSourceHead(t *testing.T) {
	t.Parallel()
	r := legionReader()
	legacy := pass("impl", 2, other)
	legacy.PullRequest, legacy.SourceHead = nil, headA
	stray := pass("base", 2, headA)
	stray.PullRequest = nil
	r.attestations = []workflowstore.Attestation{legacy, stray}
	r.steps[2].PullRequest = &workflowstore.StepPullRequest{Repo: repo, Number: number + 1}
	wantMissing(t, decide(t, r, headA), "attestation: task base: step 2 of task base has no attestation record at aaaaaaaaaa")
}

// TestDecideComparesANamedAttestationsReadHeadWithThePRsHead compares a record that names the pull
// request by its read_head: one whose read_head is the head counts, at read_head, though its
// source_head is a commit of another repository; one whose source_head is the head while its
// read_head is not counts for nothing.
func TestDecideComparesANamedAttestationsReadHeadWithThePRsHead(t *testing.T) {
	t.Parallel()
	r := legionReader()
	d := decide(t, r, headA)
	wantMissing(t, d)
	attested := 0
	for _, record := range d.Counted {
		if record.Kind != KindAttestation {
			continue
		}
		attested++
		if record.Commit != headA {
			t.Fatalf("Decide counted %+v at %s, want read_head %s", record, record.Commit, headA)
		}
	}
	if attested == 0 {
		t.Fatalf("Decide counted %+v; want the named attestations counted at read_head %s", d.Counted, headA)
	}
	r.attestations[0].SourceHead, r.attestations[0].ReadHead = headA, other
	wantMissing(t, decide(t, r, headA), "attestation: task impl: step 2 of task impl has no attestation record at aaaaaaaaaa")
}

// TestDecideListsAMissingNamedAttestationBesideAMissingAcceptance needs base's attestation for impl's
// pull request: base's own step record names another pull request, base's attester wrote only a
// record that names none, and no acceptance names the pull request. Both are missing, so neither
// hides the other.
func TestDecideListsAMissingNamedAttestationBesideAMissingAcceptance(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.steps[2].PullRequest = &workflowstore.StepPullRequest{Repo: repo, Number: number + 1}
	r.attestations[1].PullRequest, r.attestations[1].SourceHead = nil, headA
	withoutAcceptance(r)
	wantMissing(t, decide(t, r, headA),
		"attestation: task base: step 2 of task base has no attestation record at aaaaaaaaaa",
		"acceptance: no acceptance names #7")
}

// TestDecideCountsALegacyAttestationWhoseStepNamesNoPRForNothing: a record that names no pull
// request counts only for the pull request its task's own step record names, so where base's step
// record names none, base's record counts for no pull request.
func TestDecideCountsALegacyAttestationWhoseStepNamesNoPRForNothing(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.steps[2].PullRequest = nil
	r.attestations[1].PullRequest, r.attestations[1].SourceHead = nil, headA
	wantMissing(t, decide(t, r, headA), "attestation: task base: step 2 of task base has no attestation record at aaaaaaaaaa")
}

// TestDecideCountsNoLegacyAttestationWhoseAttestingRunNamesAnotherPR: a record that names no pull
// request counts where its task's daemon run names the pull request, but not where its own attesting
// run's step record names another one, as a run that names another pull request decides nothing for
// this one (spec R25), and not where the step records read hold no attesting run, whose pull request
// and session the decision could not name (spec R31).
func TestDecideCountsNoLegacyAttestationWhoseAttestingRunNamesAnotherPR(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.attestations[0].PullRequest, r.attestations[0].SourceHead = nil, headA
	wantMissing(t, decide(t, r, headA))
	r.steps[1].PullRequest = &workflowstore.StepPullRequest{Repo: repo, Number: number + 1}
	wantMissing(t, decide(t, r, headA), "attestation: task impl: step 2 of task impl has no attestation record at aaaaaaaaaa")
	r.steps[1].PullRequest = pull()
	r.attestations[0].Step = "step-unread"
	wantMissing(t, decide(t, r, headA), "attestation: task impl: step 2 of task impl has no attestation record at aaaaaaaaaa")
}

func TestDecideRefusesAMissingAcceptance(t *testing.T) {
	t.Parallel()
	r := legionReader()
	withoutAcceptance(r)
	wantMissing(t, decide(t, r, headA), "acceptance: no acceptance names #7")
	failed := accepted(headA, daemon)
	failed.Result = "failed"
	r.steps = append(r.steps, failed)
	wantMissing(t, decide(t, r, headA), "acceptance: the acceptance of #7 reads failed")
}

func TestDecidePassesAnOffLegionPRWithItsChecksAndTheAssigneesAcceptance(t *testing.T) {
	t.Parallel()
	owner := model.Actor{Kind: "user", ID: "owner@example.com"}
	r := &fakeReader{checks: []Check{agentPass("k1", headA)}, steps: []workflowstore.StepRead{accepted(headA, owner)}, fail: "attestations"}
	d := decideOn(t, r, headA, "feature/widgets")
	wantMissing(t, d)
	want := []Record{
		{Kind: KindCheck, ID: "k1/result-k1", ResultID: "result-k1", Commit: headA, Source: "session s1 (tester)", Detail: "pass"},
		{Kind: KindAcceptance, ID: "accept-1", Commit: headA, Source: "user owner@example.com, acting through session-accept", Detail: "role acceptance, passed"},
	}
	if !reflect.DeepEqual(d.Counted, want) {
		t.Fatalf("Decide counted %+v\nwant %+v", d.Counted, want)
	}
}

func TestDecideNamesEachCheckResultItCounts(t *testing.T) {
	t.Parallel()
	counted := func(result CheckResult) Record {
		r := legionReader()
		r.checks = []Check{{ID: "k1", Pass: true, State: "yes", Results: []CheckResult{result}}}
		d := decide(t, r, headA)
		wantMissing(t, d)
		for _, record := range d.Counted {
			if record.Kind == KindCheck {
				return record
			}
		}
		t.Fatalf("Decide counted no check: %+v", d.Counted)
		return Record{}
	}
	for _, row := range []struct {
		name   string
		result CheckResult
		want   Record
	}{
		{name: "a pass", result: CheckResult{ID: "result-1", Commit: headA, Source: "session s1 (tester)", Detail: "pass"},
			want: Record{Kind: KindCheck, ID: "k1/result-1", ResultID: "result-1", Commit: headA, Source: "session s1 (tester)", Detail: "pass"}},
		{name: "a replacing pass at the same commit from the same session", result: CheckResult{ID: "result-2", Commit: headA, Source: "session s1 (tester)", Detail: "pass"},
			want: Record{Kind: KindCheck, ID: "k1/result-2", ResultID: "result-2", Commit: headA, Source: "session s1 (tester)", Detail: "pass"}},
		{name: "a pass on an issue the caller does not see, which the reader gives with no id or source", result: CheckResult{Commit: headA},
			want: Record{Kind: KindCheck, ID: "k1", Commit: headA}},
	} {
		if got := counted(row.result); !reflect.DeepEqual(got, row.want) {
			t.Errorf("Decide counted k1 for %s as %+v; want %+v", row.name, got, row.want)
		}
	}
}

func neededTaskPull() *workflowstore.StepPullRequest {
	return &workflowstore.StepPullRequest{Repo: repo, Number: number + 1}
}

func baseOnItsOwnPull(r *fakeReader, attested *workflowstore.StepPullRequest) {
	for i := range r.steps {
		if r.steps[i].Task == "base" {
			r.steps[i].PullRequest = neededTaskPull()
		}
	}
	r.steps = append(r.steps, func() workflowstore.StepRead {
		step := run("base", 1, "implementer")
		step.PullRequest = neededTaskPull()
		return step
	}())
	for i := range r.attestations {
		if r.attestations[i].Task == "base" {
			r.attestations[i].PullRequest = attested
		}
	}
}

func TestDecideCountsANeededTasksAttestationThatNamesItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	r := legionReader()
	baseOnItsOwnPull(r, neededTaskPull())
	d := decide(t, r, headA)
	wantMissing(t, d)
	if !slices.ContainsFunc(d.Counted, func(record Record) bool { return record.Kind == KindAttestation && record.ID == "base/base.2" }) {
		t.Fatalf("Decide counted %+v; want base's attestation of its own pull request counted for impl's", d.Counted)
	}
}

func TestDecideCountsNoNeededTasksAttestationOfAThirdPullRequest(t *testing.T) {
	t.Parallel()
	r := legionReader()
	baseOnItsOwnPull(r, &workflowstore.StepPullRequest{Repo: repo, Number: number + 2})
	wantMissing(t, decide(t, r, headA), "attestation: task base: step 2 of task base has no attestation record at "+headA[:10])
}

func TestDecideCountsNoAttestationOfTheOwnTaskThatNamesANeededTasksPullRequest(t *testing.T) {
	t.Parallel()
	r := legionReader()
	baseOnItsOwnPull(r, neededTaskPull())
	for i := range r.attestations {
		if r.attestations[i].Task == "impl" {
			r.attestations[i].PullRequest = neededTaskPull()
		}
	}
	wantMissing(t, decide(t, r, headA), "attestation: task impl: step 2 of task impl has no attestation record at "+headA[:10])
}

func TestDecideNamesTheSourceOfEachCountedRecord(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.checks = []Check{{ID: "k1", Pass: true, State: "yes", Results: []CheckResult{
		{ID: "result-1", Commit: headA, Source: "session s2 (merger)", Detail: "carried from " + other + ": the merge changed no file the check reads", CarriedFrom: other},
	}}, {ID: "k2", Pass: true, State: "yes", Results: []CheckResult{
		{ID: "ci-run:9", Commit: headA, Source: "ci job build", Detail: "run 9 https://ci.example/9"},
	}}}
	d := decide(t, r, headA)
	wantMissing(t, d)
	checks := []Record{}
	for _, record := range d.Counted {
		if record.Kind == KindCheck {
			checks = append(checks, record)
		}
	}
	want := []Record{
		{Kind: KindCheck, ID: "k1/result-1", ResultID: "result-1", Commit: headA, Source: "session s2 (merger)", Detail: "carried from " + other + ": the merge changed no file the check reads", Carried: &Carry{From: other}},
		{Kind: KindCheck, ID: "k2/ci-run:9", ResultID: "ci-run:9", Commit: headA, Source: "ci job build", Detail: "run 9 https://ci.example/9"},
	}
	if !reflect.DeepEqual(checks, want) {
		t.Fatalf("Decide counted the checks %+v\nwant %+v", checks, want)
	}
}

// TestDecideTakesAPRThatATaskRunNamesAsLegion decides #7, on no Legion branch and named by no step
// record, with the assignee's acceptance at the head: where a task run names #7 (the reader's
// LegionPR, workflowstore.LegionPRAmong), #7 is a Legion pull request, so the design gate and a plan
// are required and the assignee's acceptance counts for nothing. Where none does, #7 stays off
// Legion and passes. Then a Legion pull request whose plan and attestations all stand, with the
// assignee's acceptance in place of the daemon's, misses its acceptance.
func TestDecideTakesAPRThatATaskRunNamesAsLegion(t *testing.T) {
	t.Parallel()
	owner := model.Actor{Kind: "user", ID: "owner@example.com"}
	for _, legion := range []bool{true, false} {
		r := &fakeReader{checks: []Check{agentPass("k1", headA)}, steps: []workflowstore.StepRead{accepted(headA, owner)}, taskRuns: legion}
		d := decideOn(t, r, headA, "feature/widgets")
		want := []string{}
		if legion {
			want = []string{"design_gate: the design gate of ACME-1 is not open", "attestation: ACME-1 records no plan", "acceptance: no acceptance names #7"}
		}
		if got := missingDetails(d); d.LegionPR != legion || !reflect.DeepEqual(got, want) {
			t.Errorf("with a task run naming #7 %t: legion_pr=%t, missing %q; want legion_pr=%t, missing %q", legion, d.LegionPR, got, legion, want)
		}
	}
	r := legionReader()
	r.taskRuns = true
	withoutAcceptance(r)
	r.steps = append(r.steps, accepted(headA, owner))
	wantMissing(t, decideOn(t, r, headA, "feature/widgets"), "acceptance: no acceptance names #7")
}

// TestDecideReadsTheStepRecordsOnce decides a Legion pull request from one read of its step records
// and one of its task workflow, whose plan it decides from: whether it is Legion's (one LegionPR
// over those step records) and which acceptance it needs come from the same read of the steps. Off
// Legion it reads the steps and LegionPR once each, and no task workflow.
func TestDecideReadsTheStepRecordsOnce(t *testing.T) {
	t.Parallel()
	r := legionReader()
	wantMissing(t, decide(t, r, headA))
	if r.reads["steps"] != 1 || r.reads["legion"] != 1 || r.reads["task workflow"] != 1 {
		t.Fatalf("Decide on a Legion branch read %v, want the steps, LegionPR and the task workflow once each", r.reads)
	}
	off := &fakeReader{checks: []Check{agentPass("k1", headA)}, steps: []workflowstore.StepRead{accepted(headA, model.Actor{Kind: "user", ID: "owner@example.com"})}}
	wantMissing(t, decideOn(t, off, headA, "feature/widgets"))
	if off.reads["steps"] != 1 || off.reads["legion"] != 1 || off.reads["task workflow"] != 0 {
		t.Fatalf("Decide off Legion read %v, want the steps and LegionPR once each and no task workflow", off.reads)
	}
}

// TestDecideReadsTheTaskEvidenceUnderATaskPlan decides a Legion pull request under a task plan
// from the task workflow alone: with no attempt that binds the pull request, the binding and the
// acceptance are missing, and the step and attestation records, which no task plan writes, are not
// read, though they hold an acceptance and attestations at the head.
func TestDecideReadsTheTaskEvidenceUnderATaskPlan(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.plan.Tasks = []workflowstore.PlanTask{
		{ID: "impl", Role: "implementer", Needs: needs()},
		{ID: "review", Role: "reviewer", Attests: []string{"impl"}, Needs: needs("impl")},
	}
	if !r.plan.TaskForm() {
		t.Fatal("the fixture's plan is not task-form")
	}
	r.fail = "attestations"
	wantMissing(t, decide(t, r, headA),
		"attestation: task_pull_request_binding",
		"acceptance: no acceptance names #7: no standing report of an acceptance task accepts it at aaaaaaaaaa")
}

func TestDecideAnswersAFailedReadAsItsError(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"steps", "legion", "task workflow", "design gate", "checks", "attestations"} {
		r := legionReader()
		r.fail = read
		d, err := Decide(t.Context(), r, issue, PR{Repo: repo, Number: number, Head: headA, HeadRef: "legion/" + issue})
		if err == nil || !strings.Contains(err.Error(), read) || !reflect.DeepEqual(d, Decision{}) {
			t.Errorf("Decide with the %s read failing = %+v, %v; want no decision and its error", read, d, err)
		}
	}
}

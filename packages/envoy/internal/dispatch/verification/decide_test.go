package verification

import (
	"context"
	"errors"
	"reflect"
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
	legion       bool
	gateOpen     bool
	gateReads    int
	checks       []Check
	plan         *workflowstore.Plan
	steps        []workflowstore.StepRead
	attestations []workflowstore.Attestation
	acceptance   *workflowstore.Step
	fail         string
}

func (f *fakeReader) err(read string) error {
	if f.fail == read {
		return errors.New("read " + read + " failed")
	}
	return nil
}

func (f *fakeReader) LegionPR(context.Context, string, PR) (bool, error) {
	return f.legion, f.err("legion")
}

func (f *fakeReader) DesignGateOpen(context.Context, string) (bool, error) {
	f.gateReads++
	return f.gateOpen, f.err("design gate")
}

func (f *fakeReader) Checks(context.Context, string, PR) ([]Check, error) {
	return f.checks, f.err("checks")
}

func (f *fakeReader) Plan(context.Context, string) (*workflowstore.Plan, error) {
	return f.plan, f.err("plan")
}

func (f *fakeReader) Steps(context.Context, string) ([]workflowstore.StepRead, error) {
	return f.steps, f.err("steps")
}

func (f *fakeReader) Attestations(context.Context, string) ([]workflowstore.Attestation, error) {
	return f.attestations, f.err("attestations")
}

func (f *fakeReader) Acceptance(context.Context, string, PR) (workflowstore.Step, bool, error) {
	if f.acceptance == nil {
		return workflowstore.Step{}, false, f.err("acceptance")
	}
	return *f.acceptance, true, f.err("acceptance")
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

func accepted(head string, by model.Actor) *workflowstore.Step {
	return &workflowstore.Step{ID: "accept-1", Role: workflowstore.RoleAcceptance, Result: workflowstore.ResultPassed,
		EndCommit: head, MadeBy: by, Session: "session-accept"}
}

func agentPass(id, head string) Check {
	return Check{ID: id, Pass: true, State: "yes", Results: []CheckResult{{ID: "result-" + id, Commit: head,
		Source: "session s1 (tester)", Detail: "pass"}}}
}

func legionReader() *fakeReader {
	return &fakeReader{
		legion: true, gateOpen: true,
		checks: []Check{agentPass("k1", headA)},
		plan: &workflowstore.Plan{ID: "plan-1", Issue: issue, Generation: 1, Tasks: []workflowstore.PlanTask{
			{ID: "base", Needs: needs(), Attesters: attesters(workflowstore.PlanAttester{Task: "base", Place: 2})},
			{ID: "impl", Needs: needs("base"), Attesters: attesters(workflowstore.PlanAttester{Task: "impl", Place: 2})},
			{ID: "later", Needs: needs("impl")},
		}},
		steps:        []workflowstore.StepRead{run("impl", 1, "implementer"), run("impl", 2, "tester"), run("base", 2, "tester")},
		attestations: []workflowstore.Attestation{pass("impl", 2, headA), pass("base", 2, headA)},
		acceptance:   accepted(headA, daemon),
	}
}

func decide(t *testing.T, r Reader, head string) Decision {
	t.Helper()
	d, err := Decide(t.Context(), r, issue, PR{Repo: repo, Number: number, Head: head, HeadRef: "legion/" + issue})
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
		{Kind: KindCheck, ID: "k1", Commit: headA, Source: "session s1 (tester)", Detail: "pass"},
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
	r.legion, r.gateOpen = false, false
	r.acceptance = accepted(headA, model.Actor{Kind: "user", ID: "owner@example.com"})
	d := decide(t, r, headA)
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
	r.steps = []workflowstore.StepRead{run("impl", 1, "implementer"), run("impl", 2, "tester")}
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
	r.acceptance = nil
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
	r.acceptance = nil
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

func TestDecideRefusesAMissingAcceptance(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.acceptance = nil
	wantMissing(t, decide(t, r, headA), "acceptance: no acceptance names #7")
	failed := accepted(headA, daemon)
	failed.Result = "failed"
	r.acceptance = failed
	wantMissing(t, decide(t, r, headA), "acceptance: the acceptance of #7 reads failed")
}

func TestDecidePassesAnOffLegionPRWithItsChecksAndTheAssigneesAcceptance(t *testing.T) {
	t.Parallel()
	owner := model.Actor{Kind: "user", ID: "owner@example.com"}
	r := &fakeReader{checks: []Check{agentPass("k1", headA)}, acceptance: accepted(headA, owner), fail: "attestations"}
	d := decide(t, r, headA)
	wantMissing(t, d)
	want := []Record{
		{Kind: KindCheck, ID: "k1", Commit: headA, Source: "session s1 (tester)", Detail: "pass"},
		{Kind: KindAcceptance, ID: "accept-1", Commit: headA, Source: "user owner@example.com, acting through session-accept", Detail: "role acceptance, passed"},
	}
	if !reflect.DeepEqual(d.Counted, want) {
		t.Fatalf("Decide counted %+v\nwant %+v", d.Counted, want)
	}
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
		{Kind: KindCheck, ID: "k1", Commit: headA, Source: "session s2 (merger)", Detail: "carried from " + other + ": the merge changed no file the check reads", Carried: &Carry{From: other}},
		{Kind: KindCheck, ID: "k2", Commit: headA, Source: "ci job build", Detail: "run 9 https://ci.example/9"},
	}
	if !reflect.DeepEqual(checks, want) {
		t.Fatalf("Decide counted the checks %+v\nwant %+v", checks, want)
	}
}

func TestDecideTakesATaskFormPlansAttestersFromThePlan(t *testing.T) {
	t.Parallel()
	r := legionReader()
	r.plan.Tasks = []workflowstore.PlanTask{
		{ID: "impl", Role: "implementer", Needs: needs()},
		{ID: "review", Role: "reviewer", Attests: []string{"impl"}, Needs: needs("impl")},
	}
	if !r.plan.TaskForm() {
		t.Fatal("the fixture's plan is not task-form")
	}
	review := pass("impl", 1, headA)
	review.Attester, review.Step = "review", "step-impl.2"
	r.attestations = []workflowstore.Attestation{review}
	d := decide(t, r, headA)
	wantMissing(t, d)
	if got := d.Counted[2]; got != (Record{Kind: KindAttestation, ID: "impl/review", Commit: headA, Source: "session session-impl.2 (step step-impl.2)", Detail: "task impl, task review, pass"}) {
		t.Fatalf("Decide counted %+v, want the review's attestation after the design gate and the check", d.Counted)
	}
	r.attestations = nil
	wantMissing(t, decide(t, r, headA), "attestation: task impl: task review has no attestation record at aaaaaaaaaa")
	r.plan.Tasks[1].Attests = nil
	wantMissing(t, decide(t, r, headA), "attestation: the plan records no attesters for task impl")
}

func TestDecideAnswersAFailedReadAsItsError(t *testing.T) {
	t.Parallel()
	for _, read := range []string{"legion", "design gate", "checks", "plan", "steps", "attestations", "acceptance"} {
		r := legionReader()
		r.fail = read
		d, err := Decide(t.Context(), r, issue, PR{Repo: repo, Number: number, Head: headA})
		if err == nil || !strings.Contains(err.Error(), read) || !reflect.DeepEqual(d, Decision{}) {
			t.Errorf("Decide with the %s read failing = %+v, %v; want no decision and its error", read, d, err)
		}
	}
}

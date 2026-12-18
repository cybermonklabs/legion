package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/redact/answertest"
)

type stagingDispatchCall struct {
	repo, ref, base string
}

type stagingDispatchFake struct {
	builder    *stagingBuilder
	calls      []stagingDispatchCall
	intents    []string
	runs       []mergebot.StagingRun
	conclusion string
	completed  bool
	ambiguous  bool
	hide       bool
	foreign    bool
	refuse     error // answered to every Start, which starts no run
}

func (d *stagingDispatchFake) Start(_ context.Context, repo, ref, base, intent string) (int64, error) {
	if parsed, err := uuid.Parse(intent); err != nil || parsed.Version() != 7 {
		return 0, fmt.Errorf("dispatch intent is not UUIDv7")
	}
	d.builder.mu.Lock()
	defer d.builder.mu.Unlock()
	if len(d.builder.sent) == 0 || d.builder.sent[len(d.builder.sent)-1].Ref != ref {
		return 0, errors.New("dispatch before staging push")
	}
	d.calls = append(d.calls, stagingDispatchCall{repo, ref, base})
	d.intents = append(d.intents, intent)
	if d.refuse != nil {
		return 0, d.refuse
	}
	id := int64(len(d.calls) * 100)
	d.runs = append(d.runs, mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: id, Attempt: 1}, Branch: ref})
	if d.ambiguous {
		return 0, errors.New("dispatch response lost")
	}
	return id, nil
}

func (d *stagingDispatchFake) Runs(_ context.Context, _, _ string) ([]mergebot.StagingRun, error) {
	if d.hide {
		return nil, nil
	}
	var runs []mergebot.StagingRun
	for _, run := range d.runs {
		if d.foreign {
			runs = append(runs, mergebot.StagingRun{GroupRun: mergebot.GroupRun{ID: 999, Attempt: 1, Completed: true, Conclusion: "success"}, Branch: run.Branch})
		}
		run.Completed, run.Conclusion = d.completed, d.conclusion
		runs = append(runs, run)
	}
	return runs, nil
}

func dispatchStagingRig(t *testing.T) (*stagingRig, *stagingDispatchFake) {
	t.Helper()
	r := newStagingRig(t)
	d := &stagingDispatchFake{builder: r.builder}
	r.b.CIMode = "dispatch"
	r.b.StagingDispatch = d
	return r, d
}

func restartDispatchBot(r *stagingRig, d *stagingDispatchFake) {
	r.b = &mergebot.Bot{CIMode: "dispatch", StagingDispatch: d, Modes: r.b.Modes, Store: r.s, Stagings: r.s,
		StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller, Log: r.b.Log}
}

func dispatchJobs(conclusion string) []mergebot.RunJob {
	return []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: "sha", Status: "completed", Conclusion: conclusion}}
}

func TestDispatchStagingPersistsFreshIntentBeforeDispatch(t *testing.T) {
	r, d := dispatchStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || len(d.calls) != 1 {
		t.Fatalf("expected one dispatch: pushes=%+v calls=%+v", s.Pushes, d.calls)
	}
	var intent string
	if err := r.p.QueryRow(t.Context(), `select dispatch_intent::text from merge_bot_staging_pushes where repo=$1 and staging=$2 and n=1`, stagingRepo, s.ID).Scan(&intent); err != nil {
		t.Fatalf("dispatch intent was not persisted: %v", err)
	}
	parsed, err := uuid.Parse(intent)
	if err != nil || parsed.Version() != 7 {
		t.Fatalf("dispatch intent %q is not UUIDv7: %v", intent, err)
	}
	if len(d.intents) != 1 || d.intents[0] != intent {
		t.Fatalf("sent intent does not match the persisted claim")
	}
}

func TestDispatchStagingStartsOnceOnPushedRefAndResumesRecordedRun(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.foreign = true
	r.g.jobs[100] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "in_progress"}}
	r.g.jobs[999] = dispatchJobs("success")
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 100 || s.Verdict != "" {
		t.Fatalf("expected the started run to remain in flight: %+v; %s", s, r.logs.String())
	}
	if want := []stagingDispatchCall{{stagingRepo, s.Pushes[0].Ref, s.BaseSHA}}; !reflect.DeepEqual(d.calls, want) {
		t.Fatalf("dispatches = %+v; want %+v", d.calls, want)
	}
	restartDispatchBot(r, d)
	r.step(t)
	if got := r.first(t); len(d.calls) != 1 || got.Pushes[0].Run != 100 || got.Verdict != "" {
		t.Fatalf("restart reissued or substituted the run: calls=%+v staging=%+v", d.calls, got)
	}
	d.completed, d.conclusion = true, "success"
	r.g.jobs[100] = dispatchJobs("success")
	r.step(t)
	if got := r.first(t); got.Verdict != mergebot.StagingPassed || got.Pushes[0].Run != 100 || len(d.calls) != 1 {
		t.Fatalf("started run did not pass: calls=%+v staging=%+v; %s", d.calls, got, r.logs.String())
	}
}

func TestDispatchStagingAmbiguousStartNeverBindsForeignRunOrRedispatches(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.ambiguous, d.foreign, d.completed, d.conclusion = true, true, true, "success"
	r.g.jobs[999] = dispatchJobs("success")
	r.step(t)
	restartDispatchBot(r, d)
	for range 3 {
		r.step(t)
	}
	s := r.first(t)
	if len(d.calls) != 1 || len(s.Pushes) != 1 || s.Pushes[0].Run != 0 || s.Verdict == mergebot.StagingPassed {
		t.Fatalf("ambiguous send was retried or an unproven run accepted: calls=%+v staging=%+v", d.calls, s)
	}
}

func TestDispatchStagingRequiresItsOwnDispatchCIOK(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		jobs []mergebot.RunJob
	}{
		{"missing", nil},
		{"staging_check", greenStagingJobs()},
		{"in_progress", []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "in_progress"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, d := dispatchStagingRig(t)
			d.completed, d.conclusion, d.foreign = true, "success", true
			r.g.jobs[100] = tc.jobs
			r.g.jobs[999] = dispatchJobs("success")
			r.step(t)
			if s := r.first(t); s.Verdict == mergebot.StagingPassed || len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
				t.Fatalf("unrelated or missing dispatch check passed: %+v", s)
			}
		})
	}
}

func TestDispatchStagingRequiresCIOKAtItsStagingHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, head string
		pass       bool
	}{
		{"other_head", "other", false},
		{"missing_head", "", false},
		{"staging_head", "sha", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, d := dispatchStagingRig(t)
			d.completed, d.conclusion = true, "success"
			r.g.jobs[100] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", HeadSHA: tc.head, Status: "completed", Conclusion: "success"}}
			r.step(t)
			s := r.first(t)
			if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || (s.Verdict == mergebot.StagingPassed) != tc.pass {
				t.Fatalf("check head %q: staging=%+v; want pass=%t; %s", tc.head, s, tc.pass, r.logs.String())
			}
		})
	}
}

func TestDispatchStagingFailureSplitsWithoutAttributionOrRetry(t *testing.T) {
	t.Parallel()
	r, _ := retryRig(t)
	d := &stagingDispatchFake{builder: r.builder, completed: true, conclusion: "failure"}
	r.b.CIMode, r.b.StagingDispatch = "dispatch", d
	r.g.jobs[100] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}, {Name: "test-arm64 (1)", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1, FailedInGroupsStep: true}}
	r.step(t)
	s := r.first(t)
	if s.Verdict != mergebot.StagingSplits || len(s.Pushes) != 1 || len(s.Pushes[0].Retry) != 0 || len(s.Retried) != 0 || !reflect.DeepEqual(s.Halves, [][]int{{1, 2}, {3, 4}}) || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("failed dispatch attributed or retried instead of splitting: %+v; %s", s, r.logs.String())
	}
}

func TestDispatchStagingCancellationRecoversSameMembers(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "in_progress"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "in_progress"}}
	r.step(t)
	before := r.first(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "test-arm64 (1)", Status: "completed", Conclusion: "cancelled"}}
	r.step(t)
	after := r.first(t)
	if len(after.Pushes) != 2 || after.Pushes[1].Reason != mergebot.PushOutsideCancel || after.SHA != before.SHA || !reflect.DeepEqual(after.Members, before.Members) || after.Verdict != "" || len(recoveryLeft(t, r)) != 0 || len(d.calls) != 2 || d.calls[1].ref != after.Pushes[1].Ref {
		t.Fatalf("outside cancellation did not recover: calls=%+v staging=%+v", d.calls, after)
	}
}

func TestDispatchStagingMissingRunUsesStartTimeoutRecovery(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.hide = true
	r.step(t)
	before := r.first(t)
	if len(before.Pushes) != 1 || before.Pushes[0].SentAt.IsZero() {
		t.Fatalf("initial dispatch was not sent: %+v", before)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where staging=$1 and n=1`, before.ID); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	after := r.first(t)
	if len(after.Pushes) != 2 || after.Pushes[1].Reason != mergebot.PushOutsideCancel || after.Cancels["start"] != 1 || after.Verdict != "" || after.SHA != before.SHA || !reflect.DeepEqual(after.Members, before.Members) || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("missing run did not recover after grace: %+v", after)
	}
}

func TestDispatchStagingTimedOutJobSplitsWithoutRetry(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.completed, d.conclusion = true, "failure"
	r.g.jobs[100] = []mergebot.RunJob{{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}, {Name: "slow test", Status: "completed", Conclusion: "timed_out"}}
	r.step(t)
	s := r.first(t)
	if s.Verdict != mergebot.StagingSplits || len(s.Pushes) != 1 || len(s.Cancels) != 0 || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("job timeout did not keep unknown-cause split: %+v; %s", s, r.logs.String())
	}
}

type unreadableDispatchFailures struct{ mergebot.StagingReads }

func (unreadableDispatchFailures) FailedTargets(context.Context, string, mergebot.GroupRun) (mergebot.RunFailures, error) {
	return mergebot.RunFailures{}, errors.New("failed-target evidence unavailable")
}

func requireDispatchUnknownSplit(t *testing.T, r *stagingRig) {
	t.Helper()
	s := r.first(t)
	if s.Verdict != mergebot.StagingSplits || len(s.Pushes) != 1 || len(s.Pushes[0].Retry) != 0 || len(s.Retried) != 0 || len(s.Cancels) != 0 || !reflect.DeepEqual(s.Halves, [][]int{{1, 2}, {3, 4}}) || len(recoveryLeft(t, r)) != 0 {
		t.Fatalf("dispatch did not split without retry or attribution: %+v; %s", s, r.logs.String())
	}
	var verdict string
	var named, tests int
	err := r.p.QueryRow(t.Context(), `select verdict,cardinality(named),cardinality(tests) from merge_bot_run_causes where repo=$1 and run=100 and attempt=1`, stagingRepo).Scan(&verdict, &named, &tests)
	if err != nil || verdict != "unknown" || named != 0 || tests != 0 {
		t.Fatalf("run cause = %q, named=%d tests=%d, err=%v", verdict, named, tests, err)
	}
}

func TestDispatchStagingSetupFailureSplitsWithUnknownCause(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.completed, d.conclusion = true, "failure"
	r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 501, Name: "setup shard", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true}}
	r.g.failures[100] = mergebot.RunFailures{Jobs: []mergebot.FailedJob{{CheckRunID: 501, Name: "setup shard", SetupOnly: true}}}
	r.step(t)
	requireDispatchUnknownSplit(t, r)
}

func TestDispatchStagingFailureDoesNotRequireFailedTargets(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.completed, d.conclusion = true, "failure"
	r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 501, Name: "setup shard", Status: "completed", Conclusion: "failure", Steps: 2, FailedSteps: 1, FailedInSetupStep: true}}
	r.b.StagingGitHub = unreadableDispatchFailures{r.g}
	r.step(t)
	requireDispatchUnknownSplit(t, r)
}

func TestDispatchStagingCancelledRunWithTimedOutJobSplits(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.completed, d.conclusion = true, "cancelled"
	r.g.jobs[100] = []mergebot.RunJob{
		{Name: "ci-ok (dispatch)", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
		{Name: "slow test", Status: "completed", Conclusion: "timed_out"},
		{Name: "cancelled sibling", Status: "completed", Conclusion: "cancelled"},
	}
	r.step(t)
	requireDispatchUnknownSplit(t, r)
}

// In dispatch CI mode a staging needs Actions: write to start its CI, so the bot mints that token
// before it records a staging, as it mints Contents: write; staging CI mode needs no such token.
func TestDispatchStagingMintsActionsWriteBeforeItStarts(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	r.tokens.actionsErr = githubapp.ErrNoActionsWrite
	r.step(t)
	if all := r.all(t); len(all) != 0 || len(d.calls) != 0 || len(r.builder.sent) != 0 || r.tokens.actionsMints == 0 {
		t.Fatalf("staging started without Actions: write: stagings=%+v calls=%+v pushes=%+v mints=%d", all, d.calls, r.builder.sent, r.tokens.actionsMints)
	}
	if !strings.Contains(r.logs.String(), "staging needs Actions: write") {
		t.Fatalf("refusal not logged: %s", r.logs.String())
	}
	r.tokens.actionsErr = nil
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 1 || s.Pushes[0].Run != 100 || len(d.calls) != 1 {
		t.Fatalf("staging did not start once the token was granted: calls=%+v staging=%+v", d.calls, s)
	}

	staging := newStagingRig(t)
	staging.tokens.actionsErr = githubapp.ErrNoActionsWrite
	staging.step(t)
	if all := staging.all(t); len(all) != 1 || staging.tokens.actionsMints != 0 {
		t.Fatalf("staging CI mode read Actions: write: stagings=%d mints=%d", len(all), staging.tokens.actionsMints)
	}
}

// A definite refusal of the dispatch (a 4xx from GitHub) started no run: the bot releases the
// claim and records the refusal, never counts it as an outside cancel, sends at most
// mergebot.CISendLimit times, then ends the staging stalled with GitHub's answer as the cause.
func TestDispatchStagingRefusedStartReleasesTheClaimWithoutACancel(t *testing.T) {
	t.Parallel()
	r, d := dispatchStagingRig(t)
	d.refuse = fmt.Errorf("POST /repos/acme/widgets/actions/workflows/ci.yaml/dispatches: %w",
		githubapp.NewStatusError(422, answertest.Of(422, `{"message":"Unexpected inputs provided: [\"merge-bot-intent\"]"}`)))
	refusals := func() (int, string) {
		t.Helper()
		var n int
		var refusal *string
		if err := r.p.QueryRow(t.Context(), `select dispatch_refusals,dispatch_refusal from merge_bot_staging_pushes where repo=$1 and n=1`, stagingRepo).Scan(&n, &refusal); err != nil {
			t.Fatal(err)
		}
		if refusal == nil {
			return n, ""
		}
		return n, *refusal
	}
	for i := 1; i < mergebot.CISendLimit; i++ {
		r.step(t)
		s := r.first(t)
		if n, refusal := refusals(); n != i || !strings.Contains(refusal, "Unexpected inputs provided") {
			t.Fatalf("after send %d: refusals=%d %q", i, n, refusal)
		}
		if len(d.calls) != i || len(s.Pushes) != 1 || s.Pushes[0].Run != 0 || len(s.Cancels) != 0 || s.Verdict != "" {
			t.Fatalf("after send %d: calls=%+v staging=%+v; %s", i, d.calls, s, r.logs.String())
		}
		// The released claim is not a start whose run is missing, however old the push is.
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where repo=$1 and n=1`, stagingRepo); err != nil {
			t.Fatal(err)
		}
	}
	r.step(t)
	s := r.first(t)
	if n, _ := refusals(); n != mergebot.CISendLimit || s.Verdict != mergebot.StagingStalled || len(s.Pushes) != 1 || len(s.Cancels) != 0 || len(d.calls) != mergebot.CISendLimit {
		t.Fatalf("refused dispatch did not end stalled without a cancel: refusals=%d calls=%+v staging=%+v; %s", n, d.calls, s, r.logs.String())
	}
	for _, intent := range d.intents {
		if intent != d.intents[0] {
			t.Fatal("retry of the same claim changed its durable intent")
		}
	}
	var reason string
	if err := r.p.QueryRow(t.Context(), `select unknown_reason from merge_bot_stagings where repo=$1 and id=$2`, stagingRepo, s.ID).Scan(&reason); err != nil || !strings.Contains(reason, "GitHub refused the staging CI dispatch 3 times") || !strings.Contains(reason, "Unexpected inputs provided") {
		t.Fatalf("stalled reason = %q, %v", reason, err)
	}
	for _, left := range recoveryLeft(t, r) {
		if left.Reason == mergebot.LeftCancelledThrice {
			t.Fatalf("a refused dispatch told members it was cancelled: %v", recoveryLeft(t, r))
		}
	}
}

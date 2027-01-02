//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type buildStagingReads struct {
	stagings    []mergebot.Staging
	events      map[int][]mergebot.BuildEvent
	asked       []int
	mainAsked   []uuid.UUID
	mainIntents []mergebot.BuildEvent
}

func (r *buildStagingReads) DayStagings(context.Context, string, time.Time) ([]mergebot.Staging, error) {
	return r.stagings, nil
}
func (r *buildStagingReads) DayStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, nil
}
func (r *buildStagingReads) DayEndedStagings(context.Context, string, time.Time) ([]mergebot.Staging, error) {
	return r.stagings, nil
}
func (r *buildStagingReads) DayEndedStagingLeft(context.Context, string, time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, nil
}
func (r *buildStagingReads) BuildEvents(_ context.Context, _ string, _ uuid.UUID, push int) ([]mergebot.BuildEvent, error) {
	r.asked = append(r.asked, push)
	return r.events[push], nil
}

func (r *buildStagingReads) MainBuildIntents(_ context.Context, _ string, staging uuid.UUID) ([]mergebot.BuildEvent, error) {
	r.mainAsked = append(r.mainAsked, staging)
	return r.mainIntents, nil
}

func TestMergeBotStagingShowsTheBuildServiceRun(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	pod := &mergebot.BuildPod{Name: "p", UID: "uid-p", OwnerUID: "uid-w", Phase: "Succeeded",
		Ended: []mergebot.BuildContainerEnd{{Name: "test", Message: "LEGION_REMOTE_TEST_EXIT=0\n"}}}
	reads := &buildStagingReads{
		stagings: []mergebot.Staging{
			{ID: uuid.New(), Tester: mergebot.TesterBuild, Pushes: []mergebot.StagingPush{{N: 1, IntendedAt: at}, {N: 2, IntendedAt: at}}},
			{ID: uuid.New(), Pushes: []mergebot.StagingPush{{N: 1, IntendedAt: at, Run: 7}}},
		},
		events: map[int][]mergebot.BuildEvent{
			1: {
				{Kind: mergebot.BuildJobIntent, Job: "mbb-x-1-a-plan", Token: "t1", Role: mergebot.BuildRolePlan, Arch: "amd64"},
				{Kind: mergebot.BuildJobCreated, Job: "mbb-x-1-a-plan", UID: "uid-m"},
				{Kind: mergebot.BuildJobLost, Job: "mbb-x-1-a-plan", Reason: "the Job ended Failed (PodFailurePolicy)"},
				{Kind: mergebot.BuildResult, Result: "none", Reason: "job mbb-x-1-a-plan is lost", RecordedAt: at},
			},
			2: {
				{Kind: mergebot.BuildJobIntent, Job: "mbb-x-2-b-plan", Token: "t2", Role: mergebot.BuildRolePlan, Arch: "amd64"},
				{Kind: mergebot.BuildJobCreated, Job: "mbb-x-2-b-plan", Name: "mbb-x-2-b-plan-q7x2k", UID: "uid-m2"},
				{Kind: mergebot.BuildJobAdmitted, Job: "mbb-x-2-b-plan", Worker: "dispatch"},
				{Kind: mergebot.BuildJobWorker, Job: "mbb-x-2-b-plan", Worker: "dispatch", Name: "mbb-x-2-b-plan-q7x2k", UID: "uid-w"},
				{Kind: mergebot.BuildPodSeen, Job: "mbb-x-2-b-plan", Worker: "dispatch", Pod: &mergebot.BuildPod{Name: "p", UID: "uid-p", OwnerUID: "uid-w", Phase: "Running"}},
				{Kind: mergebot.BuildPodEnd, Job: "mbb-x-2-b-plan", Worker: "dispatch", Pod: pod, RecordedAt: at},
				{Kind: mergebot.BuildEvidence, Job: "mbb-x-2-b-plan", Digest: strings.Repeat("a", 64), Objects: []mergebot.BuildObjectRef{{Name: "plan.json", Generation: 5, SHA256: "s"}}},
			},
		},
	}
	answer, err := delivery.MergeBotStagingDayForTest(context.Background(), nil, reads, model.Viewer{All: true}, "acme/widgets", at, false)
	if err != nil {
		t.Fatal(err)
	}
	build, github := answer.Stagings[0], answer.Stagings[1]
	if build.Tester != mergebot.TesterBuild || github.Tester != mergebot.TesterGitHub || github.Pushes[0].Build != nil {
		t.Fatalf("testers %q and %q, GitHub push build %+v", build.Tester, github.Tester, github.Pushes[0].Build)
	}
	if !slices.Equal(reads.asked, []int{1, 2}) || !slices.Equal(reads.mainAsked, []uuid.UUID{reads.stagings[0].ID}) {
		t.Fatalf("read pushes %v and main intents for %v; want no journal reads for the GitHub staging %s", reads.asked, reads.mainAsked, github.ID)
	}
	first, second := build.Pushes[0].Build, build.Pushes[1].Build
	if first == nil || first.Result == nil || first.Result.Outcome != "none" || !first.Result.RecordedAt.Equal(at) ||
		first.Jobs[0].End != "lost" || first.Jobs[0].ManagerUID != "uid-m" || first.Jobs[0].Token != "t1" {
		t.Fatalf("first push's run %+v", first)
	}
	if second == nil || second.Result != nil || len(second.Jobs) != 1 {
		t.Fatalf("second push's run %+v", second)
	}
	job := second.Jobs[0]
	if job.Name != "mbb-x-2-b-plan-q7x2k" || job.Run != "mbb-x-2-b-plan" || job.End != "complete" || job.Worker != "dispatch" || job.WorkerUID != "uid-w" || len(job.Pods) != 1 || job.Pods[0].Phase != "Succeeded" ||
		job.Pods[0].EndedAt == nil || job.ManifestDigest != strings.Repeat("a", 64) || job.Objects[0].Generation != 5 {
		t.Fatalf("second push's Job %+v", job)
	}
	data, _ := json.Marshal(job.Pods[0])
	if !strings.Contains(string(data), `"exit_code":0`) || !strings.Contains(string(data), `"owner_uid":"uid-w"`) {
		t.Fatalf("pod JSON %s", data)
	}
}

func TestMergeBotStagingShowsARefusedJobAsLost(t *testing.T) {
	t.Parallel()
	const reason = `the manager placed the Job on cluster "elsewhere", which is not one of the workers Dispatch reads (dispatch)`
	events := []mergebot.BuildEvent{
		{Kind: mergebot.BuildJobIntent, Job: "plan", Token: "t", Role: mergebot.BuildRolePlan, Arch: "amd64"},
		{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "plan-x", UID: "uid-m"},
		{Kind: mergebot.BuildJobRefused, Job: "plan", Reason: reason},
	}
	if job := delivery.MergeBotBuildRunOfForTest(events, nil).Jobs[0]; job.End != "lost" || job.LostReason != reason {
		t.Fatalf("a refused Job projects as %+v; want it lost with the refusal's reason", job)
	}
}

// A Job that the bot deleted, or a Job of a run whose result is none, does not show as running: it
// shows as lost, with a reason. The controls: a Job that completed first stays complete, and a Job of
// a run with no result yet stays running.
func TestMergeBotStagingShowsADeletedJobAsLost(t *testing.T) {
	t.Parallel()
	const limit = "the build had no result within its test limit"
	complete := mergebot.BuildEvent{Kind: mergebot.BuildEvidence, Job: "plan", Digest: strings.Repeat("a", 64)}
	for _, row := range []struct {
		name, end, reason string
		last              []mergebot.BuildEvent
	}{
		{"deleted", "lost", "the bot deleted the Job", []mergebot.BuildEvent{{Kind: mergebot.BuildJobDeleted, Job: "plan", Name: "plan-x", UID: "uid-m"}}},
		{"result_of_none", "lost", limit, []mergebot.BuildEvent{{Kind: mergebot.BuildResult, Result: "none", Reason: limit}}},
		{"result_of_none_with_no_reason", "lost", "the run had no result", []mergebot.BuildEvent{{Kind: mergebot.BuildResult, Result: "none"}}},
		{"deleted_then_lost_keeps_the_loss_reason", "lost", "the Job was not admitted within its limit", []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobDeleted, Job: "plan", Name: "plan-x", UID: "uid-m"},
			{Kind: mergebot.BuildJobLost, Job: "plan", Reason: "the Job was not admitted within its limit"}}},
		{"deleted_then_complete", "complete", "", []mergebot.BuildEvent{{Kind: mergebot.BuildJobDeleted, Job: "plan", Name: "plan-x", UID: "uid-m"}, complete}},
		{"deleted_in_a_run_whose_result_is_none", "lost", limit, []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobDeleted, Job: "plan", Name: "plan-x", UID: "uid-m"},
			{Kind: mergebot.BuildResult, Result: "none", Reason: limit}}},
		{"control_complete_then_deleted", "complete", "", []mergebot.BuildEvent{complete, {Kind: mergebot.BuildJobDeleted, Job: "plan", Name: "plan-x", UID: "uid-m"}}},
		{"control_complete_then_result_of_none", "complete", "", []mergebot.BuildEvent{complete, {Kind: mergebot.BuildResult, Result: "none", Reason: limit}}},
		{"control_running_with_no_result", "running", "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			events := append([]mergebot.BuildEvent{
				{Kind: mergebot.BuildJobIntent, Job: "plan", Token: "t", Role: mergebot.BuildRolePlan, Arch: "amd64"},
				{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "plan-x", UID: "uid-m"},
			}, row.last...)
			if job := delivery.MergeBotBuildRunOfForTest(events, nil).Jobs[0]; job.End != row.end || job.LostReason != row.reason {
				t.Fatalf("the Job projects as %+v; want end %q with reason %q", job, row.end, row.reason)
			}
		})
	}
}

// A Job whose create the journal refused, or whose create got no answer, has the name and UID that
// the API server gave it where the journal binds them with the Job's loss, so it shows them as a
// created Job does, with the reason of its first loss. The controls: a loss with no name leaves the
// Job with none, and a later loss with a name keeps the name of the create's answer.
func TestMergeBotStagingShowsTheBoundJobOfALostCreate(t *testing.T) {
	t.Parallel()
	const refused, unanswered, bound = "the journal refused the record of the Job's create: its push's run ended",
		"the create got no answer", "the create got no answer, and this is the one Job on the manager with its run token"
	for _, row := range []struct {
		name, jobName, uid, reason string
		last                       []mergebot.BuildEvent
	}{
		{"refused_create", "plan-x", "uid-m", refused, []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobLost, Job: "plan", Name: "plan-x", UID: "uid-m", Reason: refused},
			{Kind: mergebot.BuildJobDeleted, Job: "plan", Name: "plan-x", UID: "uid-m"}}},
		{"unanswered_create_bound_later", "plan-x", "uid-m", unanswered, []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobUnknown, Job: "plan", Reason: unanswered},
			{Kind: mergebot.BuildJobLost, Job: "plan", Name: "plan-x", UID: "uid-m", Reason: bound}}},
		{"control_loss_with_no_name", "", "", "the manager refused the create: forbidden", []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobLost, Job: "plan", Reason: "the manager refused the create: forbidden"}}},
		{"control_created_then_bound_loss", "plan-x", "uid-m", refused, []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "plan-x", UID: "uid-m"},
			{Kind: mergebot.BuildJobLost, Job: "plan", Name: "plan-y", UID: "uid-n", Reason: refused}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			events := append([]mergebot.BuildEvent{{Kind: mergebot.BuildJobIntent, Job: "plan", Token: "t", Role: mergebot.BuildRolePlan, Arch: "amd64"}}, row.last...)
			job := delivery.MergeBotBuildRunOfForTest(events, nil).Jobs[0]
			if job.Name != row.jobName || job.ManagerUID != row.uid || job.End != "lost" || job.LostReason != row.reason {
				t.Fatalf("the Job projects as %+v; want name %q, UID %q, lost with reason %q", job, row.jobName, row.uid, row.reason)
			}
		})
	}
}

// A Job whose completion the journal holds shows as complete, with no loss reason, whatever the
// journal holds of it after the completion: a loss (job_lost), a refusal of the cluster that the
// manager placed it on (job_refused) or a create that got no answer (job_create_unknown). A later loss
// that binds the Job's name and UID still binds them. The control: a completion after a loss shows as
// complete.
func TestMergeBotStagingKeepsACompletedJobComplete(t *testing.T) {
	t.Parallel()
	const failed, bound = "the Job ended Failed (PodFailurePolicy)",
		"the create got no answer, and this is the one Job on the manager with its run token"
	digest := strings.Repeat("a", 64)
	created := mergebot.BuildEvent{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "plan-x", UID: "uid-m"}
	complete := mergebot.BuildEvent{Kind: mergebot.BuildEvidence, Job: "plan", Digest: digest}
	for _, row := range []struct {
		name string
		last []mergebot.BuildEvent
	}{
		{"complete_then_lost", []mergebot.BuildEvent{created, complete, {Kind: mergebot.BuildJobLost, Job: "plan", Reason: failed}}},
		{"complete_then_refused", []mergebot.BuildEvent{created, complete, {Kind: mergebot.BuildJobRefused, Job: "plan",
			Reason: `the manager placed the Job on cluster "elsewhere", which is not one of the workers Dispatch reads (dispatch)`}}},
		{"complete_then_create_unknown", []mergebot.BuildEvent{created, complete, {Kind: mergebot.BuildJobUnknown, Job: "plan", Reason: "the create got no answer"}}},
		{"complete_then_bound_loss", []mergebot.BuildEvent{complete, {Kind: mergebot.BuildJobLost, Job: "plan", Name: "plan-x", UID: "uid-m", Reason: bound}}},
		{"control_lost_then_complete", []mergebot.BuildEvent{created, {Kind: mergebot.BuildJobLost, Job: "plan", Reason: failed}, complete}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			events := append([]mergebot.BuildEvent{{Kind: mergebot.BuildJobIntent, Job: "plan", Token: "t", Role: mergebot.BuildRolePlan, Arch: "amd64"}}, row.last...)
			job := delivery.MergeBotBuildRunOfForTest(events, nil).Jobs[0]
			if job.End != "complete" || job.LostReason != "" || job.ManifestDigest != digest || job.Name != "plan-x" || job.ManagerUID != "uid-m" {
				t.Fatalf("the Job projects as %+v; want it complete with no loss reason, its evidence's digest, name plan-x and UID uid-m", job)
			}
		})
	}
}

// A Job whose delete the bot refused (refusal), and whose completion the journal does not hold, does
// not show as running: it shows as lost, with the reason of its first refusal. A run whose result is
// none, a delete that the bot sent and the Job's own loss each give their reason before it. A refusal
// recorded under the Job's name, where the journal binds that name to the Job's run, as a refusal
// whose read of the journal failed, is the Job's too. The controls: a completion before the refusal
// shows as complete, a refusal of a name that the journal binds to no run of the push leaves the Job
// running, and so does a Job with neither a refusal nor a delete.
func TestMergeBotStagingShowsARefusedDeleteAsLost(t *testing.T) {
	t.Parallel()
	const none, many = "the manager holds no Job with the run token of this create 10m0s after its intent",
		"the Jobs on the manager with the run token of this create are plan-x/uid-m, plan-y/uid-n, not one Job of name prefix plan-"
	const limit, lost = "the build had no result within its test limit", "the Job was not admitted within its limit"
	complete := mergebot.BuildEvent{Kind: mergebot.BuildEvidence, Job: "plan", Digest: strings.Repeat("a", 64)}
	refusal := func(reason string) mergebot.BuildEvent {
		return mergebot.BuildEvent{Kind: mergebot.BuildRefusal, Job: "plan", Reason: reason}
	}
	for _, row := range []struct {
		name, end, reason string
		last              []mergebot.BuildEvent
	}{
		{"refused", "lost", none, []mergebot.BuildEvent{refusal(none)}},
		{"refused_twice_keeps_the_first_reason", "lost", none, []mergebot.BuildEvent{refusal(none), refusal(many)}},
		{"refused_then_complete", "complete", "", []mergebot.BuildEvent{refusal(none), complete}},
		{"refused_in_a_run_whose_result_is_none", "lost", limit, []mergebot.BuildEvent{refusal(none), {Kind: mergebot.BuildResult, Result: "none", Reason: limit}}},
		{"deleted_then_refused", "lost", "the bot deleted the Job", []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobDeleted, Job: "plan", Name: "plan-x", UID: "uid-m"}, refusal("the manager holds no Job of this name")}},
		{"refused_then_lost_keeps_the_loss_reason", "lost", lost, []mergebot.BuildEvent{refusal(none), {Kind: mergebot.BuildJobLost, Job: "plan", Reason: lost}}},
		{"refused_by_its_bound_name", "lost", "the journal could not be read: timeout", []mergebot.BuildEvent{
			{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "plan-x", UID: "uid-m"},
			{Kind: mergebot.BuildRefusal, Job: "plan-x", Name: "plan-x", Reason: "the journal could not be read: timeout"}}},
		{"control_complete_then_refused", "complete", "", []mergebot.BuildEvent{complete, refusal(none)}},
		{"control_refusal_of_an_unbound_name", "running", "", []mergebot.BuildEvent{
			{Kind: mergebot.BuildRefusal, Job: "plan-x", Name: "plan-x", Reason: "the manager holds no Job of this name"}}},
		{"control_running_with_neither", "running", "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			events := append([]mergebot.BuildEvent{{Kind: mergebot.BuildJobIntent, Job: "plan", Token: "t", Role: mergebot.BuildRolePlan, Arch: "amd64"}}, row.last...)
			if job := delivery.MergeBotBuildRunOfForTest(events, nil).Jobs[0]; job.End != row.end || job.LostReason != row.reason {
				t.Fatalf("the Job projects as %+v; want end %q with reason %q", job, row.end, row.reason)
			}
		})
	}
}

func TestMergeBotStagingProjectsOnlyTheAdmittedWorkerJobAndItsPods(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	ended := &mergebot.BuildPod{Name: "bound-pod", UID: "bound-pod-uid", OwnerUID: "admitted-job-uid", Phase: "Succeeded",
		Ended: []mergebot.BuildContainerEnd{{Name: "test", Message: "termination evidence"}}}
	running := &mergebot.BuildPod{Name: ended.Name, UID: ended.UID, OwnerUID: ended.OwnerUID, Phase: "Running"}
	events := []mergebot.BuildEvent{
		{Kind: mergebot.BuildJobIntent, Job: "plan"},
		{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "plan-created", UID: "manager-job-uid"},
		{Kind: mergebot.BuildJobWorker, Job: "plan", Worker: "admitted", Name: "plan-created", UID: ended.OwnerUID},
		{Kind: mergebot.BuildJobWorker, Job: "plan", Worker: "other", Name: "plan-created", UID: "other-job-uid"},
		{Kind: mergebot.BuildPodSeen, Job: "plan", Worker: "admitted", Pod: running},
		{Kind: mergebot.BuildJobAdmitted, Job: "plan", Worker: "admitted"},
		{Kind: mergebot.BuildPodEnd, Job: "plan", Worker: "admitted", Pod: ended, RecordedAt: at},
		{Kind: mergebot.BuildPodSeen, Job: "plan", Worker: "admitted", Pod: running},
		{Kind: mergebot.BuildJobWorker, Job: "plan", Worker: "admitted", Name: "wrong-name", UID: "wrong-job-uid"},
		{Kind: mergebot.BuildPodSeen, Job: "plan", Worker: "admitted", Pod: &mergebot.BuildPod{UID: "wrong-owner-pod", OwnerUID: "wrong-job-uid"}},
		{Kind: mergebot.BuildPodSeen, Job: "plan", Worker: "other", Pod: &mergebot.BuildPod{UID: "other-pod", OwnerUID: ended.OwnerUID}},
		{Kind: mergebot.BuildJobWorker, Job: "plan", Worker: "other", Name: "plan-created", UID: "other-job-uid"},
	}
	projected := delivery.MergeBotBuildRunOfForTest(events, nil).Jobs[0]
	if projected.Worker != "admitted" || projected.WorkerUID != ended.OwnerUID || len(projected.Pods) != 1 {
		t.Fatalf("projected Job %+v, want the admitted worker Job and its sole owned pod", projected)
	}
	pod := projected.Pods[0]
	if pod.UID != ended.UID || pod.Phase != ended.Phase || pod.EndedAt == nil || !pod.EndedAt.Equal(at) || !slices.Equal(pod.Ended, ended.Ended) {
		t.Fatalf("projected pod %+v, want the saved end of %+v at %v", pod, ended, at)
	}
}

func TestMergeBotStagingNamesTheBaseBuildsInsideTheBuildResult(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	baseStaging := uuid.New()
	var cause mergebot.Cause
	if err := json.Unmarshal([]byte(`{"Complete":true,"BaseBuilds":[{"staging":"`+baseStaging.String()+`","push":2}]}`), &cause); err != nil {
		t.Fatal(err)
	}
	reads := &buildStagingReads{
		stagings: []mergebot.Staging{{ID: uuid.New(), Tester: mergebot.TesterBuild, Pushes: []mergebot.StagingPush{{N: 1, IntendedAt: at}}}},
		events: map[int][]mergebot.BuildEvent{1: {
			{Kind: mergebot.BuildJobIntent, Job: "mbb-x-1-a-p1", Role: mergebot.BuildRolePart, Part: 1},
			{Kind: mergebot.BuildResult, Result: "failed", RecordedAt: at},
			{Kind: mergebot.BuildEvidence, Cause: &cause},
		}},
	}
	answer, err := delivery.MergeBotStagingDayForTest(context.Background(), nil, reads, model.Viewer{All: true}, "acme/widgets", at, false)
	if err != nil {
		t.Fatal(err)
	}
	pushes := answer.Stagings[0].Pushes
	if len(pushes) != 1 || len(pushes[0].BaseRuns) != 0 {
		t.Fatalf("a build staging's pushes %+v, want one that names no GitHub base run", pushes)
	}
	data, err := json.Marshal(pushes[0])
	if err != nil {
		t.Fatal(err)
	}
	var answered struct {
		Build struct {
			Result struct {
				BaseRuns []struct {
					Staging string `json:"staging"`
					Push    int    `json:"push"`
				} `json:"base_runs"`
			} `json:"result"`
		} `json:"build"`
	}
	if err := json.Unmarshal(data, &answered); err != nil {
		t.Fatal(err)
	}
	base := answered.Build.Result.BaseRuns
	if len(base) != 1 || base[0].Staging != baseStaging.String() || base[0].Push != 2 {
		t.Fatalf("the push answered %s, which does not name the base build %s/2", data, baseStaging)
	}
}

func TestMergeBotStagingRouteReadsTheLandedMainRunFromItsJournal(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	const repo = "acme/widgets"
	const otherRepo = "acme/other"
	const landedCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const landedBase = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const landedTree = "cccccccccccccccccccccccccccccccccccccccc"
	const stagingBase = "dddddddddddddddddddddddddddddddddddddddd"
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	members := []mergebot.Member{{Number: 7, Head: "pr-head"}}
	staging := stagingDayRow(t, db, repo, day, members)
	noMain := stagingDayRow(t, db, repo, day.Add(time.Minute), nil)
	github := stagingDayRow(t, db, repo, day.Add(2*time.Minute), nil)
	apitest.SeedExec(t, db, "staging awaiting landing", `update merge_bot_stagings
		set tester='build', verdict='passed', started_mode='land', ended_mode='land', ended_at=null, base_sha=$3, tree=$4
		where repo=$1 and id=$2`, repo, staging, stagingBase, landedTree)
	apitest.SeedExec(t, db, "build staging with no main intent", `update merge_bot_stagings set tester='build' where repo=$1 and id=$2`, repo, noMain)
	apitest.SeedExec(t, db, "staged batch push", `insert into merge_bot_staging_pushes
		(repo,staging,n,ref,reason,intended_at,sent_at) values ($1,$2,4,$3,'retry',$4,$4)`,
		repo, staging, "automation/merge-bot-build/"+staging.String()+"/4", day)

	records := mergebotstore.New(db.Pool)
	merge, err := records.IntendMerge(t.Context(), repo, staging, members, stagingBase)
	if err != nil {
		t.Fatal(err)
	}
	if err := records.ConfirmMerge(t.Context(), merge, []mergebot.MergeLayer{{
		Commit: landedCommit, Parent: landedBase, Tree: landedTree, LandedAt: apitest.DatabaseClock(t, db),
	}}, true); err != nil {
		t.Fatal(err)
	}
	events, err := records.BuildEvents(t.Context(), repo, staging, 5)
	if err != nil || len(events) != 1 || events[0].Kind != mergebot.BuildMainIntent ||
		events[0].MainCommit != landedCommit || events[0].MainBase != landedBase || events[0].MainTree != landedTree {
		t.Fatalf("main intent at confirmation = %+v, %v; want %s/5 for %s with parent %s and tree %s",
			events, err, staging, landedCommit, landedBase, landedTree)
	}
	intendedAt := events[0].At.UTC().Format(time.RFC3339Nano)
	if ok, err := records.FinishLanding(t.Context(), repo, staging); err != nil || !ok {
		t.Fatalf("finish the staging's landing: %t, %v", ok, err)
	}
	if events, err := records.BuildEvents(t.Context(), repo, staging, 5); err != nil || len(events) != 1 {
		t.Fatalf("main journal after closing the staging = %+v, %v; want only the confirmation's intent", events, err)
	}

	appendEvent := func(repository string, push int, event mergebot.BuildEvent) {
		t.Helper()
		event.Repo, event.Staging, event.Push = repository, staging, push
		if err := records.AppendBuildEvent(t.Context(), event); err != nil {
			t.Fatalf("write %s to %s/%s/%d: %v", event.Kind, repository, staging, push, err)
		}
	}
	appendEvent(repo, 4, mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "passed"})
	appendEvent(otherRepo, 6, mergebot.BuildEvent{Kind: mergebot.BuildMainIntent, MainCommit: "other-commit", MainBase: landedBase, MainTree: landedTree})
	appendEvent(otherRepo, 5, mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "passed", MainCommit: landedCommit, MainBase: landedBase, MainTree: landedTree})
	appendEvent(repo, 5, mergebot.BuildEvent{Kind: mergebot.BuildJobIntent, Job: "main-part", Role: mergebot.BuildRolePart, Part: 1})

	read := func() map[string]any {
		t.Helper()
		report := botDayJSON(t, handler, "staging", "alice", "repo=Acme/Widgets&day="+day.Format(time.DateOnly))
		rows, ok := report["stagings"].([]any)
		if !ok || len(rows) != 3 {
			t.Fatalf("staging answer = %v, want three rows", report)
		}
		row, empty, old := rows[0].(map[string]any), rows[1].(map[string]any), rows[2].(map[string]any)
		if row["id"] != staging.String() || empty["id"] != noMain.String() || old["id"] != github.String() {
			t.Fatalf("wrong staging rows: %v", rows)
		}
		if none, ok := empty["main_runs"].([]any); !ok || len(none) != 0 {
			t.Fatalf("staging with no main intent answered main_runs = %#v, want []", empty["main_runs"])
		}
		if _, exists := old["main_runs"]; exists {
			t.Fatalf("historical GitHub staging answered main_runs = %#v, want it absent", old["main_runs"])
		}
		pushes := row["pushes"].([]any)
		if len(pushes) != 1 {
			t.Fatalf("staged batch pushes = %v, want only push 4", pushes)
		}
		push := pushes[0].(map[string]any)
		if push["n"] != float64(4) || push["build"].(map[string]any)["result"].(map[string]any)["outcome"] != "passed" {
			t.Fatalf("staged batch lost its own result: %v", push)
		}
		runs, ok := row["main_runs"].([]any)
		if !ok || len(runs) != 1 {
			t.Fatalf("staging answered main_runs = %#v, want exactly one", row["main_runs"])
		}
		run := runs[0].(map[string]any)
		if row["sha"] != "staging-sha" || row["ended_at"] == nil || len(run) != 3 || run["commit"] != landedCommit || run["intended_at"] != intendedAt {
			t.Fatalf("main run = %v, want only commit %s, intended_at %s, and build for the staging that ended at %v",
				run, landedCommit, intendedAt, row["ended_at"])
		}
		return run["build"].(map[string]any)
	}
	if result, exists := read()["result"]; !exists || result != nil {
		t.Fatalf("pending main result = %#v (present = %t), want explicit null", result, exists)
	}

	appendEvent(repo, 5, mergebot.BuildEvent{Kind: mergebot.BuildJobCreated, Job: "main-part", Name: "main-part-created", UID: "main-manager-uid"})
	appendEvent(repo, 5, mergebot.BuildEvent{Kind: mergebot.BuildEvidence, Job: "main-part", Objects: []mergebot.BuildObjectRef{{Name: "bep.json", Generation: 23}}})
	appendEvent(repo, 5, mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "failed",
		MainCommit: landedCommit, MainBase: landedBase, MainTree: landedTree, Cause: &mergebot.Cause{Complete: true}})
	accepted, err := records.MainBuildRunsAt(t.Context(), repo, landedCommit)
	if err != nil || !slices.Equal(accepted, []mergebot.BuildRunRef{{Staging: staging, Push: 5}}) {
		t.Fatalf("the accepted landed-commit runs = %v, %v; want %s/5", accepted, err, staging)
	}

	build := read()
	result, ok := build["result"].(map[string]any)
	if !ok || len(result) != 3 || result["outcome"] != "failed" || result["reason"] != "" || result["recorded_at"] == nil {
		t.Fatalf("main result = %v, want failed with an empty reason and a recorded_at timestamp", build["result"])
	}
	jobs, ok := build["jobs"].([]any)
	if !ok || len(jobs) != 1 {
		t.Fatalf("main run jobs = %v, want one completed part", build["jobs"])
	}
	job := jobs[0].(map[string]any)
	objects := job["objects"].([]any)
	if job["name"] != "main-part-created" || job["manager_uid"] != "main-manager-uid" || job["end"] != "complete" ||
		len(objects) != 1 || objects[0].(map[string]any)["name"] != "bep.json" || objects[0].(map[string]any)["generation"] != float64(23) {
		t.Fatalf("main run lost its job evidence: %v", job)
	}
}

func TestMergeBotStagingDoesNotAcceptAnUnboundMainResult(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	staging := uuid.New()
	const repo = "acme/widgets"
	intent := mergebot.BuildEvent{Repo: repo, Kind: mergebot.BuildMainIntent, Staging: staging, Push: 2, At: at,
		MainCommit: "landed", MainBase: "parent", MainTree: "tree"}
	accepted := mergebot.BuildEvent{Repo: repo, Kind: mergebot.BuildResult, Staging: staging, Push: 2, RecordedAt: at,
		Result: "passed", MainCommit: "landed", MainBase: "parent", MainTree: "tree"}
	wrongParent := accepted
	wrongParent.MainBase = "other-parent"
	wrongTree := accepted
	wrongTree.MainTree = "other-tree"
	wrongTreeIntent := intent
	wrongTreeIntent.MainTree = "other-tree"
	wrongStagingIntent := intent
	wrongStagingIntent.Staging = uuid.New()
	unboundIntent, unboundResult := intent, accepted
	unboundIntent.MainTree, unboundResult.MainTree = "", ""
	lost := accepted
	lost.Result = "none"
	lost.Reason = "main part was lost"
	for _, tc := range []struct {
		name    string
		journal []mergebot.BuildEvent
		subject *mergebot.BuildEvent
		outcome string
		reason  string
	}{
		{name: "result precedes intent", journal: []mergebot.BuildEvent{accepted, intent, accepted}},
		{name: "first result names the wrong parent", journal: []mergebot.BuildEvent{intent, wrongParent, accepted}},
		{name: "first result names the wrong tree", journal: []mergebot.BuildEvent{intent, wrongTree, accepted}},
		{name: "intent names the wrong tree", journal: []mergebot.BuildEvent{wrongTreeIntent, accepted}},
		{name: "intent names another staging", journal: []mergebot.BuildEvent{wrongStagingIntent, accepted}},
		{name: "both records lack the landed tree", journal: []mergebot.BuildEvent{unboundIntent, unboundResult}, subject: &unboundIntent},
		{name: "matching result", journal: []mergebot.BuildEvent{intent, accepted}, outcome: "passed"},
		{name: "terminal without accepted evidence", journal: []mergebot.BuildEvent{intent, lost, accepted}, outcome: "none", reason: "main part was lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := intent
			if tc.subject != nil {
				subject = *tc.subject
			}
			reads := &buildStagingReads{
				stagings:    []mergebot.Staging{{ID: staging, Tester: mergebot.TesterBuild}},
				events:      map[int][]mergebot.BuildEvent{2: tc.journal},
				mainIntents: []mergebot.BuildEvent{subject},
			}
			answer, err := delivery.MergeBotStagingDayForTest(t.Context(), nil, reads, model.Viewer{All: true}, repo, at, false)
			if err != nil {
				t.Fatal(err)
			}
			runs := answer.Stagings[0].MainRuns
			if len(runs) != 1 {
				t.Fatalf("main runs = %v, want the intended run", runs)
			}
			result := runs[0].Build.Result
			if tc.outcome == "" {
				if result != nil {
					t.Fatalf("main result = %+v, want no result", result)
				}
				return
			}
			if result == nil || result.Outcome != tc.outcome || result.Reason != tc.reason || !result.RecordedAt.Equal(at) {
				t.Fatalf("main result = %+v, want outcome %q, reason %q, and recorded_at %s", result, tc.outcome, tc.reason, at)
			}
		})
	}
}

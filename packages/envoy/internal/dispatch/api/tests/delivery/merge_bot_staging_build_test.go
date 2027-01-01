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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
		Ended: []mergebot.BuildContainerEnd{{Name: "test", Message: "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=" + strings.Repeat("a", 64) + "\n"}}}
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

// The staging view shows a run's inventory Job with its role, and the published contract names
// each role that the build-service tester journals a Job with.
func TestMergeBotStagingShowsTheInventoryJob(t *testing.T) {
	t.Parallel()
	events := []mergebot.BuildEvent{
		{Kind: mergebot.BuildJobIntent, Job: "mbb-x-1-a-plan", Token: "t1", Role: mergebot.BuildRolePlan, Arch: "amd64"},
		{Kind: mergebot.BuildJobIntent, Job: "mbb-x-1-a-inventory", Token: "t2", Role: mergebot.BuildRoleInventory, Arch: "amd64"},
		{Kind: mergebot.BuildJobCreated, Job: "mbb-x-1-a-inventory", Name: "mbb-x-1-a-inventory-k2v9q", UID: "uid-i"},
	}
	jobs := delivery.MergeBotBuildRunOfForTest(events, nil).Jobs
	if len(jobs) != 2 || jobs[1].Role != mergebot.BuildRoleInventory || jobs[1].Run != "mbb-x-1-a-inventory" || jobs[1].ManagerUID != "uid-i" {
		t.Fatalf("the run's Jobs project as %+v; want the plan Job and then the inventory Job with its role", jobs)
	}
	// Only MergeBotBuildJobV2 is decoded: an enum of another schema can hold numbers.
	var document struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(testserver.RenderOpenAPI(t, core.ApiV2ForTest), &document); err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(document.Components.Schemas["MergeBotBuildJobV2"], &schema); err != nil {
		t.Fatalf("the contract's MergeBotBuildJobV2: %v", err)
	}
	roles := schema.Properties["role"].Enum
	if want := []string{mergebot.BuildRolePlan, mergebot.BuildRoleInventory, mergebot.BuildRolePart}; !slices.Equal(roles, want) {
		t.Fatalf("the contract's MergeBotBuildJobV2 roles = %v, want %v", roles, want)
	}
}

// TestMergeBotStagingShowsAHeldBuildRun: a build run shows held, with the count of the tester's
// running part Jobs, the cap and the parts left, from its last parts_held event until a later part
// Job's intent or the run's result.
func TestMergeBotStagingShowsAHeldBuildRun(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	plan := mergebot.BuildEvent{Kind: mergebot.BuildJobIntent, Job: "plan", Token: "t", Role: mergebot.BuildRolePlan, Arch: "amd64"}
	held := mergebot.BuildEvent{Kind: mergebot.BuildPartsHeld, Running: 2, MaxRunningParts: 2, Waiting: 2, RecordedAt: at}
	part := mergebot.BuildEvent{Kind: mergebot.BuildJobIntent, Job: "part-1", Token: "t1", Role: mergebot.BuildRolePart, Part: 1, Arch: "amd64"}
	later := held
	later.Waiting, later.RecordedAt = 1, at.Add(time.Minute)
	result := mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "none", Reason: "the staging ended", RecordedAt: at.Add(time.Hour)}
	for _, row := range []struct {
		name   string
		events []mergebot.BuildEvent
		want   string
	}{
		{"held", []mergebot.BuildEvent{plan, held}, `"held":{"at":"2026-12-31T12:00:00Z","running":2,"max_running_parts":2,"waiting":2}`},
		{"a part sent after the hold", []mergebot.BuildEvent{plan, held, part}, ""},
		{"held again after a part", []mergebot.BuildEvent{plan, held, part, later}, `"held":{"at":"2026-12-31T12:01:00Z","running":2,"max_running_parts":2,"waiting":1}`},
		{"a result after the hold", []mergebot.BuildEvent{plan, held, result}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			data, err := json.Marshal(delivery.MergeBotBuildRunOfForTest(row.events, nil))
			if err != nil {
				t.Fatal(err)
			}
			if row.want == "" && strings.Contains(string(data), `"held"`) || row.want != "" && !strings.Contains(string(data), row.want) {
				t.Fatalf("the run projects as %s; want %q in it (none where empty)", data, row.want)
			}
		})
	}
}

// TestMergeBotStagingShowsADeletedJobAsDeleted: a Job that the tester deleted before it ended has
// the end deleted. A Job that it deleted and that is lost, also deleted past its deadline before
// the loss, stays lost.
func TestMergeBotStagingShowsADeletedJobAsDeleted(t *testing.T) {
	t.Parallel()
	intent := mergebot.BuildEvent{Kind: mergebot.BuildJobIntent, Job: "part-1", Token: "t1", Role: mergebot.BuildRolePart, Part: 1, Arch: "amd64"}
	created := mergebot.BuildEvent{Kind: mergebot.BuildJobCreated, Job: "part-1", Name: "part-1-x", UID: "uid-m"}
	deleted := mergebot.BuildEvent{Kind: mergebot.BuildJobDeleted, Job: "part-1", Name: "part-1-x", UID: "uid-m"}
	lost := mergebot.BuildEvent{Kind: mergebot.BuildJobLost, Job: "part-1", Reason: "the Job had no terminal condition 5m0s after its deadline"}
	refused := mergebot.BuildEvent{Kind: mergebot.BuildJobRefused, Job: "part-1", Reason: `the manager placed the Job on cluster "elsewhere"`}
	for _, row := range []struct {
		name        string
		events      []mergebot.BuildEvent
		end, reason string
	}{
		{"deleted", []mergebot.BuildEvent{intent, created, deleted}, "deleted", ""},
		{"deleted past its deadline, then lost", []mergebot.BuildEvent{intent, created, deleted, lost}, "lost", lost.Reason},
		{"lost, then deleted by the run's end", []mergebot.BuildEvent{intent, created, lost, deleted}, "lost", lost.Reason},
		{"refused, then deleted", []mergebot.BuildEvent{intent, created, refused, deleted}, "lost", refused.Reason},
		{"not deleted", []mergebot.BuildEvent{intent, created}, "running", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if job := delivery.MergeBotBuildRunOfForTest(row.events, nil).Jobs[0]; job.End != row.end || job.LostReason != row.reason {
				t.Fatalf("the Job projects as %+v; want the end %q and the reason %q", job, row.end, row.reason)
			}
		})
	}
}

// TestMergeBotStagingLeavesHeldOutOnceTheStagingEnded: a staging that ends while its run holds
// parts back writes no result for that run, and the tester deletes the run's Jobs that have not
// ended. The view leaves held out of the run once the staging has ended, and shows each Job that
// the tester deleted with the end deleted. A staging that has not ended still shows held.
func TestMergeBotStagingLeavesHeldOutOnceTheStagingEnded(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	held := []mergebot.BuildEvent{
		{Kind: mergebot.BuildJobIntent, Job: "plan", Token: "t0", Role: mergebot.BuildRolePlan, Arch: "amd64"},
		{Kind: mergebot.BuildJobCreated, Job: "plan", Name: "plan-x", UID: "uid-0"},
		{Kind: mergebot.BuildEvidence, Job: "plan", Digest: strings.Repeat("a", 64)},
		{Kind: mergebot.BuildJobIntent, Job: "part-1", Token: "t1", Role: mergebot.BuildRolePart, Part: 1, Arch: "amd64"},
		{Kind: mergebot.BuildJobCreated, Job: "part-1", Name: "part-1-x", UID: "uid-1"},
		{Kind: mergebot.BuildJobIntent, Job: "part-2", Token: "t2", Role: mergebot.BuildRolePart, Part: 2, Arch: "amd64"},
		{Kind: mergebot.BuildJobCreated, Job: "part-2", Name: "part-2-x", UID: "uid-2"},
		{Kind: mergebot.BuildPartsHeld, Running: 2, MaxRunningParts: 2, Waiting: 3, RecordedAt: at},
	}
	retired := append(slices.Clone(held),
		mergebot.BuildEvent{Kind: mergebot.BuildJobDeleted, Job: "part-1", Name: "part-1-x", UID: "uid-1"},
		mergebot.BuildEvent{Kind: mergebot.BuildJobDeleted, Job: "part-2", Name: "part-2-x", UID: "uid-2"})
	reads := &buildStagingReads{
		stagings: []mergebot.Staging{
			{ID: uuid.New(), Tester: mergebot.TesterBuild, StartedAt: at, Pushes: []mergebot.StagingPush{{N: 1, IntendedAt: at}}},
			{ID: uuid.New(), Tester: mergebot.TesterBuild, StartedAt: at, EndedAt: at.Add(time.Hour), Pushes: []mergebot.StagingPush{{N: 2, IntendedAt: at}}},
		},
		events: map[int][]mergebot.BuildEvent{1: held, 2: retired},
	}
	answer, err := delivery.MergeBotStagingDayForTest(context.Background(), nil, reads, model.Viewer{All: true}, "acme/widgets", at, false)
	if err != nil {
		t.Fatal(err)
	}
	live, ended := answer.Stagings[0].Pushes[0].Build, answer.Stagings[1].Pushes[0].Build
	if live == nil || live.Held == nil || live.Held.Waiting != 3 || answer.Stagings[0].EndedAt != nil {
		t.Fatalf("the run of the staging that has not ended projects as %+v; want held with 3 parts waiting", live)
	}
	data, err := json.Marshal(ended)
	if err != nil {
		t.Fatal(err)
	}
	if ended == nil || answer.Stagings[1].EndedAt == nil || strings.Contains(string(data), `"held"`) {
		t.Fatalf("the run of the ended staging projects as %s; want no held", data)
	}
	var ends []string
	for _, job := range ended.Jobs {
		ends = append(ends, job.Run+" "+job.End)
	}
	if want := []string{"plan complete", "part-1 deleted", "part-2 deleted"}; !slices.Equal(ends, want) {
		t.Fatalf("the ended staging's Jobs end %q; want %q", ends, want)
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
	appendEvent(repo, 5, mergebot.BuildEvent{Kind: mergebot.BuildResult, Result: "failed", Bound: true,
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

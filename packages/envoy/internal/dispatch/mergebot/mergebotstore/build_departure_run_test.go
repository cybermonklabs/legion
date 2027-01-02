package mergebotstore_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A member that the build of a staging tested by the build service left out was in no commit of
// the staging, so its untold departure names no build push, also after the build service runs
// the commit of the others. A member of that commit that leaves at the staging's end names the
// push whose build job was created, as before.
func TestUntoldDepartureOfAMemberTheBuildLeftOutNamesNoBuildPush(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	st := mergebotstore.New(database.Pool)
	members := []mergebot.Member{{Number: 1, Head: "one"}, {Number: 2, Head: "two", Lower: 1}, {Number: 3, Head: "three"}}
	staging := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: members, StartedMode: mergebot.ModeLand, Tester: mergebot.TesterBuild}
	if ok, err := st.StartStaging(ctx, staging, nil); err != nil || !ok {
		t.Fatalf("start = %t, %v", ok, err)
	}
	left := []mergebot.StagingLeft{
		{Repo: staging.Repo, Staging: staging.ID, Number: 1, Head: "one", Reason: mergebot.LeftConflict, Test: "a.txt"},
		{Repo: staging.Repo, Staging: staging.ID, Number: 2, Head: "two", Reason: mergebot.LeftLayerBelow, Test: "#1", Named: []int{1}},
	}
	if ok, err := st.RecordStagingBuild(ctx, staging.Repo, staging.ID, "sha", "tree", []string{"sha"}, left...); err != nil || !ok {
		t.Fatalf("build = %t, %v", ok, err)
	}
	push := mergebot.StagingPush{N: 1, Ref: "automation/merge-bot-build/" + staging.ID.String() + "/1", Reason: mergebot.PushFirst}
	if ok, err := st.IntendPush(ctx, staging.Repo, staging.ID, 0, 0, push); err != nil || !ok {
		t.Fatalf("intend push = %t, %v", ok, err)
	}
	if ok, err := st.MarkPushSent(ctx, staging.Repo, staging.ID, 1); err != nil || !ok {
		t.Fatalf("mark push sent = %t, %v", ok, err)
	}
	intent := mergebot.BuildEvent{Repo: staging.Repo, Staging: staging.ID, Push: 1, Kind: mergebot.BuildJobIntent, Job: "plan", Token: "token", Role: mergebot.BuildRolePlan}
	if err := st.AppendBuildEvent(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendBuildEvent(ctx, mergebot.BuildEvent{Repo: staging.Repo, Staging: staging.ID, Push: 1, Kind: mergebot.BuildJobCreated, Job: intent.Job, Name: "plan-1", UID: "uid"}); err != nil {
		t.Fatal(err)
	}
	failed := mergebot.StagingLeft{Repo: staging.Repo, Staging: staging.ID, Number: 3, Head: "three", Reason: mergebot.LeftOwnFailure, Test: "//pkg:x_test"}
	if ok, err := st.EndStaging(ctx, staging.Repo, staging.ID, 1, 0, mergebot.StagingLeaves, []mergebot.StagingLeft{failed}, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatalf("end = %t, %v", ok, err)
	}
	pending, err := st.UntoldLeft(ctx, staging.Repo, 10)
	if err != nil {
		t.Fatal(err)
	}
	pushes := map[int]int{}
	for _, l := range pending {
		pushes[l.Number] = l.BuildPush
	}
	if want := map[int]int{1: 0, 2: 0, 3: 1}; len(pending) != 3 || pushes[1] != want[1] || pushes[2] != want[2] || pushes[3] != want[3] {
		t.Fatalf("untold departures = %+v; want build pushes %v by number", pending, want)
	}
}

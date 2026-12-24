//go:build e2e

package mergebotstore_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestDriveTypedQueueEvents(t *testing.T) {
	dsn, a, b := os.Getenv("LEGION_E2E_QUEUE_DATABASE"), os.Getenv("LEGION_E2E_QUEUE_ISSUE_A"), os.Getenv("LEGION_E2E_QUEUE_ISSUE_B")
	if dsn == "" || a == "" || b == "" {
		t.Skip("the Dispatch typed-events rig supplies its database and two issue keys")
	}
	ctx := t.Context()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Pool.Close)
	s := mergebotstore.New(db.Pool)
	const repo = "example/project"
	first := mergebot.Member{Number: 91, Head: strings.Repeat("a", 40), Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: a, Project: "LEGION"}}
	second := mergebot.Member{Number: 92, Head: strings.Repeat("b", 40), Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: b, Project: "LEGION"}}
	refused := group(t, db.Pool, repo, time.Now().UTC())
	refused.Members, refused.Mode = nil, mergebot.ModeLand
	refused.LeftOut = []mergebot.LeftOut{
		{Number: first.Number, Head: first.Head, Rank: first.Rank, Reason: mergebot.LeftOutIssueResultsNotPassed, Failing: []string{"first-only"}},
		{Number: second.Number, Head: second.Head, Rank: second.Rank, Reason: mergebot.LeftOutIssueResultsNotPassed, Failing: []string{"foreign-only"},
			Refusals: []mergebot.CheckRefusal{{CheckID: "foreign-only", Reason: "revision did not pass", RequestID: "00000000-0000-4000-8000-000000000092"}}},
	}
	record(t, s, refused)
	g := group(t, db.Pool, repo, time.Now().UTC())
	g.Members, g.LeftOut, g.Mode = []mergebot.Member{first, second}, nil, mergebot.ModeLand
	record(t, s, g)
	staging := mergebot.Staging{Repo: repo, ID: newID(t), Group: g.ID, BaseSHA: g.BaseSHA, Members: g.Members, StartedMode: mergebot.ModeLand}
	ok := func(result bool, err error) {
		t.Helper()
		if err != nil || !result {
			t.Fatalf("staging step: %t, %v", result, err)
		}
	}
	ok(s.StartStaging(ctx, staging, nil))
	sha := strings.Repeat("d", 40)
	ok(s.RecordStagingBuild(ctx, repo, staging.ID, sha, "tree", []string{first.Head, sha}))
	ok(s.IntendPush(ctx, repo, staging.ID, 0, 0, mergebot.StagingPush{N: 1, Ref: "automation/merge-bot/" + staging.ID.String() + "/1", Reason: mergebot.PushFirst}))
	ok(s.MarkPushSent(ctx, repo, staging.ID, 1))
	ok(s.RecordStagingRun(ctx, repo, staging.ID, 1, 101))
	ok(s.EndStaging(ctx, repo, staging.ID, 1, 101, mergebot.StagingSplits, nil, nil, mergebot.ModeLand))
	if err := s.RecordOutcomes(ctx, []mergebot.Outcome{
		{Repo: repo, Number: first.Number, Head: first.Head, Kind: mergebot.OutcomeLeftOther, At: time.Now().UTC()},
		{Repo: repo, Number: second.Number, Head: second.Head, Kind: mergebot.OutcomeLeftOther, At: time.Now().UTC()},
	}); err != nil {
		t.Fatal(err)
	}
}

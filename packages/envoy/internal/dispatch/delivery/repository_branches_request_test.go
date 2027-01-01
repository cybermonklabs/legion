package delivery

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestABranchThatARequestRecordsMovesTheOrderOfAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	broker := events.NewBroker()
	landed, joined := seedHeadIssue(t, ctx, pool, 92), seedHeadIssue(t, ctx, pool, 93)
	if _, err := pool.Exec(ctx, `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
			language sql immutable parallel safe as $$ select true $$;
		insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'alice', 'private');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('PRIV-1', 'PRIV', 1, 'Hidden', 'todo', '{"kind":"user","id":"alice"}', 'a')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ('PRIV-1', 'blocked_by', $1)`, joined); err != nil {
		t.Fatal(err)
	}
	target, source := attributedHeadRow(192, &landed, sourceBranch), attributedHeadRow(193, &joined, sourceBranch)
	source.HeadSHA = "6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b"
	target.State, target.MergeCommitSHA = "merged", finalizedMerge
	source.State, source.MergeCommitSHA = "merged", target.HeadSHA
	for _, head := range []PullRequestHead{target, source} {
		if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
			t.Fatal(err)
		}
	}
	type hiddenProject struct{ Revision, Notices int64 }
	readHidden := func() hiddenProject {
		t.Helper()
		var read hiddenProject
		if err := pool.QueryRow(ctx, `select `+store.StoredProjectRankRevision("'PRIV'")+`,
			(select count(*) from events where issue_key = 'PRIV-1' and type = $1)`, model.IssueEligibilityChangedEventType).Scan(&read.Revision, &read.Notices); err != nil {
			t.Fatal(err)
		}
		return read
	}
	before := readHidden()
	requests := storetest.Request(t, &store.Store{Pool: pool}).Pool
	outsider := store.WithViewer(ctx, store.Viewer{Person: "bob", Sees: []string{deliveryProject}, Open: true})
	var visible int
	if err := requests.QueryRow(outsider, `select count(*) from issues where project_key = 'PRIV'`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("the request sees %d issues of the private project: %v, want none", visible, err)
	}
	if err := recordRepositoryBranch(outsider, requests, broker, target.Repo, "main", time.Now()); err != nil {
		t.Fatalf("record the default branch as a request: %v", err)
	}
	if found := finalizedPayloads(t, ctx, pool, landed); len(found) != 2 || found[0].Protected || !found[1].Protected {
		t.Fatalf("the branch left %+v, want one correction to a protected merge", found)
	}
	if after := readHidden(); after.Notices != before.Notices+1 || after.Revision <= before.Revision {
		t.Errorf("the hidden issue that waits for the joined merge has %d notices and its project's order revision %d, want one more than %d and a later one than %d",
			after.Notices, after.Revision, before.Notices, before.Revision)
	}
}

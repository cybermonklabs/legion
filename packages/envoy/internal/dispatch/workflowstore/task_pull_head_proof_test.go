package workflowstore

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A renamed repository leaves two rows of one pull request. The row under the old name says that the head repository is
// gone, and the row under the new name says nothing of it, so the answer for the new name comes from the old one.
func TestTheLossOfAHeadRepositoryCountsUnderEachNameOfThePullRequest(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	const oldName, newName = "team/build", "team/renamed"
	const repositoryID = 10
	for i, tc := range []struct {
		name, change string
		lost         bool
	}{
		{name: "the same observation", lost: true},
		{name: "another number", change: `update pull_request_heads set number = number + 1000 where number = $1 and repo = 'team/build'`},
		{name: "another pull request", change: `update pull_request_heads set pull_request_id = 999, verified_repository_pull_request_id = 999
			where number = $1 and repo = 'team/build'`},
		{name: "another repository", change: `update pull_request_heads set pull_repository_id = 999, verified_repository_pull_repository_id = 999
			where number = $1 and repo = 'team/build'`},
		{name: "another head", change: `update pull_request_heads set head_sha = 'before', verified_repository_head_sha = 'before'
			where number = $1 and repo = 'team/build'`},
		{name: "another event", change: `update pull_request_heads set event_at = event_at - interval '1 minute',
			verified_repository_event_at = event_at - interval '1 minute' where number = $1 and repo = 'team/build'`},
		{name: "no time of an event", change: `update pull_request_heads set event_at = null, verified_repository_event_at = null where number = $1`},
		{name: "a loss read at another head", change: `update pull_request_heads set verified_repository_head_sha = 'before'
			where number = $1 and repo = 'team/build'`},
		{name: "a head repository that is there", change: `update pull_request_heads set verified_head_repository = repo
			where number = $1 and repo = 'team/build'`},
	} {
		number := i + 1
		exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at, checked_at, pull_repository_id, pull_request_id,
				verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
				verified_repository_pull_repository_id, verified_repository_pull_request_id)
			values ($1, $3, 'head', 'open', $4, $4, $5, $6, '', 'head', $4, $5, $6), ($2, $3, 'head', 'open', $4, $4, $5, $6, null, null, null, null, null)`,
			oldName, newName, number, minute(1), repositoryID, 100+number)
		if tc.change != "" {
			exec(tc.change, number)
		}
		head, err := ReadTaskPullHead(ctx, pool, newName, number)
		if err != nil {
			t.Fatal(err)
		}
		if head.Repository != newName || head.Head != "head" {
			t.Fatalf("%s: read %+v, want the row under the new name", tc.name, head)
		}
		if lost := head.InRepository != nil && !*head.InRepository; lost != tc.lost || head.InRepository != nil && *head.InRepository {
			t.Errorf("%s: the row under the old name makes the head repository of the new one lost: %t (known: %t), want %t and nothing else known",
				tc.name, lost, head.InRepository != nil, tc.lost)
		}
	}
}

func TestAPullRequestsHeadReadsNoOtherPullRequest(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, state, event_at, checked_at, pull_repository_id, pull_request_id)
			select 'team/build', n, 'head-' || n, 'open', now(), now(), 10, 100 + n from generate_series(1, 3000) n`,
		`analyze pull_request_heads`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	recorded := &explaintest.RecordedTx{Tx: tx}
	byName, err := ReadTaskPullHead(ctx, recorded, "team/build", 7)
	if err != nil || byName.Head != "head-7" {
		t.Fatalf("the head by its name is %+v, %v, want head-7", byName, err)
	}
	byID, err := ReadTaskPullHeadByID(ctx, recorded, "team/build", 7, 10, 107)
	if err != nil || byID.Head != "head-7" {
		t.Fatalf("the head by GitHub's ids is %+v, %v, want head-7", byID, err)
	}
	if len(recorded.Sent) != 2 {
		t.Fatalf("the two reads sent %d statements, want one each", len(recorded.Sent))
	}
	for i, name := range []string{"by name", "by GitHub's ids"} {
		for _, mode := range explaintest.PlanCacheModes {
			t.Run(fmt.Sprint(name, "/", mode), func(t *testing.T) {
				plan := explaintest.ExplainBuffered(t, ctx, tx, recorded.Sent[i], mode, "json")
				if whole := explaintest.ScansWithoutIndexCondOf(t, plan, "pull_request_heads"); len(whole) != 0 {
					t.Errorf("the read of one head reads every row of pull_request_heads at %q", whole)
				}
				if keyed := explaintest.IndexScans(t, plan); len(keyed) == 0 {
					t.Error("the plan reads no index, so it shows nothing about the rows that the read visits")
				}
			})
		}
	}
}

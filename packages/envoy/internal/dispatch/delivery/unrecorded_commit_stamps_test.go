package delivery

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recordedCommit is what a stamp asks of each commit that a stored pull request has.
const recordedCommit = "where not exists (select from public.pull_request_item_heads"

// readUnrecordedCommits lets the stamp of each table give a row of a commit that no item records yet as read.
func readUnrecordedCommits(t *testing.T, ctx context.Context, pool *store.Pool, tables ...string) {
	t.Helper()
	for _, table := range tables {
		var held string
		if err := pool.QueryRow(ctx, `select pg_get_functiondef(($1 || '_row_security_stamp()')::regprocedure)`, "public."+table).Scan(&held); err != nil || !strings.Contains(held, recordedCommit) {
			t.Fatalf("the stamp of %s asks whether a commit is recorded: %t, %v", table, strings.Contains(held, recordedCommit), err)
		}
		claimMarkExec(t, pool, strings.ReplaceAll(held, recordedCommit, strings.Replace(recordedCommit, "where", "where false and", 1)))
	}
}

// unsettledClaims is the condition under which the stamp of a head or a delivery row leaves it to a reader of every project.
const unsettledClaims = "t.item_claims_unread is not false"

// refreshWhole also reads the commits, which a refresh leaves unread where the title names the issue. HIDE names the
// repository, so while a word is unread nobody without HIDE sees the pull request.
func (r *itemProtectionRig) refreshWhole(t *testing.T, fake *fakeGitHub, number int) {
	t.Helper()
	r.refresh(t, fake, number)
	reconcile := NewReconcile(r.pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.readsEveryWord = true
	if err := reconcile.readObservedItemClaims(r.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls)); err != nil {
		t.Fatalf("read every word of #%d: %v", number, err)
	}
}

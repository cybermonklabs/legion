package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestItemClaimMarkOnlyLinkCommitsWhileItemChildAndGrandchildAreHeld(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, sql string }{
		{"item", `select from pull_request_items where repo = 'acme/gadgets' and number = 906 for update`},
		{"child", `select from delivery_runs where repo = 'acme/gadgets' and run_id = 906 for update`},
		{"grandchild", `select from delivery_run_jobs where repo = 'acme/gadgets' and run_id = 906 for update`},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source)
				values ($1,906,'held-closure','work','main','open',$2,'external_link')`, gadgetsRepo, rig.own)
			database := &store.Store{Pool: rig.pool}
			if err := database.SettleItemClaimMarks(rig.ctx, ""); err != nil {
				t.Fatal(err)
			}
			rig.recordRun(t, 906)
			holder, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			claimMarkExec(t, holder, held.sql)
			writer, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			written := make(chan error, 1)
			go func() {
				_, err := writer.Exec(rig.ctx, `insert into issue_external_links(issue_key,url,kind)
					values ($1,'https://github.com/acme/gadgets/pull/906/files','url')`, hiddenIssue)
				if err == nil {
					err = writer.Commit(rig.ctx)
				}
				written <- err
			}()
			if err := testwait.Receive(t, "the link to commit without acquiring a held "+held.name, written); err != nil {
				t.Fatal(err)
			}
			if n := claimMarkCount(t, rig.pool); n == 0 {
				t.Fatal("the unmarked link committed without a repair mark")
			}
			if err := holder.Rollback(rig.ctx); err != nil {
				t.Fatal(err)
			}
			if err := database.SettleItemClaimMarks(rig.ctx, ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestItemClaimMarkedWriterConsumesVisibleMarksInItsTransaction(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	claimMarkExec(t, rig.pool, `insert into pull_request_item_claim_marks(repo,number,head_sha,head_ref,own_issue_keys)
		values ('acme/gadgets',907,'earlier-head','earlier-branch',array['HIDE-1'])`)
	head := PullRequestHead{Repo: gadgetsRepo, Number: 907, HeadSHA: "current-head", HeadRef: "work", BaseRef: "main",
		State: "open", IssueKey: &rig.own, AttributionSource: "branch", AttributionComplete: true}
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, head); err != nil {
		t.Fatal(err)
	}
	var marks int
	var retained bool
	if err := rig.pool.QueryRow(rig.ctx, `select
		(select count(*) from pull_request_item_claim_marks where repo=$1 and number=907),
		exists(select from pull_request_item_heads where repo=$1 and number=907 and head_sha='earlier-head')`, gadgetsRepo).Scan(&marks, &retained); err != nil || marks != 0 || !retained {
		t.Fatalf("same-transaction visible marks=%d retained earlier head=%t error=%v", marks, retained, err)
	}
}

package embedqueue

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// planBindingWindowsPass names, in release_pass_receipts, the one marking of the documents whose
// windows were built before a plan task's binding values were cut from them.
const planBindingWindowsPass = "embedding-plan-binding-windows"

// markPlanBindingDocuments marks owed their windows the documents that have a window showing a
// plan task, so the window arm writes them again from the cut Markdown. A block holding a plan
// task opens with it, so a document whose opening line was cut across windows shows it in the
// first. A document indexed at no version is left alone: its next block index marks it, and the
// arm then writes its windows from cut text.
const markPlanBindingDocuments = `
	update document_block_versions v set windows_owed_at = pg_catalog.now()
	  from (
	    select distinct pg_catalog.split_part(e.id, '#', 1) as artifact_id
	      from embeddings e
	     where e.kind = 'document_block'
	       and pg_catalog.strpos(e.text_snapshot, ':::plan_task{') > 0
	  ) held
	 where v.artifact_id::text = held.artifact_id and v.windows_owed_at is null and v.version is not null`

// markPlanBindingWindows runs markPlanBindingDocuments once for a deployment, when every live
// server process serves build. Before that a server of the release before can still write a window
// from raw Markdown, and embeddings_enqueue_window, which sees one window at a time, cuts nothing
// from a window holding part of an opening line. The receipt is written first, so a second server that
// runs the pass at the same time waits for the first one's commit and marks nothing. A failure is
// logged and not answered, so it holds back no other step of the coverage pass, which calls this
// again at its next turn.
func markPlanBindingWindows(ctx context.Context, database *store.Store, build string) {
	if err := markPlanBindingWindowsOnce(ctx, database, build); err != nil && ctx.Err() == nil {
		slog.Error("dispatch embedqueue: marking the documents whose windows show a plan task failed; it runs again later", "error", err)
	}
}

func markPlanBindingWindowsOnce(ctx context.Context, database *store.Store, build string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the marking of plan binding windows: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var done bool
	if err := tx.QueryRow(ctx, `select exists (select from release_pass_receipts where pass = $1)`, planBindingWindowsPass).Scan(&done); err != nil {
		return fmt.Errorf("read whether the plan binding windows were marked: %w", err)
	}
	if done {
		return nil
	}
	agreed, err := processes.EveryLiveServes(ctx, tx, build)
	if err != nil || !agreed {
		return err
	}
	receipt, err := tx.Exec(ctx, `insert into release_pass_receipts (pass, build) values ($1, $2) on conflict do nothing`, planBindingWindowsPass, build)
	if err != nil {
		return fmt.Errorf("record the marking of plan binding windows: %w", err)
	}
	if receipt.RowsAffected() == 0 {
		return nil
	}
	marked, err := tx.Exec(ctx, markPlanBindingDocuments)
	if err != nil {
		return fmt.Errorf("mark the documents whose windows show a plan task: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the marking of plan binding windows: %w", err)
	}
	slog.Info("dispatch embedqueue: marked the documents whose windows show a plan task, to be written again", "documents", marked.RowsAffected())
	return nil
}

package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const ciRepairOutboxVersion = 20261228075538

// The down file of 20261228075538 gives back a lease of its own to the claim of an answer that a
// writer of the release that stores answers commits while the file runs, so the release before,
// which knows no stored answers, can release the claim once the lease lapses. The writer's
// transaction stores an answer in ci_repair_outbox and ends its claim's lease (claimed_at
// 'infinity'), and has not committed when the down file starts; once the down file waits on a lock
// the writer holds, the writer commits. The claim then holds a lease of its own (lease_through its
// claimed_through). The control: a down file that takes no lock on ci_repair_outbox before it
// restores the leases reads the table before the writer's commit and drops it after, which leaves
// the claim at 'infinity' with its answer gone.
func TestTheCIRepairOutboxDownFileRestoresTheLeaseOfAnAnswerStoredWhileItRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, ciRepairOutboxVersion)
	execFixture(t, ctx, store, "insert a claimed receipt", `insert into ci_receipt_debts (repo, repository_id, head_sha, kind,
		object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream,
		claimed_through, claimed_at, lease_through)
		values ('acme/app', 1, 'abc123', 'check_run', 7, '', 0, 'delivery-1', 100, 5, now(), 6, 'copies', 5, now(), 5)`)
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.WithoutCancel(ctx))
	if _, err := writer.Exec(ctx, `insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind,
		object_id, context, attempt, stream_epoch, raw_stream, claimed_through, notification_epoch)
		values ('repair:check_run:acme/app:7:1', 'notifications.github.acme.app.ci.repair', convert_to('{}', 'UTF8'),
			'acme/app', 'abc123', 'check_run', 7, '', 0, 100, 'copies', 5, 200)`); err != nil {
		t.Fatalf("store the answer: %v", err)
	}
	if _, err := writer.Exec(ctx, `update ci_receipt_debts set claimed_at = 'infinity' where delivery_guid = 'delivery-1'`); err != nil {
		t.Fatalf("end the claim's lease: %v", err)
	}
	down, err := migrationFiles.ReadFile("migrations/20261228075538_ci_repair_outbox.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() {
		_, err := store.Pool.Exec(ctx, string(down))
		ran <- err
	}()
	testwait.Eventually(t, "the down file waits on a lock the writer holds", func() bool {
		var waiting bool
		err := store.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waiting)
		return err == nil && waiting
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := testwait.Receive(t, "the down file", ran); err != nil {
		t.Fatalf("run the down file: %v", err)
	}
	var leased bool
	if err := store.Pool.QueryRow(ctx, `select claimed_at < 'infinity' and lease_through = claimed_through
		from ci_receipt_debts where delivery_guid = 'delivery-1'`).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if !leased {
		t.Errorf("after the down file the claim of the answer the writer committed while it ran holds no lease of its own," +
			" with its answer dropped; want a lease, so the release before releases the claim once it lapses")
	}
}

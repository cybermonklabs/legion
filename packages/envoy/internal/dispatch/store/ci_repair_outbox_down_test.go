package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const ciRepairOutboxVersion = 20261229043658

// The down file of 20261229043658 ends, 30 minutes after it was stored at the latest, the lease of
// the claim of an answer that a writer of the release that stores answers commits while the file
// runs, so the release before, which knows no stored answers, reads the object again soon. The
// writer locks the claim's key row first, as storeAnswers does; the down file then starts and waits
// on the lock of ci_receipt_repairs, which the writer holds. Only then does the writer store an answer
// in ci_repair_outbox and hold the claim for a day, and commit. The claim's lease then ends within 31
// minutes, it names no stored answer, and the table is gone. The control: a down file that only drops
// the table leaves the claim held for a day; one that takes no lock runs to its end while the writer
// holds the key row; one that locks ci_repair_outbox before ci_receipt_repairs holds the table the
// writer then needs, and one of the two fails on the deadlock.
func TestTheCIRepairOutboxDownFileEndsTheLeaseOfAnAnswerStoredWhileItRuns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, ciRepairOutboxVersion)
	key := `raw_stream = 'copies' and stream_epoch = 100 and repo = 'acme/app' and kind = 'check_run' and object_id = 7
		and context = '' and attempt = 0 and head_key = ''`
	execFixture(t, ctx, store, "insert a claim", `insert into ci_receipt_repairs (raw_stream, stream_epoch, repo, kind,
		object_id, context, attempt, head_key, claim_gen, claim_through, claim_until)
		values ('copies', 100, 'acme/app', 'check_run', 7, '', 0, '', 3, 5, clock_timestamp() + interval '30 minutes')`)
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.WithoutCancel(ctx))
	if _, err := writer.Exec(ctx, `insert into ci_receipt_repairs (raw_stream, stream_epoch, repo, kind, object_id, context,
			attempt, head_key) values ('copies', 100, 'acme/app', 'check_run', 7, '', 0, '') on conflict do nothing`); err != nil {
		t.Fatalf("take the key row: %v", err)
	}
	if _, err := writer.Exec(ctx, `select 1 from ci_receipt_repairs where `+key+` for update`); err != nil {
		t.Fatalf("lock the key row: %v", err)
	}
	down, err := migrationFiles.ReadFile("migrations/20261229043658_ci_repair_outbox.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() {
		_, err := store.Pool.Exec(ctx, string(down))
		ran <- err
	}()
	var early error
	ended := false
	testwait.Eventually(t, "the down file to wait on the lock of ci_receipt_repairs the writer holds", func() bool {
		select {
		case early = <-ran:
			ended = true
			return true
		default:
		}
		var waiting bool
		err := store.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks where not granted
			and database = (select oid from pg_database where datname = current_database())
			and relation = 'ci_receipt_repairs'::regclass)`).Scan(&waiting)
		return err == nil && waiting
	})
	if ended {
		t.Fatalf("the down file ran to its end (%v) while the writer held the claim's key row: it waited on no lock the writer holds",
			early)
	}
	if _, err := writer.Exec(ctx, `insert into ci_repair_outbox (message_id, subject, answer, raw_stream, stream_epoch, repo,
			head_sha, head_key, kind, object_id, context, attempt, claim_gen, boundary, effect, notification_epoch)
		values ('repair:check_run:acme/app:7:1', 'notifications.github.acme.app.ci.repair', convert_to('{}', 'UTF8'),
			'copies', 100, 'acme/app', 'abc123', '', 'check_run', 7, '', 0, 3, 5, 'keep', 200)`); err != nil {
		t.Fatalf("store the answer while the down file waits: %v", err)
	}
	if _, err := writer.Exec(ctx, `update ci_receipt_repairs set answer_stored_at = clock_timestamp(),
		claim_until = clock_timestamp() + interval '24 hours' where `+key+` and claim_gen = 3`); err != nil {
		t.Fatalf("hold the claim for a day: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := testwait.Receive(t, "the down file", ran); err != nil {
		t.Fatalf("run the down file: %v", err)
	}
	var ends, dropped bool
	if err := store.Pool.QueryRow(ctx, `select claim_until < clock_timestamp() + interval '31 minutes'
			and answer_stored_at is null and claim_through = 5, to_regclass('public.ci_repair_outbox') is null
		from ci_receipt_repairs where `+key).Scan(&ends, &dropped); err != nil {
		t.Fatal(err)
	}
	if !ends || !dropped {
		t.Errorf("after the down file the claim of the answer the writer committed while it ran ends within 31 minutes"+
			" with no stored answer: %t, and the table is dropped: %t; want both, so the release before reads the object"+
			" again", ends, dropped)
	}
}

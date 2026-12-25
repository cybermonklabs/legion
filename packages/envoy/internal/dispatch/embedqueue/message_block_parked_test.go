package embedqueue

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// auditMessageBlockWrites installs on database a trigger only this test holds, which records each
// write of a message_block row of embeddings made with the mirroring guard off: a write a Go
// statement makes, since the mirror writes the message side under the guard.
func auditMessageBlockWrites(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `
		create table message_block_writes (op text not null, id text not null);
		create function message_block_writes_audit() returns trigger language plpgsql as $$
		begin
		  if (case when tg_op = 'DELETE' then old.kind else new.kind end) = 'message_block'
		     and current_setting('dispatch.mirroring', true) is distinct from 'on' then
		    insert into message_block_writes (op, id) values (tg_op, case when tg_op = 'DELETE' then old.id else new.id end);
		  end if;
		  return null;
		end $$;
		create trigger message_block_writes_audit after insert or update or delete on embeddings
		  for each row execute function message_block_writes_audit();`)
}

// messageBlockWrites answers the audited writes since the last call, and forgets them.
func messageBlockWrites(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `delete from message_block_writes returning op || ' ' || id`)
	if err != nil {
		t.Fatalf("read the audited message_block writes: %v", err)
	}
	defer rows.Close()
	var writes []string
	for rows.Next() {
		var write string
		if err := rows.Scan(&write); err != nil {
			t.Fatalf("read an audited message_block write: %v", err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the audited message_block writes: %v", err)
	}
	return writes
}

// TestReleaseOneEmbedsNoMessageBlockRow writes a moved post's windows as the base writes them, a
// message and then embeddings_enqueue_window of message_block, so the mirror gives each a
// comment_block twin and the parking trigger parks each message_block row; then this build's scan
// embeds and settles, and its coverage pass settles a dead row with nothing to embed and drops a
// vector another identity made. Only the twins are claimed, embedded and settled: no Go statement
// writes a message_block row, the embedder sees each window's text once, and the message rows
// take what the twins hold through the mirror.
//
// Production change that fails it: the coverage pass running its settle or identity steps over
// message_block (coverPass) writes the message rows itself, with the guard off.
func TestReleaseOneEmbedsNoMessageBlockRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedIssue(t, database, "PARK", "PARK-1", "Parked windows")
	var message string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body) values ('PARK-1', '{"kind":"user","id":"alice"}', 'A moved post.')
		returning id::text`).Scan(&message); err != nil {
		t.Fatalf("write the message as the base writes it: %v", err)
	}
	const text = "Parked windows\n\nA moved post."
	enqueueWindow(t, database.Pool, "message_block", "message/"+message, "b1", text, "b1")
	enqueueWindow(t, database.Pool, "message_block", "message/"+message, "b2", whitespaceOnly, "b2")
	window := func(kind, suffix string) string { return kind + "/" + message + "#" + suffix }
	messageB1, messageB2 := window("message", "b1"), window("message", "b2")
	commentB1, commentB2 := window("comment", "b1"), window("comment", "b2")

	parked := func(what string) {
		t.Helper()
		var parked int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from embeddings
			where kind = 'message_block' and id = any($1) and next_attempt_at = '9999-12-31 00:00:00+00'`,
			[]string{messageB1, messageB2}).Scan(&parked); err != nil {
			t.Fatalf("%s: read the message rows' due times: %v", what, err)
		}
		if parked != 2 {
			t.Errorf("%s: %d of the two message_block rows are parked at the fixed time, want both", what, parked)
		}
	}
	var twins int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from embeddings where kind = 'comment_block' and id = any($1) and next_attempt_at <= now()`,
		[]string{commentB1, commentB2}).Scan(&twins); err != nil {
		t.Fatalf("read the twins: %v", err)
	}
	if twins != 2 {
		t.Fatalf("the base's window write left %d eligible comment_block twins, want 2: the mirror and the parking trigger are not in place", twins)
	}
	parked("after the base's window write")
	auditMessageBlockWrites(t, database)

	foreign := newPlaceEmbedder(foreignIdentity)
	drain(t, Deps{Store: database, Embedder: foreign})
	var embedded []string
	for _, call := range foreign.calls {
		embedded = append(embedded, call...)
	}
	if windows := slices.DeleteFunc(embedded, func(embeddedText string) bool { return embeddedText != text }); len(windows) != 1 {
		t.Errorf("the scan embedded the window's text %d times, want once: the message row is parked and its twin alone is claimed", len(windows))
	}
	if writes := messageBlockWrites(t, database); len(writes) != 0 {
		t.Errorf("the scan wrote message_block rows with the guard off: %q, want none", writes)
	}
	var messageVector, commentVector bool
	if err := database.Pool.QueryRow(ctx, `
		select (select embedding is not null and model = $3 from embeddings where kind = 'message_block' and id = $1),
		       (select embedding is not null and model = $3 from embeddings where kind = 'comment_block' and id = $2)`,
		messageB1, commentB1, foreignIdentity).Scan(&messageVector, &commentVector); err != nil {
		t.Fatalf("read the embedded window: %v", err)
	}
	if !messageVector || !commentVector {
		t.Errorf("after the scan the comment twin holds its vector %t and the message row %t, want both", commentVector, messageVector)
	}
	parked("after the scan")

	// A dead window with nothing to embed, as a model service that refused its text left it before
	// the queue settled such texts; the base's write reaches the message row through the mirror.
	mustExec(t, database.Pool, `
		update embeddings set dead = true, confirmed_failures = 10, dead_model = $2
		where kind = 'comment_block' and id = $1`, commentB2, foreignIdentity)
	// A window embedded before the migration whose twin the vector copy has not written yet,
	// written as it stands then: under the guard, so no mirror gives it a twin.
	messageB3 := window("message", "b3")
	withGuard, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write of a window from before the migration: %v", err)
	}
	mustExec(t, withGuard, `select set_config('dispatch.mirroring', 'on', true)`)
	mustExec(t, withGuard, `select embeddings_enqueue_window('message_block', $1, 'A window from before the migration.', array['b3'])`, messageB3)
	mustExec(t, withGuard, `
		update embeddings set embedding = array_fill(1::real, array[1536])::vector, model = $2,
		       embedded_hash = content_hash, embedded_at = now()
		where kind = 'message_block' and id = $1`, messageB3, foreignIdentity)
	if err := withGuard.Commit(ctx); err != nil {
		t.Fatalf("commit the window from before the migration: %v", err)
	}
	messageBlockWrites(t, database)

	cover(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	if writes := messageBlockWrites(t, database); len(writes) != 0 {
		t.Errorf("the coverage pass wrote message_block rows with the guard off: %q, want none: it writes the twins, and the mirror the message rows", writes)
	}
	for _, row := range []struct{ kind, id string }{{"comment_block", commentB1}, {"message_block", messageB1}} {
		var vector bool
		if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = $1 and id = $2`,
			row.kind, row.id).Scan(&vector); err != nil {
			t.Fatalf("read %s: %v", row.id, err)
		}
		if vector {
			t.Errorf("%s still holds the vector %s made after the coverage pass under %s, want it dropped", row.id, foreignIdentity, configuredIdentity)
		}
	}
	for _, row := range []struct{ kind, id string }{{"comment_block", commentB2}, {"message_block", messageB2}} {
		if got := readSettledRow(t, database, row.kind, row.id); got.dead {
			t.Errorf("%s is still dead after the coverage pass, want the dead window with nothing to embed settled: %+v", row.id, got)
		}
	}
	var uncopied bool
	if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = 'message_block' and id = $1`,
		messageB3).Scan(&uncopied); err != nil {
		t.Fatalf("read %s: %v", messageB3, err)
	}
	if !uncopied {
		t.Errorf("the coverage pass dropped the vector of %s, whose twin the copy has not written, want it left for the copy to carry", messageB3)
	}
	parked("after the coverage pass")
}

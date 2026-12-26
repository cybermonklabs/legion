package store_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// keptRecord is one kept_delivery_expiries row as these tests read it: its key and its
// forward_unconfirmed.
type keptRecord struct {
	envelope, role, kind, post string
	forward                    bool
}

// keptRecords is every kept_delivery_expiries row of database, in key order.
func keptRecords(t *testing.T, database *store.Store) []keptRecord {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select envelope_id, role, post_kind, post_id::text, forward_unconfirmed from kept_delivery_expiries
		order by envelope_id, role, post_kind, post_id`)
	if err != nil {
		t.Fatalf("read the kept records: %v", err)
	}
	defer rows.Close()
	var records []keptRecord
	for rows.Next() {
		var record keptRecord
		if err := rows.Scan(&record.envelope, &record.role, &record.kind, &record.post, &record.forward); err != nil {
			t.Fatalf("read a kept record: %v", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the kept records: %v", err)
	}
	return records
}

// keptExec runs statement on database, failing t with what.
func keptExec(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// keptIssue writes issue KEPT-1, which the posts of these tests are on.
func keptIssue(t *testing.T, database *store.Store) {
	t.Helper()
	keptExec(t, database, "write the project", `insert into projects (key, name, default_assignee) values ('KEPT', 'Kept', 'alice')`)
	keptExec(t, database, "write the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('KEPT-1', 'KEPT', 1, 'Kept', '{"kind":"user","id":"alice"}', 'U0001')`)
}

// TestReleaseOnesPruneKeepsAQueuedAttemptsKeptRecord: release 1's prune deletes, past the bound,
// a message-kind record and a comment-kind record whose attempt is no longer queued, and keeps a
// comment-kind record whose attempt is still queued, which release 1's settle of the copy's end
// still reads; a record inside the bound stays whatever its attempt. A prune that deletes every
// row past the bound deletes the queued attempt's record, and that attempt stays queued for good.
func TestReleaseOnesPruneKeepsAQueuedAttemptsKeptRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenLatestMigratedTestStore(t)
	keptIssue(t, database)
	const role = "kept-prune"
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('KEPT-1', '{"kind":"user","id":"alice"}', 'For the role.')
		returning id::text`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	keptExec(t, database, "write the comment's mention of the role",
		`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'aside')`, comment, "role:"+role)
	for _, attempt := range []struct {
		number          int
		envelope, state string
	}{
		{1, "env-queued", "queued"},
		{2, "env-settled", "failed"},
		{3, "env-recent", "failed"},
	} {
		if _, err := storetest.ExecAttempts(ctx, database.Pool, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
			values ($1, $2, $3, 'aside', $4, $5)`, comment, "role:"+role, attempt.number, attempt.envelope, attempt.state); err != nil {
			t.Fatalf("write attempt %s: %v", attempt.envelope, err)
		}
	}
	queued := keptRecord{envelope: "env-queued", role: role, kind: "comment", post: comment}
	recent := keptRecord{envelope: "env-recent", role: role, kind: "comment", post: comment}
	for _, record := range []struct {
		keptRecord
		hours int
	}{
		{keptRecord{envelope: "env-message", role: role, kind: "message", post: uuid.NewString()}, 74},
		{keptRecord{envelope: "env-settled", role: role, kind: "comment", post: comment}, 74},
		{queued, 74},
		{recent, 72},
	} {
		keptExec(t, database, "record the end of "+record.envelope, `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, recorded_at)
			values ($1, $2, $3, $4, now() - make_interval(hours => $5))`,
			record.envelope, record.role, record.kind, record.post, record.hours)
	}
	holder := uuid.New()
	keptExec(t, database, "hold the duty the prune is fenced on",
		`insert into duty_holds (name, holder, expires_at) values ('kept-prune', $1, now() + interval '1 hour')`, holder)

	pruned, err := store.PruneKeptDeliveryExpiries(ctx, database.Pool, "kept-prune", holder)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}

	if want := []keptRecord{queued, recent}; !slices.Equal(keptRecords(t, database), want) || pruned != 2 {
		t.Errorf("the prune deleted %d records and left %+v, want the message-kind and the settled comment-kind record deleted and %+v left",
			pruned, keptRecords(t, database), want)
	}
}

// TestTheKeptExpiryMirrorCarriesNoDelete: the kept_delivery_expiries pair's mirror carries a
// record to its twin kind and no delete, so the base's prune of a message-kind record at its 73
// hours leaves the comment-kind record release 1 reads until the attempt settles, and a delete of
// a comment-kind record leaves its message-kind twin, which the base prunes itself. A mirror that
// deletes the twin loses the comment-kind record, and the attempt it names stays queued for good.
func TestTheKeptExpiryMirrorCarriesNoDelete(t *testing.T) {
	t.Parallel()
	database := store.OpenLatestMigratedTestStore(t)
	keptIssue(t, database)
	const role = "kept-mirror"
	for _, row := range []struct {
		name, written, twin string
	}{
		{"a delete of a message-kind record", "message", "comment"},
		{"a delete of a comment-kind record", "comment", "message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := uuid.NewString()
			keptExec(t, database, "write the base's message, which the mirror carries",
				`insert into messages (id, issue_key, author, body, target) values ($1, 'KEPT-1', '{"kind":"user","id":"alice"}', 'For the role.', $2)`,
				post, "role:"+role)
			keptExec(t, database, "record the end of the copy", `
				insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, recorded_at)
				values ('env-mirror', $1, $2, $3, true, now() - interval '74 hours')`, role, row.written, post)
			written := keptRecord{envelope: "env-mirror", role: role, kind: row.written, post: post, forward: true}
			twin := written
			twin.kind = row.twin
			of := func(records []keptRecord) []keptRecord {
				return slices.DeleteFunc(records, func(record keptRecord) bool { return record.post != post })
			}
			if records := of(keptRecords(t, database)); !slices.Contains(records, written) || !slices.Contains(records, twin) {
				t.Fatalf("the mirror left %+v, want the record and its %s-kind twin", records, row.twin)
			}

			keptExec(t, database, "delete the record", `delete from kept_delivery_expiries where post_kind = $1 and post_id = $2`, row.written, post)

			if records := of(keptRecords(t, database)); !slices.Equal(records, []keptRecord{twin}) {
				t.Errorf("the delete of the %s-kind record left %+v, want its twin %+v", row.written, records, twin)
			}
		})
	}
}

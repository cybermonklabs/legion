package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keptRecord struct {
	envelope, role, kind, post string
	forward                    bool
}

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

func keptExec(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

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
		keptExec(t, database, "write attempt "+attempt.envelope, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
			values ($1, $2, $3, 'aside', $4, $5)`, comment, "role:"+role, attempt.number, attempt.envelope, attempt.state)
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

func TestThePruneKeepsTheRecordOfAQueuedAttemptUnderItsRolesDigest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenLatestMigratedTestStore(t)
	keptIssue(t, database)
	const role = "kept-prune-digest"
	sum := sha256.Sum256([]byte(role))
	digest := "role-digest." + hex.EncodeToString(sum[:])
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
	} {
		keptExec(t, database, "write attempt "+attempt.envelope, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
			values ($1, $2, $3, 'aside', $4, $5)`, comment, "role:"+role, attempt.number, attempt.envelope, attempt.state)
		keptExec(t, database, "record the end of "+attempt.envelope+" under the role's digest", `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, recorded_at)
			values ($1, $2, 'comment', $3, now() - interval '74 hours')`, attempt.envelope, digest, comment)
	}
	holder := uuid.New()
	keptExec(t, database, "hold the duty the prune is fenced on",
		`insert into duty_holds (name, holder, expires_at) values ('kept-prune', $1, now() + interval '1 hour')`, holder)

	pruned, err := store.PruneKeptDeliveryExpiries(ctx, database.Pool, "kept-prune", holder)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}

	queued := keptRecord{envelope: "env-queued", role: digest, kind: "comment", post: comment}
	if want := []keptRecord{queued}; !slices.Equal(keptRecords(t, database), want) || pruned != 1 {
		t.Errorf("the prune deleted %d records and left %+v, want the settled attempt's record deleted and %+v left",
			pruned, keptRecords(t, database), want)
	}
}

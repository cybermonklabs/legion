package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

const copyProofVersion = 20270102101102

// The copy proof's rollback leaves the release before a record it could have stored itself. That
// release stores a receipt only after the broker accepts the copy, reads raw_seq as the copy's own
// sequence, and holds a context at every unanswered row. So the down file deletes each receipt that
// names no accepted copy (copy_seq 0) and keeps the rest: an accepted copy's receipt, whose raw_seq is
// its copy's sequence as the intake writes it (copy_seq the same), and one of main's release (no
// copy_seq). The view it restores then holds the two kept rows and no first receipt alone, each at its
// copy's exact sequence, which the release before reads from raw_seq.
// Mutant: the down file keeps the rows with no accepted copy (the first-only row stays and the restored
// view holds it; fails).
func TestTheCopyProofRollbackDeletesEachReceiptWithNoAcceptedCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, copyProofVersion)
	if _, err := store.Pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
			attempt, delivery_guid, stream_epoch, raw_seq, received_at, raw_stream, copy_seq)
		values ('octo-org/octo-repo', 1, 'a1', 'check_run', 11, '', 1, 'first-only', 1, 3, now(), 'dispatch-ci-copies', 0),
			('octo-org/octo-repo', 1, 'a1', 'check_run', 12, '', 1, 'accepted', 1, 9, now(), 'dispatch-ci-copies', 9),
			('octo-org/octo-repo', 1, 'a1', 'check_run', 13, '', 1, 'mains', 1, 5, now(), 'dispatch-ci-copies', null)`); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%d_ci_receipt_copy_proof.down.sql", copyProofVersion)
	if err := runDownFile(ctx, connectForTest(t, ctx, store), name, readMigrationText(t, name)); err != nil {
		t.Fatalf("the copy proof's down file: %v", err)
	}
	read := func(query string) []string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var delivery string
			if err := rows.Scan(&delivery); err != nil {
				t.Fatal(err)
			}
			got = append(got, delivery)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := []string{"accepted@9", "mains@5"}
	if got := read(`select delivery_guid || '@' || raw_seq from ci_receipt_debts order by delivery_guid`); !slices.Equal(got, want) {
		t.Fatalf("receipt rows after the rollback = %v, want %v", got, want)
	}
	if got := read(`select delivery_guid || '@' || raw_seq from ci_receipt_uncovered order by delivery_guid`); !slices.Equal(got, want) {
		t.Fatalf("uncovered receipts after the rollback = %v, want %v", got, want)
	}
}

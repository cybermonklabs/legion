package graphcensus

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The mark of TestTheHeadProjectionBackfillReadsZero (c-head-projection): the backfill marks each
// issue in the transaction that holds the issue's owner lock, after it writes every row of that
// issue. The mark is one insert into issue_head_marks and the rows are many, and after the pass
// commits nothing in either says which transaction wrote the mark or what that transaction had
// written by then. So a trigger this test's own database alone holds reads both inside the
// statement that inserts the mark: whether the transaction then holds the issue's owner lock, as
// pg_locks carries it, and each row of issue_head_nodes of the issue it then sees, with its digest
// (headDigest) and whether that transaction wrote it (the row's xmin).

// headMarkLogStatements add that log to a test's database: head_mark_log, one row for each mark
// inserted, and head_mark_log_rows, the issue's head rows as the inserting transaction saw them,
// and the trigger on issue_head_marks that fills both. The owner lock is read by the keys
// store.TryLockOwners takes it with (store.OwnerLockNamespace, and the hashtext of the issue's
// owner lock key, store.Owner.LockKey, which is the lock key of an issue with no key followed by
// the issue's key), passed in from store rather than spelled again here: a two-key advisory lock
// held in exclusive mode by this backend, in this database, as the unsigned 32-bit values pg_locks
// carries (api's issueOwnerLockKey reads it so).
func headMarkLogStatements() string {
	ownerKeyPrefix := store.IssueOwner("").LockKey()
	return `
		create table head_mark_log (
			seq bigserial primary key,
			issue_key text not null,
			xact bigint not null default txid_current(),
			owner_locked boolean not null
		);
		create table head_mark_log_rows (
			seq bigint not null references head_mark_log,
			node_kind text not null,
			node_address text not null,
			digest text not null,
			written_here boolean not null
		);
		create function head_mark_log() returns trigger language plpgsql as $$
		declare
			logged bigint;
		begin
			insert into head_mark_log (issue_key, owner_locked)
			values (new.issue_key, exists (
				select 1 from pg_locks l
				where l.pid = pg_backend_pid() and l.granted and l.mode = 'ExclusiveLock'
				  and l.locktype = 'advisory' and l.objsubid = 2
				  and l.database = (select oid from pg_database where datname = current_database())
				  and l.classid = (` + fmt.Sprint(int64(store.OwnerLockNamespace)) + `::bigint & 4294967295)::oid
				  and l.objid = (hashtext('` + strings.ReplaceAll(ownerKeyPrefix, "'", "''") + `' || new.issue_key)::bigint & 4294967295)::oid))
			returning seq into logged;
			insert into head_mark_log_rows (seq, node_kind, node_address, digest, written_here)
			select logged, h.node_kind, h.node_address, ` + headDigest("h") + `,
			       h.xmin::text = (txid_current() & 4294967295)::text
			from issue_head_nodes h where h.issue_key = new.issue_key;
			return null;
		end $$;
		create trigger head_mark_log after insert on issue_head_marks
			for each row execute function head_mark_log();`
}

// installHeadMarkLog adds the log of the marks (headMarkLogStatements) to the database of the test.
func installHeadMarkLog(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, headMarkLogStatements()); err != nil {
		t.Fatalf("add the log of the marks issue_head_marks is given: %v", err)
	}
}

// headMarkLogged is the seq of the newest mark the log holds, 0 for none: the marks a pass writes
// are the ones logged after it.
func headMarkLogged(t *testing.T, ctx context.Context, database *store.Store) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(seq), 0) from head_mark_log`).Scan(&seq); err != nil {
		t.Fatalf("read the log of the marks: %v", err)
	}
	return seq
}

// requireMarkedUnderTheOwnerLockAfterItsRows holds the mark the backfill wrote of each issue of
// keys after the log's mark after (headMarkLogged before the pass) - the newest, the one that
// stands - to the transaction that wrote it: that transaction held the issue's owner lock as it
// inserted the mark, else the test prints `the backfill marked <key> in a transaction that holds no
// owner lock of it`; and as it inserted the mark it saw, as it had written them itself, every row
// the issue holds after the pass and no other, else the test prints `the backfill marked <key>
// before it wrote every row of that issue in that transaction`, with how many it had written of
// how many and each row that differed. An issue the pass wrote no mark of fails too, as `the
// backfill wrote no mark of <key>`.
func requireMarkedUnderTheOwnerLockAfterItsRows(t *testing.T, ctx context.Context, database *store.Store, keys []string, after int64) {
	t.Helper()
	for _, key := range keys {
		var seq, xact int64
		var ownerLocked bool
		err := database.Pool.QueryRow(ctx, `
			select seq, xact, owner_locked from head_mark_log
			where issue_key = $1 and seq > $2 order by seq desc limit 1`, key, after).Scan(&seq, &xact, &ownerLocked)
		if err != nil {
			t.Errorf("the backfill wrote no mark of %s: the log of the marks holds no insert of it after mark %d (%v)", key, after, err)
			continue
		}
		if !ownerLocked {
			t.Errorf("the backfill marked %s in a transaction that holds no owner lock of it: transaction %d inserted its mark without the issue's owner lock", key, xact)
		}
		atMark := map[string]string{}
		written := map[string]bool{}
		rows, err := database.Pool.Query(ctx, `
			select node_kind || ' ' || node_address, digest, written_here from head_mark_log_rows where seq = $1`, seq)
		if err != nil {
			t.Fatalf("read the head rows of %s at its mark: %v", key, err)
		}
		for rows.Next() {
			var node, digest string
			var here bool
			if err := rows.Scan(&node, &digest, &here); err != nil {
				t.Fatalf("read a head row of %s at its mark: %v", key, err)
			}
			atMark[node], written[node] = digest, here
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the head rows of %s at its mark: %v", key, err)
		}
		final := map[string]string{}
		rows, err = database.Pool.Query(ctx, `
			select h.node_kind || ' ' || h.node_address, `+headDigest("h")+` from issue_head_nodes h where h.issue_key = $1`, key)
		if err != nil {
			t.Fatalf("read the head rows of %s: %v", key, err)
		}
		for rows.Next() {
			var node, digest string
			if err := rows.Scan(&node, &digest); err != nil {
				t.Fatalf("read a head row of %s: %v", key, err)
			}
			final[node] = digest
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the head rows of %s: %v", key, err)
		}
		var differed []string
		writtenBefore := 0
		for _, node := range slices.Sorted(maps.Keys(final)) {
			digest, seen := atMark[node]
			switch {
			case !seen:
				differed = append(differed, node+" (not yet written)")
			case !written[node]:
				differed = append(differed, node+" (written by another transaction)")
			case digest != final[node]:
				differed = append(differed, node+" (written again after the mark)")
			default:
				writtenBefore++
			}
		}
		for _, node := range slices.Sorted(maps.Keys(atMark)) {
			if _, kept := final[node]; !kept {
				differed = append(differed, node+" (held at the mark and not after the pass)")
			}
		}
		if len(differed) != 0 || len(final) == 0 {
			t.Errorf("the backfill marked %s before it wrote every row of that issue in that transaction: as transaction %d inserted the mark it had written %d of the %d rows %s holds after the pass: %s",
				key, xact, writtenBefore, len(final), key, strings.Join(differed, ", "))
			continue
		}
		if ownerLocked {
			t.Logf("the backfill marked %s in transaction %d, which held the issue's owner lock, after it had written all %d rows %s holds after the pass", key, xact, len(final), key)
		}
	}
}

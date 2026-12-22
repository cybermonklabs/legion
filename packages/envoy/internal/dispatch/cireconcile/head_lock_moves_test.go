package cireconcile

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// reconcileApplication names the pool of the CI reconcile a test holds a lock against.
const reconcileApplication = "ci-reconcile"

// headLinkReadHold holds acme/widgets#7's head link read lock at session level, as a head write of
// this build, the merge window's park and the merge bot's retirement hold it: the key
// refs.PullRequestHeadLockKey hashes, spelled here so the test reads the same lock whatever
// spelling the code under test takes it in.
var headLinkReadHold = storetest.InvocationKey(`hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0)`, "acme/widgets", int64(7))

// heldWrite is what the write under the head lock saw of the backend that ran the final check,
// while it ran: whether that backend had a transaction open, and whether it held an advisory lock.
type heldWrite struct {
	wrote, open, held bool
	err               error
}

// writeUnderTheHeadLock runs r's writeUnderHeadLock of acme/widgets#7 at head-7 with a final check
// that records, in reconcile_checks, a statement of the lock's own connection, the backend it ran
// on, and a write, standing for the CI record's writes to the NATS server, that reads through
// database what that backend holds while it runs.
func writeUnderTheHeadLock(ctx context.Context, r *Reconciler, database *store.Store) heldWrite {
	var got heldWrite
	var backend int32
	got.wrote, got.err = r.writeUnderHeadLock(ctx, "acme/widgets", 7, "head-7", func(q rowQuerier) (bool, error) {
		return true, q.QueryRow(ctx, `insert into reconcile_checks (pid) values (pg_backend_pid()) returning pid`).Scan(&backend)
	}, func() {
		if err := database.Pool.QueryRow(ctx, `select a.xact_start is not null,
			exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype = 'advisory' and l.granted)
			from pg_stat_activity a where a.pid = $1`, backend).Scan(&got.open, &got.held); err != nil && got.err == nil {
			got.err = err
		}
	})
	return got
}

// reconcileCase is a database of its own with the check's record table, and a reconciler whose
// every connection shows reconcileApplication.
func reconcileCase(t *testing.T) (*store.Store, *Reconciler) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `create table reconcile_checks (pid int)`); err != nil {
		t.Fatal(err)
	}
	named := storetest.InvocationStore(t, database, reconcileApplication)
	return database, &Reconciler{Pool: named.Pool, Logger: slog.Default()}
}

// The CI reconcile's write of what GitHub answered for a head, beside a writer that holds the pull
// request's head link read lock for 6 s, waits for it with no transaction open (Verification v30,
// a moved lock wait's head test): from before the wait until the write ends, every transaction of
// the reconcile ends within 5 s, its bounded tries included; no transaction that waited is the
// final check's, which began after the holder let go; and while the write to the NATS server runs,
// the lock's backend holds the lock and has no transaction open.
func TestTheReconcileWritesUnderTheHeadLockWithNoTransactionOpen(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, r := reconcileCase(t)
	storetest.RecordInvocationWrites(t, database, "reconcile_checks")
	got, invocation := storetest.WitnessInvocation(t, database, reconcileApplication, headLinkReadHold, func(ctx context.Context) heldWrite {
		return writeUnderTheHeadLock(ctx, r, database)
	})
	if got.err != nil || !got.wrote {
		t.Fatalf("writeUnderHeadLock = %t, %v; want the write made", got.wrote, got.err)
	}
	invocation.RequireMovedWait(t)
	if got.open || !got.held {
		t.Errorf("while the write ran, the lock's backend had a transaction open %t and held the lock %t; want none open and the lock held", got.open, got.held)
	}
}

// The CI reconcile's write whose context ends while it waits behind the head link read lock
// answers the cancellation, leaves no transaction open and no lock held, and writes once the
// holder let go.
func TestTheReconcileWriteUnderTheHeadLockCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, r := reconcileCase(t)
	storetest.CancelledInvocation(t, database, reconcileApplication, headLinkReadHold, func(ctx context.Context) error {
		return writeUnderTheHeadLock(ctx, r, database).err
	})
	if got := writeUnderTheHeadLock(t.Context(), r, database); got.err != nil || !got.wrote {
		t.Fatalf("writeUnderHeadLock once the holder let go = %t, %v; want the write made", got.wrote, got.err)
	}
}

// headRowHold holds acme/widgets#7's head row, as a head write, the merge window's park, the
// record watch or the check states settler holds it.
var headRowHold = storetest.InvocationRows(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 for update`)

// headTry is one of the CI reconcile's writes of a head row, a try each: row is the row it finds
// (its ci_read_sha, ci_record_expires_at and ci_gave_up_sha), write makes it, and landed answers
// whether the write is on the row.
type headTry struct {
	name   string
	row    string
	write  func(ctx context.Context, r *Reconciler, head unreadHead)
	landed string
}

// headTryExpiry is the deadline a head's row holds where a try finds one.
var headTryExpiry = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

var headTries = []headTry{
	{"stampRead", `null, null, null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) {
			r.stampRead(ctx, nil, head, true, time.Time{})
		},
		`ci_read_sha = head_sha`},
	{"keepExpiry", `null, null, null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) {
			r.recordAge = recordAge{read: true, ok: true, age: time.Hour}
			r.keepExpiry(ctx, nil, head, headTryExpiry)
		},
		`ci_record_expires_at = '2026-01-01T01:00:00Z'`},
	{"clearExpiry", `'head-7', '2026-01-01T00:00:00Z', null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) { r.clearExpiry(ctx, head, true) },
		`ci_record_expires_at is null and ci_read_sha is null`},
	{"advanceExpiry", `'head-7', '2026-01-01T00:00:00Z', null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) {
			r.advanceExpiry(ctx, head, pgtype.Timestamptz{})
		},
		`ci_record_expires_at > now()`},
	{"leaveExpired", `'head-7', '2026-01-01T00:00:00Z', null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) { r.leaveExpired(ctx, head) },
		`ci_read_sha is null`},
	{"leaveUnread", `'head-7', null, null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) { r.leaveUnread(ctx, head) },
		`ci_read_sha is null`},
	{"stampGivenUp", `null, null, null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) { r.stampGivenUp(ctx, head) },
		`ci_gave_up_sha = head_sha`},
	{"stampAnswered", `null, null, null`,
		func(ctx context.Context, r *Reconciler, head unreadHead) {
			r.recordAge = recordAge{read: true, ok: true, age: time.Hour}
			r.stampAnswered(ctx, noRecordWriter{}, head)
		},
		`ci_read_sha = head_sha`},
}

// noRecordWriter answers that the bucket holds no record of any head (HasRecord), as a read of a
// head GitHub answered for before its CI put anything; it reads nothing else.
type noRecordWriter struct{ Writer }

func (noRecordWriter) HasRecord(context.Context, string, string, string, string) (bool, time.Time, error) {
	return false, time.Time{}, nil
}

// headTryCase is a database of its own holding acme/widgets#7, open at head-7 with columns, a
// reconciler whose every connection shows reconcileApplication, and the head as a pass reads it.
func headTryCase(t *testing.T, columns string) (*store.Store, *Reconciler, unreadHead) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, ci_read_sha, ci_record_expires_at, ci_gave_up_sha)
		values ('acme/widgets', 7, 'head-7', 'topic', 'main', 'open', now(), now(), `+columns+`)`); err != nil {
		t.Fatal(err)
	}
	named := storetest.InvocationStore(t, database, reconcileApplication)
	head := unreadHead{repo: "acme/widgets", number: 7, sha: "head-7"}
	if err := database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&head.expiresAt); err != nil {
		t.Fatal(err)
	}
	return database, &Reconciler{Pool: named.Pool, Logger: slog.Default()}, head
}

// headWriteLanded reads landed on acme/widgets#7's row.
func headWriteLanded(t *testing.T, database *store.Store, landed string) bool {
	t.Helper()
	var on bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(`+landed+`, false) from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&on); err != nil {
		t.Fatal(err)
	}
	return on
}

// Each write of a head row the CI reconcile makes, beside a transaction that holds the row for
// 6 s, waits for nothing (the decision's tries for the CI expiry's writes): it answers before the
// holder lets go, every transaction of it ends within 5 s, and it writes nothing. Once the holder
// has let go, the same write, as the next pass makes it, lands on the row: the refused row is left
// for the next pass, and drains there.
func TestEachReconcileHeadWriteLeavesAHeldRowForTheNextPass(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	for _, try := range headTries {
		t.Run(try.name, func(t *testing.T) {
			database, r, head := headTryCase(t, try.row)
			storetest.RecordInvocationWrites(t, database, "pull_request_heads")
			_, invocation := storetest.WitnessInvocation(t, database, reconcileApplication, headRowHold, func(ctx context.Context) struct{} {
				try.write(ctx, r, head)
				return struct{}{}
			})
			invocation.RequireNoWait(t)
			if headWriteLanded(t, database, try.landed) {
				t.Fatalf("%s wrote the row its holder held", try.name)
			}
			try.write(t.Context(), r, head)
			if !headWriteLanded(t, database, try.landed) {
				t.Errorf("%s once the holder let go left the row unwritten: %s", try.name, try.landed)
			}
		})
	}
}

// The CI reconcile's mark of the heads whose record is due to have expired, with no bucket, beside
// a transaction that holds one due head's row for 6 s, waits for nothing: it answers before the
// holder lets go, with no transaction of it open 5 s, moves on the deadline of the other due head,
// and leaves the held one, deadline passed, for the next pass, which moves it on: a backlog of due
// heads drains past a held row.
func TestTheReconcileMarkOfDueHeadsPassesOverAHeldRow(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at, ci_read_sha, ci_record_expires_at)
		values ('acme/widgets', 7, 'head-7', 'topic', 'main', 'open', now(), now(), 'head-7', '2026-01-01T00:00:00Z'),
		       ('acme/widgets', 8, 'head-8', 'topic', 'main', 'open', now(), now(), 'head-8', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	storetest.RecordInvocationWrites(t, database, "pull_request_heads")
	named := storetest.InvocationStore(t, database, reconcileApplication)
	r := &Reconciler{Pool: named.Pool, Logger: slog.Default()}
	moved := func(number int) bool {
		t.Helper()
		var on bool
		if err := database.Pool.QueryRow(t.Context(), `select ci_record_expires_at > now() from pull_request_heads
			where repo = 'acme/widgets' and number = $1`, number).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}
	_, invocation := storetest.WitnessInvocation(t, database, reconcileApplication, headRowHold, func(ctx context.Context) struct{} {
		r.markDueWithoutBucket(ctx, &counts{})
		return struct{}{}
	})
	t.Logf("%s", invocation)
	if !invocation.Answered || invocation.Problem != "" || invocation.Longest >= 5*time.Second {
		t.Errorf("the mark beside the held row answered before the holder let go %t, with its oldest transaction %v (%q); want at once, under 5 s",
			invocation.Answered, invocation.Longest, invocation.Problem)
	}
	if moved(7) || !moved(8) {
		t.Fatalf("beside the held #7 the mark moved #7 %t and #8 %t; want #8 alone", moved(7), moved(8))
	}
	r.markDueWithoutBucket(t.Context(), &counts{})
	if !moved(7) {
		t.Errorf("the next pass's mark left #7's deadline passed once the holder let go")
	}
}

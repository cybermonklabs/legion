package delivery

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// botQueueRead is one merge_bot_queue_reads row of acme/widgets: when its read began, and its
// groups as Postgres writes the jsonb back as text.
type botQueueRead struct {
	readAt time.Time
	groups string
}

// botQueueReads is every merge_bot_queue_reads row of acme/widgets, oldest first.
func botQueueReads(t *testing.T, r *WindowReconcile) []botQueueRead {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select read_at, groups::text from merge_bot_queue_reads where repo = 'acme/widgets' order by read_at`)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (botQueueRead, error) {
		var read botQueueRead
		err := row.Scan(&read.readAt, &read.groups)
		return read, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return reads
}

// asJSONB is text as Postgres writes it back once read as jsonb, so two spellings of one value
// compare equal.
func asJSONB(t *testing.T, r *WindowReconcile, text string) string {
	t.Helper()
	var out string
	if err := r.pool.QueryRow(t.Context(), `select $1::jsonb::text`, text).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// windowQueueEntryNode is one entry of the fake's merge queue: its merge group's head commit (nil
// for none), the pull request it names (none for number 0) at head, its state and its place.
func windowQueueEntryNode(group string, number int, head, state string, position int) map[string]any {
	var commit, pull any
	if group != "" {
		commit = map[string]any{"oid": group}
	}
	if number != 0 {
		pull = map[string]any{"number": number, "headRefOid": head}
	}
	return map[string]any{"headCommit": commit, "pullRequest": pull, "state": state, "position": position}
}

// Each queue read records its entries by the merge group GitHub builds for them, in
// merge_bot_queue_reads, one row per read at the moment the read began, the moment
// merge_window_queues records for it: each group's head commit and its entries front first, two
// entries one group holds together, an entry GitHub names no pull request for with no number and
// no head, and the entries GitHub builds no group for under no head commit. The next read adds a
// row of its own, an empty queue as no group, and leaves the first as it was. A queue read that
// writes no row, writes one per entry, keeps entries GitHub builds one group for apart, or writes
// over the last read's row, fails.
func TestAQueueReadRecordsItsEntriesByMergeGroup(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.queue = []any{
		windowQueueEntryNode("group-7", 7, "head-7", "AWAITING_CHECKS", 1),
		windowQueueEntryNode("group-8", 8, "head-8", "AWAITING_CHECKS", 2),
		windowQueueEntryNode("group-8", 10, "head-10", "AWAITING_CHECKS", 3),
		windowQueueEntryNode("group-x", 0, "", "MERGEABLE", 4),
		windowQueueEntryNode("", 9, "head-9", "QUEUED", 5),
		windowQueueEntryNode("", 11, "head-11", "QUEUED", 6),
	}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	want := asJSONB(t, r, `[
		{"group_sha": "group-7", "entries": [{"number": 7, "head": "head-7", "position": 1}]},
		{"group_sha": "group-8", "entries": [{"number": 8, "head": "head-8", "position": 2}, {"number": 10, "head": "head-10", "position": 3}]},
		{"group_sha": "group-x", "entries": [{"position": 4}]},
		{"entries": [{"number": 9, "head": "head-9", "position": 5}, {"number": 11, "head": "head-11", "position": 6}]}]`)
	var queueReadAt time.Time
	if err := r.pool.QueryRow(t.Context(), `select read_at from merge_window_queues where repo = 'acme/widgets'`).Scan(&queueReadAt); err != nil {
		t.Fatal(err)
	}
	first := botQueueReads(t, r)
	if len(first) != 1 || first[0].groups != want || !first[0].readAt.Equal(queueReadAt) {
		t.Fatalf("the queue read recorded %+v; want one read begun at %s, the queue record's read, holding %s", first, queueReadAt, want)
	}

	fake.mu.Lock()
	fake.queue = nil
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass of an empty queue: %v", err)
	}
	both := botQueueReads(t, r)
	if len(both) != 2 || both[0] != first[0] || both[1].groups != "[]" || !both[1].readAt.After(first[0].readAt) {
		t.Fatalf("after a second read of an empty queue the reads are %+v; want the first as it was, %+v, and a later one holding []", both, first[0])
	}
}

// A queue read deletes its repository's queue reads that began more than queueReadRetention (30
// days) before it began, in its own transaction: one 30 days and a minute old goes, one 29 days
// old stays, and another repository's old read stays for that repository's own reads. A read
// that keeps every row, or that deletes another repository's, fails.
func TestAQueueReadDeletesItsRepositorysQueueReadsOlderThan30Days(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := r.pool.Exec(t.Context(), `
		insert into merge_bot_queue_reads (repo, read_at, groups) values
			('acme/widgets', clock_timestamp() - interval '30 days 1 minute', '[]'),
			('acme/widgets', clock_timestamp() - interval '29 days', '[]'),
			('acme/gadgets', clock_timestamp() - interval '31 days', '[]')`); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	var kept []string
	rows, err := r.pool.Query(t.Context(), `
		select repo || ' ' || (clock_timestamp() - read_at > interval '28 days')::text from merge_bot_queue_reads order by repo, read_at`)
	if err != nil {
		t.Fatal(err)
	}
	if kept, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	want := []string{"acme/gadgets true", "acme/widgets true", "acme/widgets false"}
	if strings.Join(kept, ", ") != strings.Join(want, ", ") {
		t.Fatalf("the queue reads after a read are %v (repository, older than 28 days); want %v: the 30-day-old read of acme/widgets deleted, its 29-day-old read and acme/gadgets' kept, and the new read", kept, want)
	}
}

// A queue read that fails records no queue read: one GitHub refuses, and one whose transaction
// fails at its commit, after every statement of it ran, here from a deferred trigger on the
// window's own queue record. The second shows the read's membership record and its write of
// merge_window_queues are one transaction: a membership record written outside it would stay.
// Once the trigger is gone, the next read records its row.
func TestAFailedQueueReadRecordsNoQueueRead(t *testing.T) {
	t.Parallel()
	t.Run("GitHub refuses the read", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		fake.mu.Lock()
		fake.queue = []any{windowQueueEntryNode("group-7", 7, "head-7", "AWAITING_CHECKS", 1)}
		fake.queueRefused = true
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err == nil {
			t.Fatal("Pass with the queue read refused = nil; want the read's failure")
		}
		if reads := botQueueReads(t, r); len(reads) != 0 {
			t.Fatalf("a refused queue read recorded %+v; want no read", reads)
		}
	})
	t.Run("the read's transaction fails at its commit", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		fake.mu.Lock()
		fake.queue = []any{windowQueueEntryNode("group-7", 7, "head-7", "AWAITING_CHECKS", 1)}
		fake.mu.Unlock()
		const refusal = "the queue read fails at its commit"
		if _, err := r.pool.Exec(t.Context(), `
			create function fail_queue_read_commit() returns trigger language plpgsql as $$
			begin raise exception '`+refusal+`'; end $$;
			create constraint trigger fail_queue_read_commit after insert or update on merge_window_queues
				deferrable initially deferred for each row execute function fail_queue_read_commit()`); err != nil {
			t.Fatal(err)
		}
		if err := r.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("Pass whose queue read fails at its commit = %v; want %q", err, refusal)
		}
		var records int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_queues where repo = 'acme/widgets'`).Scan(&records); err != nil || records != 0 {
			t.Fatalf("the queue records after the failed commit = %d, %v; want none, the read's transaction undone", records, err)
		}
		if reads := botQueueReads(t, r); len(reads) != 0 {
			t.Fatalf("a queue read that failed at its commit recorded %+v; want no read", reads)
		}
		if _, err := r.pool.Exec(t.Context(), `drop trigger fail_queue_read_commit on merge_window_queues`); err != nil {
			t.Fatal(err)
		}
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass after the trigger is gone: %v", err)
		}
		if reads := botQueueReads(t, r); len(reads) != 1 {
			t.Fatalf("the read after the trigger is gone recorded %+v; want one read", reads)
		}
	})
}

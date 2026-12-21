package delivery

import (
	"fmt"
	"slices"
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
// merge_bot_queue_reads, one row per read at the moment the read began: each group's head commit
// and its entries front first, two
// entries one group holds together, an entry GitHub names no pull request for with no number and
// no head, and the entries GitHub builds no group for under no head commit, each entry with its
// state as GitHub answered it and its place in the read. The next read adds a row of its own, an
// empty queue as no group, and leaves the first as it was. A queue read that writes no row, writes
// one per entry, keeps entries GitHub builds one group for apart, records no state or place, or
// writes over the last read's row, fails.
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
	if _, err := r.pool.Exec(t.Context(), `alter table merge_bot_queue_reads disable trigger merge_bot_queue_reads_entry_states`); err != nil {
		t.Fatal(err)
	}
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	read, err := r.readQueue(t.Context(), repo, &windowPassCost{})
	if err != nil {
		t.Fatalf("readQueue: %v", err)
	}
	want := asJSONB(t, r, `[
		{"group_sha": "group-7", "entries": [{"number": 7, "head": "head-7", "position": 1, "state": "AWAITING_CHECKS", "place": 1}]},
		{"group_sha": "group-8", "entries": [{"number": 8, "head": "head-8", "position": 2, "state": "AWAITING_CHECKS", "place": 2},
			{"number": 10, "head": "head-10", "position": 3, "state": "AWAITING_CHECKS", "place": 3}]},
		{"group_sha": "group-x", "entries": [{"position": 4, "state": "MERGEABLE", "place": 4}]},
		{"entries": [{"number": 9, "head": "head-9", "position": 5, "state": "QUEUED", "place": 5}, {"number": 11, "head": "head-11", "position": 6, "state": "QUEUED", "place": 6}]}]`)
	queueReadAt := read.started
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
// merge-group write. A membership record written outside the same transaction would survive.
// Once the trigger is gone, the next read records both the group and its members.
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
			create constraint trigger fail_queue_read_commit after insert on merge_window_merge_groups
				deferrable initially deferred for each row execute function fail_queue_read_commit()`); err != nil {
			t.Fatal(err)
		}
		if err := r.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Fatalf("Pass whose queue read fails at its commit = %v; want %q", err, refusal)
		}
		var records int
		if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_merge_groups where repo = 'acme/widgets' and head_sha = 'group-7'`).Scan(&records); err != nil || records != 0 {
			t.Fatalf("the merge group count after the failed commit = %d, %v; want 0", records, err)
		}
		if reads := botQueueReads(t, r); len(reads) != 0 {
			t.Fatalf("a queue read that failed at its commit recorded %+v; want no read", reads)
		}
		if _, err := r.pool.Exec(t.Context(), `drop trigger fail_queue_read_commit on merge_window_merge_groups`); err != nil {
			t.Fatal(err)
		}
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass after the trigger is gone: %v", err)
		}
		if reads := botQueueReads(t, r); len(reads) != 1 {
			t.Fatalf("the read after the trigger is gone recorded %+v; want one read", reads)
		}
		if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_merge_groups where repo = 'acme/widgets' and head_sha = 'group-7'`).Scan(&records); err != nil || records != 1 {
			t.Fatalf("the merge group count after the successful commit = %d, %v; want 1", records, err)
		}
	})
}

// A queue read whose two entries GitHub builds no merge group for stand apart, #1 in front of #2's
// group and #3 behind it, is held as one group of #1 and #3 in merge_bot_queue_reads, where the
// group stands at its first entry; and the window reads the queue back in the read's order, #1,
// #2, #3, each at its position with its state and group, by each entry's place in the read. Read
// back group by group it would hold #3 before #2, which the window takes for a queue whose order
// disagrees with GitHub's positions (mergewindow.queueDisorder) and so holds as not read.
func TestAQueueReadsEntriesComeBackInTheReadsOrder(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.queue = []any{
		windowQueueEntryNode("", 1, "head-1", "QUEUED", 1),
		windowQueueEntryNode("group-2", 2, "head-2", "AWAITING_CHECKS", 2),
		windowQueueEntryNode("", 3, "head-3", "QUEUED", 3),
	}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	want := asJSONB(t, r, `[
		{"entries": [{"number": 1, "head": "head-1", "position": 1, "state": "QUEUED", "place": 1},
			{"number": 3, "head": "head-3", "position": 3, "state": "QUEUED", "place": 3}]},
		{"group_sha": "group-2", "entries": [{"number": 2, "head": "head-2", "position": 2, "state": "AWAITING_CHECKS", "place": 2}]}]`)
	stored := botQueueReads(t, r)
	if len(stored) != 1 || stored[0].groups != want {
		t.Fatalf("the queue read recorded %+v; want one read holding %s, #1 and #3 in one group", stored, want)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	var queue []string
	for _, entry := range read.Queue {
		queue = append(queue, fmt.Sprintf("#%d at %d %s %q", entry.Number, entry.Position, entry.State, entry.Group))
	}
	wantQueue := []string{`#1 at 1 QUEUED ""`, `#2 at 2 AWAITING_CHECKS "group-2"`, `#3 at 3 QUEUED ""`}
	if !slices.Equal(queue, wantQueue) {
		t.Fatalf("the window reads the queue as %q; want %q, the read's order", queue, wantQueue)
	}
	if read.QueueReadAt == nil || !read.QueueReadAt.Equal(stored[0].readAt) {
		t.Fatalf("the window reads the queue as read at %v; want %s, the read's", read.QueueReadAt, stored[0].readAt)
	}
}

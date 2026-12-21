package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// fakeKindsClock is a kindsClock that starts at start and whose sleeps move it on and return at
// once; slept holds each sleep.
func fakeKindsClock(start time.Time, slept *[]time.Duration) kindsClock {
	now := start
	return kindsClock{
		now: func() time.Time { return now },
		sleep: func(_ context.Context, d time.Duration) error {
			*slept = append(*slept, d)
			now = now.Add(d)
			return nil
		},
	}
}

// TestKindsGateWaitsForTheFirstQuietSpanOfTheWAL holds the quiet gate both commands wait on
// (walGate): it reads the WAL every Every, judges the span of the last Span of readings once it
// has one, passes the first span at or under Bound records a second, and fails once a busy span
// is read Limit after its start, naming that span's rate; a count below the one before it fails
// at once.
func TestKindsGateWaitsForTheFirstQuietSpanOfTheWAL(t *testing.T) {
	t.Parallel()
	gate := walGate{Every: 10 * time.Second, Span: 30 * time.Second, Bound: 5, Limit: 600 * time.Second}
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	// reader reads the counts in turn, each 10 s after the one before, and the last again.
	reader := func(records ...int64) (func(context.Context) (walCount, error), *int) {
		n := 0
		return func(context.Context) (walCount, error) {
			c := walCount{Records: records[min(n, len(records)-1)], Epoch: 1_000 + 10*float64(n)}
			n++
			return c, nil
		}, &n
	}

	var slept []time.Duration
	// 600 records in the span of the first four readings (20 a second), then 440 and 280 in the next
	// two spans, and 120 in the span from the fourth reading to the seventh (4 a second).
	read, reads := reader(0, 200, 400, 600, 640, 680, 720)
	span, waited, err := gate.wait(context.Background(), fakeKindsClock(start, &slept), read)
	if err != nil || *reads != 7 || span != (walSpan{Records: 120, Seconds: 30}) || waited != 60*time.Second {
		t.Errorf("the gate over a busy start passed %+v after %d reads and %s (%v), want the span of 120 records in 30 s after 7 reads and 60 s", span, *reads, waited, err)
	}
	if len(slept) != 6 || slept[0] != 10*time.Second {
		t.Errorf("the gate slept %v, want six sleeps of 10 s", slept)
	}

	busy := make([]int64, 100)
	for i := range busy {
		busy[i] = int64(i) * 300
	}
	read, reads = reader(busy...)
	span, waited, err = gate.wait(context.Background(), fakeKindsClock(start, &slept), read)
	if err == nil || !strings.Contains(err.Error(), "its last span read 900 records in 30.0 s, 30.0 a second") || waited != 600*time.Second || *reads != 61 {
		t.Errorf("the gate over a busy database ended %+v after %d reads and %s with %v, want a failure at 600 s naming 30 records a second", span, *reads, waited, err)
	}

	read, _ = reader(500, 520, 10)
	if _, _, err := gate.wait(context.Background(), fakeKindsClock(start, &slept), read); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Errorf("a WAL count that went back gave %v, want the failure that names the reset", err)
	}
}

// TestKindsSettleWaitsForTwoReadingsAlike holds the wait both commands take after a kind's last
// write (flushSettle): its first reading comes Flush after the write, then one every Every, and it
// answers the first two in a row alike; readings that still differ Limit after the first end it
// with errUnsettled and the last two.
func TestKindsSettleWaitsForTwoReadingsAlike(t *testing.T) {
	t.Parallel()
	s := flushSettle{Flush: 12 * time.Second, Every: 5 * time.Second, Limit: 60 * time.Second}
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	reader := func(counts ...int) func(context.Context) (int, error) {
		n := 0
		return func(context.Context) (int, error) {
			c := counts[min(n, len(counts)-1)]
			n++
			return c, nil
		}
	}
	same := func(a, b int) (bool, error) { return a == b, nil }

	var slept []time.Duration
	previous, last, err := settle(context.Background(), s, fakeKindsClock(start, &slept), reader(7, 9, 11, 11, 12), same)
	if err != nil || previous != 11 || last != 11 {
		t.Errorf("settle answered %d and %d (%v), want the third and fourth readings, 11 and 11", previous, last, err)
	}
	if want := []time.Duration{12 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second}; len(slept) != len(want) || slept[0] != want[0] || slept[3] != want[3] {
		t.Errorf("settle slept %v, want %v", slept, want)
	}

	moving := make([]int, 40)
	for i := range moving {
		moving[i] = i
	}
	previous, last, err = settle(context.Background(), s, fakeKindsClock(start, &slept), reader(moving...), same)
	if !errors.Is(err, errUnsettled) || previous != 11 || last != 12 {
		t.Errorf("settle over readings that never agree answered %d and %d with %v, want errUnsettled with the 12th and 13th readings", previous, last, err)
	}
}

// TestKindsPickTakesTheListedIssuesFirst holds the pick both commands write on
// (pickKindsIssues) against Dispatch's schema: of a project's open issues without the label
// legion, the status issue is the first todo or backlog root with no open child and the other
// three follow it, those the run lists first and then the rest by number; a project with no such
// root, or with fewer than four open issues, is refused, naming it.
func TestKindsPickTakesTheListedIssuesFirst(t *testing.T) {
	ctx := context.Background()
	db := storetest.Open(t)
	write := func(statement string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	write(`insert into people (email) values ('person-0')`)
	write(`insert into projects (key, name, default_assignee) values ('P01', 'P01', 'person-0'), ('P02', 'P02', 'person-0')`)
	// P01-1 is in progress, P01-2 done, P01-3 labelled legion, P01-4 a todo root with an open child
	// (P01-5), P01-6 a backlog child, P01-7 a backlog root with no open child, P01-8 to P01-10 todo
	// roots. P02 holds three open issues.
	write(`insert into issues (key, project_key, number, title, status, created_by, rank, parent_key, labels)
		select v.key, split_part(v.key, '-', 1), split_part(v.key, '-', 2)::int, 'Issue ' || v.key, v.status,
			'{"kind": "user", "id": "person-0"}', 'r' || split_part(v.key, '-', 2), v.parent, v.labels
		from (values ('P01-1', 'in_progress', null, '{}'::text[]), ('P01-2', 'done', null, '{}'), ('P01-3', 'todo', null, '{legion}'),
			('P01-4', 'todo', null, '{}'), ('P01-5', 'todo', 'P01-4', '{}'), ('P01-6', 'backlog', 'P01-4', '{}'),
			('P01-7', 'backlog', null, '{}'), ('P01-8', 'todo', null, '{}'), ('P01-9', 'todo', null, '{}'), ('P01-10', 'todo', null, '{}'),
			('P02-1', 'todo', null, '{}'), ('P02-2', 'todo', null, '{}'), ('P02-3', 'todo', null, '{}')) v (key, status, parent, labels)`)

	keys := func(p kindsPick) string {
		return strings.Join([]string{p.Status.Key, p.Status.Status, p.Append.Key, p.Rank.Key, p.Anchor.Key, p.OtherStatus()}, " ")
	}
	for _, c := range []struct {
		name   string
		listed []string
		want   string
	}{
		{"by number", nil, "P01-7 backlog P01-1 P01-4 P01-5 todo"},
		{"the listed first", []string{"P01-9", "P01-10", "P01-3", "P02-1"}, "P01-9 todo P01-10 P01-1 P01-4 backlog"},
	} {
		pick, err := pickKindsIssues(ctx, db.Pool, "P01", c.listed)
		if err != nil || keys(pick) != c.want {
			t.Errorf("%s: the pick is %q (%v), want %q", c.name, keys(pick), err, c.want)
		}
	}
	if _, err := pickKindsIssues(ctx, db.Pool, "P02", nil); err == nil || !strings.Contains(err.Error(), "P02 holds fewer than four open issues") {
		t.Errorf("a project of three open issues gave %v, want the refusal that names P02", err)
	}
	write(`update issues set status = 'in_progress' where key in ('P01-7', 'P01-8', 'P01-9', 'P01-10')`)
	if _, err := pickKindsIssues(ctx, db.Pool, "P01", nil); err == nil || !strings.Contains(err.Error(), "of the open issues of P01, none is todo or backlog") {
		t.Errorf("a project with no todo or backlog root free of open children gave %v, want the refusal that names P01", err)
	}

	var raw []byte
	if err := db.Pool.QueryRow(ctx, heapOnlyReadingStatement, "append", "after").Scan(&raw); err != nil {
		t.Fatalf("the heap-only reading on Dispatch's schema: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"phase", "when", "at", "epoch", "lsn", "records", "fpi", "bytes", "n_tup_ins", "n_tup_upd", "n_tup_hot_upd",
		"autovacuum_count", "autoanalyze_count", "total_autovacuum_time", "total_autoanalyze_time", "issue_last_event", "events_n_tup_ins"} {
		if _, ok := fields[field]; !ok {
			t.Errorf("the heap-only reading holds no %s, which kinds_summary reads: %s", field, raw)
		}
	}
	if fields["phase"] != "append" || fields["when"] != "after" {
		t.Errorf("the reading names the phase %v at %v, want append after", fields["phase"], fields["when"])
	}
}

// TestKindsWALOfTableCountsItsIndexAndTOAST holds walOfTable: a table's WAL is its heap's, its
// indexes', its TOAST table's and the TOAST index's records and bytes, and no other table's.
func TestKindsWALOfTableCountsItsIndexAndTOAST(t *testing.T) {
	t.Parallel()
	text := func(s string) *string { return &s }
	row := func(relation, owner *string, records, bytes int64) walRelation {
		return walRelation{Relation: relation, OwningTable: owner, ResourceManager: "Heap", RecordType: "HOT_UPDATE", Records: records, Bytes: bytes}
	}
	side := text("issue_list_times")
	rows := []walRelation{
		row(text("issue_list_times"), side, 2, 100),
		row(text("issue_list_times_pkey"), side, 1, 30),
		row(text("pg_toast.pg_toast_4242"), side, 1, 7),
		row(text("pg_toast.pg_toast_4242_index"), side, 1, 5),
		row(text("issues"), text("issues"), 40, 1000),
		row(text("issues_list_order"), text("issues"), 20, 2000),
		row(text("pg_toast.pg_toast_17"), text("issues"), 3, 300),
		row(text("events"), text("events"), 10, 500),
		row(text("issue_list_times_archive"), text("issue_list_times_archive"), 6, 600),
		row(nil, nil, 9, 9999),
	}
	if records, bytes := walOfTable(rows, "issue_list_times"); records != 5 || bytes != 142 {
		t.Errorf("issue_list_times's WAL is %d records and %d bytes, want 5 and 142: its heap, its index, its TOAST table and the TOAST index, and no row of issues, events, another table or an unresolved relation",
			records, bytes)
	}
}

// TestKindsWordIsTheLettersOfTheSeedsHash holds kindsWord to the word the kinds phase's creates
// carry: `printf 'kinds 0' | sha256sum | cut -c1-16 | tr 0-9a-f a-p` printed bomegdgbeadcnmhd.
func TestKindsWordIsTheLettersOfTheSeedsHash(t *testing.T) {
	t.Parallel()
	if got := kindsWord("kinds 0", 16); got != "bomegdgbeadcnmhd" {
		t.Errorf("kindsWord(kinds 0, 16) = %q, want bomegdgbeadcnmhd", got)
	}
}

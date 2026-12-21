package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movingKindsClock is a fake clock at start that moves to each wait as it is armed, so a wait of
// the protocol ends at once with the clock at the moment it named.
func movingKindsClock(t *testing.T, start time.Time) *clocktest.Fake {
	t.Helper()
	fake := clocktest.New(start)
	fake.MoveAtEachArm(t)
	return fake
}

// TestKindsGateWaitsForTheFirstQuietSpanOfTheWAL holds the quiet gate both commands wait on
// (walGate): it reads the WAL every Every on its clock, judges the span of the last Span of
// readings once it has one, passes the first span at or under Bound records a second, and fails
// once a busy span is read Limit after its start, naming that span's rate; a count below the one
// before it fails at once.
func TestKindsGateWaitsForTheFirstQuietSpanOfTheWAL(t *testing.T) {
	t.Parallel()
	gate := walGate{Every: 10 * time.Second, Span: 30 * time.Second, Bound: 5, Limit: 600 * time.Second}
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	// reader reads the counts in turn, each at the time of the clock it waits on, and the last
	// again; at holds when each was read, from start.
	reader := func(records ...int64) (*clocktest.Fake, func(context.Context) (walCount, error), *[]time.Duration) {
		fake := movingKindsClock(t, start)
		var at []time.Duration
		return fake, func(context.Context) (walCount, error) {
			now := fake.Now()
			c := walCount{Records: records[min(len(at), len(records)-1)], Epoch: float64(now.Unix())}
			at = append(at, now.Sub(start))
			return c, nil
		}, &at
	}

	// 600 records in the span of the first four readings (20 a second), then 440 and 280 in the next
	// two spans, and 120 in the span from the fourth reading to the seventh (4 a second).
	fake, read, at := reader(0, 200, 400, 600, 640, 680, 720)
	span, waited, err := gate.wait(context.Background(), fake, read)
	if err != nil || len(*at) != 7 || span != (walSpan{Records: 120, Seconds: 30}) || waited != 60*time.Second {
		t.Errorf("the gate over a busy start passed %+v after %d reads and %s (%v), want the span of 120 records in 30 s after 7 reads and 60 s", span, len(*at), waited, err)
	}
	if want := []time.Duration{0, 10 * time.Second, 20 * time.Second, 30 * time.Second, 40 * time.Second, 50 * time.Second, 60 * time.Second}; !slices.Equal(*at, want) {
		t.Errorf("the gate read at %v from its start, want %v: a read every 10 s", *at, want)
	}

	busy := make([]int64, 100)
	for i := range busy {
		busy[i] = int64(i) * 300
	}
	fake, read, at = reader(busy...)
	span, waited, err = gate.wait(context.Background(), fake, read)
	if err == nil || !strings.Contains(err.Error(), "its last span read 900 records in 30.0 s, 30.0 a second") || waited != 600*time.Second || len(*at) != 61 {
		t.Errorf("the gate over a busy database ended %+v after %d reads and %s with %v, want a failure at 600 s naming 30 records a second", span, len(*at), waited, err)
	}

	fake, read, _ = reader(500, 520, 10)
	if _, _, err := gate.wait(context.Background(), fake, read); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Errorf("a WAL count that went back gave %v, want the failure that names the reset", err)
	}
}

// TestKindsSettleWaitsForTwoReadingsAlike holds the wait both commands take after a kind's last
// write (flushSettle): its first reading comes Flush after the write on its clock, then one every
// Every, and it answers the first two in a row alike; readings that still differ Limit after the
// first end it with errUnsettled and the last two.
func TestKindsSettleWaitsForTwoReadingsAlike(t *testing.T) {
	t.Parallel()
	s := flushSettle{Flush: 12 * time.Second, Every: 5 * time.Second, Limit: 60 * time.Second}
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	// reader reads the counts in turn and the last again; at holds when each was read on fake,
	// from start.
	reader := func(fake *clocktest.Fake, at *[]time.Duration, counts ...int) func(context.Context) (int, error) {
		return func(context.Context) (int, error) {
			c := counts[min(len(*at), len(counts)-1)]
			*at = append(*at, fake.Now().Sub(start))
			return c, nil
		}
	}
	same := func(a, b int) (bool, error) { return a == b, nil }

	fake := movingKindsClock(t, start)
	var at []time.Duration
	previous, last, err := settle(context.Background(), s, fake, reader(fake, &at, 7, 9, 11, 11, 12), same)
	if err != nil || previous != 11 || last != 11 {
		t.Errorf("settle answered %d and %d (%v), want the third and fourth readings, 11 and 11", previous, last, err)
	}
	if want := []time.Duration{12 * time.Second, 17 * time.Second, 22 * time.Second, 27 * time.Second}; !slices.Equal(at, want) {
		t.Errorf("settle read at %v after the write, want %v: 12 s after it and then every 5 s", at, want)
	}

	moving := make([]int, 40)
	for i := range moving {
		moving[i] = i
	}
	fake, at = movingKindsClock(t, start), nil
	previous, last, err = settle(context.Background(), s, fake, reader(fake, &at, moving...), same)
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
}

// TestKindsWordIsTheLettersOfTheSeedsHash holds kindsWord to the word the kinds phase's creates
// carry: `printf 'kinds 0' | sha256sum | cut -c1-16 | tr 0-9a-f a-p` printed bomegdgbeadcnmhd.
func TestKindsWordIsTheLettersOfTheSeedsHash(t *testing.T) {
	t.Parallel()
	if got := kindsWord("kinds 0", 16); got != "bomegdgbeadcnmhd" {
		t.Errorf("kindsWord(kinds 0, 16) = %q, want bomegdgbeadcnmhd", got)
	}
}

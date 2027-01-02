package graphcensus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type countedSleeps struct {
	clock.Clock
	slept  int
	during func(sleep int)
}

func (c *countedSleeps) Sleep(context.Context, time.Duration) error {
	c.slept++
	if c.during != nil {
		c.during(c.slept)
	}
	return nil
}

func plantLinkFacts(t *testing.T, database *store.Store) {
	t.Helper()
	storetest.PastTheTriggers(t, database, "plant the facts", `delete from graph_tuples`, `
		insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select seq, from_kind, from_id, kind, to_kind, to_id, '2026-12-01 12:00:00+00', '{"kind":"user","id":"alice"}', 0, asserted
		from (values
			(1, 'block', 'ONE-1/spec#a', 'mentions', 'issue', 'ONE-2', true),
			(2, 'block', 'ONE-1/spec#a', 'in_document', 'artifact', 'ONE-1/spec', true),
			(3, 'block', 'ONE-1/spec#a', 'needs', 'block', 'ONE-1/spec#b', true),
			(4, 'block', 'ONE-1/spec#a', 'parent', 'block', 'ONE-1/spec#b', true),
			(5, 'block', 'ONE-1/spec#a', 'serves', 'block', 'ONE-1/spec#b', true),
			(6, 'block', 'ONE-1/spec#a', 'attests', 'block', 'ONE-1/spec#b', true),
			(7, 'block', 'ONE-1/spec#a', 'shaped', 'block', 'ONE-1/spec#b', true),
			(8, 'block', 'ONE-1/spec#a', 'from_ask', 'ask', '0b0b7a52-6d3f-4c57-9d5b-0c6a3e6f7a10', true),
			(20, 'block', 'ONE-1/spec#a', 'mentions', 'issue', 'ONE-2', false),
			(21, 'block', 'ONE-1/spec#a', 'decided_by', 'person', 'alice', true),
			(22, 'block', 'ONE-1/spec#a', 'parent', 'value', 'b', true),
			(23, 'block', 'lens/finding/body', 'mentions', 'issue', 'ONE-2', true),
			(24, 'ask', '0b0b7a52-6d3f-4c57-9d5b-0c6a3e6f7a10', 'shaped', 'block', 'ONE-1/spec#b', true),
			(25, 'ask', '0b0b7a52-6d3f-4c57-9d5b-0c6a3e6f7a10', 'answered_by', 'person', 'alice', true),
			(26, 'comment', '0b0b7a52-6d3f-4c57-9d5b-0c6a3e6f7a11', 'mentions', 'issue', 'ONE-2', true)
		) fact (seq, from_kind, from_id, kind, to_kind, to_id, asserted)`)
}

func factsLeft(t *testing.T, database *store.Store) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select seq from graph_tuples order by seq`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return left
}

func linkFactsRunOn(t *testing.T, database *store.Store, c clock.Clock, progress func(LinkFactsReport)) *LinkFactsRun {
	t.Helper()
	conn, err := store.Connect(t.Context(), database.Pool.Config().ConnString(), "link facts test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	run := NewLinkFactsRun(conn, c, progress)
	run.seqs = 6
	run.lockTimeout = 20 * time.Millisecond
	return run
}

var (
	everyPlantedFact = []int64{1, 2, 3, 4, 5, 6, 7, 8, 20, 21, 22, 23, 24, 25, 26}
	factsOfNoText    = []int64{2, 21, 22, 23, 25, 26}
)

func TestLinkFactsGoInAscendingBatchesAndEveryOtherFactStays(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plantLinkFacts(t, database)
	var left [][]int64
	sleeps := &countedSleeps{Clock: clock.Real()}
	run := linkFactsRunOn(t, database, sleeps, func(LinkFactsReport) { left = append(left, factsLeft(t, database)) })

	want := LinkFactsReport{Batches: 5, Facts: 9, At: 26, Top: 26}
	counted, err := run.Count(t.Context())
	if err != nil || counted != want {
		t.Fatalf("the count is %+v, %v, want %+v", counted, err, want)
	}
	if !slices.Equal(left[len(left)-1], everyPlantedFact) || sleeps.slept != 0 {
		t.Fatalf("the count left %v and slept %d times, want every fact and no rest", left[len(left)-1], sleeps.slept)
	}

	left = nil
	deleted, err := run.Delete(t.Context())
	if err != nil || deleted != want {
		t.Fatalf("the deletion is %+v, %v, want %+v", deleted, err, want)
	}
	afterEach := [][]int64{
		{2, 7, 8, 20, 21, 22, 23, 24, 25, 26},
		{2, 20, 21, 22, 23, 24, 25, 26},
		{2, 20, 21, 22, 23, 24, 25, 26},
		factsOfNoText,
		factsOfNoText,
	}
	if !slices.EqualFunc(left, afterEach, slices.Equal) {
		t.Errorf("the facts after each batch are %v, want %v", left, afterEach)
	}
	if sleeps.slept != 5 {
		t.Errorf("the deletion rested %d times, want once after each of the 5 batches", sleeps.slept)
	}
	var marks int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from backlink_pending`).Scan(&marks); err != nil || marks != 0 {
		t.Errorf("the deletion marked %d kept counts (%v), want none", marks, err)
	}

	again, err := run.Delete(t.Context())
	if want := (LinkFactsReport{Batches: 5, At: 26, Top: 26}); err != nil || again != want {
		t.Errorf("a second deletion is %+v, %v, want %+v", again, err, want)
	}
}

func TestLinkFactsWaitForTheKeyFillOfTheirTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, row := range []struct {
		name, fill string
		holds      bool
	}{
		{name: "no fill of the table", fill: `delete from key_fills where table_name = 'graph_tuples'`},
		{name: "a fill that has not begun", fill: `insert into key_fills (table_name) values ('graph_tuples')`},
		{name: "a fill under way", fill: `update key_fills set started_at = now() where table_name = 'graph_tuples'`, holds: true},
		{name: "a fill that has ended", fill: `update key_fills set done_at = now() where table_name = 'graph_tuples'`},
	} {
		plantLinkFacts(t, database)
		executeStatements(t, database, row.fill)
		_, err := linkFactsRunOn(t, database, &countedSleeps{Clock: clock.Real()}, func(LinkFactsReport) {}).Delete(t.Context())
		want := factsOfNoText
		if row.holds {
			want = everyPlantedFact
		}
		if left := factsLeft(t, database); errors.Is(err, ErrKeyFillHoldsLinkFacts) != row.holds || (!row.holds && err != nil) || !slices.Equal(left, want) {
			t.Errorf("%s: the deletion ends with %v and leaves %v, want held back: %t, and %v", row.name, err, left, row.holds, want)
		}
	}
}

func TestLinkFactsTryABatchAgainThatMeetsALockedFact(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	plantLinkFacts(t, database)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `select from graph_tuples where seq = 3 for update`); err != nil {
		t.Fatal(err)
	}
	sleeps := &countedSleeps{Clock: clock.Real(), during: func(sleep int) {
		if sleep == 2 {
			_ = holder.Rollback(context.Background())
		}
	}}
	report, err := linkFactsRunOn(t, database, sleeps, func(LinkFactsReport) {}).Delete(t.Context())
	if err != nil || report.Facts != 9 || !slices.Equal(factsLeft(t, database), factsOfNoText) {
		t.Errorf("the deletion is %+v, %v, and leaves %v, want 9 facts deleted after two tries that met the lock", report, err, factsLeft(t, database))
	}
}

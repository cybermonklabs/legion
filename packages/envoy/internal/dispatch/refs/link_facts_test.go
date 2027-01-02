package refs

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type linkFactsClock struct {
	clock.Clock
	now, first time.Time
	rests      []time.Duration
	tooShort   bool
	asleep     func(rest int)
}

func (c *linkFactsClock) Now() time.Time {
	c.now = c.now.Add(time.Second)
	if c.first.IsZero() {
		c.first = c.now
	}
	return c.now
}

func (c *linkFactsClock) Sleep(ctx context.Context, rest time.Duration) error {
	c.tooShort = c.tooShort || rest < c.now.Sub(c.first)
	c.first = time.Time{}
	c.rests = append(c.rests, rest)
	if c.asleep != nil {
		c.asleep(len(c.rests))
	}
	return ctx.Err()
}

func (c *linkFactsClock) deletion(database *store.Store) *LinkFacts {
	deletion := NewLinkFacts(database, slog.New(slog.DiscardHandler), c, 0)
	deletion.batch = 6
	return deletion
}

func openWithLinkFacts(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	storetest.PastTheTriggers(t, database, "plant the facts",
		`alter table graph_tuples disable trigger link_facts_closed`,
		`delete from graph_tuples`, `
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
	return database
}

var (
	everyPlantedFact = []int64{1, 2, 3, 4, 5, 6, 7, 8, 20, 21, 22, 23, 24, 25, 26}
	factsOfNoText    = []int64{2, 21, 22, 23, 25, 26}
)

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

func assertLinkFactsEnded(t *testing.T, database *store.Store, facts int64) {
	t.Helper()
	var ended bool
	var counted int64
	if err := database.Pool.QueryRow(t.Context(), `select copied_at is not null, (counts ->> 'facts')::bigint from table_copies where copy = $1`, LinkFactsDeletion).
		Scan(&ended, &counted); err != nil || !ended || counted != facts {
		t.Errorf("the row of the deletion has ended: %t, with %d facts (%v), want an end with %d", ended, counted, err, facts)
	}
}

func TestLinkFactsGoInAscendingBatchesAndEveryOtherFactStays(t *testing.T) {
	t.Parallel()
	database := openWithLinkFacts(t)
	var left [][]int64
	slept := &linkFactsClock{}
	slept.asleep = func(int) { left = append(left, factsLeft(t, database)) }
	slept.deletion(database).Run(t.Context())

	want := [][]int64{
		{2, 7, 8, 20, 21, 22, 23, 24, 25, 26},
		{2, 20, 21, 22, 23, 24, 25, 26},
		{2, 20, 21, 22, 23, 24, 25, 26},
		factsOfNoText,
	}
	if !slices.EqualFunc(left, want, slices.Equal) || !slices.Equal(factsLeft(t, database), factsOfNoText) {
		t.Errorf("the facts behind each batch are %v and then %v, want %v and then %v", left, factsLeft(t, database), want, factsOfNoText)
	}
	if slept.tooShort {
		t.Errorf("the rests were %v, and one was shorter than its batch", slept.rests)
	}
	assertLinkFactsEnded(t, database, 9)
	var marks int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from backlink_pending`).Scan(&marks); err != nil || marks != 0 {
		t.Errorf("the deletion marked %d kept counts (%v), want none", marks, err)
	}

	again := &linkFactsClock{}
	again.deletion(database).Run(t.Context())
	if len(again.rests) != 0 {
		t.Errorf("a process that starts after the end took %d batches, want none", len(again.rests))
	}
}

func TestLinkFactsGoOnWhereTheLastProcessStopped(t *testing.T) {
	t.Parallel()
	database := openWithLinkFacts(t)
	ctx, stop := context.WithCancel(t.Context())
	(&linkFactsClock{asleep: func(int) { stop() }}).deletion(database).Run(ctx)
	storetest.PastTheTriggers(t, database, "plant a fact behind the place", `
		insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values (3, 'block', 'ONE-1/spec#a', 'needs', 'block', 'ONE-1/spec#b', '2026-12-01 12:00:00+00', '{}', 0, true)`)

	(&linkFactsClock{}).deletion(database).Run(t.Context())
	if left, want := factsLeft(t, database), slices.Insert(slices.Clone(factsOfNoText), 1, 3); !slices.Equal(left, want) {
		t.Errorf("the second process left %v, want %v: the first batch is not its own", left, want)
	}
	assertLinkFactsEnded(t, database, 9)
}

func TestLinkFactsWaitAndDeleteNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, begin, end string }{
		{
			name:  "while the key fill of the table is under way",
			begin: `insert into key_fills (table_name, started_at) values ('graph_tuples', now()) on conflict (table_name) do update set started_at = now(), done_at = null`,
			end:   `update key_fills set done_at = now() where table_name = 'graph_tuples'`,
		},
		{
			name:  "while another process has the batch",
			begin: `select from table_copies where copy = 'link_facts_deletion' for update`,
			end:   `rollback`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openWithLinkFacts(t)
			other, err := database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer other.Release()
			if row.end == `rollback` {
				if _, err := other.Exec(t.Context(), `begin`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := other.Exec(t.Context(), row.begin); err != nil {
				t.Fatal(err)
			}
			slept := &linkFactsClock{}
			slept.asleep = func(rest int) {
				if rest > 2 {
					return
				}
				if left := factsLeft(t, database); !slices.Equal(left, everyPlantedFact) || slept.rests[rest-1] != linkFactsIdleWait {
					t.Errorf("try %d left %v and waited %s, want every fact and %s", rest, left, slept.rests[rest-1], linkFactsIdleWait)
				}
				if rest == 2 {
					if _, err := other.Exec(t.Context(), row.end); err != nil {
						t.Errorf("end the wait: %v", err)
					}
				}
			}
			slept.deletion(database).Run(t.Context())
			if left := factsLeft(t, database); !slices.Equal(left, factsOfNoText) {
				t.Errorf("after the wait %v is left, want %v", left, factsOfNoText)
			}
			assertLinkFactsEnded(t, database, 9)
		})
	}
}

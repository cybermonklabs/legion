package events

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The page begins at events that already have their state, over a finished history, and is explained
// from the statement and the arguments that the seed ran.
func TestDeliveryStateSeedPageReadsItsOwnEventsHoweverManyAreMissing(t *testing.T) {
	t.Parallel()
	const history, skipped, page = 5000, 100, 500
	for _, missing := range []int{1000, 10000} {
		t.Run(fmt.Sprintf("with %d events missing", missing), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			insert := `insert into events (seq, type, actor, payload, notify, published_at)
				select n, 'test.delivery_seed', '{"kind":"system","id":"test"}', jsonb_build_object('body', repeat('same body ', 160)), false, now()
				from generate_series($1::int, $2::int) n`
			for _, step := range []struct {
				sql  string
				args []any
			}{
				{insert, []any{1, history}},
				{`alter table events disable trigger event_delivery_insert`, nil},
				{insert, []any{history + 1, history + missing}},
				{`alter table events enable trigger event_delivery_insert`, nil},
				{`update event_delivery_rollout set seeded = false, through_id = (select max(id) from events),
					cursor_id = (select id from events where seq = $1::int)`, []any{history - skipped}},
				{`analyze events, event_delivery_state`, nil},
			} {
				if _, err := database.Pool.Exec(ctx, step.sql, step.args...); err != nil {
					t.Fatalf("%s: %v", step.sql, err)
				}
			}
			var newest int64
			if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&newest); err != nil {
				t.Fatal(err)
			}
			statements := &storetest.StatementArgsRecorder{}
			if done, err := storetest.TracedStore(t, database, statements).SeedDeliveryState(ctx, newest, page); err != nil || done {
				t.Fatalf("the first page answered done %t: %v", done, err)
			}
			var seeded int
			var next int64
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from event_delivery_state),
				       (select id from events where id <= (select cursor_id from event_delivery_rollout) order by id desc offset $1 limit 1)
			`, skipped).Scan(&seeded, &next); err != nil || seeded != history+page-skipped {
				t.Fatalf("the first page left %d events with a state, want the %d of the history and the %d that the page added: %v", seeded, history, page-skipped, err)
			}
			pages := statements.Matching("insert into event_delivery_state")
			if len(pages) != 1 || len(pages[0].Args) != 3 {
				t.Fatalf("the first page ran %+v, want one statement of a cursor, a bound and a size", pages)
			}
			statement := explaintest.Statement{SQL: pages[0].SQL, Args: []any{next, pages[0].Args[1], pages[0].Args[2]}}
			for _, mode := range explaintest.PlanCacheModes {
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
				read := 0.0
				for _, scan := range explaintest.ScanReads(t, plan) {
					if scan.Relation == "events" {
						read += scan.RowsRead
					}
				}
				if read < page || read > 2*page {
					t.Errorf("under %s a page of %d reads %.0f of the %d events, want each of its own at most twice:\n%s", mode, page, read, history+missing, plan)
				}
			}
		})
	}
}

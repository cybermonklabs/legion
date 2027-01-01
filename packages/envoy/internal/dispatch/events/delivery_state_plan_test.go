package events

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

var seedPageReads = regexp.MustCompile(`\b(from|join) (events|event_delivery_state)\b`)

// The page begins at events that already have their state, over a finished history. Each statement of the
// page that reads an event or its state is explained with the arguments that the seed ran it with, on the
// rows that the seed found.
func TestDeliveryStateSeedPageReadsItsOwnEventsHoweverLongTheLogIs(t *testing.T) {
	t.Parallel()
	const skipped, page = 100, 500
	for _, log := range []struct{ history, missing int }{{5000, 1000}, {5000, 10000}, {50000, 1000}} {
		t.Run(fmt.Sprintf("with %d events finished and %d missing", log.history, log.missing), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				for _, step := range []struct {
					sql  string
					args []any
				}{
					{`set local session_replication_role = replica`, nil},
					{`insert into events (seq, type, actor, payload, notify, published_at)
						select n, 'test.delivery_seed', '{"kind":"system","id":"test"}', jsonb_build_object('body', repeat('same body ', 16)), false, now()
						from generate_series(1, $1::int) n`, []any{log.history + log.missing}},
					{`insert into event_delivery_state (id, published_at) select id, published_at from events where seq <= $1::int`, []any{log.history}},
					{`update event_delivery_rollout set seeded = false, through_id = (select max(id) from events),
						cursor_id = (select id from events where seq = $1::int)`, []any{log.history - skipped}},
				} {
					if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
						return fmt.Errorf("%s: %w", step.sql, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `analyze events, event_delivery_state`); err != nil {
				t.Fatal(err)
			}
			var finished, newest int64
			if err := database.Pool.QueryRow(ctx, `select (select max(id) from event_delivery_state), max(id) from events`).Scan(&finished, &newest); err != nil {
				t.Fatal(err)
			}
			statements := &storetest.StatementArgsRecorder{}
			if done, err := storetest.TracedStore(t, database, statements).SeedDeliveryState(ctx, newest, page); err != nil || done {
				t.Fatalf("the first page answered done %t: %v", done, err)
			}
			if tag, err := database.Pool.Exec(ctx, `delete from event_delivery_state where id > $1`, finished); err != nil || tag.RowsAffected() != page-skipped {
				t.Fatalf("the first page added %d states, want the %d that were missing: %v", tag.RowsAffected(), page-skipped, err)
			}
			for _, mode := range explaintest.PlanCacheModes {
				read, scans := map[string]float64{}, map[string]int{}
				var plans strings.Builder
				for _, statement := range statements.Matching() {
					if !seedPageReads.MatchString(statement.SQL) {
						continue
					}
					plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: statement.SQL, Args: statement.Args}, mode, "json")
					fmt.Fprintf(&plans, "%s\n", plan)
					for _, scan := range explaintest.ScanReads(t, plan) {
						if scan.Node.Type != "ModifyTable" {
							read[scan.Relation] += scan.RowsRead
							scans[scan.Relation]++
						}
					}
				}
				if read["events"] < page || read["events"] > 2*page+1 {
					t.Errorf("under %s a page of %d reads %.0f of the %d events, want each of its own at most twice and one more:\n%s",
						mode, page, read["events"], log.history+log.missing, plans.String())
				}
				if scans["event_delivery_state"] == 0 || read["event_delivery_state"] > page {
					t.Errorf("under %s a page of %d reads %.0f of the %d states in %d scans, want at most one for each of its own events:\n%s",
						mode, page, read["event_delivery_state"], log.history, scans["event_delivery_state"], plans.String())
				}
			}
		})
	}
}

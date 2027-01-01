package outbox

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox/copyrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

// The owner owes the same events at each size, and none of them holds the mention, so the query runs
// whole: the holder's part, then that of the role routes.
func TestTheMentionQueryReadsItsOwnersOwedEventsHoweverManyOtherOwnersOwe(t *testing.T) {
	t.Parallel()
	const own, most = 10, 60
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			fewest := map[string]float64{}
			for _, others := range []int{1000, 10000} {
				database, mention := seedMentionAmongOwed(t, mode, own, others)
				trace := &statementTracer{}
				holder, err := copyrule.Holder(t.Context(), tracedStore(t, database, trace).Pool, mention, "notifications.agent.mentioned", nil)
				if err != nil || holder != nil {
					t.Fatalf("beside %d events of other owners the mention waits behind %+v, want nothing: %v", others, holder, err)
				}
				queries := trace.matching("event_delivery_outstanding")
				if len(queries) != 1 {
					t.Fatalf("the read of what the mention waits behind ran %d statements, want one", len(queries))
				}
				for _, planMode := range explaintest.PlanCacheModes {
					plan := explaintest.ExplainBuffered(t, t.Context(), database.Pool,
						explaintest.Statement{SQL: queries[0].sql, Args: queries[0].args}, planMode, "json")
					read := map[string]float64{}
					for _, scan := range explaintest.ScanReads(t, plan) {
						read[scan.Relation] += scan.RowsRead
					}
					for _, relation := range []string{"events", "event_delivery_state", "event_delivery_queue"} {
						if read[relation] < own || read[relation] > most {
							t.Errorf("under %s, beside %d events of other owners, the query reads %.0f rows of %s, want from the %d that its owner owes to %d:\n%s",
								planMode, others, read[relation], relation, own, most, plan)
						}
					}
					root := explaintest.Nodes(t, plan)[0]
					buffers := root.SharedHitBlocks + root.SharedReadBlocks
					if before, ok := fewest[planMode]; ok && buffers > 2*before {
						t.Errorf("under %s the query reads %.0f buffers beside %d events of other owners and %.0f beside a tenth of them, want at most twice as many:\n%s",
							planMode, buffers, others, before, plan)
					}
					fewest[planMode] = buffers
				}
			}
		})
	}
}

func seedMentionAmongOwed(t *testing.T, mode string, own, others int) (database *store.Store, mention int64) {
	t.Helper()
	const history, perOwner = 5000, 10
	database = seedOwedAmongHistory(t, mode, history, own)
	newest := history + own + 2
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into issues (key, project_key, number, title, created_by, rank)
			select 'T-' || n, 'TT', n, 'Another owner', '{"kind":"user","id":"alice"}', 'V'
			from generate_series(2, 1 + $1::int) n`, []any{others / perOwner}},
		{`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'T-' || (2 + (n - 1) / $2::int), 1 + (n - 1) % $2::int, 'issue.updated', '{"kind":"system","id":"queued"}', '{}', false
			from generate_series(1, $1::int) n`, []any{others, perOwner}},
		{`update event_delivery_state set owed_keys = '{notifications.agent.other,notifications.role.reviewer}', owed_seq = $1::int
			where published_at is null and id in (select id from events where issue_key = 'T-1')`, []any{newest}},
	} {
		if _, err := database.Pool.Exec(t.Context(), step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
	}
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('T-1', $1, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid()::text), true)
		returning id`, newest).Scan(&mention); err != nil {
		t.Fatalf("insert the mention's comment: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum analyze events, event_delivery_state, event_delivery_queue`); err != nil {
		t.Fatal(err)
	}
	return database, mention
}

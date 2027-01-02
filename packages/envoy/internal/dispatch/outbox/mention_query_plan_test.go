package outbox

import (
	"fmt"
	"math"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The owner owes the same events at each size, and none of them holds the mention, so the query runs
// whole: the holder's part, then that of the role routes.
func TestTheMentionQueryReadsItsOwnersOwedEventsHoweverManyOtherOwnersOwe(t *testing.T) {
	t.Parallel()
	const own, most = 10, 60
	fewest := map[string]float64{}
	for _, others := range []int{1000, 10000} {
		database, mention := seedMentionAmongOwed(t, own, others)
		trace := &storetest.StatementArgsRecorder{}
		holder, err := copyrule.Holder(t.Context(), tracedStore(t, database, trace).Pool, mention, "notifications.agent.mentioned", nil)
		if err != nil || holder != nil {
			t.Fatalf("beside %d events of other owners the mention waits behind %+v, want nothing: %v", others, holder, err)
		}
		queries := trace.Matching("event_delivery_outstanding")
		if len(queries) != 1 {
			t.Fatalf("the read of what the mention waits behind ran %d statements, want one", len(queries))
		}
		for _, planMode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, t.Context(), database.Pool,
				explaintest.Statement{SQL: queries[0].SQL, Args: queries[0].Args}, planMode, "json")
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
}

// The planner takes two costs that differ by less than one in a hundred as equal. A join of the attempt to its answer costs so
// much in a large log that it then reads every attempt for each receipt.
func TestTheReadOfAStatedDeliveryTakesTheAttemptByItsKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	comment := seedThreadComment(t, database, "T-1", "", model.Actor{Kind: "user", ID: "alice"}, nil)
	for _, step := range []string{
		`insert into comment_deliveries (comment_id, target, attempt, delivery, state, session_id)
			select '` + comment + `', 'session:s-' || n, 1, 'steer', 'sent', 's-' || n from generate_series(1, 1000) n`,
		`analyze comment_deliveries`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'T-1', n, 'comment.answered', '{"kind":"session","id":"s-1"}', jsonb_build_object('id', gen_random_uuid()), false from generate_series(1, 20) n`,
		largeLog("events"), largeLog("events_comment_state"), largeLog("events_delivery_receipts"),
	} {
		if _, err := database.Pool.Exec(t.Context(), step); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	for _, planMode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainBuffered(t, t.Context(), database.Pool, explaintest.Statement{
			SQL: statedMentionDeliverySQL, Args: []any{int64(math.MaxInt64), comment, "session:s-77", 1, "s-77"},
		}, planMode, "json")
		attempts := 0
		for _, scan := range explaintest.IndexScans(t, plan) {
			if scan.Relation == "comment_deliveries" && scan.Index == "comment_deliveries_pkey" {
				attempts++
			}
		}
		if attempts != 1 || explaintest.SeqScansRelation(t, plan, "comment_deliveries") || explaintest.SeqScansRelation(t, plan, "events") {
			t.Errorf("under %s the read takes the attempt by its key %d times, want once, and no scan of a whole table:\n%s", planMode, attempts, plan)
		}
	}
}

func largeLog(relation string) string {
	return fmt.Sprintf(`select pg_restore_relation_stats('schemaname', 'public', 'relname', '%[1]s',
		'relpages', greatest(pg_relation_size('public.%[1]s') / current_setting('block_size')::bigint, 1)::integer,
		'reltuples', 20000000::real, 'relallvisible', 0::integer)`, relation)
}

func seedMentionAmongOwed(t *testing.T, own, others int) (database *store.Store, mention int64) {
	t.Helper()
	const history, perOwner = 5000, 10
	database = seedOwedAmongHistory(t, history, own)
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

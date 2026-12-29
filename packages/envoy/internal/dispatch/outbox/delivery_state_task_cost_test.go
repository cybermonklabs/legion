package outbox

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

//nolint:paralleltest // building both histories occupies the same Postgres server as the other tests. Run this fixture before the parallel tests resume.
func TestDeliveryStateTaskClaimCostDoesNotGrowWithCompletedHistory(t *testing.T) {
	modes := []string{"force_custom_plan", "force_generic_plan"}
	healthy, legacy := map[string][]claimCost{}, map[string][]claimCost{}
	for _, completed := range []int{1000, 16000} {
		t.Run(strconv.Itoa(completed), func(t *testing.T) {
			database, live := taskClaimHistory(t, completed)
			box := holding(t, Deps{Store: database})
			args := []any{batchSize, []string{}, model.RecordEventTypes, recordLanePrefix, controllerFeedOwnerPrefix,
				publisherHold, box.instance.String(), box.deps.take.String()}
			conn, err := database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Release()
			for _, mode := range modes {
				cost := taskClaimCost(t, conn, mode, readBatchSQL, args)
				healthy[mode] = append(healthy[mode], cost)
				if !slices.Equal(cost.kept, live) || cost.seqRead != 0 {
					t.Errorf("%s over %d completed targets claimed %s, want %s, and read %d rows sequentially, want none",
						mode, completed, someIDs(cost.kept), someIDs(live), cost.seqRead)
				}
				cost.plans[0].root.walk(func(node planNode) {
					switch node.Relation {
					case "events", "event_delivery_state", "event_delivery_queue", "outbox_task_reconciliations", "outbox_task_reconciliation_queue":
					default:
						return
					}
					if node.NodeType == "Seq Scan" || node.RemovedByFilter != 0 || node.RemovedByRecheck != 0 {
						t.Errorf("%s over %d completed targets: the %s of %s (%s) removed %.0f rows by filter and %.0f by recheck, want no Seq Scan and none removed:\n%s",
							mode, completed, node.NodeType, node.Relation, node.Index, node.RemovedByFilter, node.RemovedByRecheck, cost.plans[0].body)
					}
				})
			}
			for _, index := range []string{
				`create index events_outbox_task_fresh on events (id)
				 where published_at is null and next_attempt_at is null and type = 'workflow.task.dependency_changed' and payload ->> 'pending' = 'true'`,
				`create index events_outbox_task_retry on events (next_attempt_at, id)
				 where published_at is null and next_attempt_at is not null and type = 'workflow.task.dependency_changed' and payload ->> 'pending' = 'true'`,
			} {
				if _, err := conn.Exec(t.Context(), index); err != nil {
					t.Fatal(err)
				}
			}
			for _, mode := range modes {
				walk := taskClaimCost(t, conn, mode, eventWalkTaskClaim(true), args)
				legacy[mode] = append(legacy[mode], walk)
				if !slices.Equal(walk.kept, live) {
					t.Errorf("control: the %s walk of events judged by state claimed %s, want %s", mode, someIDs(walk.kept), someIDs(live))
				}
				raw := taskClaimCost(t, conn, mode, eventWalkTaskClaim(false), args)
				var again int
				if err := conn.QueryRow(t.Context(), `select count(*) from event_delivery_state
					where id = any($1::bigint[]) and published_at is not null`, raw.kept).Scan(&again); err != nil || again == 0 {
					t.Errorf("control: the %s claim judged by events.published_at claimed %d completed targets, want some: %v", mode, again, err)
				}
			}
		})
	}
	if t.Failed() {
		return
	}
	for _, mode := range modes {
		if len(healthy[mode]) != 2 || len(legacy[mode]) != 2 {
			t.Skipf("measured %d of the 2 history sizes, so there are no two figures to compare", len(healthy[mode]))
		}
		small, big := healthy[mode][0], healthy[mode][1]
		if small.rowsRead == 0 || big.rowsRead != small.rowsRead {
			t.Errorf("%s read %d rows over 1,000 completed targets and %d over 16,000, want one figure above zero", mode, small.rowsRead, big.rowsRead)
		}
		if bound := 8 * int64(len(small.kept)); small.rowsRead > bound {
			t.Errorf("%s read %d rows to claim %d targets, want at most %d", mode, small.rowsRead, len(small.kept), bound)
		}
		if bound := small.blocks + small.blocks/2; big.blocks > bound {
			t.Errorf("%s fetched %d blocks over 1,000 completed targets and %d over 16,000, want at most %d", mode, small.blocks, big.blocks, bound)
		}
		small, big = legacy[mode][0], legacy[mode][1]
		if big.rowsRead <= small.rowsRead && big.blocks <= small.blocks+small.blocks/2 {
			t.Errorf("control: the %s walk of events read %d and %d rows and %d and %d blocks, want its cost to grow with completed history",
				mode, small.rowsRead, big.rowsRead, small.blocks, big.blocks)
		}
	}
}

func taskClaimHistory(t *testing.T, completed int) (*store.Store, []int64) {
	t.Helper()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	activateStateOnly(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'T-' || n, 'TT', n, 'Claim fixture', '{"kind":"user","id":"alice"}', 'V'
		from generate_series(2, 53 + $1 / 1000) n;
		insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select 'T-1', n, 'workflow.task.changed', '{"kind":"system","id":"source"}', '{}', false, now()
		from generate_series(1, 1000) n;
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'T-' || (53 + owner), n, 'workflow.task.dependency_changed', '{"kind":"system","id":"dispatch-outbox"}', '{"pending":true}', false
		from generate_series(1, $1 / 1000) owner, generate_series(1, 1000) n;
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'T-2', n, 'workflow.task.dependency_changed', '{"kind":"system","id":"dispatch-outbox"}', '{"pending":true}', false
		from generate_series(1, 10) n;
		insert into events (issue_key, seq, type, actor, payload, notify, next_attempt_at)
		select 'T-3', n, 'workflow.task.dependency_changed', '{"kind":"system","id":"dispatch-outbox"}', '{"pending":true}', false, now() + interval '1 hour'
		from generate_series(1, 1000) n;
		insert into outbox_task_reconciliations (source_event_id, target_issue, target_event_id)
		select source.id, target.issue_key, target.id
		from events target join events source on source.issue_key = 'T-1' and source.seq = target.seq
		where target.type = 'workflow.task.dependency_changed';
		update event_delivery_state s set published_at = now() from events e
		where e.id = s.id and e.type = 'workflow.task.dependency_changed' and e.issue_key not in ('T-2', 'T-3');
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('T-2', 11, 'workflow.task.dependency_changed', '{"kind":"system","id":"unmapped"}', '{"pending":true}', false);
		insert into events (issue_key, seq, type, actor, payload, notify, next_attempt_at)
		select 'T-' || (4 + n % 50), n, 'issue.updated', '{"kind":"system","id":"backed-off"}', '{}', false, now() + interval '1 hour'
		from generate_series(1, 1000) n;
	`, pgx.QueryExecModeSimpleProtocol, completed); err != nil {
		t.Fatalf("seed the completed, live and backed-off targets: %v", err)
	}
	assertTaskQueueInvariant(t, database)
	var live []int64
	var done int
	if err := database.Pool.QueryRow(t.Context(), `select
		(select array_agg(id order by id) from events where issue_key = 'T-2' and seq <= 10),
		(select count(*) from outbox_task_reconciliations r join event_delivery_state s on s.id = r.target_event_id where s.published_at is not null)`,
	).Scan(&live, &done); err != nil || len(live) != 10 || done != completed {
		t.Fatalf("the fixture holds %d live and %d completed targets, want 10 and %d: %v", len(live), done, completed, err)
	}
	const tables = "events, event_delivery_state, event_delivery_queue, outbox_task_reconciliations, outbox_task_reconciliation_queue"
	for _, statement := range []string{"analyze " + tables, "vacuum (index_cleanup on) " + tables} {
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	logTaskClaimQueueStatistics(t, database, completed)
	return database, live
}

func logTaskClaimQueueStatistics(t *testing.T, database *store.Store, completed int) {
	t.Helper()
	var statistics []byte
	if err := database.Pool.QueryRow(t.Context(), `
		with queues as (
			select c.* from pg_class c
			where c.oid in ('event_delivery_queue'::regclass, 'outbox_task_reconciliation_queue'::regclass)
		)
		select jsonb_build_object(
			'tables', (select jsonb_agg(jsonb_build_object(
				'name', q.relname, 'relpages', q.relpages, 'reltuples', q.reltuples,
				'relallvisible', q.relallvisible, 'bytes', pg_relation_size(q.oid),
				'statistics', to_jsonb(s)) order by q.relname)
				from queues q left join pg_stat_user_tables s on s.relid = q.oid),
			'indexes', (select jsonb_agg(jsonb_build_object(
				'name', c.relname, 'relpages', c.relpages, 'reltuples', c.reltuples,
				'bytes', pg_relation_size(c.oid), 'definition', pg_get_indexdef(c.oid),
				'valid', i.indisvalid, 'ready', i.indisready, 'live', i.indislive,
				'check_xmin', i.indcheckxmin, 'statistics', to_jsonb(s)) order by c.relname)
				from pg_index i join pg_class c on c.oid = i.indexrelid
				left join pg_stat_user_indexes s on s.indexrelid = c.oid
				where i.indrelid in (select oid from queues)),
			'columns', (select jsonb_agg(jsonb_build_object(
				'table', tablename, 'column', attname, 'null_fraction', null_frac,
				'distinct', n_distinct, 'correlation', correlation,
				'common_values', most_common_vals::text, 'common_frequencies', most_common_freqs)
				order by tablename, attname)
				from pg_stats where schemaname = 'public'
				  and tablename in ('event_delivery_queue', 'outbox_task_reconciliation_queue')),
			'planner', (select jsonb_object_agg(name, setting) from pg_settings
				where name in ('random_page_cost', 'seq_page_cost', 'effective_cache_size',
					'cpu_tuple_cost', 'cpu_index_tuple_cost', 'cpu_operator_cost', 'default_statistics_target'))
		)`).Scan(&statistics); err != nil {
		t.Fatalf("read queue statistics after %d completed targets: %v", completed, err)
	}
	t.Logf("queue statistics after %d completed targets:\n%s", completed, statistics)
}

func taskClaimCost(t *testing.T, conn *pgxpool.Conn, mode, query string, args []any) claimCost {
	t.Helper()
	ctx := t.Context()
	if _, err := conn.Exec(ctx, "set plan_cache_mode = "+mode); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "prepare task_claim (bigint, text[], text[], text, text, text, uuid, uuid) as "+query, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("prepare the claim: %v\n%s", err, query)
	}
	claim := tracedStatement{sql: "execute task_claim ($1, $2, $3, $4, $5, $6, $7, $8)", args: append([]any{pgx.QueryExecModeSimpleProtocol}, args...)}
	rowsRead, seqRead, blocks, kept := claimReads(t, conn, claim)
	var body []byte
	if err := conn.QueryRow(ctx, "explain (analyze, buffers, format json) "+claim.sql, claim.args...).Scan(&body); err != nil {
		t.Fatalf("explain the claim: %v\n%s", err, query)
	}
	var explained []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(body, &explained); err != nil || len(explained) != 1 {
		t.Fatalf("decode the plan: %v\n%s", err, body)
	}
	if _, err := conn.Exec(ctx, "deallocate task_claim"); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s read %d rows, %d of them sequentially, fetched %d blocks and claimed %s:\n%s", mode, rowsRead, seqRead, blocks, someIDs(kept), body)
	return claimCost{rowsRead: rowsRead, seqRead: seqRead, blocks: blocks, kept: kept, plans: []explainedPlan{{root: explained[0].Plan, body: body}}}
}

func eventWalkTaskClaim(judgedByState bool) string {
	schedule, completion := "e.next_attempt_at", "true"
	if judgedByState {
		schedule, completion = "s.next_attempt_at", "s.published_at is null"
	}
	walk := `with event_walk as materialized (
		select e.id, e.issue_key as owner, ` + schedule + ` as next_attempt_at
		from events e
		join outbox_task_reconciliations r on r.target_event_id = e.id and r.target_issue = e.issue_key
		join event_delivery_state s on s.id = e.id
		where e.published_at is null and e.type = 'workflow.task.dependency_changed' and e.payload ->> 'pending' = 'true' and ` + completion + `
	), held as`
	return strings.Replace(strings.ReplaceAll(readBatchSQL, "outbox_task_reconciliation_queue", "event_walk"), "with held as", walk, 1)
}

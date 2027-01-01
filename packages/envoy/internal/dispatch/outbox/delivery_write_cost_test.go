//go:build testhooks

package outbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox/copyrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sessionanswers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type deliveryWriteTable struct {
	Name        string
	Inserted    int64
	Updated     int64
	Deleted     int64
	HOT         int64
	NewPage     int64
	Live        int64
	Dead        int64
	Heap        int64
	Indexes     int64
	Total       int64
	Vacuum      int64
	AutoVacuum  int64
	Analyze     int64
	AutoAnalyze int64
}

type deliveryWriteSnapshot struct {
	Tables         []deliveryWriteTable
	LSN            string
	WALBytes       string
	WALRecords     int64
	WALFPI         int64
	Checkpoints    int64
	OtherBackends  int64
	UnknownClients int64
	AutoWorkers    int64
	Settings       map[string]string
}

type deliveryWriteInterval struct {
	Mode      string
	History   int
	Phase     string
	Before    deliveryWriteSnapshot
	After     deliveryWriteSnapshot
	Delta     []deliveryWriteTable
	Totals    deliveryWriteTable
	ServerWAL int64
	ElapsedNS int64
}

type deliveryWriteStatement struct {
	Family string
	SQL    string
	Args   []any
}

type deliveryWriteTracer struct {
	mu         sync.Mutex
	family     string
	statements []deliveryWriteStatement
}

func (r *deliveryWriteTracer) add(sql string, args []any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.family != "" {
		r.statements = append(r.statements, deliveryWriteStatement{Family: r.family, SQL: sql, Args: slices.Clone(args)})
	}
}

func (r *deliveryWriteTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.add(data.SQL, data.Args)
	return ctx
}

func (*deliveryWriteTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *deliveryWriteTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, query := range data.Batch.QueuedQueries {
			r.add(query.SQL, query.Arguments)
		}
	}
	return ctx
}

func (*deliveryWriteTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*deliveryWriteTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *deliveryWriteTracer) during(family string, run func()) {
	r.mu.Lock()
	r.family = family
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.family = ""
		r.mu.Unlock()
	}()
	run()
}

func (r *deliveryWriteTracer) take() []deliveryWriteStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}

//nolint:paralleltest // WAL covers the exclusive PostgreSQL server.
func TestDeliveryWriteCostAcrossStorageModesAtCurrentHistory(t *testing.T) {
	deliveryWriteCostAt(t, 1000)
}

//nolint:paralleltest // WAL covers the exclusive PostgreSQL server.
func TestDeliveryWriteCostAcrossStorageModesAtTenTimesHistory(t *testing.T) {
	deliveryWriteCostAt(t, 10000)
}

func deliveryWriteCostAt(t *testing.T, history int) {
	t.Helper()
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			var statements []deliveryWriteStatement
			var written []model.Event
			t.Run("physical", func(t *testing.T) {
				statements, written = deliveryWritePhysical(t, mode, history)
			})
			if t.Failed() {
				return
			}
			deliveryWriteRequireFamilies(t, statements)
			for _, planMode := range []string{"force_custom_plan", "force_generic_plan"} {
				t.Run(planMode, func(t *testing.T) {
					deliveryWritePlans(t, mode, history, planMode, statements, written)
				})
			}
		})
	}
}

func deliveryWriteOpen(t *testing.T, trace *deliveryWriteTracer) *store.Store {
	t.Helper()
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
		config.ConnConfig.Tracer = trace
	})
	seedIssue(t, database, "T-1", nil)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'T-' || n, 'TT', n, 'Delivery measurement', '{"kind":"user","id":"alice"}', 'V'
		from generate_series(2, 20) n
	`); err != nil {
		t.Fatal(err)
	}
	return database
}

func deliveryWritePhysical(t *testing.T, mode string, history int) ([]deliveryWriteStatement, []model.Event) {
	t.Helper()
	trace := &deliveryWriteTracer{}
	database := deliveryWriteOpen(t, trace)
	deliveryWriteRequireAlone(t, database)
	beforeSchema := deliveryWriteSchema(t, database)
	deliveryWriteMeasure(t, database, mode, history, "history_import", func() {
		deliveryWriteHistory(t, database, history)
	})
	deliveryWriteMeasure(t, database, mode, history, "bounded_seed_and_activation", func() {
		deliveryWriteActivate(t, database, mode)
	})
	deliveryWriteAnalyze(t, database)
	broker := events.NewBroker()
	var written []model.Event
	deliveryWriteMeasure(t, database, mode, history, "broker_append_and_insert_bridge", func() {
		trace.during("append", func() {
			for index := range 40 {
				issue := fmt.Sprintf("T-%d", index%20+1)
				written = append(written, appendEvent(t, database, broker, model.Event{
					IssueKey: &issue, Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("delivery-write-%02d", index), IssueKey: &issue, Body: strings.Repeat("same fixture body ", 32)}},
				}))
			}
		})
	})
	deliveryWriteMeasure(t, database, mode, history, "fixture_timestamp_setup", func() {
		trace.during("fixture_pin_timestamps", func() {
			for index, event := range written {
				at := fixtureTime.Add(time.Duration(index) * time.Microsecond)
				if _, err := database.Pool.Exec(t.Context(), `update events set created_at = $2 where id = $1`, event.ID, at); err != nil {
					t.Fatal(err)
				}
			}
		})
	})
	digest := sha256.New()
	for _, event := range written {
		data, err := json.Marshal([]any{event.ID, event.IssueKey, event.Seq, event.Type, event.Actor, event.Payload})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = digest.Write(data)
	}
	deliveryWriteLog(t, map[string]any{"kind": "fixture", "mode": mode, "history": history,
		"workload_sha256": hex.EncodeToString(digest.Sum(nil)), "owners": 20, "events": 40})
	var box *Outbox
	trace.during("holder_setup", func() { box = holding(t, Deps{Store: database}) })
	original := deliveryWriteEvents(t, database, written)
	delay := time.Hour
	var partial, releases, complete, noOp []outcome
	for _, event := range written {
		partial = append(partial, outcome{id: event.ID, state: backedOff, attempts: 1, delay: &delay, failure: "answer lost",
			reached: []string{"notifications.agent.first"}, owedKnown: true, owed: []string{"notifications.agent.second"}, owedSeq: event.Seq})
		releases = append(releases, outcome{id: event.ID, state: released, owedKnown: true, owed: []string{"notifications.agent.second"}, owedSeq: event.Seq})
		complete = append(complete, outcome{id: event.ID, state: published, reached: []string{"notifications.agent.second"}, owedKnown: true, owed: []string{}, owedSeq: event.Seq})
		noOp = append(noOp, outcome{id: event.ID, state: owedAgain, owedKnown: true, owed: []string{"notifications.agent.second"}, owedSeq: event.Seq})
	}
	record := func(family string, results []outcome) {
		t.Helper()
		trace.during(family, func() {
			if held, _, err := recordBatch(t.Context(), box.deps, results, box.instance, graphWrite{}); err != nil || !held {
				t.Fatalf("record the fixed publish outcomes: held=%t %v", held, err)
			}
		})
	}
	claim := func(family string, want int) {
		t.Helper()
		trace.during(family, func() {
			pending, stopped, excluded, err := readBatch(t.Context(), box.deps, box.instance)
			if err != nil || stopped || excluded || len(pending) != want {
				t.Fatalf("%s returned %d events, stopped=%t excluded=%t, want %d: %v", family, len(pending), stopped, excluded, want, err)
			}
		})
	}
	owed := func(family, query string) {
		t.Helper()
		trace.during(family, func() {
			rows, err := database.Pool.Query(t.Context(), query, model.RecordEventTypes)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			read := 0
			for rows.Next() {
				read++
			}
			if err := rows.Err(); err != nil || read != len(written) {
				t.Fatalf("%s returned %d events, want all %d: %v", family, read, len(written), err)
			}
		})
	}
	claim("claim_fresh_and_owner_window", 40)
	deliveryWriteMeasure(t, database, mode, history, "settlement_partial_ack_and_backoff", func() { record("settlement_partial", partial) })
	deliveryWriteAssertEvents(t, database, mode, original, written)
	deliveryWriteMeasure(t, database, mode, history, "claims_and_catch_up", func() {
		claim("claim_future_retry", 0)
		trace.during("retry", func() { deliveryWriteRetry(t, box) })
		trace.during("oldest", func() {
			var oldest *time.Time
			if err := database.Pool.QueryRow(t.Context(), readOldestUnsentSQL).Scan(&oldest); err != nil || oldest == nil {
				t.Fatalf("read the oldest fixed pending event: %v %v", oldest, err)
			}
		})
		owed("owed_oldest", owedEventsSQL)
		owed("owed_count", owedCountSQL)
		trace.during("mention_holder_and_role_rule", func() {
			holder, err := copyrule.Holder(t.Context(), database.Pool, written[20].ID, "notifications.agent.second", func(context.Context, string) bool { return false })
			if err != nil {
				t.Fatal(err)
			}
			if holder == nil || holder.EventID != written[0].ID {
				t.Fatalf("holder measurement lost its earlier unsettled event: got=%v want=%d", holder, written[0].ID)
			}
		})
		trace.during("answers_position", func() {
			if _, err := sessionanswers.PositionAt(t.Context(), database.Pool, *model.ServerViewer, written[len(written)-1].ID, fixtureTime.Add(-48*time.Hour)); err != nil {
				t.Fatal(err)
			}
		})
		trace.during("catchup", func() {
			if _, err := database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
				t.Fatal(err)
			}
		})
	})
	trace.during("fixture_make_retry_due", func() { deliveryWriteMakeDue(t, database, mode) })
	claim("claim_due_retry_and_owner_window", 40)
	deliveryWriteMeasure(t, database, mode, history, "settlement_release_due_retry", func() { record("settlement_release", releases) })
	deliveryWriteAssertEvents(t, database, mode, original, written)
	beforeUnchanged := deliveryWriteVersions(t, database, mode, written)
	unchanged := deliveryWriteMeasure(t, database, mode, history, "settlement_unchanged_release_and_owed_snapshot", func() {
		record("settlement_unchanged_release", releases)
		record("settlement_unchanged_owed", noOp)
	})
	if mode != "baseline" && deliveryWriteChanges(unchanged.Totals) != 0 {
		t.Fatalf("unchanged settlement wrote delivery or bookkeeping rows: %+v", unchanged.Totals)
	}
	if mode != "baseline" && !reflect.DeepEqual(beforeUnchanged, deliveryWriteVersions(t, database, mode, written)) {
		t.Fatal("unchanged settlement changed an authoritative delivery row's xmin or ctid")
	}
	deliveryWriteMeasure(t, database, mode, history, "settlement_final_ack_and_completion", func() { record("settlement_complete", complete) })
	deliveryWriteAssertEvents(t, database, mode, original, written)
	late := deliveryWriteMeasure(t, database, mode, history, "settlement_repeat_completed_outcome", func() { record("settlement_repeat_complete", complete) })
	if deliveryWriteChanges(late.Totals) != 0 {
		t.Fatalf("repeating a completed outcome wrote rows: %+v", late.Totals)
	}
	deliveryWriteAssertComplete(t, database, mode, written)
	if afterSchema := deliveryWriteSchema(t, database); afterSchema != beforeSchema {
		t.Fatalf("measurement changed table storage settings: before=%s after=%s", beforeSchema, afterSchema)
	}
	return trace.take(), written
}

func deliveryWriteLog(t *testing.T, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DELIVERY_WRITE_COST %s", data)
}

func deliveryWriteRequireAlone(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "other clients to be idle before measuring bounded server WAL", func() (int64, bool) {
		var others int64
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
			where (backend_type = 'client backend' or backend_type is null) and pid <> pg_backend_pid() and datname is not null
			and datname !~ '^template[01]$' and state is distinct from 'idle'`).Scan(&others); err != nil {
			t.Fatal(err)
		}
		return others, others == 0
	})
}

func deliveryWriteSchema(t *testing.T, database *store.Store) string {
	t.Helper()
	var schema string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_array(c.relname, c.reloptions) order by c.relname)::text, '[]')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and c.relkind = 'r'`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

func deliveryWriteRead(t *testing.T, database *store.Store) deliveryWriteSnapshot {
	t.Helper()
	for _, conn := range database.Pool.AcquireAllIdle(t.Context()) {
		_, err := conn.Exec(t.Context(), `select pg_stat_force_next_flush()`)
		// Released alone, a lent connection is closed at the next statement, and the interval would open another.
		store.ReleaseAsNew(t.Context(), conn)
		if err != nil {
			t.Fatal(err)
		}
	}
	var snapshot deliveryWriteSnapshot
	rows, err := database.Pool.Query(t.Context(), `select s.relname, s.n_tup_ins, s.n_tup_upd, s.n_tup_del, s.n_tup_hot_upd,
		s.n_tup_newpage_upd, s.n_live_tup, s.n_dead_tup, pg_relation_size(s.relid), pg_indexes_size(s.relid), pg_total_relation_size(s.relid),
		s.vacuum_count, s.autovacuum_count, s.analyze_count, s.autoanalyze_count
		from pg_stat_user_tables s where s.schemaname = 'public' order by s.relname`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table deliveryWriteTable
		if err := rows.Scan(&table.Name, &table.Inserted, &table.Updated, &table.Deleted, &table.HOT, &table.NewPage,
			&table.Live, &table.Dead, &table.Heap, &table.Indexes, &table.Total, &table.Vacuum, &table.AutoVacuum, &table.Analyze, &table.AutoAnalyze); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		snapshot.Tables = append(snapshot.Tables, table)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select pg_current_wal_insert_lsn()::text, w.wal_bytes::text, w.wal_records, w.wal_fpi,
		(select num_timed + num_requested from pg_stat_checkpointer),
		(select count(*) from pg_stat_activity where (backend_type = 'client backend' or backend_type is null) and pid <> pg_backend_pid()
		 and datname is not null and datname !~ '^template[01]$' and state is distinct from 'idle'),
		(select count(*) from pg_stat_activity where (backend_type = 'client backend' or backend_type is null)
		 and pid <> pg_backend_pid() and datname is not null and (state is null or backend_type is null)),
		(select count(*) from pg_stat_activity where backend_type = 'autovacuum worker') from pg_stat_wal w`).Scan(
		&snapshot.LSN, &snapshot.WALBytes, &snapshot.WALRecords, &snapshot.WALFPI, &snapshot.Checkpoints,
		&snapshot.OtherBackends, &snapshot.UnknownClients, &snapshot.AutoWorkers); err != nil {
		t.Fatal(err)
	}
	snapshot.Settings = map[string]string{}
	for _, name := range []string{"server_version", "full_page_writes", "wal_compression", "wal_level", "shared_buffers", "autovacuum", "checkpoint_timeout", "max_wal_size"} {
		var value string
		if err := database.Pool.QueryRow(t.Context(), `select current_setting($1)`, name).Scan(&value); err != nil {
			t.Fatal(err)
		}
		snapshot.Settings[name] = value
	}
	return snapshot
}

func deliveryWriteMeasure(t *testing.T, database *store.Store, mode string, history int, phase string, run func()) deliveryWriteInterval {
	t.Helper()
	before := testwait.Until(t, "a quiet Before snapshot for "+phase, func() (deliveryWriteSnapshot, bool) {
		snapshot := deliveryWriteRead(t, database)
		return snapshot, snapshot.OtherBackends == 0
	})
	interval := deliveryWriteInterval{Mode: mode, History: history, Phase: phase, Before: before}
	started := time.Now()
	run()
	interval.ElapsedNS = time.Since(started).Nanoseconds()
	interval.After = deliveryWriteRead(t, database)
	previous := map[string]deliveryWriteTable{}
	for _, row := range interval.Before.Tables {
		previous[row.Name] = row
	}
	for _, row := range interval.After.Tables {
		before := previous[row.Name]
		delta := deliveryWriteTable{Name: row.Name, Inserted: row.Inserted - before.Inserted, Updated: row.Updated - before.Updated,
			Deleted: row.Deleted - before.Deleted, HOT: row.HOT - before.HOT, NewPage: row.NewPage - before.NewPage,
			Live: row.Live - before.Live, Dead: row.Dead - before.Dead, Heap: row.Heap - before.Heap,
			Indexes: row.Indexes - before.Indexes, Total: row.Total - before.Total, Vacuum: row.Vacuum - before.Vacuum,
			AutoVacuum: row.AutoVacuum - before.AutoVacuum, Analyze: row.Analyze - before.Analyze, AutoAnalyze: row.AutoAnalyze - before.AutoAnalyze}
		interval.Delta = append(interval.Delta, delta)
		interval.Totals.Inserted += delta.Inserted
		interval.Totals.Updated += delta.Updated
		interval.Totals.Deleted += delta.Deleted
		interval.Totals.HOT += delta.HOT
		interval.Totals.NewPage += delta.NewPage
		interval.Totals.Live += delta.Live
		interval.Totals.Dead += delta.Dead
		interval.Totals.Heap += delta.Heap
		interval.Totals.Indexes += delta.Indexes
		interval.Totals.Total += delta.Total
		interval.Totals.Vacuum += delta.Vacuum
		interval.Totals.AutoVacuum += delta.AutoVacuum
		interval.Totals.Analyze += delta.Analyze
		interval.Totals.AutoAnalyze += delta.AutoAnalyze
		if delta.Inserted < 0 || delta.Updated < 0 || delta.Deleted < 0 || delta.HOT < 0 || delta.NewPage < 0 {
			t.Fatalf("table statistics reset inside %s: %+v", phase, delta)
		}
		if mode == "state-only" && row.Name == "events" && strings.HasPrefix(phase, "settlement_") && deliveryWriteChanges(delta) != 0 {
			t.Errorf("state-only settlement changed indexed events in %s: %+v", phase, delta)
		}
	}
	if err := database.Pool.QueryRow(t.Context(), `select pg_wal_lsn_diff($1::pg_lsn, $2::pg_lsn)::bigint`, interval.After.LSN, interval.Before.LSN).Scan(&interval.ServerWAL); err != nil {
		t.Fatal(err)
	}
	deliveryWriteLog(t, map[string]any{"kind": "interval", "measurement": interval, "wal_scope": "bounded server aggregate including background work"})
	if interval.After.OtherBackends != 0 {
		t.Fatalf("bounded aggregate WAL interval %s overlapped another active or uninspectable client", phase)
	}
	return interval
}

func deliveryWriteChanges(table deliveryWriteTable) int64 {
	return table.Inserted + table.Updated + table.Deleted
}

func deliveryWriteVersions(t *testing.T, database *store.Store, mode string, written []model.Event) map[int64][2]string {
	t.Helper()
	relation := "events"
	if mode != "baseline" {
		relation = "event_delivery_state"
	}
	versions := map[int64][2]string{}
	for _, event := range written {
		var version [2]string
		if err := database.Pool.QueryRow(t.Context(), `select xmin::text, ctid::text from `+relation+` where id = $1`, event.ID).Scan(&version[0], &version[1]); err != nil {
			t.Fatal(err)
		}
		versions[event.ID] = version
	}
	return versions
}

func deliveryWriteAssertComplete(t *testing.T, database *store.Store, mode string, written []model.Event) {
	t.Helper()
	relation := "events"
	if mode != "baseline" {
		relation = "event_delivery"
	}
	for _, event := range written {
		var completed bool
		var attempts int
		var reached, owed []string
		if err := database.Pool.QueryRow(t.Context(), `select published_at is not null, attempt_count, published_destinations, owed_keys from `+relation+` where id = $1`, event.ID).Scan(&completed, &attempts, &reached, &owed); err != nil {
			t.Fatal(err)
		}
		if !completed || attempts != 1 || !slices.Equal(reached, []string{"notifications.agent.first", "notifications.agent.second"}) || owed == nil || len(owed) != 0 {
			t.Fatalf("measurement compared different publish outcomes for event %d: complete=%t attempts=%d reached=%v owed=%#v", event.ID, completed, attempts, reached, owed)
		}
	}
}

func deliveryWritePlans(t *testing.T, storage string, history int, mode string, statements []deliveryWriteStatement, written []model.Event) {
	t.Helper()
	database := deliveryWriteOpen(t, &deliveryWriteTracer{})
	deliveryWriteHistory(t, database, history)
	deliveryWriteActivate(t, database, storage)
	deliveryWriteAnalyze(t, database)
	deliveryWriteReplay(t, database, storage, history, mode, statements, written)
	deliveryWriteAssertComplete(t, database, storage, written)
}

func deliveryWriteReplay(t *testing.T, database *store.Store, storage string, history int, mode string, statements []deliveryWriteStatement, written []model.Event) {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	if _, err := connection.Exec(t.Context(), "set plan_cache_mode = "+mode); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Exec(t.Context(), "set standard_conforming_strings = on"); err != nil {
		t.Fatal(err)
	}
	var original map[int64][3]string
	plannedFamilies := map[string]bool{}
	explainedQueries := map[string]bool{}
	for index, statement := range statements {
		if original == nil && statement.Family == "settlement_partial" {
			original = map[int64][3]string{}
			for _, event := range written {
				var value [3]string
				if err := connection.QueryRow(t.Context(), `select xmin::text, ctid::text, to_jsonb(e)::text from events e where id = $1`, event.ID).Scan(&value[0], &value[1], &value[2]); err != nil {
					t.Fatal(err)
				}
				original[event.ID] = value
			}
		}
		fields := strings.Fields(statement.SQL)
		if len(fields) == 0 {
			t.Fatalf("empty SQL captured at %s", statement.Family)
		}
		verb := strings.ToLower(fields[0])
		key := statement.Family + "\x00" + statement.SQL
		if explainedQueries[key] || strings.HasPrefix(statement.Family, "fixture_") {
			if _, err := connection.Exec(t.Context(), statement.SQL, statement.Args...); err != nil {
				t.Fatalf("replay %s: %v", statement.Family, err)
			}
			continue
		}
		if !slices.Contains([]string{"select", "with", "insert", "update", "delete"}, verb) {
			if _, err := connection.Exec(t.Context(), statement.SQL, statement.Args...); err != nil {
				t.Fatalf("replay %s utility %q: %v", statement.Family, statement.SQL, err)
			}
			continue
		}
		name := fmt.Sprintf("delivery_write_%d", index)
		description, err := connection.Conn().Prepare(t.Context(), name, statement.SQL)
		if err != nil {
			t.Fatalf("prepare %s: %v\n%s", statement.Family, err, statement.SQL)
		}
		args := statement.Args
		for len(args) > 0 {
			if _, ok := args[0].(pgx.QueryExecMode); !ok {
				break
			}
			args = args[1:]
		}
		if len(args) != len(description.ParamOIDs) {
			t.Fatalf("%s captured %d arguments for %d parameters", statement.Family, len(args), len(description.ParamOIDs))
		}
		literals := make([]string, len(args))
		for parameter, value := range args {
			encoded, err := connection.Conn().TypeMap().Encode(description.ParamOIDs[parameter], pgx.TextFormatCode, value, []byte{})
			if err != nil {
				t.Fatalf("encode %s parameter %d as OID %d: %v", statement.Family, parameter+1, description.ParamOIDs[parameter], err)
			}
			literals[parameter] = "null"
			if encoded != nil {
				literals[parameter] = "'" + strings.ReplaceAll(string(encoded), "'", "''") + "'"
			}
		}
		call := "execute " + name
		if len(literals) != 0 {
			call += " (" + strings.Join(literals, ", ") + ")"
		}
		var explained []byte
		if err := connection.QueryRow(t.Context(), "explain (analyze, buffers, wal, format json) "+call, pgx.QueryExecModeSimpleProtocol).Scan(&explained); err != nil {
			t.Fatalf("measure %s %s: %v\n%s", statement.Family, mode, err, statement.SQL)
		}
		explainedQueries[key] = true
		plannedFamilies[statement.Family] = true
		deliveryWriteLog(t, map[string]any{"kind": "plan", "mode": storage, "history": history, "family": statement.Family,
			"ordinal": index, "plan_mode": mode, "sql": statement.SQL, "args": args, "plan": json.RawMessage(explained), "effects": "committed in separate plan fixture"})
		if err := connection.Conn().Deallocate(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range statements {
		if !strings.HasPrefix(statement.Family, "fixture_") && !plannedFamilies[statement.Family] {
			t.Errorf("plan replay captured no executable plan for entry point %s", statement.Family)
		}
	}
	connection.Release()
	if original == nil {
		t.Fatal("plan replay never reached settlement")
	}
	deliveryWriteAssertEvents(t, database, storage, original, written)
}

func deliveryWriteRequireFamilies(t *testing.T, statements []deliveryWriteStatement) {
	t.Helper()
	for _, family := range []string{"claim_fresh_and_owner_window", "claim_future_retry", "claim_due_retry_and_owner_window", "retry", "oldest", "owed_oldest", "owed_count", "mention_holder_and_role_rule", "answers_position", "catchup", "append", "settlement_partial", "settlement_complete"} {
		if !slices.ContainsFunc(statements, func(statement deliveryWriteStatement) bool { return statement.Family == family }) {
			t.Errorf("query measurement missed required production entry point %s", family)
		}
	}
}

func deliveryWriteAnalyze(t *testing.T, database *store.Store) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "analyze"); err != nil {
		t.Fatal(err)
	}
}

func deliveryWriteHistorySQL() string {
	return `insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
		select 'T-' || (1 + (n - 1) % 20), 1 + (n - 1) / 20,
			case when n % 10 = 0 then 'message.created' else 'issue.updated' end,
			'{"kind":"user","id":"alice"}'::jsonb,
			jsonb_build_object('id', 'history-' || n, 'body', repeat('same history body ', 32)), false,
			$2::timestamptz + n * interval '1 microsecond', $2::timestamptz + interval '1 hour', array['notifications.agent.history']
		from generate_series(1, $1::int) n`
}

func deliveryWriteHistory(t *testing.T, database *store.Store, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `alter table events disable trigger event_delivery_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), deliveryWriteHistorySQL(), count, fixtureTime.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `alter table events enable trigger event_delivery_insert`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update issues set last_seq = $1 where project_key = 'TT'`, count/20); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout
		set cursor_id = 0, through_id = (select max(id) from events), seeded = false`); err != nil {
		t.Fatal(err)
	}
}

func deliveryWriteRetry(t *testing.T, box *Outbox) {
	t.Helper()
	if delay, waiting := box.nextRetry(t.Context(), false); !waiting || delay < 50*time.Minute || delay > time.Hour {
		t.Fatalf("the retry measurement lost its fixed future schedule: delay=%s waiting=%t", delay, waiting)
	}
}

func deliveryWriteMakeDue(t *testing.T, database *store.Store, mode string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update `+deliveryWriteRelation(mode)+`
		set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatal(err)
	}
}

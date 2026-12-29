package podview

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSessionUseAndMetricPublishFinishWithCurrentProtection(t *testing.T) {
	t.Parallel()
	for _, filled := range []bool{true, false} {
		for _, publisherFirst := range []bool{true, false} {
			name := fmt.Sprintf("filled=%t/publisher_first=%t", filled, publisherFirst)
			t.Run(name, func(t *testing.T) {
				database := storetest.Open(t)
				ctx, cancel := context.WithCancel(testwait.Context(t))
				t.Cleanup(cancel)
				const session = "metric-publish-lock-session"
				const person = "metric-publish-lock-person"
				const source = "example-project.spend.crossing"
				exec := func(q interface {
					Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
				}, sql string, args ...any) {
					t.Helper()
					if _, err := q.Exec(ctx, sql, args...); err != nil {
						t.Fatalf("SQL %s; args=%v: %v", sql, args, err)
					}
				}
				begin := func() pgx.Tx {
					t.Helper()
					tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
					if err != nil {
						t.Fatalf("begin a read-committed transaction: %v", err)
					}
					t.Cleanup(func() {
						cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
						defer stop()
						_ = tx.Rollback(cleanupCtx)
					})
					return tx
				}
				exec(database.Pool, `insert into people (email, member_kind) values ($1, 'full')`, person)
				exec(database.Pool, `insert into projects (key, name, default_assignee, visibility)
					values ('METRIC', 'Metric crossing', $1, 'public')`, person)
				if settled, err := store.RecordSessionUse(ctx, database.Pool, store.SessionUse{Session: session, Person: person}); err != nil || !settled {
					t.Fatalf("record the initially unplaced session: settled=%t error=%v", settled, err)
				}
				exec(database.Pool, `insert into graph_nodes
					(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
					values ('session', $1, 'session', 'project', 'live', '{}', now(), jsonb_build_object('kind', 'user', 'id', $2::text), 0)`, session, person)
				var askedAt, started time.Time
				if err := database.Pool.QueryRow(ctx, `insert into podview_metric_cache
					(metric, session_id, asked_at, source, read_at, spend_usd, last_turn_at)
					values ('spend', $1, clock_timestamp(), 'previous-source', now() - interval '1 day', 0.5, now())
					returning asked_at`, session).Scan(&askedAt); err != nil {
					t.Fatalf("seed the actual spend cache: %v", err)
				}
				if err := database.Pool.QueryRow(ctx, `update podview_metric_refreshes
					set attempted_at = clock_timestamp(), held_until = clock_timestamp() + interval '1 hour'
					where metric = 'spend' returning attempted_at`).Scan(&started); err != nil {
					t.Fatalf("start the spend refresh lease: %v", err)
				}
				class := store.RowSecurityClasses["podview_metric_cache"].Class
				var keyColumns int
				if err := database.Pool.QueryRow(ctx, `select count(*) from pg_attribute
					where attrelid = 'public.podview_metric_cache'::regclass and not attisdropped
					and attname in ('project_key', 'owner', 'parties')`).Scan(&keyColumns); err != nil {
					t.Fatalf("read the cache's installed protection columns: %v", err)
				}
				if class != store.RowSecurityOwned && class != store.RowSecurityServer || keyColumns != 0 && keyColumns != 3 || class == store.RowSecurityOwned && keyColumns != 3 {
					t.Fatalf("cache class=%q protection columns=%d; want owned with three columns or server", class, keyColumns)
				}
				if !filled && keyColumns == 3 {
					tx := begin()
					exec(tx, `alter table podview_metric_cache disable trigger zz_row_security_stamp`)
					exec(tx, `update podview_metric_cache set project_key = null, owner = null, parties = null
						where metric = 'spend' and session_id = $1`, session)
					exec(tx, `alter table podview_metric_cache enable trigger zz_row_security_stamp`)
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the unfilled cache fixture: %v", err)
					}
				}
				var allPublic, unplaced, protectionFilled bool
				if err := database.Pool.QueryRow(ctx, `select
					not exists (select from projects where visibility <> 'public'),
					s.project_key is null and s.person = $2 and s.target_project_keys = '{}'::text[],
					to_jsonb(c) ->> 'project_key' is not null or to_jsonb(c) ->> 'owner' is not null
					from agent_sessions s join podview_metric_cache c on c.session_id = s.id
					where s.id = $1 and c.metric = 'spend'`, session, person).Scan(&allPublic, &unplaced, &protectionFilled); err != nil {
					t.Fatalf("read the initial session and cache protection: %v", err)
				}
				if !allPublic || !unplaced || keyColumns == 3 && protectionFilled != filled {
					t.Fatalf("fixture: all-public=%t unplaced=%t filled=%t; want true, true, %t where keys exist", allPublic, unplaced, protectionFilled, filled)
				}
				t.Logf("cache class=%s protection columns=%d; filled case applicable=%t", class, keyColumns, keyColumns == 3)
				exec(database.Pool, `create function hold_metric_publish_crossing() returns trigger language plpgsql as $$
					begin perform pg_advisory_xact_lock(10021, 3); return new; end $$`)
				exec(database.Pool, `create trigger a_hold_metric_publish_crossing before update of spend_usd on podview_metric_cache
					for each row when (new.metric = 'spend') execute function hold_metric_publish_crossing()`)
				graphHold, publishHold, publisher := begin(), begin(), begin()
				var graphPID, gatePID, publishPID uint32
				const graphSQL = `select pg_backend_pid() from graph_nodes where kind = 'session' and id = $1 for update`
				if err := graphHold.QueryRow(ctx, graphSQL, session).Scan(&graphPID); err != nil {
					t.Fatalf("hold the earlier propagated graph node: %v", err)
				}
				exec(publishHold, `select pg_advisory_xact_lock(10021, 3)`)
				if err := publishHold.QueryRow(ctx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
					t.Fatalf("read the publisher gate's backend: %v", err)
				}
				var publishIsolation string
				if err := publisher.QueryRow(ctx, `select pg_backend_pid(), current_setting('transaction_isolation')`).Scan(&publishPID, &publishIsolation); err != nil {
					t.Fatalf("read the publisher's backend and isolation: %v", err)
				}
				if publishIsolation != "read committed" {
					t.Fatalf("publishMetricSnapshot isolation=%q, want read committed", publishIsolation)
				}
				recorder := storetest.SingleConnection(t, database)
				var recordPID uint32
				var isolation string
				if err := recorder.Pool.QueryRow(ctx, `select pg_backend_pid(), current_setting('transaction_isolation')`).Scan(&recordPID, &isolation); err != nil {
					t.Fatalf("read the session recorder's backend and isolation: %v", err)
				}
				if isolation != "read committed" {
					t.Fatalf("RecordSessionUse isolation=%q, want read committed", isolation)
				}
				use := store.SessionUse{Session: session, Person: person, Project: "METRIC", Projects: []string{"METRIC"}, Broker: true}
				t.Logf("RecordSessionUse args=%+v; publisher SQL: %s; args=[spend %s %s [%s] [1.25] []]; graph SQL: %s; args=[%s]; graph holder=%d publish gate=%d recorder=%d publisher=%d",
					use, publishMetricSnapshot, started.Format(time.RFC3339Nano), source, session, graphSQL, session, graphPID, gatePID, recordPID, publishPID)
				logLocks := func(stage string) {
					t.Helper()
					diagnosticCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
					defer stop()
					var snapshot string
					err := database.Pool.QueryRow(diagnosticCtx, `select coalesce(jsonb_agg(jsonb_build_object(
						'pid', a.pid, 'state', a.state, 'blockers', pg_blocking_pids(a.pid), 'query', a.query,
						'locks', (select jsonb_agg(jsonb_build_object('type', l.locktype, 'mode', l.mode,
							'granted', l.granted, 'relation', l.relation::regclass::text, 'page', l.page,
							'tuple', l.tuple, 'transaction', l.transactionid::text, 'class', l.classid, 'object', l.objid))
							from pg_locks l where l.pid = a.pid)) order by a.pid), '[]'::jsonb)::text
						from pg_stat_activity a where a.pid = any($1::int[])`,
						[]int32{int32(graphPID), int32(gatePID), int32(recordPID), int32(publishPID)}).Scan(&snapshot)
					t.Logf("%s: %s (diagnostic error: %v)", stage, snapshot, err)
				}
				requireHeld := func(sql string) {
					t.Helper()
					var available bool
					if err := database.Pool.QueryRow(ctx, sql, session).Scan(&available); err != nil {
						t.Fatalf("probe the operation's row lock: %v", err)
					}
					if available {
						t.Fatalf("operation reached its gate without holding its row: %s; args=[%s]", sql, session)
					}
				}
				var recordErr, publishErr error
				var settled bool
				var affected int64
				var recorded, published chan struct{}
				t.Cleanup(func() {
					if t.Failed() {
						logLocks("failure before releasing fixture locks")
					}
					cancel()
					cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
					defer stop()
					_ = graphHold.Rollback(cleanupCtx)
					_ = publishHold.Rollback(cleanupCtx)
					if recorded != nil {
						testwait.ReceiveInCleanup(t, "RecordSessionUse to finish during cleanup", recorded)
					}
					if published != nil {
						testwait.ReceiveInCleanup(t, "publishMetricSnapshot to finish during cleanup", published)
					}
				})
				startRecord := func() {
					recorded = make(chan struct{})
					go func() {
						defer close(recorded)
						settled, recordErr = store.RecordSessionUse(ctx, recorder.Pool, use)
					}()
					if _, early := storetest.WaitForQueuedBehind(t, graphHold, recordPID, recorded); early {
						t.Fatalf("RecordSessionUse ended before the earlier propagated graph row: %v", recordErr)
					}
					requireHeld(`select exists (select from agent_sessions where id = $1 for no key update skip locked)`)
				}
				startPublish := func() {
					published = make(chan struct{})
					go func() {
						defer close(published)
						defer func() {
							cleanupCtx, stop := context.WithTimeout(context.Background(), testwait.CleanupShare())
							defer stop()
							_ = publisher.Rollback(cleanupCtx)
						}()
						var tag pgconn.CommandTag
						tag, publishErr = publisher.Exec(ctx, publishMetricSnapshot, spendMetric, started, source,
							[]string{session}, []float64{1.25}, []*time.Time(nil))
						if publishErr != nil {
							return
						}
						affected = tag.RowsAffected()
						publishErr = publisher.Commit(ctx)
					}()
					if _, early := storetest.WaitForQueuedBehind(t, publishHold, publishPID, published); early {
						t.Fatalf("publishMetricSnapshot ended before its cache-row gate: %v", publishErr)
					}
					requireHeld(`select exists (select from podview_metric_cache where metric = 'spend' and session_id = $1 for no key update skip locked)`)
				}
				if publisherFirst {
					startPublish()
					startRecord()
				} else {
					startRecord()
					startPublish()
				}
				logLocks("both operations hold their source rows at independent gates")
				if publisherFirst {
					if err := graphHold.Rollback(ctx); err != nil {
						t.Fatalf("release the recorder's earlier graph-row gate: %v", err)
					}
					_, finished := storetest.WaitForQueuedBehindBackend(t, database, publishPID, recordPID, recorded)
					t.Logf("after releasing graph row: RecordSessionUse finished=%t; otherwise waits behind publisher %d", finished, publishPID)
					logLocks("recorder completed or reached its production wait")
					if err := publishHold.Rollback(ctx); err != nil {
						t.Fatalf("release the publisher's cache-row gate: %v", err)
					}
				} else {
					if err := publishHold.Rollback(ctx); err != nil {
						t.Fatalf("release the publisher's cache-row gate: %v", err)
					}
					_, finished := storetest.WaitForQueuedBehindBackend(t, database, recordPID, publishPID, published)
					t.Logf("after releasing publisher gate: publishMetricSnapshot finished=%t; otherwise waits behind recorder %d", finished, recordPID)
					logLocks("publisher completed or reached its production wait")
					if err := graphHold.Rollback(ctx); err != nil {
						t.Fatalf("release the recorder's earlier graph-row gate: %v", err)
					}
				}
				testwait.Receive(t, "RecordSessionUse to finish after both gates are released", recorded)
				testwait.Receive(t, "publishMetricSnapshot to finish after both gates are released", published)
				var recordServer, publishServer *pgconn.PgError
				errors.As(recordErr, &recordServer)
				errors.As(publishErr, &publishServer)
				t.Logf("RecordSessionUse: settled=%t error=%v PostgreSQL=%#v; publishMetricSnapshot: affected=%d error=%v PostgreSQL=%#v",
					settled, recordErr, recordServer, affected, publishErr, publishServer)
				if recordErr != nil || publishErr != nil {
					t.Fatalf("both read-committed operations must succeed: RecordSessionUse=%v; publishMetricSnapshot=%v", recordErr, publishErr)
				}
				if !settled || affected != 1 {
					t.Fatalf("RecordSessionUse settled=%t, publishMetricSnapshot affected=%d; want true and 1", settled, affected)
				}
				var current bool
				var state string
				if err := database.Pool.QueryRow(ctx, `select
					s.project_key = 'METRIC' and s.person = $2 and s.placed_by_broker and s.target_project_keys = array['METRIC']::text[]
					and c.source = $3 and c.read_at = $4 and c.spend_usd = 1.25 and c.last_turn_at is null and c.asked_at = $5
					and r.attempted_at = $4 and r.held_until = '-infinity'::timestamptz
					and g.subject_project = 'METRIC',
					jsonb_build_object('session', to_jsonb(s), 'cache', to_jsonb(c), 'lease', to_jsonb(r), 'graph', to_jsonb(g))::text
					from agent_sessions s join podview_metric_cache c on c.session_id = s.id and c.metric = 'spend'
					join podview_metric_refreshes r on r.metric = c.metric
					join graph_nodes g on g.kind = 'session' and g.id = s.id where s.id = $1`,
					session, person, source, started, askedAt).Scan(&current, &state); err != nil {
					t.Fatalf("read the committed session, metric, lease and graph node: %v", err)
				}
				t.Logf("committed data: %s", state)
				if !current {
					t.Fatalf("session placement or published metric was lost: %s", state)
				}
				if keyColumns == 3 {
					if err := database.Pool.QueryRow(ctx, `select
						(to_jsonb(c) -> 'project_key') is not distinct from (to_jsonb(s) -> 'project_key')
						and (to_jsonb(c) -> 'owner') is not distinct from (to_jsonb(s) -> 'owner')
						and (to_jsonb(c) -> 'parties') is not distinct from (to_jsonb(s) -> 'parties')
						from agent_sessions s join podview_metric_cache c on c.session_id = s.id
						where s.id = $1 and c.metric = 'spend'`, session).Scan(&current); err != nil {
						t.Fatalf("compare committed cache and session protection: %v", err)
					}
					if !current {
						t.Fatalf("cache protection does not match the current session: %s", state)
					}
				}
				if class == store.RowSecurityServer {
					request := storetest.Request(t, database)
					viewer := store.WithViewer(ctx, store.Viewer{Sees: []string{"METRIC"}, Person: person, Session: session, Open: true})
					var role string
					if err := request.Pool.QueryRow(viewer, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
						t.Fatalf("request-role probe: role=%q error=%v", role, err)
					}
					probe, _ := storetest.WithOwnRequestStatements(viewer)
					var visible int
					err := request.Pool.QueryRow(probe, `select count(*) from podview_metric_cache where metric = 'spend' and session_id = $1`, session).Scan(&visible)
					var denied *pgconn.PgError
					if err != nil && (!errors.As(err, &denied) || denied.Code != "42501") || err == nil && visible != 0 {
						t.Fatalf("request read of server-only cache: visible=%d error=%v PostgreSQL=%#v", visible, err, denied)
					}
					t.Logf("server-only request read: role=%s visible=%d error=%v PostgreSQL=%#v", role, visible, err, denied)
					tag, err := request.Pool.Exec(probe, `update podview_metric_cache set spend_usd = 9 where metric = 'spend' and session_id = $1`, session)
					denied = nil
					if err != nil && (!errors.As(err, &denied) || denied.Code != "42501") || err == nil && tag.RowsAffected() != 0 {
						t.Fatalf("request write of server-only cache: tag=%s error=%v PostgreSQL=%#v", tag, err, denied)
					}
					t.Logf("server-only request write: tag=%s error=%v PostgreSQL=%#v", tag, err, denied)
					if err := database.Pool.QueryRow(ctx, `select source = $2 and read_at = $3 and spend_usd = 1.25
						and last_turn_at is null and asked_at = $4 from podview_metric_cache
						where metric = 'spend' and session_id = $1`, session, source, started, askedAt).Scan(&current); err != nil || !current {
						t.Fatalf("server-owned snapshot after denied request write: preserved=%t error=%v", current, err)
					}
				}
			})
		}
	}
}

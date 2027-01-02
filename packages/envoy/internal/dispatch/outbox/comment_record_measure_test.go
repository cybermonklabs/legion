//go:build testhooks

package outbox

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const firstOfThisChange = 20270102034101

var _ = pgmigrate.LockTimeoutRetryBudget

type measured struct {
	name     string
	database *store.Store
	outbox   *Outbox
	broker   *events.Broker
	times    *batchTimes
	records  []time.Duration
	rounds   []time.Duration
	largest  int
}

type batchTimes struct {
	mu    sync.Mutex
	took  []time.Duration
	sizes []int
}

type batchBegan struct{}

type beganAt struct {
	at   time.Time
	size int
}

func (b *batchTimes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (b *batchTimes) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (b *batchTimes) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if strings.Contains(query.SQL, strings.Trim(recordStatement, "%")) {
			return context.WithValue(ctx, batchBegan{}, beganAt{time.Now(), len(query.Arguments[2].([]int64))})
		}
	}
	return ctx
}
func (b *batchTimes) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (b *batchTimes) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if began, ok := ctx.Value(batchBegan{}).(beganAt); ok {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.took = append(b.took, time.Since(began.at))
		b.sizes = append(b.sizes, began.size)
	}
}

func at(values []time.Duration, percent int) time.Duration {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(len(sorted)*percent+99)/100-1].Round(100 * time.Microsecond)
}

func number(t *testing.T, name string, otherwise int) int {
	t.Helper()
	if text := os.Getenv(name); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	return otherwise
}

//nolint:paralleltest // it times records, so no other test may load its database.
func TestMeasureCommentRecords(t *testing.T) {
	older, attempts, rounds := number(t, "MEASURE_EVENTS", 1_000_000), number(t, "MEASURE_ATTEMPTS", 371_000), number(t, "MEASURE_ROUNDS", 60)
	before := storetest.MigrationBefore(t, firstOfThisChange)
	var both []*measured
	for _, name := range []string{"main", "this change"} {
		database := storetest.OpenThrough(t, before)
		seedMeasured(t, database, older, attempts)
		if name != "main" {
			migrateMeasured(t, database, before)
		}
		m := &measured{name: name, database: database, broker: events.NewBroker(), times: &batchTimes{}}
		traced := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = m.times })
		m.outbox = holding(t, Deps{Store: traced, Publisher: &recordingPublisher{}, Broker: m.broker})
		both = append(both, m)
	}
	for round := range rounds + 2 {
		for _, m := range both {
			m.round(t, round, round >= 2)
		}
	}
	for _, m := range both {
		t.Logf("MEASURED record %s: %d older events, %d rounds of 100 comments, at most %d events in one record; one record with its commit: p50 %v p95 %v max %v; all records of a round: p50 %v p95 %v max %v",
			m.name, older, rounds, m.largest, at(m.records, 50), at(m.records, 95), at(m.records, 100), at(m.rounds, 50), at(m.rounds, 95), at(m.rounds, 100))
	}
	for _, m := range both {
		for _, size := range []string{"heavy", "huge"} {
			var took []time.Duration
			for n := range 5 {
				began := time.Now()
				if _, err := m.database.Pool.Exec(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('session', $1, 'alias_of', 'person', 'p9', now(), '{"kind":"system","id":"test"}', 0)`, fmt.Sprintf("%s-%d", size, n)); err != nil {
					t.Fatalf("give %s its person: %v", size, err)
				}
				took = append(took, time.Since(began))
			}
			var listed int
			if err := m.database.Pool.QueryRow(t.Context(), `select count(*) from person_nodes where login = 'p9'`).Scan(&listed); err != nil {
				t.Fatal(err)
			}
			t.Logf("MEASURED first tie %s: 5 %s sessions get their person, p50 %v max %v, %d rows on the list", m.name, size, at(took, 50), at(took, 100), listed)
		}
	}
}

func (m *measured) round(t *testing.T, round int, count bool) {
	t.Helper()
	ids, keys, written := make([]string, 100), make([]string, 100), make([]model.Event, 100)
	for n := range written {
		ids[n], keys[n] = uuid.NewString(), fmt.Sprintf("TT-%d", n+1)
		written[n] = model.Event{IssueKey: &keys[n], Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "writer"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: ids[n], IssueKey: &keys[n], Body: "a comment"}}}
	}
	if _, err := m.database.Pool.Exec(t.Context(), `insert into comments (id, issue_key, author, body)
		select id::uuid, key, '{"kind":"user","id":"writer"}', 'a comment' from unnest($1::text[], $2::text[]) c(id, key)`, ids, keys); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	appendEvents(t, m.database, m.broker, written...)
	m.times.took, m.times.sizes = nil, nil
	m.outbox.scan(t.Context(), unfenced{})
	var listed int
	if err := m.database.Pool.QueryRow(t.Context(), `select count(*) from person_nodes where kind = 'comment' and id = any($1) and received`, ids).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if listed != 100 {
		t.Fatalf("round %d of %s: %d of 100 comments are on a list", round, m.name, listed)
	}
	if !count {
		return
	}
	var total time.Duration
	for n, took := range m.times.took {
		total += took
		m.records = append(m.records, took)
		m.largest = max(m.largest, m.times.sizes[n])
	}
	m.rounds = append(m.rounds, total)
}

func migrateMeasured(t *testing.T, database *store.Store, before int) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select 1`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for version := firstOfThisChange; version <= firstOfThisChange+8; version++ {
		began := time.Now()
		if _, err := storetest.MigrateVersions(t.Context(), database, []int{version}); err != nil {
			t.Fatalf("migrate to %d: %v", version, err)
		}
		t.Logf("MEASURED migration %d: %v", version, time.Since(began).Round(time.Millisecond))
	}
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, index := range []string{"event_recipients_of_comment", "event_recipients_of_session"} {
		var valid bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_index where indexrelid = to_regclass($1) and indisvalid)`, index).Scan(&valid); err != nil || !valid {
			t.Logf("MEASURED index %s stands: %t, %v", index, valid, err)
		}
	}
	for what := range 2 {
		began := time.Now()
		filled, err := store.FillPersonNodes(t.Context(), database.Pool)
		if err != nil {
			t.Fatalf("fill: %v", err)
		}
		t.Logf("MEASURED fill %d: %v: %+v", what+1, time.Since(began).Round(time.Millisecond), filled)
	}
}

func seedMeasured(t *testing.T, database *store.Store, older, attempts int) {
	t.Helper()
	began := time.Now()
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
			`insert into people (email) select 'p' || n from generate_series(0, 12) n`,
			`create table measured_sessions as select 's-' || n as session, 'p' || (case when n % 2 = 0 then 0 else n % 13 end) as login, n from generate_series(0, 11999) n`,
			`create unique index on measured_sessions (n)`,
			`insert into issues (key, project_key, number, title, created_by, rank, route, last_seq)
			 select 'TT-' || n, 'TT', n, 'Older', '{"kind":"user","id":"alice"}', 'U', case when n <= 100 then 'session:s-' || n end, 100 from generate_series(1, 10100) n`,
			`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			 select 'session', session, 'alias_of', 'person', login, now() - interval '40 days' + g * interval '1 hour', '{"kind":"system","id":"test"}', 0
			 from measured_sessions, generate_series(1, 40) g`,
			fmt.Sprintf(`create table measured_events as select n, md5('e' || n)::uuid as comment, 'TT-' || (n %% 10000 + 101) as key,
				now() - interval '40 days' + n * interval '3 seconds' as at, n %% 12 = 0 as sent, n %% 72 = 0 as unnamed, n %% 12000 as session_n from generate_series(1, %d) n`, older),
			`insert into comments (id, issue_key, author, body, created_at)
			 select comment, key, '{"kind":"user","id":"writer"}', 'older', at from measured_events where sent`,
			`create table measured_ids as select nextval(pg_get_serial_sequence('events', 'id')) as id, e.* from measured_events e order by n`,
			`insert into events (id, issue_key, seq, type, actor, payload, notify, created_at) overriding system value
			 select id, key, n / 10000 + 1, 'comment.created', '{"kind":"user","id":"writer"}', jsonb_build_object('id', comment, 'body', repeat('word ', 60)), false, at from measured_ids`,
			`insert into event_delivery_state (id, published_at, published_destinations)
			 select id, at, array['notifications.dispatch.issue.' || key || '.comment.created', 'notifications.dispatch.issue.TT.' || key || '.comment.created']
				|| case when sent then array['notifications.agent.s-' || session_n] else '{}' end from measured_ids`,
			`insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, comment_id)
			 select id, 'session', 's-' || session_n, 'route', 1, true, false, at, null from measured_ids where sent and not unnamed`,
			`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			 select 'comment', comment::text, 'delivered_to', 'session', 's-' || session_n, at, '{"kind":"system","id":"dispatch-outbox"}', id from measured_ids where sent`,
			fmt.Sprintf(`create table measured_attempts as select md5('a' || n)::uuid as comment, 'TT-' || (n %% 10000 + 101) as key, now() - interval '40 days' + n * interval '9 seconds' as at,
				's-' || n %% 12000 as session, case when n %% 240 = 0 then 'failed' else 'sent' end as state from generate_series(1, %d) n
				union all select md5('h' || s || '-' || n)::uuid, 'TT-' || (n %% 10000 + 101), now() - interval '40 days' + n * interval '9 seconds', 'heavy-' || s, 'sent' from generate_series(0, 4) s, generate_series(1, 4903) n
				union all select md5('g' || s || '-' || n)::uuid, 'TT-' || (n %% 10000 + 101), now() - interval '40 days' + n * interval '9 seconds', 'huge-' || s, 'sent' from generate_series(0, 4) s, generate_series(1, 20000) n`, attempts),
			`insert into comments (id, issue_key, author, body, created_at) select comment, key, '{"kind":"user","id":"writer"}', 'older', at from measured_attempts`,
			`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, error)
			 select comment, 'session:' || session, 1, 'btw', session, state, at, case when state = 'failed' then 'not taken' end from measured_attempts`,
			`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			 select 'comment', comment::text, 'delivered_to', 'session', session, at, '{"kind":"system","id":"dispatch-outbox"}', 0 from measured_attempts`,
			`insert into person_nodes (kind, id, login, wrote, received, project_key, at)
			 select 'comment', comment::text, login, false, true, 'TT', at from (
				select comment, 's-' || session_n as session, at from measured_ids where sent union all select comment, session, at from measured_attempts) d
			 join measured_sessions using (session)`,
			`insert into person_node_hours (login, project_key, hour, entries)
			 select login, project_key, date_bin('1 hour', at, timestamptz '2000-01-01 00:00:00+00'), count(*) from person_nodes group by 1, 2, 3`,
			`drop table measured_events, measured_ids, measured_attempts, measured_sessions`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement[:min(len(statement), 160)], err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `analyze events, event_delivery_state, event_recipients, comment_deliveries, graph_tuples, comments, person_nodes, person_node_hours, issues`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURED seed: %v", time.Since(began).Round(time.Millisecond))
}

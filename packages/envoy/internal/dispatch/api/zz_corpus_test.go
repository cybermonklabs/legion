package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const zzSize = `
create temporary table chunks as
	select row_number() over () - 1 as n, words from (
		select string_agg(payload->>'body', ' ') as words from (
			select payload, row_number() over (order by id) / 40 as part from corpus.events where type = 'comment.created' limit 40000) b
		group by part having count(*) = 40) c;
create unique index on chunks (n);
analyze chunks;
create function pg_temp.words(id bigint, length int) returns text language sql as $f$
	select substr(k.words, 1 + (id * 37 % 2000)::int, length) from chunks k where k.n = id % (select count(*) from chunks) $f$;
create function pg_temp.long(id bigint) returns int language sql immutable as $f$
	select (l.q[1 + s.step] + (l.q[2 + s.step] - l.q[1 + s.step]) * s.part)::int
	from (values (array[40, 100, 231, 359, 468, 589, 686, 798, 900, 989, 1096, 1197, 1302, 1414, 1545, 1690, 1861, 2109, 2470, 3225, 6447])) l(q),
		(select (id * 7919 % 20)::int as step, (id * 104729 % 1000) / 1000.0 as part) s $f$;
update corpus.events e set payload = case
	when e.type in ('comment.created', 'message.created', 'message.answered') then jsonb_set(e.payload, '{body}', to_jsonb(pg_temp.words(e.id, pg_temp.long(e.id))))
	when e.type like 'issue.%' then e.payload || jsonb_build_object('zz_size', pg_temp.words(e.id, 900))
	when e.type like 'ask.%' then e.payload || jsonb_build_object('zz_size', pg_temp.words(e.id, 1500))
	else e.payload || jsonb_build_object('zz_size', pg_temp.words(e.id, 2000)) end
	where e.type like 'comment.%' or e.type like 'message.%' or e.type like 'issue.%' or e.type like 'ask.%' or e.type = 'artifact.version';`

const zzReplies = `
with own as (
	select id, payload->>'id' as post, row_number() over (order by id) as n from corpus.events
	where issue_key = $1 and type = 'comment.created')
update corpus.events e set payload = jsonb_set(e.payload, '{reply_to}', to_jsonb(p.post))
	from own c join own p on p.n = c.n - 1 - c.n % 7
	where e.id = c.id and c.n > 10 and c.n % 9 < 5`
const zzAttempts = `
create function corpus.session(n bigint) returns text language sql immutable as $f$
	select md5('zz session ' || case when n * 48271 % 101 = 0 then 0 else 1 + n * 48271 % 899 end)::uuid::text $f$;
create index zz_plain on corpus.events (issue_key, id) where payload = '{}'::jsonb;
create index zz_comments on corpus.events (issue_key, id) where type = 'comment.created';
create table corpus.attempts as
	select a.*, 'session:' || corpus.session(a.event_id) as target, 0 as attempt from (
		select distinct on (s.id) s.id as event_id, (c.payload->>'id')::uuid as comment_id, c.created_at
		from corpus.events c
		cross join lateral (select p.id from corpus.events p where p.issue_key = c.issue_key and p.id > c.id and p.payload = '{}'::jsonb order by p.id limit 1) s
		where c.type = 'comment.created' and c.issue_key is not null and c.id * 7919 % 100 < 42
		order by s.id, c.id desc) a;
create unique index on corpus.attempts (event_id);
analyze corpus.attempts;
insert into corpus.attempts
	select s.id, (c.payload->>'id')::uuid, s.created_at, 'session:' || corpus.session(s.id), 0
	from (select e.id, e.issue_key, e.created_at from corpus.events e
		where e.payload = '{}'::jsonb and e.issue_key is not null
			and e.created_at > (select max(created_at) - interval '73 hours' from corpus.events)
			and not exists (select from corpus.attempts a where a.event_id = e.id)
		order by md5(e.id::text)
		limit greatest(0, $WANT$ - (select count(*) from corpus.attempts where created_at > (select max(created_at) - interval '73 hours' from corpus.events)))) s
	cross join lateral (select p.payload from corpus.events p where p.issue_key = s.issue_key and p.type = 'comment.created' and p.id < s.id order by p.id desc limit 1) c;
update corpus.attempts a set attempt = n.n from (select event_id, row_number() over (partition by comment_id, target order by event_id) as n from corpus.attempts) n where n.event_id = a.event_id;
update corpus.events e set type = 'comment.delivery', payload = jsonb_build_object('comment_id', a.comment_id, 'target', a.target, 'attempt', a.attempt,
		'delivery', 'steer', 'state', 'sent', 'error', null, 'reply_id', null, 'duplicate', false,
		'session_id', substr(a.target, 9), 'envelope_id', md5(a.target))
	from corpus.attempts a where a.event_id = e.id;
drop index corpus.zz_plain, corpus.zz_comments;`

const zzAttemptRows = `
insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, created_at)
	select a.comment_id, a.target, a.attempt, 'steer', substr(a.target, 9), md5(a.target), 'sent', a.created_at
	from corpus.attempts a join public.comments c on c.id = a.comment_id;
analyze public.comment_deliveries;`

const zzMessageRows = `
create temporary table sends as
	select row_number() over () as n, gen_random_uuid() as id, $1::timestamptz - (random() * interval '71 hours') as created_at,
		case when g % 3 = 0 then $2::text end as issue_key,
		corpus.session(case when g % 12 < 2 then 0 else g * 17 end) as session
	from generate_series(1, 160) g;
insert into public.messages (id, issue_key, author, body, created_at, target)
	select id, issue_key, '{"kind": "user", "id": "alice"}', 'Send ' || n || ' of the window', created_at, 'session:' || session from sends;
insert into public.events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
	select (select max(id) from public.events) + row_number() over (order by s.n, k), s.issue_key,
		case when s.issue_key is null then 0 else 1000000 + 1000 * (extract(epoch from $1::timestamptz)::bigint / 86400 % 1000)::int + 2 * s.n::int + k end,
		case k when 0 then 'message.created' else 'message.delivery' end, '{"kind": "user", "id": "alice"}',
		case k when 0 then jsonb_build_object('id', s.id, 'issue_key', s.issue_key, 'author', '{"kind": "user", "id": "alice"}'::jsonb, 'body', 'Send ' || s.n || ' of the window', 'target', 'session:' || s.session, 'in_reply_to', null)
			else jsonb_build_object('message_id', s.id, 'target', 'session:' || s.session, 'attempt', 1, 'delivery', 'steer', 'session_id', s.session, 'state', 'sent', 'duplicate', false, 'reply_id', null) end,
		false, s.created_at, s.created_at
	from sends s cross join generate_series(0, 1) k;
insert into public.message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, created_at)
	select id, 1, 'steer', session, md5(id::text), 'sent', created_at from sends;
drop table sends;`

type zzTimes struct {
	name string
	at   time.Time
}

type zzWorld struct {
	t        *testing.T
	database *store.Store
	key      string
	project  string
	session  string
	times    []zzTimes
	started  time.Time
	timing   bool
	settings []string
}

func (w *zzWorld) stage(name string) {
	fmt.Printf("ZZSTAGE %s at %.0f s\n", name, time.Since(w.started).Seconds())
}

func (w *zzWorld) exec(statement string, args ...any) {
	w.t.Helper()
	mode := []any{}
	if len(args) > 0 {
		mode = append(mode, pgx.QueryExecModeSimpleProtocol)
	}
	if _, err := w.database.Pool.Exec(w.t.Context(), statement, append(mode, args...)...); err != nil {
		w.t.Fatalf("%.120s: %v", statement, err)
	}
}

func (w *zzWorld) texts(statement string, args ...any) []string {
	w.t.Helper()
	rows, err := w.database.Pool.Query(w.t.Context(), statement, args...)
	if err != nil {
		w.t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		w.t.Fatalf("%.120s: %v", statement, err)
	}
	return found
}

func newZZWorld(t *testing.T) *zzWorld {
	t.Helper()
	ctx := t.Context()
	scale, err := strconv.ParseFloat(os.Getenv("ZZ_SCALE"), 64)
	if err != nil {
		t.Fatal(err)
	}
	counts := asOfProductionCounts
	if zzNow {
		counts = zzCountsNow
	}
	database := storetest.Open(t)
	w := &zzWorld{t: t, database: database, started: time.Now()}
	corpus := newAsOfSyntheticCorpus(t, counts.scaled(scale))
	held := map[int]int{}
	for _, post := range corpus.comments {
		if post.issue >= 0 {
			held[post.issue]++
		}
	}
	big := -1
	for index, count := range held {
		if big < 0 || count > held[big] || count == held[big] && index < big {
			big = index
		}
	}
	wanted := min(4620, len(corpus.comments)/8)
	for index := range corpus.comments {
		post := &corpus.comments[index]
		if held[big] >= wanted {
			break
		}
		if index%3 == 0 && post.issue >= 0 && post.issue != big && post.ask < 0 && post.created > corpus.issues[big].created {
			post.issue = big
			held[big]++
		}
	}
	busy, moved := min(48000, len(corpus.events)/20), 0
	for index := range corpus.events {
		event := &corpus.events[index]
		if moved >= busy {
			break
		}
		switch event.kind {
		case asOfResultRecorded, asOfChildStatus, asOfHandoffRecorded:
			if index%2 == 0 && int(event.item) != big && event.at > corpus.issues[big].created {
				event.item = int32(big)
				moved++
			}
		}
	}
	key := corpus.issues[big].key
	corpus.copyEvents(t, database)
	w.key = key
	w.stage("events copied")
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		statement string
		args      []any
	}{
		{"set statement_timeout = 0", nil},
		{zzSize, nil},
		{zzReplies, []any{key}},
		{strings.ReplaceAll(zzAttempts, "$WANT$", strconv.Itoa(int(10400*scale))), nil},
	} {
		if _, err := conn.Exec(ctx, step.statement, step.args...); err != nil {
			t.Fatalf("%.80s: %v", step.statement, err)
		}
	}
	_ = conn.Conn().Close(ctx)
	conn.Release()
	w.stage("payloads sized")
	deriveAsOfCorpusWith(t, database, asOfCorpusDerivation(t))
	w.exec(`do $$ begin execute format($q$alter role current_user in database %I set statement_timeout = '20min'$q$, current_database()); end $$`)
	for _, held := range database.Pool.AcquireAllIdle(ctx) {
		_ = held.Conn().Close(ctx)
		held.Release()
	}
	w.exec(zzAttemptRows)
	var early, half, newest time.Time
	if err := database.Pool.QueryRow(ctx, `select max(created_at), (select created_at from public.events order by id offset (select count(*) / 2 from public.events) limit 1),
		(select created_at from public.events order by id offset (select count(*) / 5 from public.events) limit 1) from public.events`).Scan(&newest, &half, &early); err != nil {
		t.Fatal(err)
	}
	w.times = []zzTimes{{"recent", newest.Add(-time.Hour)}, {"half", half}, {"early", early}}
	for _, at := range w.times {
		w.exec(zzMessageRows, at.at, key)
	}
	seedPeople(t, database, "alice")
	for _, table := range []string{"events", "messages", "message_deliveries", "comment_deliveries"} {
		w.exec("analyze public." + table)
	}
	w.session = w.texts(`select corpus.session(0)`)[0]
	w.project = w.texts(`select project_key from public.issues group by 1 order by count(*) desc limit 1`)[0]
	for _, at := range w.times {
		fmt.Printf("ZZCORPUS at %s %s: %s\n", at.name, at.at.UTC().Format(time.RFC3339), w.texts(`select format('%s events, the large issue %s comments, %s events and %s attempts; in the 72 hours before: %s attempts of mentions by %s sessions (%s of the read one), %s attempts of messages (%s of the read one)',
			(select count(*) from public.events where created_at <= $1),
			(select count(*) from public.comments where issue_key = $2 and created_at <= $1),
			(select count(*) from public.events where issue_key = $2 and created_at <= $1),
			(select count(*) from public.comment_deliveries d join public.comments c on c.id = d.comment_id where c.issue_key = $2 and d.created_at <= $1),
			(select count(*) from public.comment_deliveries where created_at between $1::timestamptz - interval '72 hours' and $1),
			(select count(distinct session_id) from public.comment_deliveries where created_at between $1::timestamptz - interval '72 hours' and $1),
			(select count(*) from public.comment_deliveries where session_id = $3 and created_at between $1::timestamptz - interval '72 hours' and $1),
			(select count(*) from public.message_deliveries where created_at between $1::timestamptz - interval '72 hours' and $1),
			(select count(*) from public.message_deliveries where session_id = $3 and created_at between $1::timestamptz - interval '72 hours' and $1))`, at.at, w.key, w.session)[0])
	}
	w.stage("derived")
	return w
}

func zzEach(prefix string, items []string, suffix string) []string {
	targets := make([]string, len(items))
	for index, item := range items {
		targets[index] = prefix + url.PathEscape(item) + suffix
	}
	return targets
}

func (w *zzWorld) ask(handler http.Handler, target string, at time.Time) (time.Duration, string) {
	if !at.IsZero() {
		joint := "?"
		if strings.Contains(target, "?") {
			joint = "&"
		}
		target += joint + "as_of=" + url.QueryEscape(at.UTC().Format(time.RFC3339Nano))
	}
	begun := time.Now()
	answer := dispatchRequest(w.t, handler, http.MethodGet, target, nil, "alice")
	took := time.Since(begun)
	if answer.Code != http.StatusOK && answer.Code != http.StatusNotFound {
		fmt.Printf("ZZSTATUS %s answered %d after %v %.300s\n", target, answer.Code, took, answer.Body.String())
	}
	return took, strconv.Itoa(answer.Code) + "\n" + answer.Header().Get("Dispatch-As-Of-Absent") + "\n" + answer.Body.String()
}

type zzStatement struct {
	sql  string
	args []any
}

type zzCapture struct {
	mu   sync.Mutex
	held []zzStatement
}

func (c *zzCapture) add(sql string, args []any) {
	for len(args) > 0 {
		switch args[0].(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID:
			args = args[1:]
			continue
		}
		break
	}
	c.mu.Lock()
	c.held = append(c.held, zzStatement{sql, slices.Clone(args)})
	c.mu.Unlock()
}

func (c *zzCapture) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.add(data.SQL, data.Args)
	return ctx
}
func (c *zzCapture) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (c *zzCapture) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		c.add(queued.SQL, queued.Arguments)
	}
	return ctx
}
func (c *zzCapture) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (c *zzCapture) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (c *zzCapture) take() []zzStatement {
	c.mu.Lock()
	defer c.mu.Unlock()
	held := c.held
	c.held = nil
	return held
}

type zzPlan struct {
	text                         string
	planning, execution, buffers float64
	eventRows, attemptRows       float64
	raw                          []byte
}

func zzWalk(node map[string]any, plan *zzPlan) {
	number := func(name string) float64 { value, _ := node[name].(float64); return value }
	rows := (number("Actual Rows") + number("Rows Removed by Filter") + number("Rows Removed by Index Recheck")) * max(number("Actual Loops"), 0)
	relation, _ := node["Relation Name"].(string)
	switch relation {
	case "events":
		plan.eventRows += rows
	case "comment_deliveries", "message_deliveries":
		plan.attemptRows += rows
	}
	children, _ := node["Plans"].([]any)
	for _, child := range children {
		zzWalk(child.(map[string]any), plan)
	}
}

func (w *zzWorld) explain(conn *pgx.Conn, statements []zzStatement) []zzPlan {
	w.t.Helper()
	var plans []zzPlan
	if len(w.settings) > 0 {
		for _, statement := range append([]string{"begin"}, w.settings...) {
			if _, err := conn.Exec(w.t.Context(), statement); err != nil {
				w.t.Fatal(err)
			}
		}
		defer func() { _, _ = conn.Exec(w.t.Context(), "rollback") }()
	}
	for _, statement := range statements {
		head := strings.ToLower(strings.TrimSpace(statement.sql))
		if !strings.HasPrefix(head, "select") && !strings.HasPrefix(head, "with") && !strings.HasPrefix(head, "/*") || strings.Contains(head, "set_config") {
			continue
		}
		var text []byte
		if err := conn.QueryRow(w.t.Context(), fmt.Sprintf("explain (analyze, buffers, timing %t, summary, format json) ", w.timing)+statement.sql, append([]any{pgx.QueryExecModeCacheDescribe}, statement.args...)...).Scan(&text); err != nil {
			fmt.Printf("ZZSKIP %.120s: %.200s\n", strings.Join(strings.Fields(statement.sql), " "), err)
			continue
		}
		var explained []struct {
			Plan      map[string]any `json:"Plan"`
			Planning  float64        `json:"Planning Time"`
			Execution float64        `json:"Execution Time"`
		}
		if err := json.Unmarshal(text, &explained); err != nil || len(explained) != 1 {
			w.t.Fatalf("read a plan: %v", err)
		}
		plan := zzPlan{text: strings.Join(strings.Fields(statement.sql), " "), planning: explained[0].Planning, execution: explained[0].Execution, raw: text}
		for _, name := range []string{"Shared Hit Blocks", "Shared Read Blocks"} {
			blocks, _ := explained[0].Plan[name].(float64)
			plan.buffers += blocks
		}
		zzWalk(explained[0].Plan, &plan)
		plans = append(plans, plan)
	}
	return plans
}

func (w *zzWorld) capturing() (http.Handler, *zzCapture) {
	capture := &zzCapture{}
	captured := storetest.Reopened(w.t, w.database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 8, 0, 0
		config.ConnConfig.Tracer = capture
	})
	handler, _, _, _ := newRegisteredTestServer(w.t, testServerOptions{store: captured, cutStatementBound: pastTheRun})
	return handler, capture
}

func zzMedian(values []float64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[len(sorted)/2]
}

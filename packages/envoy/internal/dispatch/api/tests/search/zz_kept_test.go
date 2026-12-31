//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keptOp struct {
	statements []keptStatement
	batch      bool
}

type keptStatement struct {
	sql  string
	args []any
}

// keptRecorder keeps, for each connection, what it sent from the start of a transaction to its end.
type keptRecorder struct {
	mu   sync.Mutex
	open map[*pgx.Conn][]keptOp
	done [][]keptOp
}

func (r *keptRecorder) add(conn *pgx.Conn, op keptOp) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.open == nil {
		r.open = map[*pgx.Conn][]keptOp{}
	}
	begins, ends := false, false
	for _, statement := range op.statements {
		text := strings.ToLower(strings.TrimSpace(statement.sql))
		begins = begins || strings.HasPrefix(text, "begin") || strings.HasPrefix(text, "start transaction")
		ends = ends || text == "commit" || text == "rollback"
	}
	switch {
	case begins:
		r.open[conn] = []keptOp{op}
	case ends:
		if ops := r.open[conn]; len(ops) > 0 {
			r.done = append(r.done, ops)
		}
		delete(r.open, conn)
	default:
		if ops, ok := r.open[conn]; ok {
			r.open[conn] = append(ops, op)
		}
	}
}

func (r *keptRecorder) take() [][]keptOp {
	r.mu.Lock()
	defer r.mu.Unlock()
	done := r.done
	r.done = nil
	return done
}

func (r *keptRecorder) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.add(conn, keptOp{statements: []keptStatement{{data.SQL, slices.Clone(data.Args)}}})
	return ctx
}

func (r *keptRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *keptRecorder) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		op := keptOp{batch: true}
		for _, queued := range data.Batch.QueuedQueries {
			op.statements = append(op.statements, keptStatement{queued.SQL, slices.Clone(queued.Arguments)})
		}
		r.add(conn, op)
	}
	return ctx
}

func (r *keptRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *keptRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type keptForm struct {
	name                          string
	prepared, kept, rewrite, open bool
}

var keptForms = []keptForm{
	{name: "sent"},
	{name: "named", prepared: true},
	{name: "kept", prepared: true, kept: true},
	{name: "sent-new", rewrite: true},
	{name: "named-new", prepared: true, rewrite: true},
	{name: "kept-new", prepared: true, kept: true, rewrite: true},
	{name: "sent-open", prepared: true, open: true},
	{name: "kept-open", prepared: true, kept: true, open: true},
}

func keptRewrite(text string) string {
	return strings.ReplaceAll(text, `to_bm25query($1 || '', `, `to_bm25query(case when true then $1 end, `)
}

const (
	keptPageFilters = `$13::text as status_filter, $14::text as author_filter, $15::timestamptz as updated_since`
	keptPageNone    = `''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since, $13::text as given_status, $14::text as given_author, $15::timestamptz as given_since`
)

// keptOpen is the page of a search without a filter on a status, an author or a time: its text says so.
func keptOpen(statement keptStatement) (string, bool) {
	if len(statement.args) != 27 || !strings.Contains(statement.sql, keptPageFilters) || fmt.Sprint(statement.args[12]) != "" || fmt.Sprint(statement.args[13]) != "" {
		return statement.sql, false
	}
	if since := fmt.Sprint(statement.args[14]); since != "<nil>" {
		return statement.sql, false
	}
	return strings.Replace(statement.sql, keptPageFilters, keptPageNone, 1), true
}

type keptTimes struct {
	Whole, Parse, Bind, Execute, CPU float64
}

type keptRun struct {
	keptTimes
	rows, plan string
	count      int
}

type keptReplay struct {
	conn    *pgx.Conn
	notices []*pgconn.Notice
	names   map[string]string
}

var keptUsage = regexp.MustCompile(`([0-9.]+) s user, ([0-9.]+) s system, ([0-9.]+) s elapsed`)

func newKeptReplay(t *testing.T, database *store.Store) *keptReplay {
	t.Helper()
	r := &keptReplay{names: map[string]string{}}
	config := database.Pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { r.notices = append(r.notices, notice) }
	conn, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	r.conn = conn
	r.exec(t, `load 'auto_explain'; set auto_explain.log_format = json; set auto_explain.log_analyze = on; set auto_explain.log_buffers = on;
		set auto_explain.log_timing = off; set auto_explain.log_verbose = on; set auto_explain.log_level = notice;
		set log_min_messages = panic; set log_statement = 'none'; set log_min_error_statement = panic; set log_min_duration_statement = -1;
		set client_min_messages = log; set statement_timeout = 0; set jit = off; set log_statement_stats = on`)
	return r
}

func (r *keptReplay) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := r.conn.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql[:min(len(sql), 90)], err)
	}
}

func (r *keptReplay) send(ctx context.Context, statement keptStatement) (string, int, error) {
	if len(statement.args) == 0 {
		_, err := r.conn.Exec(ctx, statement.sql)
		return "", 0, err
	}
	rows, err := r.conn.Query(ctx, statement.sql, statement.args...)
	if err != nil {
		return "", 0, err
	}
	defer rows.Close()
	var read strings.Builder
	count := 0
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			return "", 0, err
		}
		fmt.Fprintf(&read, "%v\n", values)
		count++
	}
	return read.String(), count, rows.Err()
}

func (r *keptReplay) play(t *testing.T, ops []keptOp, at int, form keptForm, explain bool) (keptRun, error) {
	t.Helper()
	ctx := context.Background()
	level := "-1"
	if explain {
		level = "0"
	}
	r.exec(t, `set auto_explain.log_min_duration = `+level)
	defer func() { _, _ = r.conn.Exec(ctx, "rollback") }()
	for _, op := range ops[:at] {
		for _, statement := range op.statements {
			if _, _, err := r.send(ctx, statement); err != nil {
				return keptRun{}, fmt.Errorf("replay %q: %w", statement.sql[:min(len(statement.sql), 80)], err)
			}
		}
	}
	for _, statement := range ops[at].statements[:len(ops[at].statements)-1] {
		if _, _, err := r.send(ctx, statement); err != nil {
			return keptRun{}, err
		}
	}
	big := ops[at].statements[len(ops[at].statements)-1]
	if form.rewrite {
		big.sql = keptRewrite(big.sql)
	}
	if form.open {
		big.sql, _ = keptOpen(big)
	}
	if form.kept {
		if _, err := r.conn.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
			return keptRun{}, err
		}
	}
	if form.prepared {
		args := big.args
		if len(args) > 0 {
			if _, mode := args[0].(pgx.QueryExecMode); mode {
				args = args[1:]
			}
		}
		key := fmt.Sprint(form.kept, big.sql)
		name, ok := r.names[key]
		if !ok {
			name = fmt.Sprintf("kept_%d", len(r.names))
			if _, err := r.conn.Prepare(ctx, name, big.sql); err != nil {
				return keptRun{}, fmt.Errorf("prepare: %w", err)
			}
			r.names[key] = name
		}
		big = keptStatement{name, args}
	}
	// The portal of the statement before this one ends here, so that its plan is not taken for this one's.
	if _, err := r.conn.Exec(ctx, "select 1"); err != nil {
		return keptRun{}, err
	}
	r.notices = nil
	started := time.Now()
	rows, count, err := r.send(ctx, big)
	run := keptRun{rows: rows, count: count}
	run.Whole = float64(time.Since(started).Microseconds()) / 1000
	if err != nil {
		return run, err
	}
	if _, err := r.conn.Exec(ctx, "select 1"); err != nil {
		return run, err
	}
	sum := func(notice *pgconn.Notice) (elapsed, cpu float64) {
		found := keptUsage.FindStringSubmatch(notice.Detail)
		if found == nil {
			t.Fatalf("no times in the notice %q", notice.Detail)
		}
		var parts [3]float64
		for i := range parts {
			parts[i], _ = strconv.ParseFloat(found[i+1], 64)
		}
		return parts[2] * 1000, (parts[0] + parts[1]) * 1000
	}
	bound := false
	for _, notice := range r.notices {
		var into *float64
		switch {
		case strings.HasPrefix(notice.Message, "PARSE MESSAGE"):
			into = &run.Parse
		case strings.HasPrefix(notice.Message, "BIND MESSAGE"):
			into, bound = &run.Bind, true
		case strings.HasPrefix(notice.Message, "EXECUTE MESSAGE"):
			into = &run.Execute
		case strings.Contains(notice.Message, "plan:"):
			// Functions that the planner runs report plans of their own.
			if _, plan, _ := strings.Cut(notice.Message, "plan:"); len(plan) > len(run.plan) {
				run.plan = plan
			}
		}
		if into != nil {
			elapsed, cpu := sum(notice)
			*into += elapsed
			run.CPU += cpu
		}
	}
	if !bound {
		t.Fatalf("no bind statistics among %d notices", len(r.notices))
	}
	return run, nil
}

func (r *keptReplay) planMemory(t *testing.T) (bytes int64) {
	t.Helper()
	if err := r.conn.QueryRow(t.Context(), `select coalesce(sum(total_bytes), 0)::bigint from pg_backend_memory_contexts where name like 'CachedPlan%'`).Scan(&bytes); err != nil {
		t.Fatal(err)
	}
	return bytes
}

func keptWord(at int) string {
	const consonants, vowels = "bdfgklmnprtvz", "aou"
	var word []byte
	for n := at + 200; n > 0; n /= len(consonants) * len(vowels) {
		piece := n % (len(consonants) * len(vowels))
		word = append(word, consonants[piece%len(consonants)], vowels[piece/len(consonants)])
	}
	return string(append(word, 'k'))
}

type keptText struct {
	draw *rand.Rand
	zipf *rand.Zipf
}

func (k keptText) of(words int) string {
	text := make([]string, words)
	for at := range text {
		text[at] = keptWord(int(k.zipf.Uint64()))
	}
	return strings.Join(text, " ")
}

func (k keptText) length(middle int) int {
	return max(3, int(float64(middle)*math.Exp(0.8*k.draw.NormFloat64())))
}

func seedKept(t *testing.T, database *store.Store) {
	t.Helper()
	draw := rand.New(rand.NewPCG(7302, 5))
	texts := keptText{draw, rand.NewZipf(draw, 1.15, 8, 30000)}
	shares := []struct {
		project string
		issues  int
	}{{"HOME", 7000}, {"SIDE", 3000}, {"SMALL", 300}, {"TINY", 30}, {"PRIV", 1700}}
	insert := func(kind, statement string, columns ...any) {
		started := time.Now()
		apitest.SeedExec(t, database, kind, statement, columns...)
		t.Logf("SEED %s %.1f s", kind, time.Since(started).Seconds())
	}
	const by, from = `'{"kind":"user","id":"alice"}'`, ` from unnest($1::text[], $2::int[], $3::text[], $4::timestamptz[]) with ordinality s(project, number, text, at, n)`
	made := func(perIssue float64, middle int) (projects []string, numbers []int, bodies []string, at []time.Time) {
		for _, share := range shares {
			for n := range int(float64(share.issues) * perIssue) {
				projects = append(projects, share.project)
				numbers = append(numbers, 1000+n%share.issues)
				bodies = append(bodies, texts.of(texts.length(middle)))
				at = append(at, keywordRowsEpoch.Add(time.Duration(draw.IntN(8000))*time.Hour+time.Duration(draw.IntN(3600))*time.Second))
			}
		}
		return projects, numbers, bodies, at
	}
	p, n, b, a := made(1, 9)
	insert("issues", `insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at, status)
		select s.project || '-' || s.number, s.project, s.number, s.text, `+by+`, 'L' || lpad(s.n::text, 9, '0'), s.at, s.at, (array['todo','in_progress','done','triage'])[1 + s.n % 4]`+from, p, n, b, a)
	p, n, b, a = made(0.8, 220)
	insert("documents", `with made as (
		insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
		select s.project, s.project || '-' || s.number, 'doc-' || s.n, 'r' || s.n || '.md', 'doc', `+by+`, s.at`+from+`
		returning id, project_key, slug)
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select made.id, 1, s.text, '[]' from made join unnest($1::text[], $2::int[], $3::text[], $4::timestamptz[]) with ordinality s(project, number, text, at, n) on made.project_key = s.project and made.slug = 'doc-' || s.n`, p, n, b, a)
	for _, post := range []struct {
		kind, table, column string
		perIssue            float64
		middle              int
	}{{"comments", "comments", "body", 1.2, 60}, {"asks", "asks", "question", 0.8, 45}, {"messages", "messages", "body", 6, 50}} {
		p, n, b, a = made(post.perIssue, post.middle)
		insert(post.kind, `insert into `+post.table+` (issue_key, author, `+post.column+`, created_at) select s.project || '-' || s.number, `+by+`, s.text, s.at`+from, p, n, b, a)
	}
	started := time.Now()
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)
	t.Logf("SEED drained and written out %.1f s", time.Since(started).Seconds())

	started = time.Now()
	var indexes []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(indexdef order by indexname) from pg_indexes where tablename = 'embeddings' and indexdef like '%hnsw%'`).Scan(&indexes); err != nil || len(indexes) == 0 {
		t.Fatalf("the vector indexes of embeddings: %v (%v)", indexes, err)
	}
	apitest.SeedExec(t, database, "vectors", `do $do$ declare one record; begin
		for one in select indexname from pg_indexes where tablename = 'embeddings' and indexdef like '%hnsw%' loop execute format('drop index %I', one.indexname); end loop; end $do$;
		set local session_replication_role = replica;
		create function pg_temp.made(seed text) returns vector language sql volatile as $f$ select array_agg(random() - 0.5)::real[]::vector from generate_series(1, 1536) where seed is not null $f$;
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select o.kind, o.id, 'made', md5(o.id), md5(o.id), '`+embed.BedrockModel+`', pg_temp.made(o.id), now(), o.covers, o.project_key from (
			select 'issue' as kind, key as id, null::text[] as covers, project_key from issues
			union all select 'document_block', a.id || '#b' || w, array['b' || w], a.project_key from (select * from artifacts where kind = 'doc' order by md5(id::text) limit 3000) a cross join generate_series(1, 2) w
			union all select 'comment_block', 'comment/' || c.id || '#b1', array['b1'], split_part(c.issue_key, '-', 1) from (select * from comments order by md5(id::text) limit 8000) c
			union all select 'message_block', 'message/' || m.id || '#b1', array['b1'], split_part(m.issue_key, '-', 1) from (select * from messages order by md5(id::text) limit `+cmp.Or(os.Getenv("ZZ_MESSAGES"), "8000")+`) m
			union all select 'ask_part', 'ask/' || q.id || '#b1', array['b1'], split_part(q.issue_key, '-', 1) from (select * from asks order by md5(id::text) limit 5000) q) o
		on conflict do nothing`)
	t.Logf("SEED vectors %.1f s", time.Since(started).Seconds())
	for _, index := range indexes {
		started = time.Now()
		apitest.SeedExec(t, database, "a vector index", `set local maintenance_work_mem = '2GB'; set local max_parallel_maintenance_workers = 0; `+index)
		t.Logf("SEED %.60s %.1f s", index, time.Since(started).Seconds())
	}
	apitest.DrainThenAnalyze(t, t.Context(), database, "vacuum (analyze)")
}

func TestZZKeptTexts(t *testing.T) {
	into := os.Getenv("ZZ_OUT")
	parameters := keywordListSearch{fields: core.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Project: "HOME"}}.parameters(t, oneList)
	for name, text := range core.SearchKeptTextsForZZ(parameters) {
		if err := os.WriteFile(filepath.Join(into, "text-"+name+".sql"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestZZKept(t *testing.T) {
	out := cmp.Or(os.Getenv("ZZ_OUT"), t.TempDir())
	turns, _ := strconv.Atoi(cmp.Or(os.Getenv("ZZ_TURNS"), "12"))
	recorder := &keptRecorder{}
	options := serverOnLists(oneList)
	options.Tracer, options.Embedder = recorder, &apitest.FakeEmbedder{}
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, options)
	for _, project := range []string{"HOME", "SIDE", "SMALL", "TINY", "PRIV"} {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
	}
	seedKept(t, database)
	const full, restricted = "fay@example.com", "rita@example.com"
	testserver.MakeProjectPrivate(t, database, deps, "PRIV")
	testserver.SeedMember(t, database, deps, full, "full", "")
	testserver.SeedMember(t, database, deps, restricted, "restricted", "SIDE")
	testserver.SeedMember(t, database, deps, restricted, "restricted", "SMALL")
	apitest.DrainThenAnalyze(t, t.Context(), database, "analyze")

	var settings []string
	rows, err := database.Pool.Query(t.Context(), `select name || '=' || setting from pg_settings where name in ('work_mem','random_page_cost','effective_cache_size','jit','max_parallel_workers_per_gather','join_collapse_limit','from_collapse_limit','shared_buffers','plan_cache_mode','server_version') order by name`)
	if err == nil {
		settings, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SETTINGS %v", settings)
	var items, vectors int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from search_items), (select count(*) from embeddings where embedding is not null)`).Scan(&items, &vectors); err != nil {
		t.Fatal(err)
	}
	t.Logf("ROWS %d search items, %d vectors", items, vectors)

	common, many, rare := keptWord(3)+" "+keptWord(11), strings.Join([]string{keptWord(2), keptWord(25), keptWord(130), keptWord(700), keptWord(2600)}, " "), keptWord(9000)+" "+keptWord(12000)
	cases := []struct {
		name, reader string
		query        url.Values
	}{
		{"all-common", full, url.Values{"q": {common}}},
		{"all-many", full, url.Values{"q": {many}}},
		{"all-rare", full, url.Values{"q": {rare}}},
		{"home-common", full, url.Values{"q": {common}, "project": {"HOME"}}},
		{"home-many", full, url.Values{"q": {many}, "project": {"HOME"}}},
		{"small-many", full, url.Values{"q": {many}, "project": {"SMALL"}}},
		{"two-many", full, url.Values{"q": {many}, "project": {"HOME", "SIDE"}}},
		{"restricted-many", restricted, url.Values{"q": {many}}},
		{"home-quoted", full, url.Values{"q": {`"` + keptWord(3) + " " + keptWord(4) + `" ` + keptWord(130)}, "project": {"HOME"}}},
		{"home-status", full, url.Values{"q": {many}, "project": {"HOME"}, "status": {"in_progress"}}},
		{"home-kinds", full, url.Values{"q": {many}, "project": {"HOME"}, "kind": {"issue", "document"}}},
		{"home-since", full, url.Values{"q": {many}, "project": {"HOME"}, "updated_since": {"2026-09-01T00:00:00Z"}}},
	}
	results, err := os.Create(filepath.Join(out, "results.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer results.Close()
	replay := newKeptReplay(t, database)
	lives := map[string]func(){}
	only := strings.Fields(os.Getenv("ZZ_CASES"))
	for _, search := range cases {
		if len(only) > 0 && !slices.Contains(only, search.name) {
			continue
		}
		target := "/api/v1/search/results?" + search.query.Encode()
		apitest.ServeSearch(handler, apitest.SearchAs(target, search.reader, ""))
		recorder.take()
		answer := apitest.ServeSearch(handler, apitest.SearchAs(target, search.reader, ""))
		var said struct {
			Results  []json.RawMessage `json:"results"`
			Total    int               `json:"total"`
			Degraded any               `json:"degraded"`
			Mode     any               `json:"mode"`
		}
		_ = json.Unmarshal(answer.Body.Bytes(), &said)
		t.Logf("CASE %s: status %d, %d results of %d, degraded %v, mode %v", search.name, answer.Code, len(said.Results), said.Total, said.Degraded, said.Mode)
		if answer.Code != http.StatusOK {
			t.Errorf("%s: %s", search.name, answer.Body.String()[:min(answer.Body.Len(), 300)])
			continue
		}
		index := 0
		for _, ops := range recorder.take() {
			for at, op := range ops {
				last := op.statements[len(op.statements)-1]
				if len(last.sql) < 9000 || len(last.args) == 0 {
					continue
				}
				index++
				name := fmt.Sprintf("%s.%d", search.name, index)
				_, unnamed := last.args[0].(pgx.QueryExecMode)
				t.Logf("STATEMENT %s: %d bytes, %d parameters, unnamed %t, the order's score twice %t, begins %.60q", name, len(last.sql), len(last.args), unnamed, keptRewrite(last.sql) != last.sql, strings.Join(strings.Fields(last.sql[:200]), " "))
				if err := os.WriteFile(filepath.Join(out, name+".sql"), []byte(last.sql), 0o644); err != nil {
					t.Fatal(err)
				}
				lives[name] = func() { keptLife(t, replay, database, ops, at, name, unnamed) }
				measureKept(t, replay, ops, at, name, unnamed, keptRewrite(last.sql) != last.sql, turns, out, results)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(lives)) {
		if strings.HasPrefix(name, "home-many.") || strings.HasPrefix(name, "all-many.") {
			lives[name]()
		}
	}
	var version string
	_ = replay.conn.QueryRow(t.Context(), `select version() || '; ' || string_agg(extname || ' ' || extversion, ', ') from pg_extension`).Scan(&version)
	t.Logf("VERSION %s; %d prepared statements held %d bytes of plans at the end", version, len(replay.names), replay.planMemory(t))
}

// keptLife says which upkeep of a table ends a kept plan, and what the search that makes it again pays.
func keptLife(t *testing.T, replay *keptReplay, database *store.Store, ops []keptOp, at int, name string, unnamed bool) {
	t.Helper()
	form := keptForms[2]
	if unnamed {
		form = keptForms[5]
	}
	bind := func() (float64, float64) {
		run, err := replay.play(t, ops, at, form, false)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return run.Bind, run.Whole
	}
	bind()
	ready, whole := bind()
	t.Logf("LIFE %s: a plan that stands ready: bind %.1f ms, whole %.1f ms", name, ready, whole)
	for _, step := range []struct{ what, change, upkeep string }{
		{"no upkeep, 200 issues changed", `update issues set updated_at = updated_at where ctid in (select ctid from issues where project_key = 'PRIV' limit 200)`, ""},
		{"vacuum of issues after 200 changed", `update issues set updated_at = updated_at where ctid in (select ctid from issues where project_key = 'PRIV' limit 200)`, "vacuum issues"},
		{"vacuum of issues, none changed", "", "vacuum issues"},
		{"analyze of issues, none changed", "", "analyze issues"},
		{"vacuum of search_items_unwritten after 100 came and went", `with made as (insert into search_items_unwritten (kind, id, written) select 'issue', 'NONE-' || n, pg_current_xact_id() from generate_series(1, 100) n returning 1) select count(*) from made; delete from search_items_unwritten where id like 'NONE-%'`, "vacuum search_items_unwritten"},
		{"analyze of search_items_unwritten", "", "analyze search_items_unwritten"},
		{"vacuum of comments, none changed", "", "vacuum comments"},
		{"vacuum of embeddings, none changed", "", "vacuum embeddings"},
	} {
		if step.change != "" {
			apitest.SeedExec(t, database, step.what, step.change)
		}
		if step.upkeep != "" {
			apitest.DrainThenAnalyze(t, t.Context(), database, step.upkeep)
		}
		after, whole := bind()
		again, _ := bind()
		t.Logf("LIFE %s: %s: bind %.1f ms, whole %.1f ms; the next one %.1f ms", name, step.what, after, whole, again)
	}
}

func measureKept(t *testing.T, replay *keptReplay, ops []keptOp, at int, name string, unnamed, rewritten bool, turns int, out string, results *os.File) {
	t.Helper()
	var forms []keptForm
	for _, form := range keptForms {
		if _, opens := keptOpen(ops[at].statements[len(ops[at].statements)-1]); (form.open && !opens) || (form.rewrite && !rewritten) || (form.name == "sent-new" || form.name == "named") && !unnamed {
			continue
		}
		forms = append(forms, form)
	}
	times, listed, first, memory := map[string][]keptTimes{}, map[string]string{}, map[string]keptTimes{}, map[string]int64{}
	counts := 0
	for _, form := range slices.Clone(forms) {
		held := replay.planMemory(t)
		run, err := replay.play(t, ops, at, form, true)
		if err != nil {
			var refused *pgconn.PgError
			if !errors.As(err, &refused) {
				t.Fatalf("%s %s: %v", name, form.name, err)
			}
			t.Logf("LEFT %s %s: %s after %.0f ms", name, form.name, refused.Code, run.Whole)
			forms = slices.DeleteFunc(forms, func(other keptForm) bool { return other == form })
			continue
		}
		first[form.name], listed[form.name], memory[form.name], counts = run.keptTimes, run.rows, replay.planMemory(t)-held, run.count
		if err := os.WriteFile(filepath.Join(out, name+"."+form.name+".json"), []byte(run.plan), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for turn := range turns {
		for step := range forms {
			form := forms[(step+turn)%len(forms)]
			run, err := replay.play(t, ops, at, form, false)
			if err != nil {
				t.Errorf("%s %s: %v", name, form.name, err)
				continue
			}
			if run.rows != listed[form.name] {
				t.Errorf("%s %s: the rows changed between two runs", name, form.name)
			}
			times[form.name] = append(times[form.name], run.keptTimes)
		}
	}
	for _, form := range forms {
		of := func(pick func(keptTimes) float64) float64 {
			var all []float64
			for _, one := range times[form.name] {
				all = append(all, pick(one))
			}
			slices.Sort(all)
			return all[len(all)/2]
		}
		row := map[string]any{"statement": name, "form": form.name, "rows": counts, "same_rows": listed[form.name] == listed[forms[0].name], "turns": len(times[form.name]),
			"whole": of(func(k keptTimes) float64 { return k.Whole }), "parse": of(func(k keptTimes) float64 { return k.Parse }), "bind": of(func(k keptTimes) float64 { return k.Bind }),
			"execute": of(func(k keptTimes) float64 { return k.Execute }), "cpu": of(func(k keptTimes) float64 { return k.CPU }),
			"first_bind": first[form.name].Bind, "first_whole": first[form.name].Whole, "plan_bytes": memory[form.name]}
		line, _ := json.Marshal(row)
		fmt.Fprintf(results, "%s\n", line)
		t.Logf("RESULT %s", line)
	}
}

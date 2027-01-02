//go:build testhooks

package step3_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

type step3Form struct {
	name string
	form *searchkit.Step3Form
	once bool
}

// step3Forms are today's form, then the likeliest one, then the others: an early end keeps the first two.
// "today again" is today's form once more. Measured beside today's, it shows what the verdict says of a form that is equal.
var step3Every = []step3Form{
	{"today", nil, false},
	{"today again", nil, false},
	{"folded 2 kB", &searchkit.Step3Form{Cut: 2000, Real: searchkit.Step3RealRead}, false},
	{"folded whole", &searchkit.Step3Form{Cut: 2000, Real: searchkit.Step3RealWhole}, true},
}

var step3Forms []step3Form

// step3Chosen keeps today's form and the named ones, or every form for "all", and plans the rows that they read.
func step3Chosen(names string, fold, over int) (plan step3Plan) {
	step3Forms = slices.DeleteFunc(slices.Clone(step3Every), func(f step3Form) bool {
		return f.name != "today" && !slices.Contains(strings.Split(names, ","), f.name) && (names != "all" || f.form == nil)
	})
	plan.fold, plan.over, plan.into = fold, over, "proof."
	if fold > 127 {
		panic("a span holds 7 bits for each version")
	}
	for _, one := range step3Forms {
		switch {
		case one.form == nil:
		case one.form.PiecesFrom > 0:
			plan.pieces = append(plan.pieces, one.form.Cut)
		default:
			one.form.Fold, one.form.FoldOver = fold, over
			if !slices.Contains(plan.folded, one.form.Cut) {
				plan.folded = append(plan.folded, one.form.Cut)
			}
		}
	}
	return plan
}

// step3Where names the step that an error belongs to. Its words are this program's own.
type step3Where struct {
	where string
	err   error
}

func (w step3Where) Error() string { return w.where + ": " + w.err.Error() }
func (w step3Where) Unwrap() error { return w.err }

// step3Told says where a step failed and with which code. It leaves out the error's own words: PostgreSQL repeats a
// statement's values in them, and a search's words are such values.
func step3Told(err error) string {
	said, last := []string{}, err
	for ; err != nil; err = errors.Unwrap(err) {
		if where, is := err.(step3Where); is {
			said = append(said, where.where)
		}
		last = err
	}
	if pg, is := last.(*pgconn.PgError); is {
		return strings.Join(append(said, "PostgreSQL's code "+pg.Code+" from "+pg.Routine), ": ")
	}
	return strings.Join(append(said, fmt.Sprintf("an error of type %T", last)), ": ")
}

type step3Search struct {
	n      int
	record string
	row    string
	failed bool
	target string
	words  string
	place  int
	found  *int
	embed  float64
}

type step3Run struct {
	n             int
	row           string
	failed        bool
	form          string
	cold          bool
	together      int
	turn          int
	group         int
	crashed       bool
	ms            float64
	status        int
	answer        string
	same          string
	members       map[string]any
	text          []byte
	total         int
	read          int64
	startedAtUnix int64
	id            string
}

type step3Bench struct {
	t        *testing.T
	pool     *pgxpool.Pool
	plan     step3Plan
	handler  http.Handler
	quick    bool
	slow     bool
	flood    string
	out      *os.File
	shown    map[string]int
	unsteady int
	texts    map[[2]any][]byte
	first    map[int]string
	runs     []step3Run
	at       string
	stopped  []string
	kept     string
	done     map[step3Unit]bool
	unsaved  []string
	server   string
	gone     bool
	asks     *store.Pool
	served   *api.ServerForTest
	counts   *os.File
}

func (b *step3Bench) exec(what, sql string, args ...any) {
	b.t.Helper()
	started := time.Now()
	if _, err := b.pool.Exec(b.t.Context(), sql, args...); err != nil {
		b.t.Fatalf("%s: %v", what, step3Told(err))
	}
	if took := time.Since(started); took > 10*time.Second {
		b.t.Logf("%s: %.0f s", what, took.Seconds())
	}
}

func step3Rowed[V any](b *step3Bench, what, sql string) []V {
	b.t.Helper()
	rows, err := b.pool.Query(b.t.Context(), sql)
	if err != nil {
		b.t.Fatalf("%s: %v", what, step3Told(err))
	}
	values, err := pgx.CollectRows(rows, pgx.RowToStructByPos[V])
	if err != nil {
		b.t.Fatalf("%s: %v", what, step3Told(err))
	}
	return values
}

func step3One[V any](b *step3Bench, what, sql string, args ...any) V {
	b.t.Helper()
	var value V
	if err := b.pool.QueryRow(b.t.Context(), sql, args...).Scan(&value); err != nil {
		b.t.Fatalf("%s: %v", what, step3Told(err))
	}
	return value
}

func step3List[V any](b *step3Bench, what, sql string, args ...any) []V {
	b.t.Helper()
	rows, err := b.pool.Query(b.t.Context(), sql, args...)
	if err != nil {
		b.t.Fatalf("%s: %v", what, step3Told(err))
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[V])
	if err != nil {
		b.t.Fatalf("%s: %v", what, step3Told(err))
	}
	return values
}

const step3PieceTables = `
	create unlogged table proof.piece_@ (artifact_id uuid not null, piece int not null, span smallint not null, body tsvector not null);
	create unlogged table proof.list_@ (artifact_id uuid not null, number int not null, pieces int[] not null, starts smallint[] not null);
	create function proof.rebuilt_@(p_artifact uuid, p_number int) returns tsvector language plpgsql stable parallel safe as $$
	declare acc tsvector := ''; reached int := 0; gap int; r record;
	begin
	  for r in select u.start::int as start, p.span::int as span, p.body from proof.list_@ l cross join lateral unnest(l.pieces, l.starts) with ordinality u(piece, start, ord)
	             join proof.piece_@ p on p.artifact_id = l.artifact_id and p.piece = u.piece where l.artifact_id = p_artifact and l.number = p_number order by u.ord loop
	    gap := r.start - reached;
	    if gap > 0 then acc := acc || ts_delete((E'\x01:' || gap)::tsvector || r.body, E'\x01'); else acc := acc || r.body; end if;
	    reached := least(r.start + r.span, 16383);
	  end loop;
	  return acc;
	end $$`

const step3SectionTables = `
	create unlogged table proof.pack_@ (artifact_id uuid not null, section int not null, word text collate "C" not null, words text[] collate "C" not null, spans smallint[] not null, starts smallint[] not null, at int[] not null);
	create unlogged table proof.lists_@ (artifact_id uuid not null, number int not null, pieces smallint[] not null, starts smallint[] not null)`

const step3Words = `
	create unlogged table proof.words (lexeme text collate "C" not null, artifact_id uuid not null, first int not null, last int not null);
	create function proof.lexemes(q tsquery) returns text[] language sql immutable parallel safe as $$
	  select coalesce(array_agg(distinct replace(replace(m[1], '''''', ''''), '\\', '\')), '{}') from regexp_matches(q::text, '''((?:[^'']|'''')+)''', 'g') m $$;
	create function proof.anyword(q tsquery) returns tsquery language sql immutable parallel safe as $$
	  select string_agg(distinct '''' || m[1] || '''', ' | ')::tsquery from regexp_matches(q::text, '''((?:[^'']|'''')+)''', 'g') m $$`

func (b *step3Bench) build(workers int) {
	b.t.Helper()
	gaps := step3One[int64](b, "documents whose versions aren't numbered 1, 2, 3, ...", `select count(*) from (select 1 from public.artifact_versions group by artifact_id having max(number) <> count(*) or min(number) <> 1) g`)
	behind := step3One[int64](b, "documents whose search row isn't the newest version", `select count(*) from public.document_search d join (select artifact_id, max(number) as number from public.artifact_versions group by 1) v using (artifact_id) where v.number <> d.number`)
	b.t.Logf("documents with a gap in their version numbers: %d; with a search row that isn't the newest version: %d", gaps, behind)
	b.exec("the schema", `drop schema if exists proof cascade; create schema proof`)
	b.exec("the words' table", step3Words)
	for _, cut := range b.plan.pieces {
		b.exec("the pieces' tables", strings.ReplaceAll(step3PieceTables, "@", strconv.Itoa(cut)))
	}
	for _, cut := range b.plan.folded {
		b.exec("the sections' tables", strings.ReplaceAll(step3SectionTables, "@", strconv.Itoa(cut)))
	}
	started := time.Now()
	count, err := step3Build(b.t.Context(), b.pool, workers, b.plan)
	if err != nil {
		b.t.Fatalf("cut the stored vectors: %v", step3Told(err))
	}
	if count.uncut > 0 {
		b.t.Errorf("%d versions have words without places, and no form but today's can read them", count.uncut)
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	b.t.Logf("cut in %.1f s by %d workers: %+v; this process holds %d MB from the system", time.Since(started).Seconds(), workers, count, memory.Sys>>20)
	started = time.Now()
	keys := []string{`alter table proof.words add primary key (lexeme, artifact_id)`}
	for _, cut := range b.plan.pieces {
		keys = append(keys, fmt.Sprintf(`alter table proof.piece_%d add primary key (artifact_id, piece)`, cut), fmt.Sprintf(`alter table proof.list_%d add primary key (artifact_id, number)`, cut))
	}
	for _, cut := range b.plan.folded {
		keys = append(keys, fmt.Sprintf(`alter table proof.pack_%d add primary key (artifact_id, section, word)`, cut), fmt.Sprintf(`alter table proof.lists_%d add primary key (artifact_id, number)`, cut))
	}
	for _, key := range keys {
		b.exec(key, `set maintenance_work_mem = '1GB'; `+key+`; reset maintenance_work_mem`)
	}
	for _, cut := range b.plan.folded {
		b.lists(cut)
		b.chain(cut)
	}
	for _, table := range step3List[string](b, "the tables", `select format('%I.%I', schemaname, tablename) from pg_tables where schemaname = 'proof' order by 1`) {
		b.exec("vacuum "+table, `vacuum (analyze) `+table)
	}
	b.exec("write every page", `checkpoint`)
	b.t.Logf("keys and statistics in %.1f s", time.Since(started).Seconds())
	for _, size := range step3List[string](b, "the sizes", `select format('%s: %s rows, %s MB and %s MB of indexes', c.relname, c.reltuples::bigint, pg_table_size(c.oid) >> 20, pg_indexes_size(c.oid) >> 20)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'proof' and c.relkind = 'r' order by c.relname`) {
		b.t.Log(size)
	}
}

// lists puts each folded version's list into the version's own row of artifact_version_forms, and makes that row where there is none.
func (b *step3Bench) lists(cut int) {
	b.t.Helper()
	with := func(sql string) string { return step3Filled(sql, "proof.", cut, b.plan.fold) }
	started, size := time.Now(), `select pg_total_relation_size('public.artifact_version_forms') >> 20`
	before := step3One[int64](b, "the size of the versions' rows", size)
	missing := step3One[int64](b, "the folded versions without a row", with(`select count(*) from proof.lists_@ l join public.artifact_versions v using (artifact_id, number) where not exists (select 1 from public.artifact_version_forms f where f.version_id = v.id)`))
	b.exec("the lists' columns", with(`alter table public.artifact_version_forms add column if not exists pieces_@ smallint[], add column if not exists starts_@ smallint[];
		update public.artifact_version_forms set pieces_@ = null, starts_@ = null where pieces_@ is not null`))
	b.exec("the lists in the versions' rows", with(`insert into public.artifact_version_forms (version_id, pieces_@, starts_@)
		select v.id, l.pieces, l.starts from proof.lists_@ l join public.artifact_versions v using (artifact_id, number) order by l.artifact_id, l.number
		on conflict (version_id) do update set pieces_@ = excluded.pieces_@, starts_@ = excluded.starts_@`))
	b.exec("vacuum the versions' rows", `vacuum (analyze) public.artifact_version_forms`)
	if other := step3One[int64](b, "the lists that differ", with(`select count(*) from proof.lists_@ l join public.artifact_versions v using (artifact_id, number) left join public.artifact_version_forms f on f.version_id = v.id
		where (f.pieces_@, f.starts_@) is distinct from (l.pieces, l.starts)`)); other > 0 {
		b.t.Errorf("%d lists in the versions' rows aren't the ones of their sections", other)
	}
	b.t.Logf("lists of %d bytes put into the versions' rows in %.1f s; %d folded versions had no row; the table takes %d MB, %d before", cut, time.Since(started).Seconds(), missing, step3One[int64](b, "the size of the versions' rows", size), before)
}

// step3Chain writes the word rows of each section anew, in their order: the first one under the empty word, and each with the word
// that the next one begins with. The new table is an ordinary one, so that it outlives a crash of the server.
const step3Chain = `create or replace function proof.gap(document uuid, version int) returns boolean language plpgsql stable parallel safe as $$
		begin raise exception 'a row of the section of version % of % is missing', version, document using errcode = 'XX001'; end $$;
	create table proof.chained (like proof.pack_@, ends text collate "C");
	set work_mem = '1GB';
	insert into proof.chained select artifact_id, section, case when row_number() over rows = 1 then '' else word end, words, spans, starts, at, lead(word) over rows
		from proof.pack_@ window rows as (partition by artifact_id, section order by word);
	reset work_mem;
	drop table proof.pack_@;
	alter table proof.chained rename to pack_@;
	set maintenance_work_mem = '1GB';
	alter table proof.pack_@ add primary key (artifact_id, section, word);
	reset maintenance_work_mem`

const step3Unchained = `select count(*) from (select word, ends, lead(word) over rows as next, row_number() over rows as turn from proof.pack_@ window rows as (partition by artifact_id, section order by word)) r
	where ends is distinct from next or (turn = 1) <> (word = '')`

// chain links the rows of each section, unless they are linked already.
func (b *step3Bench) chain(cut int) {
	b.t.Helper()
	with := func(sql string) string { return strings.ReplaceAll(sql, "@", strconv.Itoa(cut)) }
	if step3One[bool](b, "whether the rows are linked", with(`select exists (select from pg_attribute where attrelid = 'proof.pack_@'::regclass and attname = 'ends' and not attisdropped)`)) {
		return
	}
	started, size := time.Now(), with(`select format('%s rows, %s MB and %s MB of indexes', (select count(*) from proof.pack_@), pg_table_size('proof.pack_@') >> 20, pg_indexes_size('proof.pack_@') >> 20)`)
	before := step3One[string](b, "the rows before", size)
	b.exec("link the rows of each section", with(step3Chain))
	b.exec("vacuum the linked rows", with(`vacuum (analyze) proof.pack_@`))
	b.exec("write every page", `checkpoint`)
	if wrong := step3One[int64](b, "the rows with a wrong link", with(step3Unchained)); wrong > 0 {
		b.t.Errorf("%d rows don't name the row after them", wrong)
	}
	b.t.Logf("rows linked in %.1f s: %s before, %s now", time.Since(started).Seconds(), before, step3One[string](b, "the rows now", size))
}

// wrong names the versions, of most drawn at random, that don't come back from their pieces.
func (b *step3Bench) wrong(cut, most int) []string {
	b.t.Helper()
	return step3List[string](b, "compare the rebuilt vectors", fmt.Sprintf(`select l.artifact_id || ' ' || l.number from (select artifact_id, number from proof.list_%[1]d order by random() limit %[2]d) l
		join public.artifact_versions v using (artifact_id, number) where proof.rebuilt_%[1]d(l.artifact_id, l.number) is distinct from v.search`, cut, most))
}

// misread names the folded versions, of most drawn at random, that don't come back from every row of their section.
func (b *step3Bench) misread(cut, most int) []string {
	b.t.Helper()
	return step3List[string](b, "compare versions with the rows of their section", step3Filled(`select v.artifact_id || ' ' || v.number from (select artifact_id, number from proof.lists_@ order by random() limit $1) l
		join public.artifact_versions v using (artifact_id, number) where `+step3Reread+` is distinct from v.search`, "proof.", cut, b.plan.fold), most)
}

func step3Filled(sql, into string, cut, fold int) string {
	return strings.NewReplacer("#", into, "@", strconv.Itoa(cut), "%", strconv.Itoa(fold)).Replace(sql)
}

// step3Reread makes version v again from every word row of its section and from its list.
const step3Reread = `(select coalesce(string_agg('''' || replace(replace(w.lexeme, '\', '\\'), '''', '''''') || ''':' || t.at, ' ') filter (where t.at is not null), '')::tsvector
			from #pack_@ p cross join lateral unnest(p.words) with ordinality w(lexeme, i)
			cross join lateral (select string_agg(least((e.at & 16383) + u.start, 16383)::text || (array['D', 'C', 'B', 'A'])[1 + ((e.at >> 14) & 3)], ',') as at
			  from unnest(p.at[p.starts[w.i] + 1 : coalesce(p.starts[w.i + 1], cardinality(p.at))]) e(at)
			  join (select unnest(pieces) as piece, unnest(starts) as start from #lists_@ where artifact_id = v.artifact_id and number = v.number) u on u.piece = (e.at >> 16)) t
			where p.artifact_id = v.artifact_id and p.section = (v.number - 1) / % * % + 1 and v.number - p.section between p.spans[w.i] >> 7 and p.spans[w.i] & 127)`

// step3Person is who asks here. The server records each search, so a later run must not take these for recorded ones.
const step3Person = "alice"

func (b *step3Bench) ask(search step3Search, form step3Form) step3Run {
	b.t.Helper()
	run := step3Run{n: search.n, row: search.row, failed: search.failed, form: form.name, together: 1, startedAtUnix: time.Now().Unix()}
	started := time.Now()
	response := func() *httptest.ResponseRecorder {
		defer func() {
			if fault := recover(); fault != nil {
				run.crashed = true
				b.t.Logf("%s: the server's code stopped with a %T\n%s", search.in(form), fault, debug.Stack())
			}
		}()
		return apitest.DispatchRequest(b.t, b.handler, http.MethodGet, search.target, nil, step3Person)
	}()
	run.ms, run.status = float64(time.Since(started).Microseconds())/1000, http.StatusInternalServerError
	if response == nil {
		return run
	}
	if run.status = response.Code; response.Code != http.StatusOK {
		return run
	}
	answer := map[string]any{}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		b.t.Errorf("search %d in %s: %v", search.n, form.name, step3Told(err))
		return run
	}
	run.id, _ = answer["search_id"].(string)
	for _, member := range []string{"took_ms", "search_id"} {
		delete(answer, member)
	}
	if total, is := answer["total"].(float64); is {
		run.total = int(total)
	}
	run.members = answer
	same, _ := json.Marshal(answer)
	sum := sha256.Sum256(same)
	run.answer, run.text = fmt.Sprintf("%x", sum[:6]), same
	return run
}

// keep writes each run into the log at once, so that the runs so far outlive an early end. Of the answer it says only
// whether it is the same as the first one to this search, in whichever form that was.
func (b *step3Bench) keep(run step3Run) {
	of := [2]any{run.n, run.form}
	if _, is := b.texts[of]; !is && run.status == http.StatusOK {
		b.texts[of] = run.text
	}
	switch first, is := b.first[run.n]; {
	case run.status != http.StatusOK:
		run.same = "none"
	case !is:
		b.first[run.n], run.same = run.answer, "first"
	case first == run.answer:
		run.same = "same"
	default:
		run.same = "other"
	}
	run.members, run.text = nil, nil
	b.runs = append(b.runs, run)
	if run.crashed {
		b.stopped = append(b.stopped, fmt.Sprintf("the server's code, at search %d of %s, failed in production %t, in %s", run.n, run.row, run.failed, run.form))
		b.stop(fmt.Sprintf("the server's code stopped at search %d", run.n))
	}
	line := step3Line(run)
	fmt.Fprintln(b.out, line)
	b.unsaved = append(b.unsaved, line)
	b.t.Log("RUN," + line)
}

// others names the searches that a form answers otherwise than today, from the runs so far.
func (b *step3Bench) others() {
	b.t.Helper()
	for _, form := range step3Forms[1:] {
		asked, other := 0, []int{}
		for of, text := range b.texts {
			today, is := b.texts[[2]any{of[0], "today"}]
			if of[1] != form.name || !is {
				continue
			}
			if asked++; bytes.Equal(text, today) {
				continue
			}
			if other = append(other, of[0].(int)); len(other) <= 3 {
				var one, two map[string]any
				_, _ = json.Unmarshal(today, &one), json.Unmarshal(text, &two)
				apart := step3Apart("", one, two)
				b.t.Logf("search %d in %s answers otherwise in %d places: %v", of[0], form.name, len(apart), apart[:min(12, len(apart))])
			}
		}
		slices.Sort(other)
		b.t.Logf("%s: %d searches answered by it and by today; other answers: %v", form.name, asked, other)
		if len(other) > 0 {
			b.t.Errorf("%s answers searches %v otherwise", form.name, other)
		}
	}
}

// held counts the pages in PostgreSQL's cache. After empty, what a search adds is what it had to read.
func (b *step3Bench) held() int64 {
	b.t.Helper()
	return step3One[int64](b, "the pages in the cache", `select buffers_used::bigint from pg_buffercache_summary()`)
}

// step3Own names what one form reads and the other does not: today's long lists beside their rows, and the folded form's sections and
// lists of pieces. Production seldom reads old versions, so before a cold search these pages leave the memory. What both forms read
// alike stays there, since from disk it would add the same time to both and hide a part of the difference.
const step3Own = `with own as (select c.reltoastrelid as r from pg_class c where c.oid = 'public.artifact_versions'::regclass
		union all select unnest(array[c.oid, nullif(c.reltoastrelid, 0)]) from pg_class c
			where c.oid in ('public.artifact_version_forms'::regclass, 'public.artifact_version_sections'::regclass) or c.relnamespace = (select oid from pg_namespace where nspname = 'proof') and c.relname ~ '^pack_[0-9]+$' and c.relkind = 'r'),
		apart as (select r from own where r is not null union all select i.indexrelid from own join pg_index i on i.indrelid = own.r)`

// step3Alike brings into memory what both forms read: the rows, the lists of the other tables, and the indexes.
const step3Alike = step3Own + `,
		tables (name, heap, lists) as (values ('artifact_versions', true, false), ('artifacts', true, true), ('document_search', true, true), ('search_text_versions', true, true),
			('search_text_versions_spec', true, true), ('issues', true, true), ('messages', true, true), ('projects', true, true), ('comments', true, false), ('events', false, false)),
		named as (select c.oid, c.reltoastrelid, heap, lists from tables join pg_class c on c.oid = to_regclass('public.' || name)),
		alike as (select oid as r from named where heap union all select reltoastrelid from named where lists and reltoastrelid <> 0
			union all select i.indexrelid from named join pg_index i on i.indrelid = named.oid or lists and i.indrelid = named.reltoastrelid)
		select coalesce(sum(pg_prewarm(r::regclass)), 0)::bigint >> 7 from alike where r not in (select r from apart)`

func (b *step3Bench) alike() {
	b.t.Helper()
	if b.quick {
		b.t.Logf("%d MB that both forms read alike are in memory", step3One[int64](b, "bring what both forms read alike into memory", step3Alike))
	}
}

// empty takes the pages that only one form reads out of PostgreSQL's cache and then out of the operating system's. The command is fixed,
// and its file names come from pg_relation_filepath alone.
func (b *step3Bench) empty() {
	b.t.Helper()
	if !b.quick && !b.slow {
		return
	}
	if b.slow {
		b.exec("empty PostgreSQL's cache", `select pg_buffercache_evict_all()`)
		b.exec("read more than the machine's memory", `select pg_prewarm($1::regclass, 'read')`, b.flood)
		return
	}
	b.exec("empty PostgreSQL's cache", step3Own+` select pg_buffercache_evict_relation(r::regclass) from apart`)
	b.exec("write the changed pages to disk", `checkpoint`)
	b.exec("empty the operating system's cache", `do $$
		declare files text;
		begin
		  `+step3Own+`
		  select string_agg('if=' || pg_relation_filepath(c.oid) || case when part = 0 then '' else '.' || part end, ' ') into files
		    from pg_class c join apart on apart.r = c.oid cross join lateral generate_series(0, (pg_relation_size(c.oid) - 1) / 1073741824) part where pg_relation_size(c.oid) > 0;
		  execute format('copy pg_temp.dropped from program %L', 'echo ' || files || ' | xargs -n 1 -P 8 dd iflag=nocache count=0 2>/dev/null');
		end $$`)
}

func (search step3Search) in(form step3Form) string {
	return fmt.Sprintf("search %d of %s, failed in production %t, in %s", search.n, search.row, search.failed, form.name)
}

// step3Pages is how often PostgreSQL has been asked so far for a page of each part of each table: found in its cache, and not found.
type step3Pages map[string][2]int64

// pages reads the counts. A connection reports its own at the latest after ten idle seconds, so each one that the server holds is told to
// report now. The pool keeps each of them as it was, and gives the one that it used last to the next search again. The server writes the
// record of a search after its answer, on a connection of the same pool, so that has to end first.
func (b *step3Bench) pages() step3Pages {
	b.t.Helper()
	testserver.AwaitBackgroundWrites(b.t, b.served)
	for range b.asks.Stat().IdleConns() {
		conn, err := b.asks.AcquireJudged(b.t.Context())
		if err != nil {
			b.t.Fatalf("take a connection that reports its pages: %v", step3Told(err))
		}
		defer conn.Release()
		if _, err := conn.Exec(b.t.Context(), `select pg_stat_force_next_flush()`); err != nil {
			b.t.Fatalf("report the pages: %v", step3Told(err))
		}
	}
	rows, err := b.pool.Query(b.t.Context(), `select relname || ' ' || part, coalesce(hit, 0), coalesce(read, 0) from pg_statio_user_tables
			cross join lateral (values ('rows', heap_blks_hit, heap_blks_read), ('indexes', idx_blks_hit, idx_blks_read), ('lists', toast_blks_hit, toast_blks_read), ('index of the lists', tidx_blks_hit, tidx_blks_read)) parts (part, hit, read)
			where hit + read > 0
		union all select 'every read with its microseconds', (1000 * blk_read_time)::bigint, blks_read from pg_stat_database where datname = current_database()`)
	if err != nil {
		b.t.Fatalf("the pages of each table: %v", step3Told(err))
	}
	counts, part, one := step3Pages{}, "", [2]int64{}
	if _, err := pgx.ForEachRow(rows, []any{&part, &one[0], &one[1]}, func() error { counts[part] = one; return nil }); err != nil {
		b.t.Fatalf("the pages of each table: %v", step3Told(err))
	}
	return counts
}

// count writes down what was asked for since before. n is the search, or the group where several searches ran at a time. A round that was
// asked again after a break has its lines twice, and the later ones hold. A search without an answer can lose its connection, and with it
// its counts.
func (b *step3Bench) count(before step3Pages, unit step3Unit, form step3Form, answered bool) {
	b.t.Helper()
	after, lines := b.pages(), strings.Builder{}
	for part := range before {
		if _, is := after[part]; !is {
			after[part] = [2]int64{}
		}
	}
	for _, part := range slices.Sorted(maps.Keys(after)) {
		if hit, read := after[part][0]-before[part][0], after[part][1]-before[part][1]; hit+read > 0 {
			fmt.Fprintf(&lines, "%t,%d,%d,%d,%s,%s,%d,%d\n", unit.cold, unit.together, unit.turn, unit.of, form.name, part, hit, read)
		}
	}
	if lines.Len() == 0 && answered {
		b.t.Errorf("no page was counted for %s", b.at)
	}
	if _, err := b.counts.WriteString(lines.String()); err != nil {
		b.t.Fatal(step3Told(err))
	}
}

// different counts how many different pages each search needs: PostgreSQL's cache is emptied whole before it, so each page is read once. Most
// come from the operating system's cache, and the time counts for nothing.
func (b *step3Bench) different(searches []step3Search) {
	b.t.Helper()
	if !b.quick {
		return
	}
	for _, search := range searches {
		for _, form := range step3Forms {
			b.at = search.in(form)
			b.exec("empty PostgreSQL's cache", `select pg_buffercache_evict_all()`)
			pages := b.pages()
			searchkit.UseStep3Form(form.form)
			run := b.ask(search, form)
			if run.status != http.StatusOK {
				pages["no answer"] = [2]int64{-1, 0}
			}
			b.count(pages, step3Unit{false, 1, step3Different, search.n}, form, run.status == http.StatusOK)
		}
	}
}

func (b *step3Bench) cold(search step3Search, form step3Form, turn int) (read int64) {
	b.t.Helper()
	b.at = search.in(form)
	unit := step3Unit{true, 1, turn, search.n}
	b.running(unit, form)
	b.empty()
	before, pages := b.held(), b.pages()
	searchkit.UseStep3Form(form.form)
	run := b.ask(search, form)
	run.cold, run.turn, run.read = true, turn, b.held()-before
	b.count(pages, unit, form, run.status == http.StatusOK)
	b.keep(run)
	return run.read
}

// Rounds from step3Again on are no whole rounds, so the verdict takes no times from them. step3Again is the first round of the
// searches that are asked again, step3Extra the one of the added searches, step3Different the one that only counts pages, step3Control the
// one of the controls.
const step3Again, step3Extra, step3Different, step3Control, step3LostRounds = 50, 70, 80, 99, 6

// step3OlderFrom is the number after which the searches of five at once are counted. They are a question of their own: the
// verdict reads one and eight at a time alone.
const step3OlderFrom = 1000

// step3BatchFrom is how far apart the numbers of two batches of searches lie, and step3AddedFrom is the number after which the
// added searches are counted, whichever batches ran.
const step3BatchFrom, step3AddedFrom, step3BatchGroups = 500, 400, 100

// step3Ordered is the order of the forms for one search in one round. Half of each row's searches begin with today's form, and
// every round turns the order around.
func step3Ordered(search step3Search, round int) []step3Form {
	forms := step3Forms
	if round != 0 {
		forms = slices.DeleteFunc(slices.Clone(forms), func(form step3Form) bool { return form.once })
	}
	return step3Turned(forms, search.place+round)
}

// draw writes down which recorded searches the batches hold, and the group of each where eight run at a time.
func (b *step3Bench) draw(batches [][]step3Search, directory string) string {
	b.t.Helper()
	lines := []string{"search,record,row,failed,group"}
	for _, searches := range batches {
		if len(searches) == 0 {
			continue
		}
		mixed := step3Mixed(searches)
		for at, group := range b.groups(mixed) {
			for _, search := range group {
				lines = append(lines, fmt.Sprintf("%d,%s,%s,%t,%d", search.n, search.record, search.row, search.failed, step3BatchGroups*(search.n/step3BatchFrom)+at))
			}
		}
	}
	text := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(directory, "draw.csv"), []byte(text), 0o600); err != nil {
		b.t.Fatal(step3Told(err))
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	b.t.Logf("the draw: %d searches, sha256 of its list %s", len(lines)-1, sum)
	return sum
}

// groups deals the searches once into groups of about 16, each with searches of all rows, finished and failed. They stay the same in
// every round: searches of one group disturb each other, so the verdict swaps whole groups and never one search alone. In a group
// the searches that took longest alone go first, so that few of the eight places are empty at its end.
func (b *step3Bench) groups(searches []step3Search) [][]step3Search {
	alone, kinds := map[int]float64{}, map[string][]step3Search{}
	for _, run := range b.runs {
		if run.together == 1 && run.turn >= 0 && run.turn < step3Again {
			alone[run.n] += run.ms
		}
	}
	for _, search := range searches {
		kind := fmt.Sprint(search.failed, search.row)
		kinds[kind] = append(kinds[kind], search)
	}
	groups, dealt := make([][]step3Search, max(1, (len(searches)+8)/16)), 0
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		for _, search := range kinds[kind] {
			groups[dealt%len(groups)] = append(groups[dealt%len(groups)], search)
			dealt++
		}
	}
	for _, group := range groups {
		slices.SortStableFunc(group, func(a, c step3Search) int { return cmp.Compare(alone[c.n], alone[a.n]) })
	}
	return groups
}

func step3Turned(forms []step3Form, at int) []step3Form {
	forms = slices.Clone(forms)
	at = (at%len(forms) + len(forms)) % len(forms)
	return append(forms[at:], forms[:at]...)
}

// step3Mixed takes one search of each row after the other, so that the first part of them holds every row. It also gives
// each search its place among those of its row that ended alike, since the order of the forms goes by that place.
func step3Mixed(searches []step3Search) (mixed []step3Search) {
	rows := map[string][]step3Search{}
	for _, search := range searches {
		rows[search.row] = append(rows[search.row], search)
	}
	places := map[string]int{}
	for len(mixed) < len(searches) {
		for _, row := range slices.Sorted(maps.Keys(rows)) {
			if len(rows[row]) > 0 {
				search := rows[row][0]
				alike := fmt.Sprint(row, search.failed)
				search.place = places[alike]
				places[alike]++
				mixed, rows[row] = append(mixed, search), rows[row][1:]
			}
		}
	}
	return mixed
}

// alone asks each search once in all forms, one right after the other. A round below 0 doesn't count: it brings the pages into
// memory for the rounds after it.
func (b *step3Bench) alone(searches []step3Search, round int) {
	b.t.Helper()
	started := time.Now()
	for _, search := range searches {
		if b.done[step3Unit{false, 1, round, search.n}] {
			continue
		}
		for _, form := range step3Ordered(search, round) {
			b.at = search.in(form)
			unit := step3Unit{false, 1, round, search.n}
			b.running(unit, form)
			pages := b.pages()
			searchkit.UseStep3Form(form.form)
			if run := b.ask(search, form); round >= 0 {
				run.turn = round
				b.count(pages, unit, form, run.status == http.StatusOK)
				b.keep(run)
			}
		}
		b.save()
	}
	b.t.Logf("one at a time, warm, round %d: %.0f s", round, time.Since(started).Seconds())
}

func (b *step3Bench) aloneCold(searches []step3Search, round int) {
	b.t.Helper()
	b.alike()
	started, pages := time.Now(), map[string][]float64{}
	for _, search := range searches {
		if b.done[step3Unit{true, 1, round, search.n}] {
			continue
		}
		for _, form := range step3Ordered(search, round) {
			pages[form.name] = append(pages[form.name], float64(b.cold(search, form, round)))
		}
		b.save()
	}
	b.t.Logf("one at a time, cold, round %d: %.0f s", round, time.Since(started).Seconds())
	if len(pages) == 0 {
		return
	}
	for _, form := range step3Forms {
		if len(pages[form.name]) == 0 {
			continue
		}
		b.t.Logf("  %s: pages read by a search, fewest %.0f, middle %.0f, most %.0f", form.name, slices.Min(pages[form.name]), step3Middle(pages[form.name]), slices.Max(pages[form.name]))
	}
}

// eight asks group after group, eight searches at a time, each group in all forms one right after the other. Searches of one
// group disturb each other, so the group is what one form has in common with the other. A round below 0 doesn't count.
func (b *step3Bench) eight(searches []step3Search, round int, cold bool, only ...int) {
	b.t.Helper()
	if cold {
		b.alike()
	}
	started, before, running := time.Now(), len(b.runs), time.Duration(0)
	from := step3BatchGroups * (searches[0].n / step3BatchFrom)
	for at, group := range b.groups(searches) {
		if only != nil && !slices.ContainsFunc(group, func(s step3Search) bool { return slices.Contains(only, s.n) }) {
			continue
		}
		if b.done[step3Unit{cold, 8, round, from + at}] {
			continue
		}
		for _, form := range step3Turned(step3Forms, at+round) {
			running += b.together(group, form, round, from+at, 8, cold)
		}
		b.save()
	}
	busy := 0.0
	for _, run := range b.runs[before:] {
		busy += run.ms
	}
	b.t.Logf("eight at a time, cold=%t, round %d: %.0f s; %.1f of 8 places were busy while a group ran", cold, round, time.Since(started).Seconds(), busy/max(1, float64(running.Milliseconds())))
}

// again asks the searches once more that today's form answered in every round of a way of running and another form in none, in
// all forms, until they have step3LostRounds rounds. Near the limit a few rounds can come out like that by chance.
func (b *step3Bench) again(searches []step3Search, together int, cold bool) {
	b.t.Helper()
	type count struct{ asked, answered int }
	seen := map[[2]any]count{}
	for _, run := range b.runs {
		if run.together == together && run.cold == cold && run.turn < step3Again {
			one := seen[[2]any{run.n, run.form}]
			one.asked++
			if run.status == http.StatusOK {
				one.answered++
			}
			seen[[2]any{run.n, run.form}] = one
		}
	}
	lost, numbers, rounds := []step3Search{}, []int{}, step3LostRounds
	for _, search := range searches {
		today := seen[[2]any{search.n, step3Forms[0].name}]
		if today.asked > 0 && today.answered == today.asked && slices.ContainsFunc(step3Forms[1:], func(f step3Form) bool {
			other := seen[[2]any{search.n, f.name}]
			return other.asked > 0 && other.answered == 0
		}) {
			lost, numbers, rounds = append(lost, search), append(numbers, search.n), min(rounds, today.asked)
		}
	}
	b.t.Logf("cold=%t, %d at a time: today's form answers searches %v in every round and another form in none", cold, together, numbers)
	if len(b.done) > 0 && !cold && len(lost) > 0 {
		if together > 1 {
			b.eight(searches, -1, false, numbers...)
		} else {
			b.alone(lost, -1)
		}
	}
	for turn := range step3LostRounds - rounds {
		switch {
		case len(lost) == 0:
		case together > 1:
			b.eight(searches, step3Again+turn, cold, numbers...)
		case cold:
			b.aloneCold(lost, step3Again+turn)
		default:
			b.alone(lost, step3Again+turn)
		}
	}
}

func (b *step3Bench) together(searches []step3Search, form step3Form, round, group, workersAtOnce int, cold bool) time.Duration {
	b.t.Helper()
	b.at = fmt.Sprintf("group %d with all rows, in %s", group, form.name)
	unit := step3Unit{cold, workersAtOnce, round, group}
	b.running(unit, form)
	if cold {
		b.empty()
	}
	pages := b.pages()
	searchkit.UseStep3Form(form.form)
	started, work, mu, workers := time.Now(), make(chan step3Search), sync.Mutex{}, sync.WaitGroup{}
	for range workersAtOnce {
		workers.Go(func() {
			for search := range work {
				run := b.ask(search, form)
				run.turn, run.group, run.together, run.cold = round, group, workersAtOnce, cold
				if round < 0 {
					continue
				}
				mu.Lock()
				b.keep(run)
				mu.Unlock()
			}
		})
	}
	for _, search := range searches {
		work <- search
	}
	close(work)
	workers.Wait()
	took := time.Since(started)
	if round >= 0 {
		b.count(pages, unit, form, true)
	}
	return took
}

// five asks all searches five at a time, in one form and then in the other, each round from another place in the list. A cold round
// begins with an empty cache.
func (b *step3Bench) five(searches []step3Search, round int, cold bool) {
	b.t.Helper()
	started, from := time.Now(), max(0, round)*len(searches)/4%max(1, len(searches))
	searches = append(slices.Clone(searches[from:]), searches[:from]...)
	for _, form := range step3Turned(step3Forms, round) {
		b.together(searches, form, round, 0, 5, cold)
	}
	b.t.Logf("five at a time, cold=%t, round %d: %.0f s", cold, round, time.Since(started).Seconds())
}

// within says within which time 95 and 99 of 100 searches at five at a time have their answer. A search without one is later than any.
// It is the time of the word half: this server has no embedder, and production's asks for the embedding beside the word half.
func (b *step3Bench) within() {
	b.t.Helper()
	for _, cold := range []bool{true, false} {
		for at := range len(step3Forms) * len(step3Groups5) {
			form, group := step3Forms[at%len(step3Forms)], step3Groups5[at/len(step3Forms)]
			rounds, all, second, none := map[int][]float64{}, []float64{}, 0, 0
			for _, run := range b.runs {
				if run.together != 5 || run.cold != cold || run.form != form.name || !group.has(run.n) {
					continue
				}
				ms := run.ms
				if run.status != http.StatusOK {
					ms, none = math.Inf(1), none+1
				}
				if ms <= 1000 {
					second++
				}
				rounds[run.turn], all = append(rounds[run.turn], ms), append(all, ms)
			}
			if len(all) == 0 {
				continue
			}
			each := []string{}
			for _, round := range slices.Sorted(maps.Keys(rounds)) {
				each = append(each, fmt.Sprintf("%.0f", step3Nearest(rounds[round], 95)))
			}
			slowest := 0.0
			for _, ms := range all {
				if !math.IsInf(ms, 1) {
					slowest = max(slowest, ms)
				}
			}
			b.t.Logf("five at a time, the word half, cold=%t, %s, %s searches: 95 of 100 within %.0f ms (by round %s), 99 of 100 within %.0f ms, half within %.0f ms, slowest answer %.0f ms; %d of %d within 1 s; without an answer %d; the limits of 1 s for 95 and 2.5 s for 99 hold: %t",
				cold, form.name, group.name, step3Nearest(all, 95), strings.Join(each, ", "), step3Nearest(all, 99), step3Nearest(all, 50), slowest, second, len(all), none, step3Nearest(all, 95) <= 1000 && step3Nearest(all, 99) <= 2500)
		}
	}
}

// statements compares each request with its statement's own time, which the server keeps in the search's record. The server writes
// the record after its answer, so the last ones can come a moment later.
func (b *step3Bench) statements() {
	b.t.Helper()
	ids := []string{}
	for _, run := range b.runs {
		if run.id != "" && run.turn < step3Again {
			ids = append(ids, run.id)
		}
	}
	type kept struct {
		ID string
		MS float64
	}
	times := map[string]float64{}
	for wait := 0; ; wait++ {
		rows, err := b.pool.Query(b.t.Context(), `select r.id::text, (select coalesce(sum((s->>'us')::float8), 0) / 1000 from jsonb_array_elements(r.steps) s where s->>'name' = 'statement') from public.search_records r where r.id = any($1::text[]::uuid[])`, ids)
		if err != nil {
			b.t.Fatalf("read the statements' times: %v", step3Told(err))
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[kept])
		if err != nil {
			b.t.Fatalf("read the statements' times: %v", step3Told(err))
		}
		if len(found) == len(ids) || wait == 10 {
			for _, one := range found {
				times[one.ID] = one.MS
			}
			break
		}
		time.Sleep(time.Second)
	}
	b.t.Logf("the statement's own time: %d of %d answered searches have a record", len(times), len(ids))
	if len(times) == 0 && len(ids) > 0 {
		b.t.Error("no answered search has a record, so the statements' times are missing")
	}
	for _, together := range []int{1, 8, 5} {
		for _, cold := range []bool{true, false} {
			for at := range len(step3Forms) * len(step3Groups5) {
				form, group := step3Forms[at%len(step3Forms)], step3Groups5[at/len(step3Forms)]
				if together != 5 && group.name != "all" {
					continue
				}
				statement, rest := []float64{}, []float64{}
				for _, run := range b.runs {
					if ms, is := times[run.id]; is && group.has(run.n) && run.together == together && run.cold == cold && run.form == form.name {
						statement, rest = append(statement, ms), append(rest, run.ms-ms)
					}
				}
				if len(statement) > 0 {
					b.t.Logf("  %d at a time, cold=%t, %s, %s searches: statement half within %.1f ms, 95 of 100 within %.1f ms, 99 of 100 within %.1f ms, slowest %.1f ms; the rest of the request half within %.1f ms, 95 of 100 within %.1f ms; %d answers",
						together, cold, form.name, group.name, step3Nearest(statement, 50), step3Nearest(statement, 95), step3Nearest(statement, 99), slices.Max(statement), step3Nearest(rest, 50), step3Nearest(rest, 95), len(statement))
				}
			}
		}
	}
}

// step3Nearest is the smallest value that at least percent of 100 values don't exceed.
func step3Nearest(values []float64, percent int) float64 {
	values = slices.Sorted(slices.Values(values))
	return values[(len(values)*percent+99)/100-1]
}

type step3Opened struct{ Opened, Folded, FoldedHold, Hold, Match, Unchanged int }

// opened counts for each search what it reads from old versions, all projects included. Of the first checked ones it compares the
// number of matching documents with the server's own.
func (b *step3Bench) opened(name string, searches []step3Search, checked int, strict bool) {
	b.t.Helper()
	out, err := os.Create(filepath.Join(filepath.Dir(b.out.Name()), name+".csv"))
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	defer out.Close()
	started, every, differ, late := time.Now(), map[int]step3Opened{}, []int{}, []int{}
	count := func(search step3Search, moment string, projects []string) (one step3Opened, err error) {
		ctx, cancel := context.WithTimeout(b.t.Context(), 2*time.Minute)
		defer cancel()
		err = b.pool.QueryRow(ctx, searchkit.Step3OpenedSQL(), search.words, projects, moment, b.plan.fold, b.plan.over).Scan(&one.Opened, &one.Folded, &one.FoldedHold, &one.Hold, &one.Match, &one.Unchanged)
		return one, err
	}
	for at, search := range searches {
		b.at = fmt.Sprintf("the count of search %d", search.n)
		target, err := url.Parse(search.target)
		if err != nil {
			b.t.Fatal(step3Told(err))
		}
		asked, projects := target.Query(), []string{}
		if names := asked.Get("project"); names != "" {
			projects = strings.Split(names, ",")
		}
		one, err := count(search, asked.Get("as_of"), projects)
		if errors.Is(err, context.DeadlineExceeded) {
			late = append(late, search.n)
			continue
		} else if err != nil {
			b.t.Fatalf("count what search %d opens: %v", search.n, step3Told(err))
		}
		every[search.n] = one
		// the last column is how long production waited for this search's embedding, beside the word half and not before it
		line := fmt.Sprintf("%d,%s,%t,%d,%d,%d,%d,%.0f,%d", search.n, search.row, search.failed, one.Opened, one.Folded, one.Hold, one.Match, search.embed, one.FoldedHold)
		fmt.Fprintln(out, line)
		b.t.Log(strings.ToUpper(name) + "," + line)
		if at < checked {
			values := url.Values{"q": {search.words}, "as_of": {asked.Get("as_of")}, "kind": {"document"}, "keywords_only": {"true"}, "limit": {"1"}}
			if len(projects) > 0 {
				values.Set("project", strings.Join(projects, ","))
			}
			searchkit.UseStep3Form(nil)
			run := b.ask(step3Search{n: search.n, target: "/api/v1/search/results?" + values.Encode()}, step3Forms[0])
			if run.status != http.StatusOK || run.total != one.Match+one.Unchanged {
				differ = append(differ, search.n)
				b.t.Logf("search %d: the server finds %d documents, status %d; the count gives %d old versions and %d unchanged documents", search.n, run.total, run.status, one.Match, one.Unchanged)
			}
		}
	}
	if len(every) == 0 {
		b.t.Error("nothing counted")
		return
	}
	b.t.Logf("old versions of %d searches counted in %.0f s; not within 2 minutes: %v", len(every), time.Since(started).Seconds(), late)
	for _, group := range step3Groups5 {
		all := []step3Opened{}
		for n, one := range every {
			if group.has(n) {
				all = append(all, one)
			}
		}
		if len(all) == 0 {
			continue
		}
		told := func(what string, of func(step3Opened) int) string {
			values, total := []float64{}, 0.0
			for _, one := range all {
				values, total = append(values, float64(of(one))), total+float64(of(one))
			}
			return fmt.Sprintf("%s: together %.0f, middle %.0f, 95 of 100 up to %.0f, most %.0f", what, total, step3Nearest(values, 50), step3Nearest(values, 95), slices.Max(values))
		}
		b.t.Logf("old versions, %d %s searches. %s. %s. %s. %s. %s", len(all), group.name, told("Opened", func(o step3Opened) int { return o.Opened }), told("Of them in sections", func(o step3Opened) int { return o.Folded }), told("In sections and hold the words", func(o step3Opened) int { return o.FoldedHold }),
			told("Hold the words in any place", func(o step3Opened) int { return o.Hold }), told("Match", func(o step3Opened) int { return o.Match }))
	}
	b.t.Logf("of %d searches checked, the server finds another number of documents in %v", min(checked, len(searches)), differ)
	if strict && len(differ) > 0 {
		b.t.Errorf("the count of matching versions is wrong for searches %v", differ)
	}
	if none, err := count(searches[0], time.Now().Add(time.Hour).UTC().Format(time.RFC3339), []string{}); err != nil || none.Opened != 0 {
		b.t.Errorf("control 9: at a moment after every version, a search opens %d old versions, error %v; want none", none.Opened, err)
	} else {
		b.t.Log("control 9: at a moment after every version, a search opens no old version")
	}
}

type step3Issue struct {
	ID      string
	Seq     int
	Project *string
	Matches bool
	Rank    string
	Folded  bool
}

// issues compares, for each search, every issue row that the index finds: whether it matches and its rank, in today's form and in
// the folded ones. It counts how many of these rows take their words from a folded version.
func (b *step3Bench) issues(database *store.Store, searches []step3Search, strict bool) {
	b.t.Helper()
	out, err := os.Create(filepath.Join(filepath.Dir(b.out.Name()), "issues.csv"))
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	defer out.Close()
	read := func(held store.TextVersions, words string, form *searchkit.Step3Form) ([]step3Issue, error) {
		searchkit.UseStep3Form(form)
		defer searchkit.UseStep3Form(nil)
		rows, err := b.pool.Query(b.t.Context(), searchkit.Step3IssuesSQL(held, b.plan.folded[0]), words)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[step3Issue])
	}
	compared, differ, broken, names, started := 0, 0, 0, []string{}, time.Now()
	marked, folded := []float64{}, []float64{}
	for _, search := range searches {
		b.at = fmt.Sprintf("the issue rows of search %d", search.n)
		target, err := url.Parse(search.target)
		if err != nil {
			b.t.Fatal(step3Told(err))
		}
		asked := target.Query()
		if kinds := asked["kind"]; len(kinds) > 0 && !slices.Contains(kinds, "issue") {
			continue
		}
		var moment time.Time
		if err := b.pool.QueryRow(b.t.Context(), `select $1::text::timestamptz`, asked.Get("as_of")).Scan(&moment); err != nil {
			b.t.Fatalf("%s: %v", b.at, step3Told(err))
		}
		held, err := database.TextVersionsAt(b.t.Context(), moment, time.Minute)
		if err != nil {
			b.t.Fatalf("%s: %v", b.at, step3Told(err))
		}
		today, err := read(held, search.words, nil)
		if err != nil {
			b.t.Fatalf("%s: %v", b.at, step3Told(err))
		}
		for _, form := range step3Forms[1:] {
			other, err := read(held, search.words, form.form)
			if err != nil {
				b.t.Fatalf("%s, %s: %v", b.at, form.name, step3Told(err))
			}
			compared += len(today)
			for at, row := range today {
				if len(other) != len(today) || !reflect.DeepEqual(row, other[at]) {
					if differ++; len(names) < 10 {
						names = append(names, fmt.Sprintf("search %d, %s version %d, %s", search.n, row.ID, row.Seq, form.name))
					}
				}
			}
			if strict {
				control := *form.form
				control.Control = searchkit.Step3WithoutStarts
				wrong, err := read(held, search.words, &control)
				if err != nil {
					b.t.Fatalf("%s, the control: %v", b.at, step3Told(err))
				}
				if !reflect.DeepEqual(today, wrong) {
					broken++
				}
			}
		}
		project, found, of, match := asked.Get("project"), 0, 0, 0
		for _, row := range today {
			if project != "" && (row.Project == nil || !slices.Contains(strings.Split(project, ","), *row.Project)) {
				continue
			}
			found++
			if row.Folded {
				of++
				if row.Matches {
					match++
				}
			}
		}
		marked, folded = append(marked, float64(found)), append(folded, float64(of))
		fmt.Fprintf(out, "%d,%s,%t,%d,%d,%d\n", search.n, search.row, search.failed, found, of, match)
	}
	if len(folded) == 0 {
		b.t.Error("no search asks for issues")
		return
	}
	b.t.Logf("%d searches for issues compared in %.0f s, %d rows: %d answer otherwise %v", len(folded), time.Since(started).Seconds(), compared, differ, names)
	b.t.Logf("issue rows that the index finds in the projects asked: middle %.0f, 90 of 100 up to %.0f, most %.0f; of them with the words of a folded version: middle %.0f, 90 of 100 up to %.0f, most %.0f, in %d searches any",
		step3Nearest(marked, 50), step3Nearest(marked, 90), slices.Max(marked), step3Nearest(folded, 50), step3Nearest(folded, 90), slices.Max(folded), len(slices.DeleteFunc(slices.Clone(folded), func(n float64) bool { return n == 0 })))
	if differ > 0 {
		b.t.Errorf("%d issue rows match or rank otherwise in a folded form", differ)
	}
	if strict && (broken == 0 || slices.Max(folded) == 0) {
		b.t.Errorf("control 10: pieces joined without their starts change the issue rows of %d searches, and one search reads at most %.0f folded versions; want both above none", broken, slices.Max(folded))
	} else if strict {
		b.t.Logf("control 10: pieces joined without their starts change the issue rows of %d searches", broken)
	}
}

// across makes searches: phrases that begin with an issue's title and end in its spec, and words that stand in only one of the two.
func (b *step3Bench) across(after int, moments []string) (searches []step3Search) {
	b.t.Helper()
	for _, words := range step3List[string](b, "phrases over title and spec", `with one as (select v.id, ts_filter(v.search, '{a}') as head, n.search as spec
			from public.search_text_versions v join public.search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq and s.spec_vector = 'version'
			join public.artifact_versions n on n.artifact_id = v.spec_artifact_id and n.number = v.spec_version where v.kind = 'issue' and v.spec_version in (1, 32, 60)),
		ends as (select id, (select lexeme from unnest(head) h order by h.positions[cardinality(h.positions)] desc limit 1) as last, (select lexeme from unnest(spec) w order by w.positions[1] limit 1) as first from one)
		select distinct t.words from ends cross join lateral (values ('"' || last || ' ' || first || '"'), (last || ' ' || first), (last || ' -' || first), (first || ' or ' || last), (last), ('-' || last)) t(words) order by 1`) {
		for _, moment := range moments {
			after++
			searches = append(searches, step3Search{n: after, row: "1 under 1 hour", words: words, target: "/api/v1/search/results?" + url.Values{"q": {words}, "as_of": {moment}}.Encode()})
		}
	}
	return searches
}

// differing names the searches that answer otherwise in one of the forms than in today's.
func (b *step3Bench) differing(searches []step3Search, forms []step3Form) (different []int, answered int) {
	b.t.Helper()
	for _, search := range searches {
		searchkit.UseStep3Form(nil)
		today := b.ask(search, step3Forms[0])
		if today.status == http.StatusOK && today.total > 0 {
			answered++
		}
		if again := b.ask(search, step3Forms[0]); again.answer != today.answer {
			if b.unsteady++; b.unsteady <= 3 {
				apart := step3Apart("", today.members, again.members)
				b.t.Logf("search %d asked twice today answers otherwise in %d places: %v", search.n, len(apart), apart[:min(12, len(apart))])
			}
		}
		for _, form := range forms {
			searchkit.UseStep3Form(form.form)
			if run := b.ask(search, form); run.status == http.StatusOK && today.status == http.StatusOK && run.answer != today.answer || run.status != http.StatusOK && today.status == http.StatusOK {
				if b.shown[form.name]++; b.shown[form.name] <= 3 {
					apart := step3Apart("", today.members, run.members)
					b.t.Logf("search %d in %s, status %d, answers otherwise in %d places: %v", search.n, form.name, run.status, len(apart), apart[:min(12, len(apart))])
				}
				if !slices.Contains(different, search.n) {
					different = append(different, search.n)
				}
			}
		}
	}
	return different, answered
}

func step3Middle(values []float64) float64 {
	values = slices.Sorted(slices.Values(values))
	return (values[(len(values)-1)/2] + values[len(values)/2]) / 2
}

const step3Grow = `
	create schema grown;
	create unlogged table grown.piece (like proof.piece_@ including all); create unlogged table grown.list (like proof.list_@ including all); create unlogged table grown.words (like proof.words including all);
	create table grown.drawn as select l.artifact_id, l.number, v.created_at from proof.list_@ l join public.artifact_versions v using (artifact_id, number)
	 where l.artifact_id in (select artifact_id from (select artifact_id, sum(count(*)) over (order by md5(artifact_id::text)) as so_far from proof.list_@ group by 1) d where so_far <= $1 or so_far = (select min(so_far) from (select sum(count(*)) over (order by md5(artifact_id::text)) as so_far from proof.list_@ group by artifact_id) m));
	create table grown.born as select d.artifact_id, u.piece, min(d.number) as number from grown.drawn d join proof.list_@ l using (artifact_id, number) cross join lateral unnest(l.pieces) u(piece) group by 1, 2;
	create index on grown.born (artifact_id, number);
	create table grown.held as select w.* from proof.words w where w.artifact_id in (select artifact_id from grown.drawn);
	create index on grown.held (artifact_id, first); create index on grown.held (artifact_id, last);
	analyze grown.drawn; analyze grown.born; analyze grown.held;
	create procedure grown.save() language plpgsql as $$
	declare v record; begin
	  for v in select * from grown.drawn order by created_at, artifact_id, number loop
	    insert into grown.piece select p.* from grown.born b join proof.piece_@ p using (artifact_id, piece) where b.artifact_id = v.artifact_id and b.number = v.number;
	    insert into grown.list select * from proof.list_@ where artifact_id = v.artifact_id and number = v.number;
	    insert into grown.words select lexeme, artifact_id, first, 2147483647 from grown.held where artifact_id = v.artifact_id and first = v.number;
	    update grown.words g set last = h.last from grown.held h where h.artifact_id = v.artifact_id and h.last = v.number - 1 and g.artifact_id = h.artifact_id and g.lexeme = h.lexeme;
	    commit;
	  end loop;
	end $$`

// step3Apart names the places where two answers differ, and never what stands there.
func step3Apart(path string, one, other any) []string {
	switch one := one.(type) {
	case map[string]any:
		if other, is := other.(map[string]any); is {
			out := []string{}
			for _, name := range slices.Sorted(maps.Keys(one)) {
				out = append(out, step3Apart(path+"."+name, one[name], other[name])...)
			}
			for _, name := range slices.Sorted(maps.Keys(other)) {
				if _, is := one[name]; !is {
					out = append(out, path+"."+name+" is new")
				}
			}
			return out
		}
	case []any:
		if other, is := other.([]any); is {
			out := []string{}
			if len(one) != len(other) {
				out = append(out, fmt.Sprintf("%s has %d and %d", path, len(one), len(other)))
			}
			for i := range min(len(one), len(other)) {
				out = append(out, step3Apart(fmt.Sprintf("%s[%d]", path, i), one[i], other[i])...)
			}
			return out
		}
	}
	if !reflect.DeepEqual(one, other) {
		return []string{path}
	}
	return nil
}

// grow writes the forms of some documents version by version, and compares their size with the same rows written at once.
func (b *step3Bench) grow(versions int) {
	b.t.Helper()
	for _, cut := range b.plan.pieces {
		b.exec("the growing tables' schema", `drop schema if exists grown cascade`)
		for _, statement := range strings.SplitAfter(strings.ReplaceAll(step3Grow, "@", strconv.Itoa(cut)), ";\n") {
			if strings.Contains(statement, "$1") {
				statement = strings.ReplaceAll(statement, "$1", strconv.Itoa(versions))
			}
			if strings.Contains(statement, "create procedure") {
				break
			}
			b.exec("the growing tables", statement)
		}
		whole := strings.ReplaceAll(step3Grow, "@", strconv.Itoa(cut))
		b.exec("the saving procedure", whole[strings.Index(whole, "create procedure"):])
		started := time.Now()
		b.exec("save version by version", `call grown.save()`)
		took := time.Since(started)
		for _, table := range []string{"piece", "list", "words"} {
			b.exec("the same rows at once", fmt.Sprintf(`create unlogged table grown.fresh_%[1]s (like grown.%[1]s including all); insert into grown.fresh_%[1]s select * from grown.%[1]s order by 1, 2`, table))
			b.exec("vacuum", `vacuum grown.`+table)
			b.t.Logf("grown, %d bytes aimed at, %s: %s", cut, table, step3One[string](b, "its size", fmt.Sprintf(`select format('%%s versions; table %%s kB, at once %%s kB; indexes %%s kB, at once %%s kB', (select count(*) from grown.drawn),
				pg_table_size('grown.%[1]s') >> 10, pg_table_size('grown.fresh_%[1]s') >> 10, pg_indexes_size('grown.%[1]s') >> 10, pg_indexes_size('grown.fresh_%[1]s') >> 10)`, table)))
		}
		b.t.Logf("grown, %d bytes aimed at: saved in %.1f s", cut, took.Seconds())
	}
	b.exec("drop the growing tables", `drop schema if exists grown cascade`)
}

const step3Live = `
	drop schema if exists live cascade; create schema live;
	create table live.pack_@ (like proof.pack_@ including all); create table live.lists_@ (like proof.lists_@ including all);
	create table live.whole (artifact_id uuid not null, number int not null, search tsvector, primary key (artifact_id, number));
	create table live.drawn as select artifact_id, section, row_number() over (order by md5(artifact_id::text || section)) as turn
	  from (select artifact_id, (number - 1) / % * % + 1 as section from proof.lists_@ group by 1, 2 having count(*) = %) s order by turn limit $1;
	insert into live.whole select v.artifact_id, v.number, v.search from live.drawn d join public.artifact_versions v on v.artifact_id = d.artifact_id and v.number between d.section and d.section + % - 1;
	analyze live.whole`

const step3LiveRead = `select count(*), count(*) filter (where v.search is null), count(*) filter (where (case when v.search is null then ` + step3Reread + ` else v.search end) is distinct from a.search)
	from live.whole v join public.artifact_versions a using (artifact_id, number) where mod(v.number - 1, 10) = 0`

type step3Seen struct{ versions, folded, wrong int }

func (b *step3Bench) seen(cut int) (seen step3Seen) {
	b.t.Helper()
	if err := b.pool.QueryRow(b.t.Context(), step3Filled(step3LiveRead, "live.", cut, b.plan.fold)).Scan(&seen.versions, &seen.folded, &seen.wrong); err != nil {
		b.t.Errorf("read while versions are folded: %v", step3Told(err))
	}
	return seen
}

// folds makes sections from whole versions, each in one transaction that writes the section and sets the versions free, and
// reads all of them over and over meanwhile: each read finds every version as it was, whole or folded. Then it folds one
// section in two transactions, where a read between them must miss its versions.
func (b *step3Bench) folds(cut, sections int) {
	b.t.Helper()
	for _, statement := range strings.Split(step3Filled(step3Live, "live.", cut, b.plan.fold), ";") {
		b.exec("the versions to fold", strings.ReplaceAll(statement, "$1", strconv.Itoa(sections)))
	}
	type section struct {
		ID    string
		Raw   [16]byte
		First int
	}
	rows, err := b.pool.Query(b.t.Context(), `select artifact_id::text, artifact_id, section from live.drawn order by turn`)
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	drawn, err := pgx.CollectRows(rows, pgx.RowToStructByPos[section])
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	if len(drawn) < 2 {
		b.t.Errorf("%d sections to fold", len(drawn))
		return
	}
	conn, err := b.pool.Acquire(b.t.Context())
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	defer conn.Release()
	ctx, plan := b.t.Context(), step3Plan{folded: []int{cut}, fold: b.plan.fold, into: "live."}
	log := func() (at int64) {
		if err := conn.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), '0/0')::bigint`).Scan(&at); err != nil {
			b.t.Fatal(step3Told(err))
		}
		return at
	}
	free := func(tx pgx.Tx, one section) {
		if _, err := tx.Exec(ctx, `update live.whole set search = null where artifact_id = $1 and number between $2 and $3`, one.ID, one.First, one.First+plan.fold-1); err != nil {
			b.t.Fatalf("set the whole versions free: %v", step3Told(err))
		}
	}
	raw := []float64{}
	write := func(tx pgx.Tx, one section) (cutting time.Duration) {
		var copied bytes.Buffer
		if _, err := tx.Conn().PgConn().CopyTo(ctx, &copied, fmt.Sprintf(`copy (select number, search from public.artifact_versions where artifact_id = '%s' and number between %d and %d order by number) to stdout (format binary)`, one.ID, one.First, one.First+plan.fold-1)); err != nil {
			b.t.Fatalf("read the whole versions: %v", step3Told(err))
		}
		raw = append(raw, float64(copied.Len())/1024)
		started, cutter := time.Now(), newStep3Cutter(plan)
		type version struct {
			number int
			raw    []byte
		}
		versions := []version{}
		if err := step3Rows(bufio.NewReader(&copied), func(number int, raw []byte) error {
			versions = append(versions, version{number, raw})
			return nil
		}); err != nil {
			b.t.Fatal(step3Told(err))
		}
		if err := cutter.document(ctx, tx.Conn(), one.Raw[:], one.First+plan.fold, func() (int, []byte, error) {
			if len(versions) == 0 {
				cutting = time.Since(started)
				return 0, nil, io.EOF
			}
			next := versions[0]
			versions = versions[1:]
			return next.number, next.raw, nil
		}); err != nil {
			b.t.Fatalf("fold: %v", step3Told(err))
		}
		if err := cutter.flush(ctx, tx.Conn(), 0); err != nil {
			b.t.Fatal(step3Told(err))
		}
		return cutting
	}
	within := func(do func(tx pgx.Tx)) {
		tx, err := conn.Begin(ctx)
		if err != nil {
			b.t.Fatal(step3Told(err))
		}
		do(tx)
		if err := tx.Commit(ctx); err != nil {
			b.t.Fatal(step3Told(err))
		}
	}
	done, reads, group := make(chan struct{}), []step3Seen{}, sync.WaitGroup{}
	stop := sync.OnceFunc(func() {
		close(done)
		group.Wait()
	})
	defer stop()
	group.Go(func() {
		for {
			reads = append(reads, b.seen(cut))
			select {
			case <-done:
				return
			default:
			}
		}
	})
	took, cutting, logged := []float64{}, []float64{}, []float64{}
	for _, one := range drawn[1:] {
		before, started := log(), time.Now()
		within(func(tx pgx.Tx) {
			cutting = append(cutting, float64(write(tx, one).Microseconds())/1000)
			free(tx, one)
		})
		took = append(took, float64(time.Since(started).Microseconds())/1000)
		logged = append(logged, float64(log()-before)/1024)
	}
	stop()
	at := func(values []float64, share float64) float64 {
		return slices.Sorted(slices.Values(values))[min(len(values)-1, int(share*float64(len(values))))]
	}
	b.t.Logf("%d folds of %d versions, %d bytes aimed at: ms, middle %.1f, slowest 5%% from %.1f, most %.1f; of them cutting %.1f, %.1f, %.1f; kB of log %.0f, %.0f, %.0f; kB of the %d versions, not compressed, %.0f, %.0f, %.0f", len(took), plan.fold, cut,
		at(took, 0.5), at(took, 0.95), slices.Max(took), at(cutting, 0.5), at(cutting, 0.95), slices.Max(cutting), at(logged, 0.5), at(logged, 0.95), slices.Max(logged), plan.fold, at(raw, 0.5), at(raw, 0.95), slices.Max(raw))
	wrong, between := 0, 0
	for _, read := range reads {
		wrong += read.wrong
		if read.folded > 0 && read.folded < read.versions-read.versions/len(drawn) {
			between++
		}
	}
	b.t.Logf("meanwhile every tenth of these versions was read %d times, %d times while some were folded and others not; versions read otherwise than they were: %d", len(reads), between, wrong)
	if wrong > 0 || between == 0 {
		b.t.Errorf("reads while versions are folded: %d of them in between, %d versions read otherwise", between, wrong)
	}
	within(func(tx pgx.Tx) { free(tx, drawn[0]) })
	torn := b.seen(cut)
	within(func(tx pgx.Tx) { write(tx, drawn[0]) })
	after := b.seen(cut)
	if torn.wrong != torn.versions/len(drawn) || after.wrong != 0 || after.folded != after.versions {
		b.t.Errorf("control 4: a fold in two transactions: %+v between them and %+v after", torn, after)
	} else {
		b.t.Logf("control 4: in a fold of two transactions, a read between them misses the %d versions; after it, none", torn.wrong)
	}
	b.exec("drop the folded versions", `drop schema live cascade`)
}

const step3Text = `
	create table public.step3_word (i int primary key, w text not null);
	insert into public.step3_word select i - 1, w from unnest($1::text[]) with ordinality u(w, i);
	create function public.step3_part(d int, p int, n int) returns text language sql stable as $$
	  select string_agg(case when x.i % 7 = 3 then 'the' when x.i % 11 = 5 then 'of the' else (select w from public.step3_word where i = floor(power((hashint4extended(d * 7919 + p * 131 + x.i, e.edit) & 1048575) / 1048576.0, 3) * 400)::int) end, ' ' order by x.i)
	    from (select coalesce(max(m), 0) as edit from generate_series(1, n) m where hashint4extended(p, d * 10007 + m) & 15 = 0) e cross join generate_series(1, 40 + (hashint4(d + p * 31) & 31)) x(i) $$;
	create function public.step3_text(d int, n int, parts int) returns text language sql stable as $$
	  select '# Chart ' || d || E'\n\n' || string_agg(case when p % 6 = 0 then '## Leg ' || p || E'\n\n' else '' end || public.step3_part(d, p, n), E'\n\n' order by p) from generate_series(1, parts) p $$;
	create table public.step3_plan (d int primary key, versions int not null, parts int not null, project text not null, id uuid not null default gen_random_uuid());`

// step3SpecVersions is how many versions a made-up issue's spec has: with a limit of 41 the searches at both moments read folded ones.
const step3SpecVersions = 81

const step3Save = `
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select p.id, n, public.step3_text(p.d, n, p.parts), $3::timestamptz + n * interval '1 microsecond' from public.step3_plan p cross join lateral generate_series(1 + floor(p.versions * $1::float8)::int, floor(p.versions * $2::float8)::int) n order by p.d, n`

func step3Vocabulary() []string {
	first, second := []string{"ba", "ko", "mi", "ru", "ta", "ve", "zo", "lu", "ne", "fi"}, []string{"lam", "dor", "nik", "pud", "rag", "sten", "vok", "bri", "kul", "mot"}
	words := []string{}
	for i := range 400 {
		words = append(words, first[i%10]+second[i/10%10]+first[i/100]+"k")
	}
	return words
}

func step3MadeUp(t *testing.T) (http.Handler, *store.Store, *api.ServerForTest, []step3Search) {
	t.Helper()
	words := step3Vocabulary()
	vectors := map[string][]float32{}
	queries := []string{words[0], words[3], words[40], words[200], words[390], words[1] + " " + words[2], words[5] + " " + words[120], words[250] + " " + words[300],
		`"` + words[0] + " " + words[1] + `"`, `"` + words[2] + " " + words[0] + `"`, words[4] + " -" + words[9], words[60] + ` -"` + words[0] + " " + words[1] + `"`, words[350] + " OR " + words[380], "chart " + words[10], words[7], words[60], words[100] + " " + words[101], words[0] + " " + words[300],
		words[0] + " " + words[1] + " " + words[2] + " " + words[3], "nosuchword"}
	for _, query := range queries {
		vectors[query] = apitest.QueryVector()
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CutStatementBound: 66 * time.Second, Logger: slog.New(slog.DiscardHandler), Embedder: &apitest.FakeEmbedder{Vectors: vectors}})
	apitest.CreateTestProject(t, handler, "STPA", "STPB", "STPC")
	ctx := t.Context()
	run := func(what, sql string, args ...any) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}); err != nil {
			t.Fatalf("%s: %v", what, step3Told(err))
		}
	}
	for i, statement := range strings.SplitAfter(step3Text, ";\n") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if strings.Contains(statement, "$1::text[]") {
			run("the made-up words", statement, words)
			continue
		}
		run(fmt.Sprintf("the made-up text, part %d", i), statement)
	}
	run("the plan of the documents", `insert into public.step3_plan (d, versions, parts, project)
		select d, case when d % 20 = 0 then 130 when d % 4 = 0 then 45 when d % 4 = 1 then 12 when d % 4 = 2 then 2 else 1 end, 4 + d % 17, (array['STPA', 'STPB', 'STPC'])[1 + d % 3] from generate_series(1, 160) d
		union all select 901, 40, 420, 'STPA' union all select 902, 6, 2300, 'STPB'`)
	// more documents with sections, in two projects: a search there opens many folded versions
	many, err := strconv.Atoi(cmp.Or(os.Getenv("STEP3_MANY"), "0"))
	if err != nil {
		t.Fatal("STEP3_MANY is no number")
	}
	parts, err := strconv.Atoi(cmp.Or(os.Getenv("STEP3_MANY_PARTS"), "4"))
	if err != nil {
		t.Fatal("STEP3_MANY_PARTS is no number")
	}
	run("more documents with many versions", `insert into public.step3_plan (d, versions, parts, project)
		select 2000 + i, 45, $2::int + i % 17, case when i % 13 < 3 then 'STPB' else 'STPC' end from generate_series(1, $1::int) i`, many, parts)
	run("the documents", `insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		select id, project, 'chart-' || d, 'chart-' || d || '.md', 'doc', '{"kind":"user","id":"alice"}', now() - interval '10 minutes' from public.step3_plan`)
	// Each issue's spec gets its versions through the server, so that the keyword table holds an issue version for each.
	issues := []string{}
	for i, project := range []string{"STPA", "STPB", "STPC", "STPA"} {
		issues = append(issues, apitest.CreateIssue(t, handler, map[string]any{"project": project, "title": words[i] + " " + words[300+i]}, "alice").Key)
	}
	cuts := []asof.Cut{}
	for i, share := range [][2]float64{{0, 0.4}, {0.4, 0.75}, {0.75, 1}} {
		from := time.Now().Add(-9 * time.Minute)
		if i > 0 {
			from = cuts[i-1].Time().Add(time.Millisecond)
			apitest.AwaitDatabasePast(t, database, from.Add(10*time.Millisecond))
		}
		run("the versions", step3Save, share[0], share[1], from)
		for of, key := range issues {
			for n := int(step3SpecVersions*share[0]) + 1; n <= int(step3SpecVersions*share[1]); n++ {
				var text string
				if err := database.Pool.QueryRow(ctx, `select public.step3_text($1, $2, 6)`, 3000+of, n).Scan(&text); err != nil {
					t.Fatalf("the text of a spec: %v", step3Told(err))
				}
				apitest.UploadDocument(t, handler, "/api/v1/issues/"+key, "spec.md", fmt.Sprintf("%s\n\nEdit %d of this leg.\n", text, n))
			}
		}
		if i < 2 {
			cuts = append(cuts, apitest.DatabaseCut(t, database))
		}
	}
	apitest.FillTextVersionsPast(t, database, cuts[1])
	swept, err := textversions.SweepToEnd(ctx, database)
	if err != nil || swept.Narrowed == 0 {
		t.Fatalf("the keyword table takes the words of %d issue versions from their specs, error %v", swept.Narrowed, step3Told(err))
	}
	t.Logf("issue versions that take their words from their spec: %d", swept.Narrowed)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		newest := `(select max(x.number) from artifact_versions x where x.artifact_id = v.artifact_id and x.created_at <= $%d)`
		_, err := tx.Exec(ctx, fmt.Sprintf(`update artifact_versions v set search = null from public.step3_plan p
			where p.id = v.artifact_id and p.d < 2000 and (p.d %% 5 = 0 and v.number = `+newest+` or p.d %% 7 = 0 and v.number = `+newest+`)`, 1, 2), cuts[0].Time(), cuts[1].Time())
		return err
	}); err != nil {
		t.Fatalf("versions that wait for their words: %v", step3Told(err))
	}
	rows, searches := []string{"1 under 1 hour", "2 to 1 day", "3 to 7 days", "4 to 30 days", "5 over 30 days"}, []step3Search{}
	each := map[string]int{}
	for _, cut := range cuts {
		for i, query := range queries {
			for at, scope := range []url.Values{{"kind": {"document"}}, {"project": {"STPA"}}, {}, {"project": {"STPB"}}, {"project": {"STPC"}, "kind": {"document"}}} {
				values := url.Values{"q": {query}, "limit": {"20"}}
				for name, value := range scope {
					values[name] = value
				}
				row := rows[(i+at)%5]
				each[row]++
				searches = append(searches, step3Search{n: len(searches) + 1, row: row, failed: each[row]%4 == 0, words: query,
					target: testserver.WithAsOf(t, "/api/v1/search/results?"+values.Encode(), cut)})
			}
		}
	}
	return handler, database, served, searches
}

// step3Past is every recorded search at a past time that can be asked again, with its row by how far back it asked.
const step3Past = `with past as (select id, words, filters, keywords_only, page_limit, page_offset, searched_at - (filters->>'as_of')::timestamptz as back, status <> 'ok' as failed, total, total_us, (coalesce(embed_us, 0) / 1000.0)::float8 as embed_ms from search_records
		 where caller_id is distinct from $1 and filters ? 'as_of' and not words_cut and source <> 'answerer' and (not filters ? 'kinds' or filters->'kinds' ? 'document') and coalesce((filters->>'project_count')::int, 0) <= 10),
		told as (select *, case when back < interval '1 hour' then '1 under 1 hour' when back < interval '1 day' then '2 to 1 day' when back < interval '7 days' then '3 to 7 days' when back < interval '30 days' then '4 to 30 days' else '5 over 30 days' end as how from past)`

// step3Fitted finds the records of the searches that the form was chosen with. Asked again here, they would judge it by what it was fitted to.
const step3Fitted = step3Past + `,
		fitted as (select told.id, f.n from unnest($2::int[], $3::float8[], $4::float8[]) f(n, ms, age) join told on abs(told.total_us / 1000.0 - f.ms) <= 1 and abs(extract(epoch from told.back) - f.age) <= 1)`

// step3Finished is how many finished searches of each row a batch takes, from the shortest look back to the longest:
// STEP3_FINISHED holds five numbers, or one for all rows.
func step3Finished(t *testing.T) []int {
	t.Helper()
	fields := strings.Fields(cmp.Or(os.Getenv("STEP3_FINISHED"), "30"))
	if len(fields) == 1 {
		fields = slices.Repeat(fields, 5)
	}
	if len(fields) != 5 {
		t.Fatalf("STEP3_FINISHED holds %d numbers; want one, or one for each of the five rows", len(fields))
	}
	each := []int{}
	for _, field := range fields {
		n, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(step3Told(err))
		}
		each = append(each, n)
	}
	return each
}

// step3Recorded reads the copy's own record of real searches at a past time. Their words go into the requests and nowhere else.
// The order within a row is fixed, and each batch takes the next ones.
func step3Recorded(b *step3Bench, batch int, finished []int, failed int) []step3Search {
	b.t.Helper()
	fitted, err := step3NamedIn(os.Getenv("STEP3_LEAVE_OUT"))
	if err != nil {
		b.t.Fatal(err)
	}
	if batch == 1 && len(fitted.n) > 0 {
		person := cmp.Or(os.Getenv("STEP3_NOT_BY"), step3Person)
		b.t.Logf("%d searches to leave out of the draw, not found here: %v; records left out: %v", len(fitted.n),
			step3List[int](b, "the searches to leave out that aren't here", step3Fitted+` select n from unnest($2::int[]) n where n not in (select n from fitted) order by 1`, person, fitted.n, fitted.ms, fitted.age),
			step3List[string](b, "the records left out", step3Fitted+` select distinct id::text from fitted order by 1`, person, fitted.n, fitted.ms, fitted.age))
	}
	return step3Drawn(b, step3Fitted+`,
		turns as (select *, row_number() over (partition by how, failed order by md5(id::text)) as turn from told where id not in (select id from fitted))
		select $7::int + (row_number() over (order by turn, how, failed))::int, how, failed, words, filters, keywords_only, page_limit, page_offset, total, embed_ms, id::text from turns cross join lateral (select case when failed then $6::int else ($5::int[])[left(how, 1)::int] end as each) c
		where turn > $8::int * each and turn <= ($8::int + 1) * each order by 1`, fitted.n, fitted.ms, fitted.age, finished, failed, (batch-1)*step3BatchFrom, batch-1)
}

// step3Named are searches that somebody else chose: their number there, the ms they took in production, and how many seconds back
// they asked. The last two find the record of each, since a list of searches may leave this house without ids and words.
type step3Named struct {
	n       []int
	ms, age []float64
}

func step3NamedIn(list string) (named step3Named, err error) {
	for _, one := range strings.Fields(list) {
		var n int
		var ms, age float64
		if _, err := fmt.Sscanf(one, "%d:%f:%f", &n, &ms, &age); err != nil {
			return named, fmt.Errorf("a named search is n:ms:seconds: %w", err)
		}
		named.n, named.ms, named.age = append(named.n, n), append(named.ms, ms), append(named.age, age)
	}
	return named, nil
}

const step3OlderNamed = step3Past + `,
		named as (select * from unnest($2::int[], $3::float8[], $4::float8[]) n(n, ms, age)),
		found as (select told.*, named.n from told left join named on abs(told.total_us / 1000.0 - named.ms) <= 1 and abs(extract(epoch from told.back) - named.age) <= 1 where told.back >= interval '1 day')`

// step3Older takes the named searches and draws own ones beside them, for a day or more back, failed ones as often as they are in
// the record.
func step3Older(b *step3Bench, each int, named step3Named) []step3Search {
	b.t.Helper()
	person := cmp.Or(os.Getenv("STEP3_NOT_BY"), step3Person)
	if len(named.n) > 0 {
		count := step3OlderNamed + ` select named.n from named left join found using (n) group by 1 having count(found.id) `
		b.t.Logf("five at a time: %d searches named; not found here, or not to be asked again: %v; found more than once, of which the first is taken: %v", len(named.n),
			step3List[int](b, "the named searches that aren't here", count+`= 0 order by 1`, person, named.n, named.ms, named.age), step3List[int](b, "the named searches that are here twice", count+`> 1 order by 1`, person, named.n, named.ms, named.age))
	}
	return step3Drawn(b, step3OlderNamed+`,
		turns as (select *, row_number() over (partition by n, case when n is null then how end order by md5(id::text || ' five at once')) as turn from found)
		select case when n is null then $6::int + (row_number() over (partition by n is null order by turn, how))::int else 2 * $6::int + n end, how, failed, words, filters, keywords_only, page_limit, page_offset, total, embed_ms, id::text from turns
		where turn <= case when n is null then $5::int else 1 end order by 1`, named.n, named.ms, named.age, each, step3OlderFrom)
}

// step3Groups5 are the searches at five at a time: all, the drawn ones and the named ones.
var step3Groups5 = []struct {
	name string
	has  func(n int) bool
}{
	{"all", func(int) bool { return true }},
	{"drawn", func(n int) bool { return n <= 2*step3OlderFrom }},
	{"named", func(n int) bool { return n > 2*step3OlderFrom }},
}

func step3Drawn(b *step3Bench, sql string, args ...any) []step3Search {
	b.t.Helper()
	rows, err := b.pool.Query(b.t.Context(), sql, append([]any{cmp.Or(os.Getenv("STEP3_NOT_BY"), step3Person)}, args...)...)
	if err != nil {
		b.t.Fatalf("read the recorded searches: %v", step3Told(err))
	}
	searches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (search step3Search, err error) {
		var filters searchkit.SearchRecordFilters
		var keywords bool
		var limit int
		var offset int64
		if err = row.Scan(&search.n, &search.row, &search.failed, &search.words, &filters, &keywords, &limit, &offset, &search.found, &search.embed, &search.record); err != nil {
			return search, err
		}
		values := url.Values{"q": {search.words}, "limit": {strconv.Itoa(limit)}, "offset": {strconv.FormatInt(offset, 10)}, "as_of": {filters.AsOf}}
		for name, value := range map[string]string{"project": strings.Join(filters.Projects, ","), "number_project": filters.NumberProject, "status": filters.Status, "author": filters.Author, "updated_since": filters.Since} {
			if value != "" {
				values.Set(name, value)
			}
		}
		if len(filters.Kinds) > 0 {
			values["kind"] = filters.Kinds
		}
		if keywords {
			values.Set("keywords_only", "true")
		}
		search.target = "/api/v1/search/results?" + values.Encode()
		return search, nil
	})
	if err != nil {
		b.t.Fatalf("read the recorded searches: %v", step3Told(err))
	}
	return searches
}

// fits compares stored vectors with production's: the file holds one artifact id, version number and md5 of the vector a line.
// step3Added makes searches that production's records may lack, from the database's own documents: two words that stand side by
// side, and one word without another. Five of the documents are the largest old versions, whose last words all stand at the
// highest position that a tsvector holds. These searches are asked for the same answer only.
func step3Added(b *step3Bench, after int) (searches []step3Search) {
	b.t.Helper()
	type source struct {
		Large               bool
		Project             *string
		Moment              string
		First, Second, Last string
		At                  int
	}
	sources := step3Rowed[source](b, "the added searches", `with every as (
			select artifact_id, number, created_at, lead(created_at) over (partition by artifact_id order by number) as until, pg_column_size(search) as size
			from public.artifact_versions where search is not null),
		old as (select distinct on (artifact_id) * from every where until > created_at + interval '2 milliseconds' order by artifact_id, size desc),
		drawn as ((select *, true as large from old order by size desc, artifact_id limit 5) union all (select *, false from old where size > 1000 order by md5(artifact_id::text) limit 10))
		select d.large, a.project_key, to_char((d.until - interval '1 millisecond') at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), pair.first, pair.second, last.lexeme, last.at
		from drawn d join public.artifacts a on a.id = d.artifact_id join public.artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number
		cross join lateral (select w.lexeme, w.at from (select u.lexeme, unnest(u.positions)::int as at from unnest(v.search) u where u.lexeme ~ '^[a-z]{4,}$') w order by w.at desc, w.lexeme limit 1) last
		cross join lateral (with word as materialized (select u.lexeme, unnest(u.positions)::int as at from unnest(v.search) u where u.lexeme ~ '^[a-z]{4,}$')
			select one.lexeme as first, two.lexeme as second from word one join word two on two.at = one.at + 1 and two.lexeme <> one.lexeme where one.at < 16000 order by md5(one.lexeme || one.at) limit 1) pair
		order by d.large desc, d.size desc`)
	highest := 0
	for _, source := range sources {
		words := []string{`"` + source.First + " " + source.Second + `"`, source.First + " -" + source.Second}
		if source.Large {
			words = append(words, source.Last, source.Last+" -"+source.First)
			highest = max(highest, source.At)
		}
		for _, query := range words {
			values := url.Values{"q": {query}, "limit": {"20"}, "as_of": {source.Moment}, "kind": {"document"}}
			if source.Project != nil {
				values.Set("project", *source.Project)
			}
			searches = append(searches, step3Search{n: after + len(searches) + 1, row: "6 added", words: query, target: "/api/v1/search/results?" + values.Encode()})
		}
	}
	b.t.Logf("%d searches added, from %d documents; the highest position of a word in them is %d", len(searches), len(sources), highest)
	return searches
}

func (b *step3Bench) fits(path string) {
	b.t.Helper()
	lines, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	rows := [][]any{}
	for line := range strings.Lines(string(lines)) {
		fields := strings.Split(strings.TrimSpace(line), ",")
		number, err := strconv.Atoi(fields[1])
		if err != nil {
			b.t.Fatal(step3Told(err))
		}
		rows = append(rows, []any{fields[0], number, fields[2]})
	}
	b.exec("the fit's table", `drop table if exists public.step3_fit; create table public.step3_fit (id text, number int, sum text)`)
	if _, err := b.pool.CopyFrom(b.t.Context(), pgx.Identifier{"public", "step3_fit"}, []string{"id", "number", "sum"}, pgx.CopyFromRows(rows)); err != nil {
		b.t.Fatal(step3Told(err))
	}
	b.t.Log("the fit: " + step3One[string](b, "the fit", `select format('%s versions of production, %s found here, %s the same', count(*), count(v.number), count(*) filter (where md5(tsvectorsend(v.search)) = f.sum))
		from public.step3_fit f left join public.artifact_versions v on v.artifact_id = f.id::uuid and v.number = f.number`))
}

func TestMain(m *testing.M) {
	storetest.SetDefaultDecorators(apitest.KeepUnnamedBatches, asof.Decorate)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	accesslog.SetOutput(io.Discard)
	os.Exit(storetest.Main(m))
}

// bound stops the program where a read at the searches' earliest moment sees a version made after it: each form would
// then answer from the newest versions, and today's would look right.
func (b *step3Bench) bound(database *store.Store, searches []step3Search) {
	b.t.Helper()
	if len(searches) == 0 {
		return
	}
	moment := step3One[time.Time](b, "the earliest moment", `select min(m::timestamptz) from unnest($1::text[]) m`, step3Moments(searches))
	later := step3One[bool](b, "versions after the earliest moment", `select exists (select from public.artifact_versions where created_at > $1)`, moment)
	var seen bool
	if err := database.Pool.QueryRow(asof.WithCut(b.t.Context(), asof.CutAt(moment)), `select exists (select from artifact_versions where created_at > $1)`, moment).Scan(&seen); err != nil {
		b.t.Fatalf("read the versions at %s: %v", moment, step3Told(err))
	}
	if !later || seen {
		b.t.Fatalf("versions made after %s: %t; a read at that moment sees them: %t; want true and false", moment, later, seen)
	}
	b.t.Log("a read at the earliest moment sees no version made after it")
}

// standingRows counts the tables that a search at a past time reads and this program never writes: a change between the
// start and the end means that somebody else wrote.
// unlike names each migration that the database at address and this build don't share. It only reads.
func (b *step3Bench) unlike(address string) (names []string) {
	b.t.Helper()
	check, err := store.CheckVersions(b.t.Context(), address)
	if err != nil {
		b.t.Fatalf("compare the migrations: %v", step3Told(err))
	}
	for _, name := range check.Pending {
		names = append(names, "not applied: "+name)
	}
	for _, version := range check.Missing {
		names = append(names, fmt.Sprintf("not applied, and only in the baseline: %d", version))
	}
	for _, name := range step3List[string](b, "the names of unknown migrations", `select coalesce(name, version::text) from public.schema_migrations where version = any($1::bigint[]) order by version`, check.NoFile) {
		names = append(names, "unknown to this build: "+name)
	}
	for _, refusal := range check.Refusals {
		names = append(names, "applied with another text: "+refusal.Error())
	}
	return names
}

func (b *step3Bench) unlikeControl(address string) {
	b.t.Helper()
	b.exec("keep the newest migration's row", `create table public.step3_kept as select * from public.schema_migrations order by version desc limit 1`)
	b.exec("take that row out", `delete from public.schema_migrations where version = (select version from public.step3_kept)`)
	without := b.unlike(address)
	b.exec("put it back under another version", `insert into public.schema_migrations select (jsonb_populate_record(k, '{"version": 29990101000000, "name": "29990101000000_made_up.up.sql"}')).* from public.step3_kept k`)
	both := b.unlike(address)
	b.exec("put the migration's row back", `insert into public.schema_migrations select * from public.step3_kept`)
	b.exec("take the made-up one out", `delete from public.schema_migrations where version = 29990101000000`)
	b.exec("drop the kept row", `drop table public.step3_kept`)
	if after := b.unlike(address); len(without) != 1 || len(both) != 2 || len(after) != 0 {
		b.t.Errorf("control 5: one migration taken out gives %q, one more made up gives %q, and both put right gives %q", without, both, after)
	} else {
		b.t.Logf("control 5: the program stops for %s, and for %s", without[0], both[1])
	}
}

// asRecorded names each search that now finds another number of matches than its record holds. Only where the person who
// asks is the one who asked then, and nothing changed since, must none differ.
func (b *step3Bench) asRecorded(searches []step3Search) {
	b.t.Helper()
	totals := map[[2]any]int{}
	for _, run := range b.runs {
		if run.status == http.StatusOK {
			totals[[2]any{run.n, run.form}] = run.total
		}
	}
	same, of := 0, 0
	for _, search := range searches {
		today, is := totals[[2]any{search.n, step3Forms[0].name}]
		if search.found == nil || !is {
			continue
		}
		if of++; today == *search.found {
			same++
			continue
		}
		now := []string{}
		for _, form := range step3Forms {
			if total, is := totals[[2]any{search.n, form.name}]; is {
				now = append(now, fmt.Sprintf("%s %d", form.name, total))
			} else {
				now = append(now, form.name+" no answer")
			}
		}
		b.t.Logf("search %d of %s: its record holds %d matches, now %s", search.n, search.row, *search.found, strings.Join(now, ", "))
	}
	if of == 0 {
		b.t.Log("no search has a record with a number of matches")
	} else {
		b.t.Logf("%d of %d recorded searches find as many matches as when they were recorded", same, of)
	}
	if os.Getenv("STEP3_NOT_BY") != "" && (of == 0 || same < of) {
		b.t.Error("the same person asks as then and nothing changed since, so every search must find as many matches as its record holds")
	}
}

// apart counts the records that hold another number of matches than most records of the same search.
func (b *step3Bench) apart() string {
	b.t.Helper()
	return step3One[string](b, "the records of each search", `select format('%s of %s hold another number of matches than most records of their search', coalesce(sum(n) filter (where not usual), 0), coalesce(sum(n), 0))
		from (select n, row_number() over (partition by words, filters, keywords_only, page_limit, page_offset order by n desc, total) = 1 as usual
			from (select words, filters, keywords_only, page_limit, page_offset, total, count(*) as n from public.search_records where status = 'ok' group by 1, 2, 3, 4, 5, 6) each) turns`)
}

// withoutRows is the control for a row that is missing: a search that needs it fails, and every other one answers as before.
func (b *step3Bench) withoutRows(searches []step3Search, cut int, lost string) {
	b.t.Helper()
	with := func(sql string) string { return strings.ReplaceAll(sql, "@", strconv.Itoa(cut)) }
	holds := "'" + lost + "' = any (words)"
	for _, gap := range []struct{ name, rows string }{
		{"the rows of one word", holds + " and word <> ''"},
		{"the first rows of the sections", "word = ''"},
		{"the last rows of the sections", "ends is null"},
	} {
		b.exec("take "+gap.name, with(`create table proof.taken as select * from proof.pack_@ where `+gap.rows+`; delete from proof.pack_@ where `+gap.rows))
		taken, failed, other := step3One[int64](b, "the rows taken", `select count(*) from proof.taken`), []int{}, []int{}
		for _, search := range searches {
			searchkit.UseStep3Form(nil)
			today := b.ask(search, step3Forms[0])
			searchkit.UseStep3Form(step3Forms[1].form)
			switch run := b.ask(search, step3Forms[1]); {
			case today.status != http.StatusOK:
			case run.status != http.StatusOK:
				failed = append(failed, search.n)
			case run.answer != today.answer:
				other = append(other, search.n)
			}
		}
		b.exec("put back "+gap.name, with(`insert into proof.pack_@ select * from proof.taken; drop table proof.taken`))
		b.t.Logf("control 11, without %s (%d): %d of %d searches fail, and %d answer otherwise", gap.name, taken, len(failed), len(searches), len(other))
		if taken == 0 || len(failed) == 0 || len(other) > 0 {
			b.t.Errorf("control 11: without %s, searches %v fail and %v answer otherwise; want some to fail and none to answer otherwise", gap.name, failed, other)
		}
	}
}

func (b *step3Bench) standingRows() string {
	b.t.Helper()
	return step3One[string](b, "the rows of the tables searched", `select format('document_search %s, search_text_versions %s, artifact_versions %s, of them waiting for their words %s', (select count(*) from public.document_search), (select count(*) from public.search_text_versions), (select count(*) from public.artifact_versions), (select count(*) from public.artifact_versions where search is null and mime is null))`)
}

func step3Moments(searches []step3Search) (moments []string) {
	for _, search := range searches {
		if target, err := url.Parse(search.target); err == nil {
			moments = append(moments, target.Query().Get("as_of"))
		}
	}
	return moments
}

// TestStep3 measures the database that STEP3_DSN names. Without one it makes a database up, and then measures that one again
// the way it would measure a given one, with the searches that it recorded itself.
func TestStep3(t *testing.T) {
	if os.Getenv("STEP3_DSN") == "" && os.Getenv("STEP3_FOLD_OVER") == "" {
		// Of the made-up documents, the one with 40 versions stays whole, and those with 45 and 130 fold.
		t.Setenv("STEP3_FOLD_OVER", "41")
	}
	address, named := step3Measure(t), ""
	if os.Getenv("STEP3_DSN") != "" || t.Failed() {
		return
	}
	for n, seconds := range []int{100, 200, 300, 400, 500} {
		named += fmt.Sprintf("%d:1234.567:%d ", n+1, 3*24*60*60+seconds)
	}
	t.Run("as a given database, folded and not searched", func(t *testing.T) {
		t.Setenv("STEP3_DSN", address)
		t.Setenv("STEP3_BATCHES", "none")
		t.Setenv("STEP3_REST", "no")
		t.Setenv("STEP3_OLDER", "0")
		t.Setenv("STEP3_LAST_COLD", "0")
		step3Measure(t)
	})
	t.Run("as a given database, a draw with a number for each row", func(t *testing.T) {
		directory := t.TempDir()
		for name, value := range map[string]string{"DSN": address, "BUILT": "1", "NOT_BY": "nobody", "BATCHES": "1 2", "LEAVE_OUT": named, "DRAW": "only", "OUT": directory, "FINISHED": "3 2 4 6 5", "FAILED": "1"} {
			t.Setenv("STEP3_"+name, value)
		}
		step3Measure(t)
		drawn, err := os.ReadFile(filepath.Join(directory, "draw.csv"))
		if err != nil {
			t.Fatal(step3Told(err))
		}
		count, records := map[string]int{}, map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(string(drawn)), "\n")[1:] {
			fields := strings.Split(line, ",")
			n, _ := strconv.Atoi(fields[0])
			count[fmt.Sprintf("batch %d, row %s, failed %s", n/step3BatchFrom+1, fields[2][:1], fields[3])]++
			records[fields[1]] = true
		}
		want := map[string]int{}
		for batch := 1; batch <= 2; batch++ {
			for row, each := range []int{3, 2, 4, 6, 5} {
				want[fmt.Sprintf("batch %d, row %d, failed false", batch, row+1)] = each
				want[fmt.Sprintf("batch %d, row %d, failed true", batch, row+1)] = 1
			}
		}
		if !maps.Equal(count, want) || len(records) != 50 {
			t.Errorf("the draw holds %v, %d records in all; want %v, each record once", count, len(records), want)
		}
	})
	for _, name := range []string{"as a given database, two batches", "as a given database, after a break"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("STEP3_DSN", address)
			t.Setenv("STEP3_BUILT", "1")
			t.Setenv("STEP3_NOT_BY", "nobody")
			t.Setenv("STEP3_BATCHES", "1 2")
			t.Setenv("STEP3_LEAVE_OUT", named)
			t.Setenv("STEP3_REST", "no")
			t.Setenv("STEP3_OLDER", "0")
			t.Setenv("STEP3_LAST_COLD", "0")
			t.Setenv("STEP3_KEEP", "timed")
			if name == "as a given database, two batches" {
				step3On(t, address, step3BreakRecords)
				step3Measure(t)
				return
			}
			step3On(t, address, step3BreakTables)
			step3Measure(t)
			step3Mended(t, address)
			step3Restarts(t, address)
		})
	}
	t.Run("as a given database, the rest", func(t *testing.T) {
		t.Setenv("STEP3_DSN", address)
		t.Setenv("STEP3_BUILT", "1")
		t.Setenv("STEP3_NOT_BY", "nobody")
		t.Setenv("STEP3_NAMED", named)
		t.Setenv("STEP3_BATCHES", "none")
		step3Measure(t)
	})
	given := filepath.Join(os.Getenv("RT_INPUTS"), "last.sql")
	sql, err := os.ReadFile(given)
	if os.Getenv("RT_INPUTS") == "" || err != nil {
		t.Log("the run was given no last file")
		return
	}
	t.Run("the last file", func(t *testing.T) {
		t.Setenv("STEP3_DSN", address)
		t.Setenv("STEP3_LAST_SQL", given)
		t.Setenv("STEP3_LAST_SHA256", fmt.Sprintf("%x", sha256.Sum256(sql)))
		t.Setenv("STEP3_END", time.Now().Add(2*step3LastNeeds).Format(time.RFC3339))
		TestStep3Last(t)
	})
}

// TestStep3Equal measures today's form beside itself, in the same pairs. Its runs show how often the verdict turns an equal
// form down, and how much slower a form has to be before the verdict says so.
func TestStep3Equal(t *testing.T) {
	t.Setenv("STEP3_FORMS", "today again")
	for _, way := range []string{"COLD", "WARM", "EIGHT_COLD", "EIGHT_WARM"} {
		t.Setenv("STEP3_"+way+"_ROUNDS", "8")
	}
	step3Measure(t)
}

// TestStep3Explain shows where a form reads more than today's: while the statement is planned, or in which table or index while
// it runs. It measures nothing else.
func TestStep3Explain(t *testing.T) {
	t.Setenv("STEP3_EXPLAIN", "40")
	t.Setenv("STEP3_MANY", "390")
	step3Measure(t)
}

// TestStep3ExplainLong is TestStep3Explain with fewer documents whose word lists are as long as real ones: there today's form has
// to fetch several pages for each of them.
func TestStep3ExplainLong(t *testing.T) {
	t.Setenv("STEP3_EXPLAIN", "40")
	t.Setenv("STEP3_MANY", "104")
	t.Setenv("STEP3_MANY_PARTS", "250")
	step3Measure(t)
}

// step3Sent keeps the statements that the server sends, with their arguments and with how long each exchange took.
type step3Sent struct {
	mu   sync.Mutex
	all  []storetest.RecordedStatement
	took []time.Duration
}

type step3Exchange struct {
	from, to int
	started  time.Time
}

// step3ExchangeKey is the place in a context where an exchange is kept until its end.
type step3ExchangeKey struct{}

func (r *step3Sent) start(ctx context.Context, statements ...storetest.RecordedStatement) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	from := len(r.all)
	r.all, r.took = append(r.all, statements...), append(r.took, make([]time.Duration, len(statements))...)
	return context.WithValue(ctx, step3ExchangeKey{}, step3Exchange{from, len(r.all), time.Now()})
}

func (r *step3Sent) end(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if of, is := ctx.Value(step3ExchangeKey{}).(step3Exchange); is {
		for at := of.from; at < min(of.to, len(r.took)); at++ {
			r.took[at] = time.Since(of.started)
		}
	}
}

func (r *step3Sent) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return r.start(ctx, storetest.RecordedStatement{SQL: data.SQL, Args: slices.Clone(data.Args)})
}

func (r *step3Sent) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.end(ctx)
}

func (r *step3Sent) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := []storetest.RecordedStatement{}
	if data.Batch != nil {
		for index, queued := range data.Batch.QueuedQueries {
			statements = append(statements, storetest.RecordedStatement{SQL: queued.SQL, Args: slices.Clone(apitest.SentArguments(ctx, data.Batch, index))})
		}
	}
	return r.start(ctx, statements...)
}

func (r *step3Sent) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *step3Sent) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	r.end(ctx)
}

func (r *step3Sent) forget() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all, r.took = nil, nil
}

// search is the longest statement over the documents since forget, the settings sent before it, and how long its exchange took.
func (r *step3Sent) search() (found storetest.RecordedStatement, settings []storetest.RecordedStatement, took time.Duration, sent []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	last := -1
	for at, one := range r.all {
		words := strings.Join(strings.Fields(one.SQL), " ")
		sent = append(sent, fmt.Sprintf("%.60s (%d characters, %d arguments, %.1f ms)", words, len(one.SQL), len(one.Args), float64(r.took[at].Microseconds())/1000))
		if strings.Contains(one.SQL, "document_search") && len(one.SQL) > len(found.SQL) {
			found, took, last = one, r.took[at], at
		}
	}
	for at := range max(last, 0) {
		if sql := strings.ToLower(strings.TrimSpace(r.all[at].SQL)); strings.HasPrefix(sql, "set local ") || strings.HasPrefix(sql, "select set_config(") || strings.HasPrefix(sql, "select pg_catalog.set_config(") {
			settings = append(settings, r.all[at])
		}
	}
	return found, settings, took, sent
}

// step3Explained reads what EXPLAIN says of a statement: for each table and index, and while planning, the milliseconds, the pages
// looked at, those of them that came from the disk, and how long the disk took.
func step3Explained(raw []byte) (values map[string]float64, err error) {
	var plans []map[string]any
	if err = json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		return nil, fmt.Errorf("read the plan: %w", err)
	}
	number := func(one map[string]any, name string) float64 {
		value, _ := one[name].(float64)
		return value
	}
	below := func(one map[string]any, name string) map[string]any {
		value, _ := one[name].(map[string]any)
		return value
	}
	of := func(one map[string]any) [4]float64 {
		return [4]float64{number(one, "Actual Total Time") * number(one, "Actual Loops"), number(one, "Shared Hit Blocks") + number(one, "Shared Read Blocks"), number(one, "Shared Read Blocks"), number(one, "Shared I/O Read Time")}
	}
	values = map[string]float64{"ms, planning": number(plans[0], "Planning Time"), "ms, running": number(plans[0], "Execution Time"), "ms, compiling": number(below(below(plans[0], "JIT"), "Timing"), "Total")}
	kinds := [4]string{"ms", "pages", "pages from disk", "ms of the disk"}
	for kind, value := range of(below(plans[0], "Planning")) {
		if kind > 0 {
			values[kinds[kind]+", planning"] = value
		}
	}
	for kind, value := range of(below(plans[0], "Plan")) {
		if kind > 1 {
			values[kinds[kind]+", running"] = value
		}
	}
	var walk func(one map[string]any)
	walk = func(one map[string]any) {
		own := of(one)
		children, _ := one["Plans"].([]any)
		for _, child := range children {
			if child, is := child.(map[string]any); is {
				for kind, value := range of(child) {
					own[kind] -= value
				}
				walk(child)
			}
		}
		name, _ := one["Relation Name"].(string)
		if index, _ := one["Index Name"].(string); index != "" {
			name = strings.TrimSpace(name + " by " + index)
		}
		if name == "" {
			name, _ = one["Node Type"].(string)
		}
		for kind, value := range own {
			values[kinds[kind]+" of its own, "+name] += value
		}
	}
	walk(below(plans[0], "Plan"))
	return values, nil
}

// explained runs a search's statement two times as the server would, and gives what EXPLAIN says of the second time, and how long the
// server took to read the statement before. It writes the arguments into the statement, so it is for made-up data alone.
func (b *step3Bench) explained(conn *pgxpool.Conn, statement storetest.RecordedStatement, settings []storetest.RecordedStatement, cold bool) (raw []byte, prepared float64, err error) {
	b.t.Helper()
	ctx := b.t.Context()
	arguments := slices.DeleteFunc(slices.Clone(statement.Args), func(one any) bool {
		_, mode := one.(pgx.QueryExecMode)
		return mode
	})
	types, literals := apitest.StatementLiterals(b.t, conn, statement.SQL, arguments)
	prepare, execute := "prepare step3_explained", "execute step3_explained"
	if len(types) > 0 {
		prepare, execute = prepare+"("+strings.Join(types, ", ")+")", execute+"("+strings.Join(literals, ", ")+")"
	}
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, setting := range settings {
			if _, err := tx.Exec(ctx, setting.SQL, setting.Args...); err != nil {
				return fmt.Errorf("the setting %q: %w", setting.SQL, err)
			}
		}
		for _, last := range []bool{false, true} {
			if last && cold {
				b.empty()
			}
			started := time.Now()
			if _, err := tx.Exec(ctx, prepare+" as "+statement.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
				return fmt.Errorf("prepare: %w", err)
			}
			prepared = float64(time.Since(started).Microseconds()) / 1000
			if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+execute, pgx.QueryExecModeExec).Scan(&raw); err != nil {
				return fmt.Errorf("explain: %w", err)
			}
			if _, err := tx.Exec(ctx, "deallocate step3_explained", pgx.QueryExecModeSimpleProtocol); err != nil {
				return fmt.Errorf("deallocate: %w", err)
			}
		}
		return nil
	})
	return raw, prepared, err
}

// explain shows where the time and the pages of each form go, for searches with an empty cache and with a warm one.
func (b *step3Bench) explain(database *store.Store, searches []step3Search) {
	b.t.Helper()
	conn, err := b.pool.Acquire(b.t.Context())
	if err != nil {
		b.t.Fatal(step3Told(err))
	}
	defer conn.Release()
	seen, kept := &step3Sent{}, b.handler
	b.handler, _, _, _ = testserver.NewRegisteredTestServer(b.t, testserver.TestServerOptions{Store: database, Tracer: seen, CutStatementBound: time.Minute, Logger: slog.New(slog.DiscardHandler)})
	defer func() { b.handler = kept }()
	asked := func(search step3Search, form step3Form, show bool) (run step3Run, statement storetest.RecordedStatement, settings []storetest.RecordedStatement, took time.Duration) {
		b.at = search.in(form)
		searchkit.UseStep3Form(form.form)
		seen.forget()
		run = b.ask(search, form)
		statement, settings, took, sent := seen.search()
		if show || run.status != http.StatusOK || len(statement.Args) == 0 {
			b.t.Logf("%s: status %d, %d settings before the search; the server sent:\n%s", b.at, run.status, len(settings), strings.Join(sent, "\n"))
		}
		if run.status != http.StatusOK || len(statement.Args) == 0 {
			b.t.Fatalf("%s: no answer, or no statement of a search with its arguments", b.at)
		}
		return run, statement, settings, took
	}
	for _, form := range step3Forms {
		asked(searches[0], form, true)
	}
	for _, search := range searches {
		target, err := url.Parse(search.target)
		if err != nil {
			b.t.Fatal(step3Told(err))
		}
		asked, projects, one := target.Query(), []string{}, step3Opened{}
		if names := asked.Get("project"); names != "" {
			projects = strings.Split(names, ",")
		}
		if err := b.pool.QueryRow(b.t.Context(), searchkit.Step3OpenedSQL(), search.words, projects, asked.Get("as_of"), b.plan.fold, b.plan.over).Scan(&one.Opened, &one.Folded, &one.FoldedHold, &one.Hold, &one.Match, &one.Unchanged); err != nil {
			b.t.Fatalf("count what %d opens: %v", search.n, err)
		}
		if search.n == searches[0].n {
			b.t.Logf("word lists of old versions, bytes as stored: %s", step3One[string](b, "how long the word lists are", `select percentile_disc(array[0.1, 0.5, 0.9]) within group (order by pg_column_size(search))::text || ', mean ' || avg(pg_column_size(search))::int from public.artifact_versions where search is not null`))
		}
		b.t.Logf("FOLDED,%d,%d,%d,%d,%d", search.n, one.Opened, one.Folded, one.Hold, len(strings.Fields(search.words)))
	}
	rounds := 5
	for _, cold := range []bool{true, false} {
		values := map[string]map[string][]float64{}
		for round := range rounds {
			for _, search := range searches {
				for _, form := range step3Ordered(search, round) {
					if cold {
						b.empty()
					}
					run, _, _, took := asked(search, form, false)
					b.t.Logf("PAIR,%d,%t,%d,%s,%.2f,%.2f", search.n, cold, round, form.name, run.ms, float64(took.Microseconds())/1000)
				}
				for _, form := range step3Ordered(search, round) {
					_, statement, settings, _ := asked(search, form, false)
					raw, prepared, err := b.explained(conn, statement, settings, cold)
					if err != nil {
						b.t.Fatalf("%s: a statement of %d characters with %d arguments: %v", b.at, len(statement.SQL), len(statement.Args), err)
					}
					one, err := step3Explained(raw)
					if err != nil {
						b.t.Fatal(err)
					}
					one["ms, reading the statement"] = prepared
					for name, value := range one {
						if values[name] == nil {
							values[name] = map[string][]float64{}
						}
						// a table that only one form reads stands with 0 for the other, in the same place
						at := round*len(searches) + slices.IndexFunc(searches, func(s step3Search) bool { return s.n == search.n })
						if values[name][form.name] == nil {
							values[name][form.name] = make([]float64, rounds*len(searches))
						}
						values[name][form.name][at] = value
					}
				}
			}
		}
		for _, name := range slices.Sorted(maps.Keys(values)) {
			today, other := values[name][step3Forms[0].name], values[name][step3Forms[1].name]
			sums, gap, square := [2]float64{}, 0.0, 0.0
			n := float64(rounds * len(searches))
			for at := range rounds * len(searches) {
				pair := [2]float64{}
				if today != nil {
					pair[0] = today[at]
				}
				if other != nil {
					pair[1] = other[at]
				}
				sums[0], sums[1] = sums[0]+pair[0]/n, sums[1]+pair[1]/n
				gap, square = gap+(pair[1]-pair[0])/n, square+(pair[1]-pair[0])*(pair[1]-pair[0])/n
			}
			if max(sums[0], sums[1]) >= 0.05 {
				b.t.Logf("  mean of a search, cold=%t, %s: today %.2f, folded %.2f, gap %+.2f (+-%.2f)", cold, name, sums[0], sums[1], gap, math.Sqrt(max(0, square-gap*gap)/n))
			}
		}
	}
}

func step3Measure(t *testing.T) (address string) {
	setting := func(name string, otherwise int) int {
		value, err := strconv.Atoi(cmp.Or(os.Getenv(name), strconv.Itoa(otherwise)))
		if err != nil {
			t.Fatal(step3Told(err))
		}
		return value
	}
	b := &step3Bench{t: t, shown: map[string]int{}, texts: map[[2]any][]byte{}, first: map[int]string{}}
	address = os.Getenv("STEP3_DSN")
	var searches []step3Search
	var batches [][]step3Search
	var database *store.Store
	if address == "" {
		b.handler, database, b.served, searches = step3MadeUp(t)
		var name string
		if err := database.Pool.QueryRow(t.Context(), `select current_database()`).Scan(&name); err != nil {
			t.Fatal(step3Told(err))
		}
		server, err := url.Parse(os.Getenv("DISPATCH_TEST_DATABASE_URL"))
		if err != nil {
			t.Fatal(step3Told(err))
		}
		server.Path = "/" + name
		address = server.String()
	}
	config, err := pgxpool.ParseConfig(address)
	if err != nil {
		t.Fatal(step3Told(err))
	}
	workers := setting("STEP3_WORKERS", 2)
	b.plan = step3Chosen(cmp.Or(os.Getenv("STEP3_FORMS"), "folded 2 kB"), setting("STEP3_FOLD", 20), setting("STEP3_FOLD_OVER", 100))
	config.MaxConns = int32(2*workers + 2)
	config.ConnConfig.RuntimeParams["statement_timeout"] = "0"
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `create temp table dropped (line text)`)
		return err
	}
	if b.pool, err = pgxpool.NewWithConfig(t.Context(), config); err != nil {
		t.Fatal(step3Told(err))
	}
	t.Cleanup(b.pool.Close)
	if unlike := b.unlike(address); len(unlike) > 0 && os.Getenv("STEP3_UNLIKE") != "ok" {
		t.Fatalf("this database has other migrations than this program was built for, so nothing was written to it: %s", strings.Join(unlike, "; "))
	}
	if os.Getenv("STEP3_DSN") == "" {
		b.unlikeControl(address)
	}
	super := step3One[bool](b, "the login", `select rolsuper from pg_roles where rolname = current_user`)
	b.t.Logf("PostgreSQL %s; superuser %t; shared_buffers %s", step3One[string](b, "the server", `show server_version`), super, step3One[string](b, "the cache", `show shared_buffers`))
	if super {
		b.t.Logf("the server's machine: %s", step3One[string](b, "the machine's memory", `select (regexp_match(pg_read_file('/proc/meminfo'), 'MemTotal: *([0-9]+ kB)'))[1] || ' of memory, ' || (select count(*) from regexp_matches(pg_read_file('/proc/cpuinfo'), 'processor\s*:', 'g')) || ' processors'`))
		b.exec("the time of each read", `do $$ begin execute format('alter database %I set track_io_timing = on', current_database()); end $$`)
		if os.Getenv("STEP3_DSN") == "" {
			b.exec("the time of each read, on the connections that are open already", `alter system set track_io_timing = on`)
			b.exec("read the settings again", `select pg_reload_conf()`)
		}
		b.exec("the cache's functions", `create extension if not exists pg_buffercache; create extension if not exists pg_prewarm`)
	}
	switch way := cmp.Or(os.Getenv("STEP3_COLD"), "quick"); {
	case !super || way == "none":
	case way == "slow":
		b.slow, b.flood = true, os.Getenv("STEP3_FLOOD")
	default:
		b.quick = true
	}
	if os.Getenv("STEP3_DSN") != "" {
		database, err = store.Open(t.Context(), address, store.WithDecorator(apitest.KeepUnnamedBatches), store.WithDecorator(asof.Decorate))
		if err != nil {
			t.Fatal(step3Told(err))
		}
		t.Cleanup(func() { database.Pool.Close() })
		b.handler, _, _, b.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, CutStatementBound: time.Duration(setting("STEP3_BOUND", 15)) * time.Second, Logger: slog.New(slog.DiscardHandler)})
		searches = nil
		for _, name := range strings.Fields(cmp.Or(os.Getenv("STEP3_BATCHES"), "1")) {
			if batch, err := strconv.Atoi(name); err == nil {
				batches = append(batches, step3Recorded(b, batch, step3Finished(t), setting("STEP3_FAILED", 10)))
				searches = append(searches, batches[len(batches)-1]...)
			}
		}
	} else {
		batches = append(batches, searches)
	}
	directory := cmp.Or(os.Getenv("STEP3_OUT"), t.TempDir())
	sum := b.draw(batches, directory)
	if os.Getenv("STEP3_DRAW") == "only" {
		return address
	}
	b.bound(database, searches)
	before := b.standingRows()
	t.Log("rows at the start: " + before)
	if b.out, err = os.Create(filepath.Join(directory, "runs.csv")); err != nil {
		t.Fatal(step3Told(err))
	}
	defer b.out.Close()
	if b.counts, err = os.OpenFile(filepath.Join(directory, "pages.csv"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err != nil {
		t.Fatal(step3Told(err))
	}
	defer b.counts.Close()
	b.asks = database.Pool
	if name := os.Getenv("STEP3_KEEP"); name != "" {
		b.goOn(name, sum, batches)
	}
	t.Logf("%d searches, %d of them failed in production", len(searches), len(slices.DeleteFunc(slices.Clone(searches), func(s step3Search) bool { return !s.failed })))
	older := []step3Search{}
	if os.Getenv("STEP3_DSN") == "" {
		for _, search := range searches {
			if search.row[0] >= '3' {
				search.n += step3OlderFrom
				older = append(older, search)
			}
		}
	} else {
		named, err := step3NamedIn(os.Getenv("STEP3_NAMED"))
		if err != nil {
			t.Fatal(err)
		}
		each := 30
		if len(named.n) > 0 {
			each = 20
		}
		older = step3Older(b, setting("STEP3_OLDER", each), named)
	}
	t.Logf("five at a time: %d searches for a day or more back", len(older))
	started := time.Now()
	// Each round is a test of its own, so that one that stops ends only itself. Its runs stay in runs.csv, and the verdict leaves
	// out every round in which a search lacks one of the forms.
	round := func(name string, run func()) {
		whole := false
		t.Run(name, func(t *testing.T) {
			defer func() {
				if fault := recover(); fault != nil {
					t.Errorf("this program stopped with a %T\n%s", fault, debug.Stack())
				}
			}()
			b.t, b.at = t, "no search"
			run()
			whole = true
		})
		b.t = t
		b.save()
		if !whole {
			b.stopped = append(b.stopped, name+", at "+b.at)
			b.stop("a round stopped: " + name)
			b.stops()
		}
		if b.gone {
			b.over()
			t.Fatal("the database was started again, so its cache is empty; the next start of this run warms it")
		}
		t.Logf("after %s, %.0f s; stopped so far: %q", name, time.Since(started).Seconds(), b.stopped)
	}
	if path := os.Getenv("STEP3_FIT"); path != "" {
		b.fits(path)
	}
	if os.Getenv("STEP3_BUILT") == "" && len(step3Forms) > 1 && step3Forms[1].form != nil {
		b.build(workers)
	}
	for _, cut := range b.plan.folded {
		b.chain(cut)
		b.realTables(cut)
	}
	if most := setting("STEP3_EXPLAIN", 0); most > 0 {
		if os.Getenv("STEP3_DSN") != "" {
			t.Fatal("STEP3_EXPLAIN writes the words of a search into its statement and its errors: it is for made-up data alone")
		}
		round("where the forms read", func() { b.explain(database, searches[:min(most, len(searches))]) })
		return address
	}
	for _, cut := range b.plan.pieces {
		if wrong := b.wrong(cut, setting("STEP3_REBUILT", 2000)); len(wrong) > 0 {
			t.Errorf("%d versions don't come back from pieces of %d bytes, among them %v", len(wrong), cut, wrong[:min(5, len(wrong))])
		}
	}
	for _, cut := range b.plan.folded {
		round(fmt.Sprintf("the comparison of versions with their sections of %d bytes", cut), func() {
			if wrong := b.misread(cut, setting("STEP3_REREAD", 2000)); len(wrong) > 0 {
				b.t.Errorf("%d versions don't come back from the rows of their section with %d bytes, among them %v", len(wrong), cut, wrong[:min(5, len(wrong))])
			}
		})
	}
	if os.Getenv("STEP3_DSN") == "" && len(b.plan.folded) > 0 {
		round("the issue rows of the made-up searches", func() {
			b.issues(database, slices.Concat(searches, b.across(step3AddedFrom, slices.Compact(slices.Sorted(slices.Values(step3Moments(searches)))))), true)
		})
	}
	if os.Getenv("STEP3_DSN") == "" {
		different, answered := b.differing(searches, step3Forms[1:])
		t.Logf("%d searches compared, %d of them find something today; other answers: %v", len(searches), answered, different)
		if len(different) > 0 {
			t.Errorf("searches %v answer otherwise in one of the forms", different)
		}
		if len(b.plan.folded) > 0 {
			b.controls(searches)
		}
		b.t.Logf("records with the controls: %s", b.apart())
		b.exec("leave the records of the controls out", `delete from public.search_records`)
		one, handler := searches[0], b.handler
		last := step3Ordered(one, step3Control)[len(step3Forms)-1]
		round("control 6: a round that stops after one search", func() {
			b.alone(searches[:1], step3Control)
			b.t.SkipNow()
		})
		round("control 7: the server's code stops on a search", func() {
			b.handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("made up") })
			run := b.ask(one, step3Forms[0])
			run.turn = step3Control
			b.keep(run)
		})
		b.handler = handler
		for _, together := range []int{1, 8} {
			round(fmt.Sprintf("control 8: a search that one form never answers is asked again, %d at a time", together), func() {
				before := len(b.runs)
				for turn := range 3 {
					b.runs = append(b.runs, step3Run{n: one.n, form: step3Forms[0].name, together: together, turn: turn, status: http.StatusOK}, step3Run{n: one.n, form: step3Forms[1].name, together: together, turn: turn, status: http.StatusGatewayTimeout})
				}
				b.again(searches, together, false)
				more := map[string]int{}
				for _, run := range b.runs[before+6:] {
					if run.n == one.n && run.turn >= step3Again {
						more[run.form]++
					}
				}
				if more[step3Forms[0].name] != step3LostRounds-3 || more[step3Forms[1].name] != step3LostRounds-3 {
					b.t.Errorf("control 8, %d at a time: search %d was asked again %v times; want %d in each form", together, one.n, more, step3LostRounds-3)
				}
				b.runs = b.runs[:before]
			})
		}
		if len(b.stopped) != 2 || !strings.Contains(b.stopped[0], one.in(last)) || !strings.Contains(b.stopped[1], "the server's code, at "+one.in(step3Forms[0])) {
			t.Errorf("controls 6 and 7: a round stopped and the server's code stopped, and the program names %q", b.stopped)
		}
		b.stopped = nil
		if t.Failed() {
			return address
		}
	}
	standing := func() {
		if after := b.standingRows(); after != before {
			t.Errorf("somebody wrote during the runs: %s at the start, %s now", before, after)
		} else {
			t.Log("rows of the tables searched: the same as at the start")
		}
	}
	empties, coldRounds := b.quick || b.slow, setting("STEP3_COLD_ROUNDS", 3)
	for at, searches := range batches {
		of := ""
		if len(searches) == 0 {
			t.Errorf("no search is left for batch %d of %d", at+1, len(batches))
			continue
		}
		if first := searches[0].n / step3BatchFrom; first > 0 {
			of = fmt.Sprintf("batch %d: ", first+1)
		}
		round(of+"the first check of the empty cache", b.emptied)
		searches = step3Mixed(searches)
		batches[at] = searches
		if b.left(searches, 1, false, setting("STEP3_WARM_ROUNDS", 3)) || empties && (b.left(searches, 1, true, coldRounds) || b.left(searches, 8, true, setting("STEP3_EIGHT_COLD_ROUNDS", 4))) {
			round(of+"warm, not counted", func() { b.alone(searches, -1) })
		}
		for turn := range setting("STEP3_WARM_ROUNDS", 3) {
			round(of+fmt.Sprintf("warm, round %d", turn), func() { b.alone(searches, turn) })
		}
		round(of+"warm, asked again", func() { b.again(searches, 1, false) })
		if empties {
			cold := searches
			if b.slow {
				cold = cold[:min(20, len(cold))]
			}
			for turn := range coldRounds {
				round(of+fmt.Sprintf("cold, round %d", turn), func() { b.aloneCold(cold, turn) })
			}
			round(of+"cold, asked again", func() { b.again(cold, 1, true) })
			for turn := range setting("STEP3_EIGHT_COLD_ROUNDS", 4) {
				round(of+fmt.Sprintf("eight at a time, cold, round %d", turn), func() { b.eight(searches, turn, true) })
			}
			round(of+"eight at a time, cold, asked again", func() { b.again(searches, 8, true) })
			round(of+"the second check of the empty cache", b.emptied)
		}
		if b.left(searches, 8, false, setting("STEP3_EIGHT_WARM_ROUNDS", 4)) {
			round(of+"eight at a time, warm, not counted", func() { b.eight(searches, -1, false) })
		}
		for turn := range setting("STEP3_EIGHT_WARM_ROUNDS", 4) {
			round(of+fmt.Sprintf("eight at a time, warm, round %d", turn), func() { b.eight(searches, turn, false) })
		}
		round(of+"eight at a time, warm, asked again", func() { b.again(searches, 8, false) })
		b.asRecorded(searches)
	}
	b.over()
	b.others()
	standing()
	if all := slices.Concat(batches...); len(all) > 0 {
		round("what the batches' searches open", func() { b.opened("batches", all, 0, false) })
		if len(b.plan.folded) > 0 {
			round("the issue rows of the batches' searches", func() { b.issues(database, all, false) })
		}
		round("the different pages of each search", func() { b.different(all) })
	}
	if os.Getenv("STEP3_REST") == "no" {
		return address
	}
	round("the added searches", func() {
		added, find := step3Added(b, step3AddedFrom), map[int]bool{}
		b.alone(added, step3Extra)
		for _, run := range b.runs {
			if run.turn == step3Extra && run.total > 0 {
				find[run.n] = true
			}
		}
		b.t.Logf("%d of %d added searches find something", len(find), len(added))
		if len(find) == 0 {
			b.t.Error("no added search finds anything, so their answers show nothing")
		}
		if empties {
			b.aloneCold(added, step3Extra)
		}
	})
	for _, cut := range b.plan.folded {
		round(fmt.Sprintf("folds of %d bytes", cut), func() { b.folds(cut, setting("STEP3_FOLDS", 200)) })
	}
	b.grow(setting("STEP3_GROW", 2000))
	if len(older) > 0 {
		for turn := range setting("STEP3_FIVE_ROUNDS", 3) {
			if empties {
				round(fmt.Sprintf("five at a time, cold, round %d", turn), func() { b.five(older, turn, true) })
			}
		}
		round("five at a time, warm, not counted", func() { b.five(older, -1, false) })
		for turn := range setting("STEP3_FIVE_ROUNDS", 3) {
			round(fmt.Sprintf("five at a time, warm, round %d", turn), func() { b.five(older, turn, false) })
		}
		b.within()
		round("the statements' own times", b.statements)
		round("what the searches for older days open", func() { b.opened("opened", older, setting("STEP3_OPENED_CHECKED", 10), os.Getenv("STEP3_DSN") == "") })
	}
	if b.quick && setting("STEP3_LAST_COLD", 1) > 0 && len(batches) > 0 {
		round("the last cold round, which an early end may lose", func() { b.aloneCold(slices.Concat(batches...), coldRounds) })
		b.others()
		standing()
	}
	if os.Getenv("STEP3_DSN") == "" {
		t.Logf("records without the controls: %s", b.apart())
		b.exec("records of every row, a quarter of them failed", `update public.search_records r
			set searched_at = (filters->>'as_of')::timestamptz + (array['30 minutes', '12 hours', '3 days', '20 days', '60 days'])[1 + turn % 5]::interval,
				status = case when turn % 20 < 15 then 'ok' else (array['timed_out', 'failed'])[1 + turn % 2] end, total = case when turn % 20 < 15 then total end
			from (select id, row_number() over (order by md5(id::text)) as turn from public.search_records where filters ? 'as_of') t where t.id = r.id`)
		b.exec("five records for the named searches: three to be found once, two that look alike, and none for the fifth name", `update public.search_records r
			set searched_at = (filters->>'as_of')::timestamptz + interval '3 days' + least(turn, 4) * interval '100 seconds', total_us = 1234567
			from (select id, row_number() over (order by md5(id::text || 'named')) as turn from public.search_records where filters ? 'as_of' and (not filters ? 'kinds' or filters->'kinds' ? 'document') and status = 'ok' limit 5) t where t.id = r.id`)
	}
	return address
}

// emptied shows that empty takes what only one form reads out of both caches, and that what both read alike stays. A page that left
// the system's cache too takes far longer to read than one that is there.
func (b *step3Bench) emptied() {
	b.t.Helper()
	if !b.quick {
		b.t.Log("nothing to show: the login can't empty the cache, or it is emptied in another way")
		return
	}
	b.alike()
	inMemory := func(name string) int64 {
		return step3One[int64](b, "the pages in PostgreSQL's cache", `select count(*) from pg_buffercache where relfilenode = pg_relation_filenode($1::regclass) and reldatabase = (select oid from pg_database where datname = current_database())`, name)
	}
	names := step3List[string](b, "what only one form reads", step3Own+` select r::regclass::text from apart where pg_relation_size(r::regclass) >= 64 * 8192 order by pg_relation_size(r::regclass) desc`)
	if len(names) == 0 {
		b.t.Error("no table that only one form reads is large enough to show that it leaves the memory")
	}
	for _, name := range names {
		pages := step3One[int64](b, "its pages", `select pg_relation_size($1::regclass) / 8192`, name)
		read := func(way string) float64 {
			started := time.Now()
			b.exec("read up to 500 of its pages", `select sum(pg_prewarm($1::regclass, $2, 'main', page, page)) from generate_series($3::bigint - 1, 0, -greatest(1, $3::bigint / 500)) page`, name, way, pages)
			return float64(time.Since(started).Microseconds()) / 1000
		}
		read("buffer")
		held := inMemory(name)
		b.empty()
		left, disk := inMemory(name), read("read")
		memory := min(read("read"), read("read"), read("read"))
		b.t.Logf("%s, %d pages: %d in PostgreSQL's cache before it was emptied, %d after; some of them read from disk in %.1f ms, and from the system's cache in %.1f ms", name, pages, held, left, disk, memory)
		if held == 0 || left > 0 || disk < 2*memory {
			b.t.Errorf("%s: its pages did not leave the memory", name)
		}
	}
	rows, stay := step3One[int64](b, "the pages of the versions' rows", `select pg_relation_size('public.artifact_versions') / 8192`), inMemory("public.artifact_versions")
	b.t.Logf("the rows of artifact_versions: %d of %d pages stay in PostgreSQL's cache", stay, rows)
	if 10*stay < 9*rows {
		b.t.Error("what both forms read alike left the memory too")
	}
}

// controls breaks each form once, and fails where no search and no check notices it.
func (b *step3Bench) controls(searches []step3Search) {
	b.t.Helper()
	cut := b.plan.folded[0]
	with := func(sql string) string { return step3Filled(sql, "proof.", cut, b.plan.fold) }
	b.exec("keep the lists", with(`create table proof.kept as select * from proof.lists_@`))
	moved := step3One[string](b, "move one piece by one", with(`with one as (select artifact_id, number from proof.lists_@ where cardinality(starts) > 3 order by random() limit 1)
		update proof.lists_@ l set starts[2] = starts[2] + 1::smallint from one where l.artifact_id = one.artifact_id and l.number = one.number returning l.artifact_id || ' ' || l.number`))
	if wrong := b.misread(cut, math.MaxInt32); !slices.Equal(wrong, []string{moved}) {
		b.t.Errorf("control 1: the piece of version %s was moved by one, and the check names %v", moved, wrong)
	} else {
		b.t.Log("control 1: the check of the sections names the one version whose piece was moved")
	}
	b.exec("put the lists back", with(`truncate proof.lists_@; insert into proof.lists_@ select * from proof.kept; drop table proof.kept`))
	for _, form := range step3Forms[1:] {
		broken := *form.form
		broken.Control = searchkit.Step3WithoutStarts
		if different, _ := b.differing(searches, []step3Form{{form.name + ", " + broken.Control, &broken, false}}); len(different) == 0 {
			b.t.Errorf("control 2, %s: pieces %s give no search another answer", form.name, broken.Control)
		} else {
			b.t.Logf("control 2, %s: pieces %s change the answers of %d searches", form.name, broken.Control, len(different))
		}
	}
	lost := step3Vocabulary()[200]
	b.exec("keep the word's rows", with(fmt.Sprintf(`create table proof.kept as select * from proof.pack_@ where '%s' = any (words)`, lost)))
	b.exec("lose one word", strings.ReplaceAll(`update proof.pack_@ set words = array_replace(words, '`+lost+`', '') where '`+lost+`' = any (words)`, "@", strconv.Itoa(cut)))
	different, _ := b.differing(searches, step3Forms[1:2])
	asked := []int{}
	for _, search := range searches {
		if strings.Contains(search.words, lost) {
			asked = append(asked, search.n)
		}
	}
	if len(different) == 0 || slices.ContainsFunc(different, func(n int) bool { return !slices.Contains(asked, n) }) {
		b.t.Errorf("control 3: one word was taken from the sections, searches %v ask for it, and %v answer otherwise", asked, different)
	} else {
		b.t.Logf("control 3: without one word's rows, %d of the %d searches for it answer otherwise, and no other search", len(different), len(asked))
	}
	b.exec("put the word back", with(`delete from proof.pack_@ p using proof.kept k where p.artifact_id = k.artifact_id and p.section = k.section and p.word = k.word; insert into proof.pack_@ select * from proof.kept; drop table proof.kept`))
	b.withoutRows(searches, cut, lost)
	if different, _ := b.differing(searches, step3Forms[1:]); len(different) > 0 {
		b.t.Errorf("after the controls, searches %v answer otherwise", different)
	}
}

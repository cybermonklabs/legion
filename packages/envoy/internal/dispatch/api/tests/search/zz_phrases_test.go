//go:build testhooks

package search_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
)

//go:embed zz_pairs_function.sql
var drawnPairsFunction string

//go:embed zz_pairs_index.sql
var drawnPairsIndex string

// drawnRun draws phrases from the words that a database stores, with the numbers of rows and hits that
// TARGETS asks for, and times the server's own read of them. OUT gets numbers, yes or no, and names of
// kinds and relations. The phrases and the ids of what they find stay in STAY_DIR.
type drawnRun struct {
	pool               *pgxpool.Pool
	out, stay, targets string
	times, percent     float64
	rows               int
	until              time.Time
	bound              time.Duration
	memory, fault      string
	workers            int
	steps              []string
	only               map[int]bool
	state              drawnState
}

// drawnState is what the run changed in the database, so that "drop" takes back that and nothing else.
type drawnState struct {
	Function, Index bool
	Marked          []string
}

type drawnNumbers struct {
	DocumentRows float64 `json:"document_rows"`
	OtherRows    float64 `json:"other_rows"`
	DocumentHits float64 `json:"document_hits"`
	OtherHits    float64 `json:"other_hits"`
}

type drawnTarget struct {
	N        int    `json:"n"`
	Words    int    `json:"words"`
	Kinds    string `json:"kinds"`
	Requests int    `json:"requests"`
	Pairs    bool   `json:"pairs"`
	drawnNumbers
}

type drawnPhrase struct {
	N     int
	Text  string
	Kinds string
	Apart bool
}

type drawnList struct {
	Rows  []string
	Total *int64
}

func (d *drawnRun) say(line map[string]any) {
	text, _ := json.Marshal(line)
	file, err := os.OpenFile(d.out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic("the output cannot be written")
	}
	defer file.Close()
	_, _ = file.Write(append(text, '\n'))
}

func (d *drawnRun) keep(name string, value any) error {
	text, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d.stay, name), text, 0o600)
}

func (d *drawnRun) kept(name string, into any) bool {
	text, err := os.ReadFile(filepath.Join(d.stay, name))
	return err == nil && json.Unmarshal(text, into) == nil
}

func drawnCode(err error) string {
	var told *pgconn.PgError
	switch {
	case errors.As(err, &told):
		return told.Code
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	}
	return "other"
}

func drawnMS(since time.Time) float64 { return float64(time.Since(since).Microseconds()/100) / 10 }

// write runs statements in one transaction that may write, without a time limit for a statement.
func (d *drawnRun) write(ctx context.Context, statements ...string) error {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range append([]string{"set local statement_timeout = 0; set local lock_timeout = '60s'"}, statements...) {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// read opens the snapshot of a search with the settings of the server's read, and at most workers worker processes.
func (d *drawnRun) read(ctx context.Context, workers int, work func(ctx context.Context, tx pgx.Tx) error) error {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off; set local enable_bitmapscan = off; set local enable_sort = off;
		set local default_text_search_config = 'pg_catalog.english'; set local plan_cache_mode = force_custom_plan; set local jit = off;
		set local statement_timeout = `+strconv.FormatInt(d.bound.Milliseconds(), 10)+`; set local max_parallel_workers = `+strconv.Itoa(workers)); err != nil {
		return err
	}
	return work(ctx, tx)
}

const drawnSizes = `select coalesce(json_object_agg(name, bytes), '{}')::text from (
	select 'table' as name, pg_relation_size(to_regclass('public.search_items')) as bytes
	union all select 'long texts', pg_relation_size(c.reltoastrelid) from pg_class c where c.oid = to_regclass('public.search_items')
	union all select i.indexrelid::regclass::text, pg_relation_size(i.indexrelid) from pg_index i where i.indrelid = to_regclass('public.search_items')) s`

func (d *drawnRun) check(ctx context.Context) error {
	line := map[string]any{"step": "check"}
	var sizes, settings string
	var items, documents, others, withoutKeys int64
	var policies, moved bool
	if err := d.pool.QueryRow(ctx, drawnSizes).Scan(&sizes); err != nil {
		return err
	}
	if err := d.pool.QueryRow(ctx, `select json_object_agg(name, setting || coalesce(' ' || unit, ''))::text from pg_settings where name in
		('server_version_num', 'shared_buffers', 'effective_cache_size', 'work_mem', 'max_worker_processes', 'max_parallel_workers', 'max_parallel_maintenance_workers', 'effective_io_concurrency', 'io_method')`).Scan(&settings); err != nil {
		return err
	}
	if err := d.pool.QueryRow(ctx, `select count(*), count(*) filter (where kind = 'document'), count(*) filter (where kind <> all(`+drawnKinds+`)), count(*) filter (where subject_project is null),
			(select coalesce(bool_or(row_security_active(c.oid)), false) from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and c.relrowsecurity), (select coalesce(bool_and(done), false) from public.moved_posts_copy) from public.search_items`).Scan(&items, &documents, &others, &withoutKeys, &policies, &moved); err != nil {
		return err
	}
	function, index, err := d.pairsThere(ctx)
	if err != nil {
		return err
	}
	line["bytes"], line["settings"], line["items"], line["documents"] = json.RawMessage(sizes), json.RawMessage(settings), items, documents
	line["pairs_function"], line["pairs_index"] = function, index
	line["items_of_kinds_no_search_reads"], line["items_without_access_keys"], line["row_security_applies"], line["messages_carried_into_comments"] = others, withoutKeys, policies, moved
	d.say(line)
	if policies {
		return errDrawnPolicies
	}
	return nil
}

var errDrawnPolicies = errors.New("row security applies to this login, which is not the owner of the tables")

func (d *drawnRun) pairsThere(ctx context.Context) (function, index bool, err error) {
	err = d.pool.QueryRow(ctx, `select to_regprocedure('public.search_word_pairs(tsvector)') is not null, to_regclass('public.search_items_word_pairs') is not null`).Scan(&function, &index)
	return function, index, err
}

var errDrawnIndexStands = errors.New("the index of word pairs stands before the first step")

// prepare makes what the joined server needs in the database and the early stop alone uses: the function
// of the pairs, which every search with a phrase calls, and the marks that let a worker ask the session rule.
func (d *drawnRun) prepare(ctx context.Context, t testing.TB) error {
	function, index, err := d.pairsThere(ctx)
	if err != nil {
		return err
	}
	if index {
		return errDrawnIndexStands
	}
	rows, err := d.pool.Query(ctx, `select p.oid::regprocedure::text from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where n.nspname = 'public' and p.proname in ('user_threads_login', 'session_clause_visible', 'session_content_visible', 'session_addressed_visible') and p.proparallel = 'u' order by 1`)
	if err != nil {
		return err
	}
	unmarked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var statements []string
	if !function {
		statements = append(statements, drawnPairsFunction)
	}
	if d.fault == "unmarked" {
		unmarked = nil
	}
	for _, name := range unmarked {
		statements = append(statements, "alter function "+name+" parallel safe")
	}
	d.state.Function, d.state.Marked = d.state.Function || !function, append(d.state.Marked, unmarked...)
	if err := d.keep("state.json", d.state); err != nil {
		return err
	}
	if err := d.write(ctx, statements...); err != nil {
		return err
	}
	without, err := d.kindsWithoutWorker(ctx, t)
	if err != nil {
		return err
	}
	d.say(map[string]any{"step": "prepare", "function_made": !function, "functions_marked_parallel_safe": len(unmarked), "kinds_without_a_worker": without})
	if len(without) > 0 {
		return errDrawnNoWorker
	}
	return nil
}

var errDrawnNoWorker = errors.New("PostgreSQL plans the lookup of a kind without a worker")

// kindsWithoutWorker names the kinds whose lookup gets no worker even where workers cost nothing, because
// the statement names a function that no worker may run.
func (d *drawnRun) kindsWithoutWorker(ctx context.Context, t testing.TB) ([]string, error) {
	without := []string{}
	parameters := d.parameters(t, drawnPhrase{Text: "access account"})
	err := d.read(ctx, 8, func(ctx context.Context, tx pgx.Tx) error {
		engine, err := searchkit.ReadSearchEngine(ctx, tx, *searchkit.SearchParametersTextForTest(&parameters))
		if err != nil {
			return err
		}
		for _, kind := range searchkit.SearchConditionKindsReadForTest {
			settings, statement, arguments := searchkit.SearchConditionOfKindForTest(parameters, engine, kind, 1001)
			for _, setting := range append(slices.Clip(settings), "set local max_parallel_workers_per_gather = 8", "set local parallel_setup_cost = 0", "set local parallel_tuple_cost = 0", "set local min_parallel_table_scan_size = 0", "set local min_parallel_index_scan_size = 0", "set local enable_bitmapscan = on", "set local enable_seqscan = off", "set local enable_indexscan = off") {
				if _, err := tx.Exec(ctx, setting); err != nil {
					return err
				}
			}
			rows, err := tx.Query(ctx, "explain "+statement, arguments...)
			if err != nil {
				return err
			}
			plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			if !strings.Contains(strings.Join(plan, "\n"), "Workers Planned: ") {
				without = append(without, searchkit.SearchIndexedKinds[kind])
			}
		}
		return nil
	})
	return without, err
}

// drawnKinds are the kinds that the server searches. A row of another kind, such as a message that was not
// carried into a comment, is found by no search, so the program counts none.
var drawnKinds = "'{" + strings.Join(searchkit.SearchIndexedKinds[:], ",") + "}'::text[]"

const drawnSample = `create temp table phrase_sample as select s.kind, s.search from public.search_items s tablesample system (%g) repeatable (7302) where s.kind = any(%s);
	create index on phrase_sample using gin (search) with (fastupdate = off); analyze phrase_sample`

// drawnCandidates takes runs of words from random places of random rows. Words that stand apart, by a stop
// word or by a word that is not of letters alone, get "the" between them, which keeps their distance. The
// pairs help a phrase only if each of its words stands in a listed pair with the word beside it.
const drawnCandidates = `create temp table phrase_candidates as
with chosen as (
  (select search from phrase_sample where kind = 'document' order by random() limit %[1]d)
  union all (select search from phrase_sample where kind <> 'document' order by random() limit %[1]d)),
numbered as (select row_number() over () as r, search from chosen),
words as (
  select n.r, w.lexeme, p.pos::int as pos from numbered n, unnest(n.search) w, unnest(w.positions) p(pos)
   where w.lexeme ~ '^[a-z]{2,20}$' and p.pos < 16000),
placed as (select r, lexeme, pos, row_number() over (partition by r order by pos, lexeme) as at, count(*) over (partition by r) as n from words),
starts as (
  select x.r, l.draw, l.words, 1 + floor(random() * x.n)::int as start
    from (select distinct r, n from placed) x cross join unnest($1::int[]) with ordinality l(words, draw)),
runs as (
  select s.r, s.draw, s.words, p.lexeme, p.at, p.pos - lag(p.pos) over (partition by s.r, s.draw order by p.at) as gap
    from starts s join placed p on p.r = s.r and p.at >= s.start and p.at < s.start + s.words),
texts as (
  select words, string_agg(repeat('the ', coalesce(gap, 1) - 1) || lexeme, ' ' order by at) as text, bool_or(gap > 1) as apart
    from runs group by r, draw, words having count(*) = words and coalesce(bool_and(gap between 1 and 3) filter (where gap is not null), true)),
parsed as (select distinct on (phraseto_tsquery('english', text)) words, text, apart, plainto_tsquery('english', text) as every, phraseto_tsquery('english', text) as phrase from texts)
select row_number() over () as id, p.*, c.pairs, 0::bigint as document_rows, 0::bigint as other_rows, 0::bigint as document_hits, 0::bigint as other_hits
  from parsed p cross join lateral (
    select coalesce(bool_and(coalesce(before, false) or coalesce(after, false)), false) as pairs
      from (select lag(beside) over (order by pos) as before, beside as after
              from (select q.pos, lead(q.pos) over beside_it = q.pos + 1 and cardinality(public.search_word_pairs((u.lexeme || ':1 ' || lead(u.lexeme) over beside_it || ':2')::tsvector)) > 0 as beside
                      from unnest(to_tsvector('english', p.text)) u, unnest(u.positions) q(pos) window beside_it as (order by q.pos)) b) w) c
 where (numnode(p.every) + 1) / 2 = p.words`

func (n drawnNumbers) scaled(by float64) drawnNumbers {
	return drawnNumbers{DocumentRows: n.DocumentRows * by, OtherRows: n.OtherRows * by, DocumentHits: n.DocumentHits * by, OtherHits: n.OtherHits * by}
}

// apartFrom is how far two sets of numbers, both as counts of the sample, stand from each other. The rows of
// documents count most, because their long texts take the most time.
func (n drawnNumbers) apartFrom(wanted drawnNumbers, documentsAlone, hits bool) float64 {
	far := func(a, b, soft float64) float64 { return math.Abs(math.Log((a + soft) / (b + soft))) }
	distance := 2 * far(n.DocumentRows, wanted.DocumentRows, 5)
	if !documentsAlone {
		distance += far(n.OtherRows, wanted.OtherRows, 5)
	}
	if hits {
		distance += 0.7 * far(n.DocumentHits, wanted.DocumentHits, 1)
		if !documentsAlone {
			distance += 0.7 * far(n.OtherHits, wanted.OtherHits, 1)
		}
	}
	return distance
}

type drawnCandidate struct {
	id    int64
	words int
	text  string
	apart bool
	pairs bool
	drawnNumbers
}

func (d *drawnRun) candidates(ctx context.Context) ([]drawnCandidate, error) {
	rows, err := d.pool.Query(ctx, `select id, words, text, apart, pairs, document_rows::float8, other_rows::float8, document_hits::float8, other_hits::float8 from phrase_candidates order by id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (c drawnCandidate, err error) {
		return c, row.Scan(&c.id, &c.words, &c.text, &c.apart, &c.pairs, &c.DocumentRows, &c.OtherRows, &c.DocumentHits, &c.OtherHits)
	})
}

func (d *drawnRun) draw(ctx context.Context, targets []drawnTarget) ([]drawnPhrase, error) {
	began := time.Now()
	lengths := []int{}
	for _, target := range targets {
		lengths = append(lengths, target.Words)
	}
	slices.Sort(lengths)
	every := slices.Compact(slices.Clone(lengths))
	for _, common := range []int{2, 2, 2, 3, 3, 3} {
		if slices.Contains(every, common) {
			every = append(every, common)
		}
	}
	if err := d.write(ctx, "drop table if exists pg_temp.phrase_candidates, pg_temp.phrase_sample", fmt.Sprintf(drawnSample, d.percent, drawnKinds)); err != nil {
		return nil, fmt.Errorf("sample: %w", err)
	}
	var sampled, items float64
	if err := d.pool.QueryRow(ctx, `select (select count(*) from phrase_sample)::float8, (select count(*) from public.search_items where kind = any(`+drawnKinds+`))::float8`).Scan(&sampled, &items); err != nil {
		return nil, err
	}
	part := sampled / max(items, 1)
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local statement_timeout = 0; set local work_mem = '512MB'; select setseed(0.7302)"); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(drawnCandidates, d.rows), every); err != nil {
		return nil, fmt.Errorf("candidates: %w", err)
	}
	if _, err := tx.Exec(ctx, `set local enable_seqscan = on; update phrase_candidates c set document_rows = x.documents, other_rows = x.others
		from (select c.id, n.* from phrase_candidates c cross join lateral (select count(*) filter (where s.kind = 'document') as documents, count(*) filter (where s.kind <> 'document') as others
			from phrase_sample s where s.search @@ c.every) n offset 0) x where x.id = c.id`); err != nil {
		return nil, fmt.Errorf("rows of the candidates: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	all, err := d.candidates(ctx)
	if err != nil {
		return nil, err
	}
	distance := func(target drawnTarget, c drawnCandidate, hits bool) float64 {
		far := c.apartFrom(target.scaled(d.times*part), target.Kinds == "document", hits)
		if c.pairs != target.Pairs {
			far += 3
		}
		return far
	}
	nearest := func(target drawnTarget, from []drawnCandidate, hits bool, taken map[int64]bool) []drawnCandidate {
		fit := slices.DeleteFunc(slices.Clone(from), func(c drawnCandidate) bool { return c.words != target.Words || taken[c.id] })
		slices.SortStableFunc(fit, func(a, b drawnCandidate) int {
			if distance(target, a, hits) < distance(target, b, hits) {
				return -1
			}
			return 1
		})
		return fit
	}
	look := map[int64]bool{}
	for _, target := range targets {
		for at, one := range nearest(target, all, false, nil) {
			if at == 25 {
				break
			}
			look[one.id] = true
		}
	}
	ids := []int64{}
	for id := range look {
		ids = append(ids, id)
	}
	if _, err := d.pool.Exec(ctx, `update phrase_candidates c set document_hits = x.documents, other_hits = x.others
		from (select c.id, n.* from phrase_candidates c cross join lateral (select count(*) filter (where s.kind = 'document') as documents, count(*) filter (where s.kind <> 'document') as others
			from phrase_sample s where s.search @@ c.every and s.search @@ c.phrase) n where c.id = any($1) offset 0) x where x.id = c.id`, ids); err != nil {
		return nil, fmt.Errorf("hits of the candidates: %w", err)
	}
	if all, err = d.candidates(ctx); err != nil {
		return nil, err
	}
	counted := slices.DeleteFunc(slices.Clone(all), func(c drawnCandidate) bool { return !look[c.id] })
	taken, phrases := map[int64]bool{}, []drawnPhrase{}
	d.say(map[string]any{"step": "draw", "ms": drawnMS(began), "items": items, "sampled": sampled, "times": d.times, "candidates": len(all), "candidates_with_hits_counted": len(counted)})
	for _, target := range targets {
		line := map[string]any{"step": "draw", "n": target.N, "words": target.Words, "kinds": target.Kinds, "wanted": target.scaled(d.times), "pairs_wanted": target.Pairs}
		if fit := nearest(target, counted, true, taken); len(fit) > 0 {
			taken[fit[0].id] = true
			phrases = append(phrases, drawnPhrase{N: target.N, Text: fit[0].text, Kinds: target.Kinds, Apart: fit[0].apart})
			line["drawn"], line["words_apart"], line["pairs_drawn"] = fit[0].scaled(1/part), fit[0].apart, fit[0].pairs
			line["distance"] = math.Round(100*distance(target, fit[0], true)) / 100
		} else {
			line["FAILED"] = "no candidate has as many words"
		}
		d.say(line)
	}
	return phrases, d.keep("phrases.json", phrases)
}

func (d *drawnRun) parameters(t testing.TB, phrase drawnPhrase) searchkit.SearchParameters {
	search := keywordListSearch{name: strconv.Itoa(phrase.N), fields: searchkit.SearchParametersFieldsForTest{Viewer: apitest.EveryProjectViewer, Text: `"` + phrase.Text + `"`, ConditionStops: true}}
	if phrase.Kinds != "" {
		search.kinds = strings.Split(phrase.Kinds, "+")
	}
	return search.parameters(t, oneList)
}

// load counts the rows and the hits of a phrase exactly. That reads each page that the phrase's lookup
// opens, so the reads after it find them in memory where the memory holds them.
func (d *drawnRun) load(ctx context.Context, phrase drawnPhrase, line map[string]any) error {
	tx, err := d.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local statement_timeout = '900s'; set local enable_seqscan = off; set local enable_bitmapscan = on; set local work_mem = '256MB'; set local jit = off;
		set local max_parallel_workers_per_gather = 8; set local parallel_setup_cost = 0; set local parallel_tuple_cost = 0; set local min_parallel_table_scan_size = '64kB'`); err != nil {
		return err
	}
	var exact drawnNumbers
	began := time.Now()
	err = tx.QueryRow(ctx, `select (count(*) filter (where s.kind = 'document'))::float8, (count(*) filter (where s.kind <> 'document'))::float8,
			(count(*) filter (where s.kind = 'document' and s.search @@ phraseto_tsquery('english', $1)))::float8, (count(*) filter (where s.kind <> 'document' and s.search @@ phraseto_tsquery('english', $1)))::float8
		from public.search_items s where s.search @@ plainto_tsquery('english', $1) and s.kind = any(`+drawnKinds+`) and ($2 = '' or s.kind = any(string_to_array($2, '+')))`, phrase.Text, phrase.Kinds).
		Scan(&exact.DocumentRows, &exact.OtherRows, &exact.DocumentHits, &exact.OtherHits)
	if err != nil {
		return err
	}
	line["load_ms"], line["exact"] = drawnMS(began), exact
	return nil
}

func (d *drawnRun) whole(ctx context.Context, workers int, parameters searchkit.SearchParameters) (list drawnList, ms float64, err error) {
	err = d.read(ctx, workers, func(ctx context.Context, tx pgx.Tx) error {
		began := time.Now()
		read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, d.bound)
		ms = drawnMS(began)
		if err == nil {
			list = drawnList{Rows: bm25BodyList(read), Total: *searchkit.SearchBM25ReadMatchedForTest(&read)}
		}
		return err
	})
	return list, ms, err
}

func (d *drawnRun) usesPairs(ctx context.Context, parameters searchkit.SearchParameters) (uses bool, err error) {
	err = d.read(ctx, 0, func(ctx context.Context, tx pgx.Tx) error {
		engine, err := searchkit.ReadSearchEngine(ctx, tx, *searchkit.SearchParametersTextForTest(&parameters))
		if err != nil {
			return err
		}
		_, statement, _, err := searchkit.SearchConditionMetWithPairsForTest(ctx, tx, parameters, engine, 1)
		uses = strings.Contains(statement, "search_word_pairs(s.search) &&")
		return err
	})
	return uses, err
}

func (d *drawnRun) workersLaunched(ctx context.Context) (launched int64) {
	_, _ = d.pool.Exec(ctx, `select pg_stat_force_next_flush()`)
	time.Sleep(1100 * time.Millisecond)
	if d.pool.QueryRow(ctx, `select parallel_workers_launched from pg_stat_database where datname = current_database()`).Scan(&launched) != nil {
		return -1
	}
	return launched
}

// measure times each drawn search: without a worker, and with at most one. The step "pairs" compares each
// list and total with those of the step "alone".
func (d *drawnRun) measure(ctx context.Context, t testing.TB, step string, phrases []drawnPhrase, lists map[int]drawnList) {
	for _, phrase := range phrases {
		if len(d.only) > 0 && !d.only[phrase.N] {
			continue
		}
		line := map[string]any{"step": step, "n": phrase.N, "kinds": phrase.Kinds, "words_apart": phrase.Apart}
		if time.Now().After(d.until) {
			line["NOT_REACHED"] = true
			d.say(line)
			continue
		}
		if err := d.timed(ctx, t, step, phrase, line, lists); err != nil {
			line["FAILED"] = drawnCode(err)
		}
		d.say(line)
	}
}

func (d *drawnRun) timed(ctx context.Context, t testing.TB, step string, phrase drawnPhrase, line map[string]any, lists map[int]drawnList) error {
	parameters := d.parameters(t, phrase)
	if err := d.load(ctx, phrase, line); err != nil {
		return err
	}
	uses, err := d.usesPairs(ctx, parameters)
	if err != nil {
		return err
	}
	line["pairs"] = uses
	before := d.workersLaunched(ctx)
	list, ms, err := d.whole(ctx, 0, parameters)
	line["ms"] = ms
	if err != nil {
		return err
	}
	line["listed"], line["total"] = len(list.Rows), list.Total
	between := d.workersLaunched(ctx)
	again, ms, err := d.whole(ctx, 1, parameters)
	line["one_worker_ms"] = ms
	if err != nil {
		return err
	}
	line["workers_launched"] = []int64{between - before, d.workersLaunched(ctx) - between}
	line["same_with_a_worker"] = drawnSame(again, list)
	if step == "alone" {
		lists[phrase.N] = list
		return d.keep("lists.json", lists)
	}
	if first, known := lists[phrase.N]; known {
		switch {
		case d.fault == "swap" && len(list.Rows) > 2:
			list.Rows[1], list.Rows[2] = list.Rows[2], list.Rows[1]
		case d.fault == "total" && list.Total != nil:
			list.Total = new(*list.Total + 1)
		}
		line["same_as_alone"] = drawnSame(list, first)
	}
	return nil
}

func drawnSame(a, b drawnList) bool {
	return slices.Equal(a.Rows, b.Rows) && (a.Total == nil) == (b.Total == nil) && (a.Total == nil || *a.Total == *b.Total)
}

func (d *drawnRun) build(ctx context.Context) error {
	d.state.Index = true
	if err := d.keep("state.json", d.state); err != nil {
		return err
	}
	began := time.Now()
	if err := d.write(ctx, fmt.Sprintf("set local maintenance_work_mem = '%s'; set local max_parallel_maintenance_workers = %d", d.memory, d.workers), strings.ReplaceAll(drawnPairsIndex, " concurrently", "")); err != nil {
		return err
	}
	ms := drawnMS(began)
	var bytes int64
	if err := d.pool.QueryRow(ctx, `select pg_relation_size(to_regclass('public.search_items_word_pairs'))`).Scan(&bytes); err != nil {
		return err
	}
	d.say(map[string]any{"step": "build", "ms": ms, "bytes": bytes, "workers_asked": d.workers, "maintenance_work_mem": d.memory})
	return nil
}

func (d *drawnRun) drop(ctx context.Context) error {
	statements := []string{}
	if d.state.Index {
		statements = append(statements, "drop index if exists public.search_items_word_pairs")
	}
	if d.state.Function {
		statements = append(statements, "drop function if exists public.search_word_pairs(tsvector)")
	}
	for _, name := range d.state.Marked {
		statements = append(statements, "alter function "+name+" parallel unsafe")
	}
	if err := d.write(ctx, statements...); err != nil {
		return err
	}
	function, index, err := d.pairsThere(ctx)
	if err != nil {
		return err
	}
	d.say(map[string]any{"step": "drop", "index_left": index, "function_left": function, "marks_taken_back": len(d.state.Marked)})
	d.state = drawnState{}
	return d.keep("state.json", d.state)
}

func (d *drawnRun) run(t *testing.T) {
	ctx := t.Context()
	stop := func(step string, err error) {
		d.say(map[string]any{"step": step, "STOPPED": drawnCode(err), "index_stood": errors.Is(err, errDrawnIndexStands), "no_worker": errors.Is(err, errDrawnNoWorker), "row_security": errors.Is(err, errDrawnPolicies)})
		t.Errorf("the step %s stopped: %v", step, err)
	}
	var targets []drawnTarget
	text, err := os.ReadFile(d.targets)
	if err == nil {
		err = json.Unmarshal(text, &targets)
	}
	if err != nil {
		stop("targets", err)
		return
	}
	d.kept("state.json", &d.state)
	phrases, lists := []drawnPhrase{}, map[int]drawnList{}
	d.kept("phrases.json", &phrases)
	d.kept("lists.json", &lists)
	if slices.Contains(d.steps, "drop") {
		defer func() {
			if err := d.drop(context.WithoutCancel(ctx)); err != nil {
				stop("drop", err)
			}
			d.say(map[string]any{"ended": true})
		}()
	} else {
		defer d.say(map[string]any{"ended": true})
	}
	for _, step := range d.steps {
		var err error
		switch step {
		case "check":
			err = d.check(ctx)
		case "prepare":
			err = d.prepare(ctx, t)
		case "draw":
			phrases, err = d.draw(ctx, targets)
		case "build":
			err = d.build(ctx)
		case "alone", "pairs":
			if len(phrases) == 0 {
				err = errors.New("no phrase is drawn")
			}
			d.measure(ctx, t, step, phrases, lists)
		case "drop":
		default:
			err = errors.New("no such step")
		}
		if err != nil {
			stop(step, err)
			return
		}
	}
}

// TestDrawnPhrases is the program. Without DRAWN_DSN it does nothing.
func TestDrawnPhrases(t *testing.T) {
	env := func(name, fallback string) string {
		if value := os.Getenv(name); value != "" {
			return value
		}
		return fallback
	}
	dsn := os.Getenv("DRAWN_DSN")
	if dsn == "" {
		t.Skip("DRAWN_DSN names no database")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("DRAWN_DSN cannot be read")
	}
	config.MaxConns, config.MinConns = 1, 1
	config.MaxConnLifetime, config.MaxConnIdleTime = 24*time.Hour, 24*time.Hour
	config.ConnConfig.RuntimeParams["search_path"] = "public"
	config.ConnConfig.RuntimeParams["application_name"] = "drawn-phrases"
	config.ConnConfig.RuntimeParams["statement_timeout"] = "3600000"
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal("no connection")
	}
	defer pool.Close()
	number := func(name, fallback string) float64 {
		value, err := strconv.ParseFloat(env(name, fallback), 64)
		if err != nil || value <= 0 {
			t.Fatalf("%s is no number above 0", name)
		}
		return value
	}
	memory := env("MAINTENANCE_MEMORY", "4GB")
	if !regexp.MustCompile(`^[0-9]+(MB|GB)$`).MatchString(memory) {
		t.Fatal("MAINTENANCE_MEMORY cannot be read")
	}
	only := map[int]bool{}
	for _, n := range strings.Split(os.Getenv("ONLY"), ",") {
		if number, err := strconv.Atoi(n); err == nil {
			only[number] = true
		}
	}
	run := &drawnRun{pool: pool, out: os.Getenv("OUT"), stay: os.Getenv("STAY_DIR"), targets: os.Getenv("TARGETS"), times: number("TIMES", "10"), percent: number("SAMPLE_PERCENT", "1"),
		rows: int(number("DRAWN_ROWS", "3000")), until: time.Now().Add(time.Duration(number("MINUTES", "120") * float64(time.Minute))), bound: time.Duration(number("BOUND_SECONDS", "180") * float64(time.Second)),
		memory: memory, workers: int(number("BUILD_WORKERS", "8")), steps: strings.Split(env("STEPS", "check,prepare,draw,alone,build,pairs,drop"), ","), only: only, fault: os.Getenv("FAULT")}
	run.run(t)
}

var drawnCommonWords = []string{"access", "account", "add", "address", "agent", "answer", "build", "change", "check", "client", "code", "comment", "commit", "data", "default", "error", "event", "field", "file", "function", "index", "issue", "key", "line", "list", "message", "name", "number", "page", "project", "read", "request", "result", "return", "row", "run", "search", "server", "state", "table", "test", "text", "time", "token", "type", "user", "value", "version", "word", "write"}

var drawnOtherWords = []string{"aurora", "tidewater", "zephyrine", "of"}

// TestDrawnPhrasesProof starts the program as a process of its own, from an empty directory and with no
// setting of the tests, on a made-up database whose whole table is the sample. So each number that the
// draw tells must be the exact one, and every list must be the same with the pairs and without them.
func TestDrawnPhrasesProof(t *testing.T) {
	draw := rand.New(rand.NewPCG(7302, 50))
	var rows []keywordRow
	for kind, count := range map[string]int{"issue": 200, "ask": 150, "comment": 1800, "document": 1200} {
		for at := range count {
			words := make([]string, 12+draw.IntN(60))
			for i := range words {
				if words[i] = drawnCommonWords[int(float64(len(drawnCommonWords))*math.Pow(draw.Float64(), 1.6))]; draw.IntN(4) == 0 {
					words[i] = drawnOtherWords[draw.IntN(len(drawnOtherWords))]
				}
			}
			rows = append(rows, keywordRow{kind: kind, project: "HOME", text: strings.Join(words, " "), at: keywordRowsEpoch.Add(time.Duration(at) * time.Minute)})
		}
	}
	database := newKeywordListWorld(t, rows, "HOME")
	ctx := t.Context()
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	address, err := url.Parse(os.Getenv("DISPATCH_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("DISPATCH_TEST_DATABASE_URL cannot be read")
	}
	address.Path = "/" + name
	before, err := pgx.Connect(ctx, address.String())
	if err != nil {
		t.Fatal("no connection to the made-up database")
	}
	defer before.Close(context.WithoutCancel(ctx))
	for _, statement := range []string{"drop index if exists public.search_items_word_pairs", "drop function if exists public.search_word_pairs(tsvector)", "alter function public.user_threads_login(text) parallel unsafe",
		"alter function public.session_clause_visible(text, jsonb, boolean) parallel unsafe", "alter function public.session_content_visible(text, jsonb) parallel unsafe", "alter function public.session_addressed_visible(text, jsonb) parallel unsafe", "set session_replication_role = replica",
		"update public.search_items set subject_project = null, owner = null, parties = null, target_project_keys = null, target_owner_required = null, target_parties = null, copied_project_keys = null, copied_owner_required = null, copied_parties = null where written_at < (select percentile_disc(0.7) within group (order by written_at) from public.search_items)",
		"insert into public.search_items (kind, id, project_key, written_at, node_kind, node_id, text, search) select 'message', 'old' || n, 'HOME', now(), 'message', 'old' || n, 'access account', to_tsvector('english', 'access account change check') from generate_series(1, 40) n",
		"set session_replication_role = origin", "vacuum (analyze) public.search_items"} {
		if _, err := before.Exec(ctx, statement); err != nil {
			t.Fatalf("make a database before both changes: %v", err)
		}
	}
	targets := []drawnTarget{
		{N: 1, Words: 2, Requests: 1, Pairs: true, drawnNumbers: drawnNumbers{DocumentRows: 500, OtherRows: 800, DocumentHits: 60, OtherHits: 90}},
		{N: 2, Words: 2, Requests: 1, Kinds: "document", Pairs: true, drawnNumbers: drawnNumbers{DocumentRows: 300, DocumentHits: 20}},
		{N: 3, Words: 3, Requests: 2, drawnNumbers: drawnNumbers{DocumentRows: 150, OtherRows: 250, DocumentHits: 2, OtherHits: 2}},
		{N: 5, Words: 3, Requests: 1, Pairs: true, drawnNumbers: drawnNumbers{DocumentRows: 150, OtherRows: 250, DocumentHits: 2, OtherHits: 2}},
		{N: 4, Words: 2, Requests: 1, drawnNumbers: drawnNumbers{DocumentRows: 120, OtherRows: 200, DocumentHits: 4, OtherHits: 6}},
	}
	folder := t.TempDir()
	text, _ := json.Marshal(targets)
	if err := os.WriteFile(filepath.Join(folder, "targets.json"), text, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []string{"", "swap", "total", "unmarked"} {
		stay, out := t.TempDir(), filepath.Join(folder, "run"+fault+".jsonl")
		program := exec.CommandContext(ctx, os.Args[0], "-test.run", "^TestDrawnPhrases$", "-test.count", "1", "-test.timeout", "0")
		program.Dir = t.TempDir()
		program.Env = []string{"DRAWN_DSN=" + address.String(), "OUT=" + out, "STAY_DIR=" + stay, "TARGETS=" + filepath.Join(folder, "targets.json"), "TIMES=1", "SAMPLE_PERCENT=100", "DRAWN_ROWS=400", "MAINTENANCE_MEMORY=64MB", "BUILD_WORKERS=2", "FAULT=" + fault}
		said, err := program.CombinedOutput()
		if fault == "unmarked" {
			written, _ := os.ReadFile(out)
			t.Logf("fault %q: %s", fault, written)
			if err == nil || !strings.Contains(string(written), `"no_worker":true`) || !strings.Contains(string(written), `"function_left":false`) {
				t.Errorf("without the marks the program must stop before it measures, and take its changes back: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("fault %q: the program ended with %v: %s", fault, err, said)
		}
		written, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		helped := map[float64]any{}
		drawn, same, sameWithWorker, measured, paired, launched, dropped := map[float64]string{}, 0, 0, 0, 0, 0.0, false
		for _, line := range strings.Split(strings.TrimSpace(string(written)), "\n") {
			t.Logf("fault %q: %s", fault, line)
			var told map[string]any
			if err := json.Unmarshal([]byte(line), &told); err != nil {
				t.Fatal(err)
			}
			if told["FAILED"] != nil || told["STOPPED"] != nil || told["NOT_REACHED"] != nil {
				t.Errorf("fault %q: a step failed: %s", fault, line)
			}
			n, _ := told["n"].(float64)
			switch told["step"] {
			case "check":
				if told["items_of_kinds_no_search_reads"] != 40.0 || told["items_without_access_keys"] == 0.0 || told["row_security_applies"] != false || told["messages_carried_into_comments"] != true {
					t.Errorf("the check does not see the 40 rows of messages, the rows without access keys, the owner's login or the carried messages: %s", line)
				}
			case "draw":
				if n > 0 {
					numbers, _ := told["drawn"].(map[string]any)
					if told["kinds"] == "document" {
						numbers["other_rows"], numbers["other_hits"] = 0.0, 0.0
					}
					drawn[n], helped[n] = fmt.Sprint(numbers), told["pairs_drawn"]
					if distance, _ := told["distance"].(float64); distance > 2.5 {
						t.Errorf("the phrase of %v stands %v from its numbers: %s", n, distance, line)
					}
				}
			case "alone", "pairs":
				measured++
				if got := fmt.Sprint(told["exact"]); got != drawn[n] {
					t.Errorf("search %v has %s, and the draw told %s", n, got, drawn[n])
				}
				if told["same_with_a_worker"] == true {
					sameWithWorker++
				}
				if told["step"] == "pairs" {
					if told["same_as_alone"] == true {
						same++
					}
					if told["pairs"] == true {
						paired++
					}
					if told["pairs"] != helped[n] {
						t.Errorf("the draw says of search %v that the pairs help it: %v, and it uses them: %v", n, helped[n], told["pairs"])
					}
				} else if told["pairs"] == true {
					t.Errorf("a search used the pairs before the index stood: %s", line)
				}
				if workers, _ := told["workers_launched"].([]any); len(workers) == 2 {
					launched += workers[1].(float64)
					if workers[0] != 0.0 {
						t.Errorf("a read without a worker had one: %s", line)
					}
				}
			case "drop":
				dropped = told["index_left"] == false && told["function_left"] == false && told["marks_taken_back"] == 4.0
			}
		}
		want := len(targets)
		if fault != "" {
			want = 0
		}
		if same != want || sameWithWorker != 2*len(targets) || measured != 2*len(targets) || paired != 3 || launched == 0 || !dropped {
			t.Errorf("fault %q: %d of %d are the same with the pairs, want %d; %d of %d with a worker; %d use the pairs; %v workers started; all taken back: %v", fault, same, len(targets), want, sameWithWorker, measured, paired, launched, dropped)
		}
		if launched == 0 {
			var why string
			err := before.QueryRow(ctx, `select json_build_object('asked', d.parallel_workers_to_launch, 'started', d.parallel_workers_launched, 'rows', c.reltuples, 'pages', c.relpages)::text
				from pg_stat_database d, pg_class c where d.datname = current_database() and c.oid = 'public.search_items'::regclass`).Scan(&why)
			t.Logf("fault %q: no worker started: %s %v", fault, why, err)
		}
		for _, word := range slices.Concat([]string{"HOME"}, drawnCommonWords, drawnOtherWords[:3]) {
			for _, line := range strings.Split(string(written), "\n") {
				if regexp.MustCompile(`"step":"(draw|alone|pairs)"`).MatchString(line) && regexp.MustCompile(`\b`+word+`\b`).MatchString(strings.NewReplacer(`"words"`, "", `"kinds"`, "").Replace(line)) {
					t.Errorf("fault %q: a line holds the word %q", fault, word)
				}
			}
		}
	}
}

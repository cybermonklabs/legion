package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// drainClock keeps the longest statement since its last reset.
type drainClock struct {
	inner   pgx.QueryTracer
	mu      sync.Mutex
	longest time.Duration
	sql     string
}

type drainClockKey struct{}
type drainClockStart struct {
	at  time.Time
	sql string
}

func (c *drainClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.inner != nil {
		ctx = c.inner.TraceQueryStart(ctx, conn, data)
	}
	return context.WithValue(ctx, drainClockKey{}, drainClockStart{time.Now(), data.SQL})
}

func (c *drainClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if start, ok := ctx.Value(drainClockKey{}).(drainClockStart); ok {
		took := time.Since(start.at)
		c.mu.Lock()
		if took > c.longest {
			c.longest, c.sql = took, strings.Join(strings.Fields(start.sql), " ")
		}
		c.mu.Unlock()
	}
	if c.inner != nil {
		c.inner.TraceQueryEnd(ctx, conn, data)
	}
}

func (c *drainClock) take() (time.Duration, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	longest, sql := c.longest, c.sql
	c.longest, c.sql = 0, ""
	if len(sql) > 60 {
		sql = sql[:60]
	}
	return longest, sql
}

func drainRecord(t *testing.T, kind string, fields map[string]any) {
	t.Helper()
	fields["record"] = kind
	line, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("DRAIN_MEASUREMENT %s\n", line)
}

// longRowWords is, in 61 even steps from the most common word to the rarest, how many of the seed's 500 longest
// rows hold a word, over their 21,503 different words. longRowBytes is their text's bytes in 21 even steps.
var (
	longRowWords = []float64{500, 500, 500, 500, 498, 496, 490, 484, 476, 466, 456, 446, 436, 426, 416, 406, 394, 386, 376, 368, 360, 350, 342, 334, 328, 320, 312, 306, 298, 292, 286, 280, 276, 270, 266, 260, 256, 250, 246, 242, 238, 232, 230, 226, 222, 218, 214, 212, 208, 204, 200, 196, 192, 188, 182, 174, 5, 2, 2, 2, 1}
	longRowBytes = []float64{675958, 661086, 644445, 628833, 607740, 590810, 572749, 555970, 537430, 515283, 489155, 469180, 453022, 435443, 410979, 385124, 370850, 353284, 335475, 322605, 303967}
)

const longRowVocabulary = 21503

func drainStep(steps []float64, at, of int) float64 {
	x := float64(at) * float64(len(steps)-1) / float64(max(of-1, 1))
	i := min(int(x), len(steps)-2)
	return steps[i] + (steps[i+1]-steps[i])*(x-float64(i))
}

func drainWord(n, syllables int) string {
	const consonants, vowels = "bdfgklmnprtvz", "aou"
	word := make([]byte, 0, 2*syllables+1)
	for range syllables {
		word = append(word, consonants[n%13], vowels[n/13%3])
		n /= 39
	}
	return string(append(word, 'b'))
}

// seedLongRows writes rows documents with the sizes of the seed's 500 longest rows into one project, and into
// another 400 documents of 1,500 words from 300,000, and has the worker write their items.
func seedLongRows(t *testing.T, s *Store, rows int) {
	t.Helper()
	random := rand.New(rand.NewPCG(7302, 500))
	seedSearchItemsExec(t, s, "the walk's record", `insert into search_items_fill default values on conflict do nothing`)
	seedSearchItemsExec(t, s, "the two projects", `insert into projects (key, name, default_assignee) values ('LONGA', 'Long', 'alice@d.example'), ('LONGB', 'Other', 'alice@d.example')`)
	document := func(project string, n int, text string) {
		id := seedSearchItemsRow(t, s, "a document", `insert into artifacts (project_key, slug, name, kind, created_by) values ($1, $2, $2, 'doc', $3) returning id::text`,
			project, fmt.Sprintf("measure-%d", n), searchItemsAlice)
		seedSearchItemsVersion(t, s, id, 1, text)
	}
	for row := range rows {
		var words []string
		for n := range longRowVocabulary {
			if random.Float64()*500 < drainStep(longRowWords, n, longRowVocabulary) {
				words = append(words, drainWord(n, 3))
			}
		}
		text := strings.Join(words, " ")
		var more strings.Builder
		for size := int(drainStep(longRowBytes, row, rows)); len(text)+more.Len() < size; {
			more.WriteString(" ")
			more.WriteString(words[random.IntN(len(words))])
		}
		document("LONGA", row, text+more.String())
	}
	for row := range 400 {
		words := make([]string, 1500)
		for i := range words {
			words[i] = drainWord(random.IntN(300000), 4)
		}
		document("LONGB", row, strings.Join(words, " "))
	}
	for {
		tx, err := s.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), `set local statement_timeout = 0`); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		taken, err := DrainSearchItemsQueueIn(context.Background(), tx, versions.HeadForm)
		drainRecord(t, "seeding batch, no limit", map[string]any{"taken": taken, "batch_s": time.Since(started).Seconds()})
		if err == nil {
			err = tx.Commit(context.Background())
		}
		if err != nil {
			t.Fatalf("write the long rows' items: %v", err)
		}
		if taken == 0 {
			break
		}
	}
	seedSearchItemsExec(t, s, "fresh statistics", `analyze`)
}

func TestMeasureAFullWorkerBatchWithTheWordCountTriggers(t *testing.T) {
	ctx := context.Background()
	url, rows := os.Getenv("DRAIN_MEASURE_DATABASE_URL"), SearchItemsQueueBatch
	if given := os.Getenv("DRAIN_MEASURE_ROWS"); given != "" {
		parsed, err := strconv.Atoi(given)
		if err != nil {
			t.Fatal(err)
		}
		rows = parsed
	}
	var opened *Store
	switch {
	case url != "":
		first, err := Open(ctx, url)
		if err != nil {
			t.Fatalf("open the seed: %v", err)
		}
		withTestDeadline(t, first)
		started := time.Now()
		if err := first.Migrate(ctx); err != nil {
			t.Fatalf("migrate the seed to this head: %v", err)
		}
		migrated := time.Since(started)
		started = time.Now()
		built, err := first.BuildSearchIndexes(ctx)
		drainRecord(t, "migrated", map[string]any{"migrate_s": migrated.Seconds(), "indexes_s": time.Since(started).Seconds(), "built": fmt.Sprint(built), "index_error": fmt.Sprint(err)})
		if err != nil {
			t.Fatalf("build the search indexes: %v", err)
		}
		first.Pool.Close()
		if opened, err = Open(ctx, url); err != nil {
			t.Fatalf("open the seed again: %v", err)
		}
	default:
		t.Skip("DRAIN_MEASURE_DATABASE_URL names no seed")
	}
	if given := os.Getenv("DRAIN_MEASURE_LONG_ROWS"); given != "" {
		long, err := strconv.Atoi(given)
		if err != nil {
			t.Fatal(err)
		}
		seedLongRows(t, opened, long)
	} else if os.Getenv("DRAIN_MEASURE_REHEARSE") != "" {
		seedSearchItemsToWalk(t, opened)
		seedWordCountProjects(t, opened, "WORDM")
		if _, err := opened.FillSearchItems(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := opened.Pool.Exec(ctx, `insert into search_word_projects (project_key) values ('WORDM') on conflict do nothing;
			update search_word_projects set listed = true, items = 0, cursor_kind = '', cursor_id = ''; truncate search_word_counts`); err != nil {
			t.Fatal(err)
		}
	}
	var indexes string
	var invalid int
	if err := opened.Pool.QueryRow(ctx, `select string_agg(c.relname, ' ' order by c.relname), count(*) filter (where not i.indisvalid or not i.indisready)
		from pg_index i join pg_class c on c.oid = i.indexrelid where i.indrelid = 'public.search_items'::regclass`).Scan(&indexes, &invalid); err != nil {
		t.Fatal(err)
	}
	drainRecord(t, "indexes", map[string]any{"search_items": indexes, "count": len(strings.Fields(indexes)), "invalid": invalid})
	if invalid != 0 {
		t.Fatalf("%d indexes of search_items are not valid", invalid)
	}
	clock := &drainClock{}
	config := opened.Pool.Config()
	clock.inner = config.ConnConfig.Tracer
	config.ConnConfig.Tracer = clock
	config.MinConns, config.MinIdleConns = 0, 0
	config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(RoleStatementTimeout.Milliseconds(), 10)
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	database := &Store{Pool: NewPool(pool)}

	var timeout, jit string
	if err := database.Pool.QueryRow(ctx, `select current_setting('statement_timeout'), current_setting('jit')`).Scan(&timeout, &jit); err != nil {
		t.Fatal(err)
	}
	// unbound runs setup and checks, which no server runs, with no statement_timeout.
	unbound := func(what string, run func(tx pgx.Tx) error) time.Duration {
		t.Helper()
		started := time.Now()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `set local statement_timeout = 0; set local work_mem = '512MB'`); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := run(tx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return time.Since(started)
	}

	started, size, batches, counted := time.Now(), 1, 0, int64(0)
	for {
		batch, err := database.fillSearchWordCountsBatch(ctx, size)
		if err != nil {
			t.Fatalf("walk batch %d of %d rows: %v", batches, size, err)
		}
		batches, counted = batches+1, counted+batch.counted
		if batch.finished {
			break
		}
		size = NextTimedBatch(batch.size, 20000, batch.held, 4*time.Second, false)
	}
	var listed, projects, words, items, relists int64
	if err := database.Pool.QueryRow(ctx, `select count(*) filter (where listed), count(*), coalesce(sum(items),0), coalesce(sum(relists),0),
		(select count(*) from search_word_counts) from search_word_projects`).Scan(&listed, &projects, &items, &relists, &words); err != nil {
		t.Fatal(err)
	}
	drainRecord(t, "counts complete", map[string]any{"walk_s": time.Since(started).Seconds(), "batches": batches, "rows": counted,
		"projects": projects, "listed": listed, "items": items, "words": words, "statement_timeout": timeout, "jit": jit})
	if listed != 0 {
		t.Fatalf("%d projects are still listed", listed)
	}

	unbound("pick the rows", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `create table drain_measure_rows as
			select kind, id, project_key, search, text, pg_catalog.length(search) as words, octet_length(text) as bytes
			  from search_items where project_key is not null order by pg_catalog.length(search) desc, kind, id limit `+strconv.Itoa(2*rows))
		return err
	})
	enqueue := func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from search_items_queue; insert into search_items_queue (kind, item_id) select kind, id from drain_measure_rows order by kind, id`)
		return err
	}
	// The rows' sources, as this head reads them, are the state every measured batch ends in.
	unbound("bring the rows to their sources", func(tx pgx.Tx) error {
		if err := enqueue(tx); err != nil {
			return err
		}
		for {
			taken, err := DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm)
			if err != nil {
				return err
			}
			if taken == 0 {
				break
			}
		}
		_, err := tx.Exec(ctx, `delete from drain_measure_rows r where not exists (select from search_items s where s.kind = r.kind and s.id = r.id and s.project_key is not null);
			update drain_measure_rows r set project_key = s.project_key, search = s.search, text = s.text,
			words = pg_catalog.length(s.search), bytes = octet_length(s.text) from search_items s where s.kind = r.kind and s.id = r.id;
			delete from drain_measure_rows where (kind, id) not in (select kind, id from drain_measure_rows order by words desc, kind, id limit `+strconv.Itoa(rows)+`)`)
		return err
	})
	var kept, noProject int
	var least, median, most, bytesMedian, bytesMost int64
	var kinds, perProject string
	unbound("describe the rows", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(s.id), count(*) filter (where r.project_key is null), min(r.words), percentile_disc(0.5) within group (order by r.words), max(r.words),
			percentile_disc(0.5) within group (order by r.bytes), max(r.bytes),
			(select string_agg(kind || ' ' || n, ', ' order by kind) from (select kind, count(*) n from drain_measure_rows group by kind) k),
			(select string_agg(project_key || ' ' || n, ', ' order by n desc) from (select project_key, count(*) n from drain_measure_rows group by project_key) k)
			from drain_measure_rows r left join search_items s using (kind, id)`).Scan(&kept, &noProject, &least, &median, &most, &bytesMedian, &bytesMost, &kinds, &perProject)
	})
	drainRecord(t, "rows", map[string]any{"rows": rows, "in_search_items": kept, "no_project": noProject, "words_least": least, "words_median": median, "words_most": most,
		"text_bytes_median": bytesMedian, "text_bytes_most": bytesMost, "kinds": kinds, "projects": perProject})
	if kept != rows || noProject != 0 {
		t.Fatalf("%d of %d rows have a source and %d have no project", kept, rows, noProject)
	}

	setups := []struct{ name, sql string }{
		{"every word changed", `update search_items s set text = 'zq ' || s.text,
			search = array_to_tsvector(array(select distinct 'zq' || left(w, 500) from unnest(tsvector_to_array(s.search)) as w))
			from drain_measure_rows r where s.kind = r.kind and s.id = r.id`},
		{"moved to another project", `with p as (select project_key, row_number() over (order by items desc, project_key) as n from search_word_projects)
			update search_items s set project_key = (select project_key from p where p.project_key <> r.project_key order by n limit 1)
			from drain_measure_rows r where s.kind = r.kind and s.id = r.id`},
		{"one word changed", `update search_items s set text = 'zqedited ' || s.text, search = s.search || array_to_tsvector(array['zqedited'])
			from drain_measure_rows r where s.kind = r.kind and s.id = r.id`},
	}
	repeats := 3
	if os.Getenv("DRAIN_MEASURE_LONG_ROWS") != "" {
		repeats = 1
	}
	measure := func(triggers string) {
		for repeat := 1; repeat <= repeats; repeat++ {
			for _, setup := range setups {
				var changed, homeless int64
				unbound("set up: "+setup.name, func(tx pgx.Tx) error {
					tag, err := tx.Exec(ctx, setup.sql)
					changed = tag.RowsAffected()
					if err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, `select count(*) from search_items s join drain_measure_rows r using (kind, id) where s.project_key is null`).Scan(&homeless); err != nil {
						return err
					}
					return enqueue(tx)
				})
				clock.take()
				started := time.Now()
				taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
				took := time.Since(started)
				longest, sql := clock.take()
				record := map[string]any{"triggers": triggers, "change": setup.name, "repeat": repeat, "set_up_rows": changed, "without_a_project": homeless, "taken": taken,
					"batch_s": took.Seconds(), "longest_statement_s": longest.Seconds(), "longest_statement": sql}
				if err != nil {
					record["error"] = err.Error()
					record["without_timeout_s"] = unbound("the same batch with no timeout", func(tx pgx.Tx) error {
						_, err := DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm)
						return err
					}).Seconds()
				}
				var wrong, left int
				unbound("check the batch", func(tx pgx.Tx) error {
					return tx.QueryRow(ctx, `select count(*) filter (where s.search is distinct from r.search or s.project_key is distinct from r.project_key or s.text is distinct from r.text),
						(select count(*) from search_items_queue) from drain_measure_rows r left join search_items s using (kind, id)`).Scan(&wrong, &left)
				})
				record["rows_not_at_their_source"], record["queue_left"] = wrong, left
				drainRecord(t, "batch", record)
				if wrong != 0 || left != 0 || homeless != 0 || changed != int64(rows) || err == nil && taken != rows {
					t.Fatalf("the batch did not apply the whole change: %v", record)
				}
			}
		}
	}
	measure("enabled")
	var differ, after int64
	took := unbound("compare the counts with their rows", func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select count(*) filter (where r.n is distinct from c.items), (select count(*) from search_word_projects where listed or relists > 0)
			from (select s.project_key, w.word, count(*) as n from search_items s cross join lateral unnest(tsvector_to_array(s.search)) as w (word)
			       where s.project_key is not null group by 1, 2) r
			full join search_word_counts c on c.project_key = r.project_key and c.word = r.word`).Scan(&differ, &after)
	})
	drainRecord(t, "counts checked", map[string]any{"counts_that_differ": differ, "projects_listed_or_relisted": after, "took_s": took.Seconds()})
	if differ != 0 || after != 0 {
		t.Errorf("%d counts differ from their rows, %d projects are listed or relisted", differ, after)
	}
	for _, trigger := range []string{"insert", "update", "delete"} {
		if _, err := database.Pool.Exec(ctx, `alter table search_items disable trigger search_items_word_counts_`+trigger); err != nil {
			t.Fatal(err)
		}
	}
	measure("disabled")
}

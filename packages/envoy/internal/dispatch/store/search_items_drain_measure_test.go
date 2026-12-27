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

type drainedBatch struct {
	began time.Time
	rows  int64
	held  time.Duration
	ended bool
}

// batchClock reads each batch from its statements: it begins with the delete from the queue and ends with its commit or rollback.
type batchClock struct {
	inner   pgx.QueryTracer
	mu      sync.Mutex
	batches []drainedBatch
}

type batchClockKey struct{}

func (c *batchClock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if c.inner != nil {
		ctx = c.inner.TraceQueryStart(ctx, conn, data)
	}
	if data.SQL == drainSearchItemsQueueQuery {
		c.mu.Lock()
		c.batches = append(c.batches, drainedBatch{began: time.Now()})
		c.mu.Unlock()
	}
	return context.WithValue(ctx, batchClockKey{}, data.SQL)
}

func (c *batchClock) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(batchClockKey{}).(string)
	c.mu.Lock()
	if n := len(c.batches); n > 0 {
		switch last := &c.batches[n-1]; {
		case sql == drainSearchItemsQueueQuery:
			last.rows = data.CommandTag.RowsAffected()
		case (sql == "commit" || sql == "rollback") && last.held == 0:
			last.held, last.ended = time.Since(last.began), sql == "rollback"
		}
	}
	c.mu.Unlock()
	if c.inner != nil {
		c.inner.TraceQueryEnd(ctx, conn, data)
	}
}

func (c *batchClock) take() []drainedBatch {
	c.mu.Lock()
	defer c.mu.Unlock()
	batches := c.batches
	c.batches = nil
	return batches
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
	seedSearchItemsExec(t, s, "fresh statistics", `analyze`)
}

// TestMeasureTheDrainOfTheLongestRows drains, under the role's own statement_timeout, 500 documents of the seed's longest
// sizes: inserted in a new process, changed while the size stands at the most from short rows, and moved.
func TestMeasureTheDrainOfTheLongestRows(t *testing.T) {
	ctx := context.Background()
	url := os.Getenv("DRAIN_MEASURE_DATABASE_URL")
	if url == "" {
		t.Skip("DRAIN_MEASURE_DATABASE_URL names no database")
	}
	rows, err := strconv.Atoi(os.Getenv("DRAIN_MEASURE_LONG_ROWS"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	withTestDeadline(t, first)
	if err := first.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if built, err := first.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("built %v: %v", built, err)
	}
	clock := &batchClock{}
	sessions := func(limit time.Duration, traced bool) *Store {
		config := first.Pool.Config()
		config.MinConns, config.MinIdleConns = 0, 0
		config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(limit.Milliseconds(), 10)
		if traced {
			clock.inner, config.ConnConfig.Tracer = config.ConnConfig.Tracer, clock
		}
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return &Store{Pool: NewPool(pool)}
	}
	setup, worker := sessions(0, false), sessions(RoleStatementTimeout, true)
	first.Pool.Close()
	drain := func(what, triggers string, want int) {
		t.Helper()
		var limit string
		if err := worker.Pool.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&limit); err != nil {
			t.Fatal(err)
		}
		var queued int
		if err := setup.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		clock.take()
		size, started := worker.searchItemsQueueRows.Load(), time.Now()
		drained, err := worker.DrainSearchItemsQueue(ctx, versions.HeadForm)
		whole := time.Since(started)
		var sizes []string
		var longest, longestDone time.Duration
		cut := 0
		batches := clock.take()
		for _, batch := range batches {
			sizes = append(sizes, fmt.Sprintf("%d:%.2f", batch.rows, batch.held.Seconds()))
			longest = max(longest, batch.held)
			if batch.ended {
				cut++
			} else {
				longestDone = max(longestDone, batch.held)
			}
		}
		var differ, listed int64
		if triggers == "enabled" {
			if err := setup.Pool.QueryRow(ctx, `select count(*) filter (where r.n is distinct from c.items), (select count(*) from search_word_projects where listed or relists > 0)
				from (select s.project_key, w.word, count(*) as n from search_items s cross join lateral unnest(tsvector_to_array(s.search)) as w (word) where s.project_key is not null group by 1, 2) r
				full join search_word_counts c on c.project_key = r.project_key and c.word = r.word`).Scan(&differ, &listed); err != nil {
				t.Fatal(err)
			}
		}
		drainRecord(t, "drain", map[string]any{"what": what, "triggers": triggers, "limit": limit, "queued": queued, "drained": drained, "error": fmt.Sprint(err), "size_before": size,
			"size_after": worker.searchItemsQueueRows.Load(), "batches": len(batches), "ended_by_the_limit": cut, "longest_s": longest.Seconds(), "longest_written_s": longestDone.Seconds(),
			"whole_s": whole.Seconds(), "rows_and_seconds": strings.Join(sizes, " "), "counts_that_differ": differ, "projects_listed": listed})
		if err != nil || drained != queued || queued < want || differ != 0 || listed != 0 {
			t.Fatalf("%s: drained %d of %d rows (%v); %d counts differ, %d projects are listed", what, drained, queued, err, differ, listed)
		}
	}
	seedLongRows(t, setup, rows)
	seedSearchItemsExec(t, setup, "the walk's list, which new projects are not on", `delete from search_word_projects where listed and items = 0`)
	drain("inserted, in a new process", "enabled", rows)
	seedSearchItemsExec(t, setup, "the long rows", `create table drain_measure_rows as select kind, id, project_key, search, text from search_items where project_key = 'LONGA' order by pg_catalog.length(search) desc, id`)
	seedSearchItemsExec(t, setup, "an issue for the short rows", `insert into issues (key, project_key, number, title, created_by, rank) values ('LONGB-1', 'LONGB', 1, 'Short', $1, '00000001')`, searchItemsAlice)
	short := func(triggers string) {
		t.Helper()
		seedSearchItemsExec(t, setup, "short rows", `insert into comments (issue_key, author, body) select 'LONGB-1', $1, 'comment ' || n from generate_series(1, 2000) n`, searchItemsAlice)
		drain("2,000 short comments", triggers, 2000)
	}
	changed := `update search_items s set text = 'zq ' || s.text, search = array_to_tsvector(array(select distinct 'zq' || left(w, 500) from unnest(tsvector_to_array(s.search)) as w))
		from drain_measure_rows r where s.kind = r.kind and s.id = r.id`
	moved := `update search_items s set project_key = 'LONGB' from drain_measure_rows r where s.kind = r.kind and s.id = r.id`
	enqueue := func(sql string) {
		t.Helper()
		seedSearchItemsExec(t, setup, "the change", sql)
		seedSearchItemsExec(t, setup, "the queue", `insert into search_items_queue (kind, item_id) select kind, id from drain_measure_rows`)
	}
	for _, triggers := range []string{"disabled", "enabled"} {
		for _, trigger := range []string{"insert", "update", "delete"} {
			seedSearchItemsExec(t, setup, "the count triggers "+triggers, `alter table search_items `+strings.TrimSuffix(triggers, "d")+` trigger search_items_word_counts_`+trigger)
		}
		if triggers == "enabled" {
			for _, project := range []string{"LONGA", "LONGB"} {
				if err := setup.RecountSearchWordCounts(ctx, project); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now()
			rows, err := worker.FillSearchWordCounts(ctx, map[string]int{})
			drainRecord(t, "the walk after a recount", map[string]any{"rows": rows, "walk_s": time.Since(started).Seconds(), "error": fmt.Sprint(err)})
			if err != nil {
				t.Fatal(err)
			}
		}
		short(triggers)
		enqueue(changed)
		drain("every word changed, after short rows", triggers, rows)
		enqueue(moved)
		drain("moved to another project", triggers, rows)
	}
	var wrong int
	if err := setup.Pool.QueryRow(ctx, `select count(*) filter (where s.search is distinct from r.search or s.project_key is distinct from r.project_key or s.text is distinct from r.text)
		from drain_measure_rows r left join search_items s using (kind, id)`).Scan(&wrong); err != nil || wrong != 0 {
		t.Fatalf("%d rows are not at their source (%v)", wrong, err)
	}
}

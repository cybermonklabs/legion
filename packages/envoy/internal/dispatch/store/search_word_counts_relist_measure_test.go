package store

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestMeasureABatchThatFindsACountBelowZero times one worker batch of one comment whose word count is
// wrong, in a project with as many different words as DRAIN_MEASURE_WORDS says.
func TestMeasureABatchThatFindsACountBelowZero(t *testing.T) {
	sizes := os.Getenv("DRAIN_MEASURE_WORDS")
	if sizes == "" {
		t.Skip("DRAIN_MEASURE_WORDS names no size")
	}
	for _, size := range strings.Split(sizes, ",") {
		words, err := strconv.Atoi(size)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(size, func(t *testing.T) {
			ctx := context.Background()
			s := openTestStore(t)
			worker := storeWithPool(t, s.Pool.Config().ConnString(), func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(RoleStatementTimeout.Milliseconds(), 10)
			})
			var limit string
			if err := worker.Pool.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&limit); err != nil {
				t.Fatal(err)
			}
			run := func(what, sql string, args ...any) (int64, time.Duration) {
				t.Helper()
				tx, err := s.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, err := tx.Exec(ctx, `set local statement_timeout = 0`); err != nil {
					t.Fatal(err)
				}
				started := time.Now()
				tag, err := tx.Exec(ctx, sql, args...)
				took := time.Since(started)
				if err == nil {
					err = tx.Commit(ctx)
				}
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				return tag.RowsAffected(), took
			}
			run("the projects", `insert into projects (key, name, default_assignee) values ('WORDY', 'Wordy', 'alice@d.example'), ('OTHER', 'Other', 'alice@d.example')`)
			run("the issue", `insert into issues (key, project_key, number, title, created_by, rank) values ('WORDY-1', 'WORDY', 1, 'The issue', $1, '00000001')`, searchItemsAlice)
			run("rows that hold every word, 5,000 to a row", `insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
				select 'document', p.key || '-' || lpad(n::text, 8, '0'), p.key, now(), 'artifact', p.key || '-' || n, 'words', array_to_tsvector(array(select 'word' || w from generate_series(n * 5000 + 1, least((n + 1) * 5000, $1::int)) w))
				  from generate_series(0, ($1::int - 1) / 5000) n, (values ('WORDY'), ('OTHER')) p (key)`, words)
			if _, err := s.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
				t.Fatal(err)
			}
			if _, err := s.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
				t.Fatal(err)
			}
			for repeat := 1; repeat <= 3; repeat++ {
				run("the comment", `insert into comments (issue_key, author, body) values ('WORDY-1', $1, 'quokka')`, searchItemsAlice)
				if _, err := s.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
					t.Fatal(err)
				}
				if changed, _ := run("a wrong count", `update search_word_counts set items = 0 where project_key = 'WORDY' and word = 'quokka' and items = 1`); changed != 1 {
					t.Fatalf("made %d counts wrong, want 1", changed)
				}
				if repeat == 1 {
					run("statistics", `analyze search_word_counts`)
				}
				var held int64
				if err := s.Pool.QueryRow(ctx, `select count(*) from search_word_counts where project_key = 'WORDY'`).Scan(&held); err != nil {
					t.Fatal(err)
				}
				run("the comment's edit", `delete from comments where body = 'quokka'`)
				started := time.Now()
				taken, err := worker.DrainSearchItemsQueue(ctx, versions.HeadForm)
				batch := time.Since(started)
				if err != nil || taken != 1 {
					t.Fatalf("the batch took %d rows (%v), want 1", taken, err)
				}
				var left, relists int64
				var listed bool
				var word *string
				if err := s.Pool.QueryRow(ctx, `select (select count(*) from search_word_counts where project_key = 'WORDY'), listed, relists, relisted_word from search_word_projects where project_key = 'WORDY'`).Scan(&left, &listed, &relists, &word); err != nil {
					t.Fatal(err)
				}
				if left != 0 || !listed || relists != int64(repeat) || word == nil || *word != "quokka" {
					t.Fatalf("after the batch the project holds %d counts, listed %v, relisted %d times by %v", left, listed, relists, word)
				}
				started = time.Now()
				if _, err := worker.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
					t.Fatal(err)
				}
				walk := time.Since(started)
				var differ, stillListed, counts int64
				if err := s.Pool.QueryRow(ctx, `select count(*) filter (where r.n is distinct from c.items), (select count(*) from search_word_projects where listed), count(c.word)
					from (select s.project_key, w.word, count(*) as n from search_items s cross join lateral unnest(tsvector_to_array(s.search)) as w (word) where s.project_key is not null group by 1, 2) r
					full join search_word_counts c on c.project_key = r.project_key and c.word = r.word`).Scan(&differ, &stillListed, &counts); err != nil {
					t.Fatal(err)
				}
				if differ != 0 || stillListed != 0 {
					t.Fatalf("after the walk %d of %d counts differ from their rows and %d projects are listed", differ, counts, stillListed)
				}
				deleted, alone := run("the delete alone, on the other project of the same size", `delete from search_word_counts where project_key = any (array['OTHER'])`)
				run("the other project's counts back", `select search_word_counts_add(array_agg(project_key), array_agg(search), array_agg(1)) from search_items where project_key = 'OTHER'`)
				drainRecord(t, "count below zero", map[string]any{"limit": limit, "repeat": repeat, "words_of_the_project": held, "rows_deleted": held - left, "batch_s": batch.Seconds(), "delete_alone_rows": deleted,
					"delete_alone_s": alone.Seconds(), "walk_s": walk.Seconds(), "counts_after_the_walk": counts, "counts_that_differ": differ})
			}
		})
	}
}

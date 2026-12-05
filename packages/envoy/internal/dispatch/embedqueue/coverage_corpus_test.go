// coverage_corpus_test.go holds the coverage corpus the tests of the coverage statement build their
// states of embeddings from (openSmallCoverageCorpus), and what they read of it.
// TestCoverageStatementScale (coverage_scale_test.go), which builds the same corpus at
// production's scales on a server CI never starts, loads it through loadCoverageCorpus too; that
// file builds only under the benchdb tag.
package embedqueue

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// coverageScale is one scale the corpus is built at: its value, and its text as the corpus
// script and the database's name read it.
type coverageScale struct {
	value float64
	text  string
}

// coverageScaleTables are the tables the corpus fills: analyzed before the record step, whose
// statements are planned on their statistics, and vacuumed for the fresh state.
const coverageScaleTables = "issues, artifacts, artifact_versions, embeddings, embedding_issue_sources"

// updateOneRowOfPages updates one row of each heap page of embeddings that where selects (a WHERE
// clause on the page's number, (ctid::text::point)[0]; empty for every page), setting
// pending_since to its own value. The row's new version is one no vacuum has seen, so neither the
// page that held the row nor the page its new version lands on is all-visible any more, and no
// row's answer changes.
func updateOneRowOfPages(where string) string {
	return `update embeddings e set pending_since = e.pending_since
		from (select distinct on ((ctid::text::point)[0]) ctid from embeddings ` + where + `
		      order by (ctid::text::point)[0], ctid) s
		where e.ctid = s.ctid`
}

// coverageVisibleShare reads the share of embeddings' pages the statistics record as all-visible:
// pg_class.relallvisible over relpages, which only VACUUM and ANALYZE set. The scale test logs it
// in each state. A table with no page recorded counts as all-visible.
const coverageVisibleShare = `select case when relpages > 0 then relallvisible::float8 / relpages else 1 end
	from pg_class where oid = 'embeddings'::regclass`

// laggingVisibleShare is the least share of embeddings' pages (coverageVisibleShare) that the
// statistics of a lagging table must record as all-visible while no page is: the scale test's
// stale state and the table of
// TestCoverageFetchesNoWindowRowByRowWhileTheStatisticsLagTheVisibilityMap are not made unless
// their statistics record at least this share. The planner prices an index-only scan's heap
// fetches by that record, so on such a table it takes that share of a window index's rows to be
// read from the index alone, where every one is fetched from the heap. An earlier version of this
// statement read each window half by an index-only scan of its own index from this share up, and
// on such a table fetched every window row from the heap one at a time (planCoverage gives its
// times, dispatch://INFRA-4241/artifact/tester-r2-job-2f9a6fc1-log).
const laggingVisibleShare = 0.3

// repositoryProse is the English prose the corpus's texts are cut from: every markdown file
// under this repository's docs/ and skills/ (the module root is three directories up from this
// package, the repository's two above that), in the order a directory walk reads them, one row
// (n, line) a line, with no empty line. Real prose is what makes the texts compress and hash
// as Dispatch's do. A line that is no valid UTF-8, or that holds a NUL, which Postgres text
// cannot, is left out.
func repositoryProse(t *testing.T) [][]any {
	t.Helper()
	moduleRoot := filepath.Join("..", "..", "..")
	repository := filepath.Join(moduleRoot, "..", "..")
	var rows [][]any
	for _, dir := range []string{"docs", "skills"} {
		root := filepath.Join(repository, dir)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if path != root && (entry.Name() == "node_modules" || strings.HasPrefix(entry.Name(), ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(entry.Name(), ".md") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for line := range strings.SplitSeq(string(data), "\n") {
				line = strings.TrimSuffix(line, "\r")
				if strings.TrimSpace(line) == "" || !utf8.ValidString(line) || strings.ContainsRune(line, 0) {
					continue
				}
				rows = append(rows, []any{int64(len(rows) + 1), line})
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read the prose under %s: %v", root, err)
		}
	}
	// The corpus script cuts specs of up to 100 KB, each from a start of its own.
	if len(rows) < 10000 {
		t.Fatalf("found %d lines of prose under docs/ and skills/ of %s; the corpus needs at least 10,000", len(rows), repository)
	}
	return rows
}

// loadCoverageCorpus runs the corpus script at scale on one connection of databaseURL: the prose
// copied into the temporary table the script reads (COPY FROM STDIN), the scale and the two
// identities set, then the script as one simple-protocol statement, which commits once.
func loadCoverageCorpus(t *testing.T, databaseURL string, scale coverageScale, prose [][]any, script string) {
	t.Helper()
	ctx := context.Background()
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse the measurement database's URL: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to load the corpus: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	mustExec(t, conn, `set statement_timeout = 0`)
	mustExec(t, conn, `create temp table coverage_corpus_prose (n bigint not null, line text not null)`)
	if copied, err := conn.CopyFrom(ctx, pgx.Identifier{"coverage_corpus_prose"}, []string{"n", "line"}, pgx.CopyFromRows(prose)); err != nil || copied != int64(len(prose)) {
		t.Fatalf("copy the prose: %d of %d lines, %v", copied, len(prose), err)
	}
	mustExec(t, conn, `select set_config('coverage_corpus.scale', $1, false), set_config('coverage_corpus.identity', $2, false),
		set_config('coverage_corpus.foreign_identity', $3, false)`, scale.text, configuredIdentity, foreignIdentity)
	if _, err := conn.Exec(ctx, script); err != nil {
		t.Fatalf("build the corpus at scale %s: %v", scale.text, err)
	}
}

// smallCoverageCorpusKey is the key of the template openSmallCoverageCorpus clones
// (storetest.OpenFrom).
const smallCoverageCorpusKey = "the small coverage corpus (openSmallCoverageCorpus)"

// openSmallCoverageCorpus returns a store on a new database, dropped after t ends, that holds the
// corpus at 0.005 x production's size (loadCoverageCorpus), about 4,900 window rows and 56 issues,
// with the tables it fills analyzed (coverageScaleTables): the table each test of the coverage
// statement in a state of embeddings builds that state from, on a test server, once it has set
// what else the state needs. The database is a clone of a template the first test of this
// process to ask loads once (storetest.OpenFrom): this tree's migrations, autovacuum turned off on
// embeddings before the load, so no autovacuum or autoanalyze of embeddings sets its visibility
// map or its statistics while a test makes its state, then the corpus and the analyze. A clone
// keeps the template's tables, their storage parameters (autovacuum_enabled among them) and their
// statistics; it keeps none of the template's database settings, and its counters of scans start
// at none.
//
// The three tests that clone it are parallel:
// TestCoverageReadsNoWindowsTextWhileFewPagesOfEmbeddingsAreAllVisible,
// TestCoverageReadsNoWindowsTextAfterAnEmbedderChangeDropsEveryVector and
// TestCoverageFetchesNoWindowRowByRowWhileTheStatisticsLagTheVisibilityMap. The first of the three
// to ask builds the template while the package's other parallel tests run, and the other two wait
// in its build (storetest.OpenFrom's once), so their leaf times include that wait.
func openSmallCoverageCorpus(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, smallCoverageCorpusKey, func(databaseURL string) error {
		script, err := os.ReadFile(filepath.Join("testdata", "coverage_corpus.sql"))
		if err != nil {
			return fmt.Errorf("read the corpus script: %w", err)
		}
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the corpus's template: %w", err)
		}
		defer database.Pool.Close()
		if err := database.Migrate(ctx); err != nil {
			return fmt.Errorf("migrate the corpus's template: %w", err)
		}
		mustExec(t, database.Pool, `alter table embeddings set (autovacuum_enabled = false)`)
		loadCoverageCorpus(t, databaseURL, coverageScale{value: 0.005, text: "0.005"}, repositoryProse(t), string(script))
		mustExec(t, database.Pool, `analyze `+coverageScaleTables)
		return nil
	})
}

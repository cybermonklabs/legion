package store

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const serverOffersNoTextsearch = "the server does not offer pg_textsearch"

func requireServerWithoutTextsearch(t *testing.T, store *Store) {
	t.Helper()
	var offered bool
	if err := store.Pool.QueryRow(context.Background(), `select exists (select from pg_available_extensions where name = 'pg_textsearch')`).Scan(&offered); err != nil {
		t.Fatalf("read whether the server offers pg_textsearch: %v", err)
	}
	if offered {
		testdb.SkipOutsideCI(t, "the server of DISPATCH_TEST_DATABASE_URL offers pg_textsearch, and this test needs one that does not")
	}
}

func builtinRankingRecords(t *testing.T, store *Store) int {
	t.Helper()
	var rows int
	if err := store.Pool.QueryRow(context.Background(), `select count(*) from search_builtin_ranking`).Scan(&rows); err != nil {
		t.Fatalf("count the rows of search_builtin_ranking: %v", err)
	}
	return rows
}

func TestAnEarlierReleasesDatabaseMigratesWithoutPgTextsearch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var before int
	var applied string
	for _, migration := range migrations {
		if migration.Version < pgTextsearchVersion {
			before = max(before, migration.Version)
		}
		if migration.Version == pgTextsearchVersion {
			applied = migration.AppliedChecksum()
		}
	}
	const heldRows = `select (select count(*) from projects where key = 'SRCH')
		+ (select count(*) from issues where key = 'SRCH-1') + (select count(*) from comments where issue_key = 'SRCH-1')`
	for _, row := range []struct {
		name string
		seed func(*testing.T, *Store)
		held int
	}{
		{name: "an earlier release's database", held: 3, seed: func(t *testing.T, store *Store) {
			if err := store.MigrateThrough(ctx, before); err != nil {
				t.Fatalf("migrate through %d: %v", before, err)
			}
			seedSearchItemsProject(t, store)
			issue := seedSearchItemsIssue(t, store, 1, "Search table")
			seedSearchItemsExec(t, store, "a comment", `insert into comments (issue_key, author, body) values ($1, $2, 'A comment.')`,
				issue, searchItemsBob)
		}},
		{name: "a new database", seed: func(*testing.T, *Store) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := openEmptyTestStore(t)
			requireServerWithoutTextsearch(t, store)
			row.seed(t, store)
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("migrate on a server without pg_textsearch: %v", err)
			}
			var held int
			if err := store.Pool.QueryRow(ctx, heldRows).Scan(&held); err != nil || held != row.held {
				t.Errorf("the migrated database holds %d of the seeded rows, %v; want %d", held, err, row.held)
			}
			if version := pgTextsearchExtversion(t, store); version != "" {
				t.Errorf("pg_extension holds pg_textsearch %s", version)
			}
			var recorded string
			if err := store.Pool.QueryRow(ctx, `select applied_checksum from schema_migrations where version = $1`, pgTextsearchVersion).Scan(&recorded); err != nil || recorded != applied {
				t.Errorf("schema_migrations records %d at %q, %v; want the file's own checksum %q", pgTextsearchVersion, recorded, err, applied)
			}
			ranking, err := store.SettleSearchRanking(ctx)
			if err != nil || ranking.Ranker() != RankerBuiltin || ranking.Reason() != serverOffersNoTextsearch {
				t.Errorf("SettleSearchRanking answered ranker %v, reason %q, %v; want the built-in ranker because %s",
					ranking.Ranker(), ranking.Reason(), err, serverOffersNoTextsearch)
			}
			if rows := builtinRankingRecords(t, store); rows != 1 {
				t.Errorf("search_builtin_ranking holds %d rows after a built-in boot settled, want 1", rows)
			}
			built, err := store.BuildSearchIndexes(ctx)
			want := slices.DeleteFunc(searchIndexBuildResults(), func(built SearchIndexBuildResult) bool { return strings.Contains(built.Name, "bm25") })
			if err != nil || !slices.Equal(built, want) || len(want) != 2 {
				t.Errorf("BuildSearchIndexes built %+v, %v; want the two indexes that are no bm25 index, %+v", built, err, want)
			}
			requireSearchIndexesReady(t, store, true, "with the indexes of the built-in ranking built")
			applications := appliedMigrations(t, store)
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("the second migrate: %v", err)
			}
			if again := appliedMigrations(t, store); again != applications {
				t.Errorf("the second migrate changed schema_migrations from %s to %s", applications, again)
			}
		})
	}
}

func TestEachBaselineChosenAloneRunsWithoutPgTextsearch(t *testing.T) {
	t.Parallel()
	migrations, err := EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var baselines []int
	for _, migration := range migrations {
		if migration.Baseline == nil || !createsTextsearch(migration) {
			continue
		}
		baselines = append(baselines, migration.Version)
		chosen := slices.Clone(baselines)
		for _, covered := range migration.Baseline.Covers {
			chosen = append(chosen, covered.Version)
		}
		t.Run(migration.Name, func(t *testing.T) {
			t.Parallel()
			store := openEmptyTestStore(t)
			requireServerWithoutTextsearch(t, store)
			applied, err := store.MigrateVersions(context.Background(), nil, chosen)
			if err != nil {
				t.Fatalf("run the baseline and the versions it covers on a server without pg_textsearch: %v", err)
			}
			if !slices.Contains(applied, migration.Version) {
				t.Errorf("the run applied %d versions, and not the baseline", len(applied))
			}
		})
	}
	if len(baselines) == 0 {
		t.Fatal("no embedded baseline creates pg_textsearch, so this test shows nothing")
	}
}

func appliedMigrations(t *testing.T, store *Store) string {
	t.Helper()
	var state string
	if err := store.Pool.QueryRow(context.Background(), `select count(*) || ' rows, digest ' || md5(string_agg(m::text, ',' order by version)) from schema_migrations m`).Scan(&state); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	return state
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestTheRepackLineNamesOnlyVersionsBelow170(t *testing.T) {
	var recorder logtest.Recorder
	logtest.SetDefault(t, &recorder)
	for _, row := range []struct {
		version string
		logged  bool
	}{
		{"1.5.1", true},
		{"1.6.9", true},
		{"1.7.0", false},
		{"1.10.0", false},
		{"unreleased", true},
	} {
		before := len(recorder.Records())
		logBM25Repack(row.version, "search_items_bm25")
		lines := slices.DeleteFunc(recorder.Records()[before:], func(line slog.Record) bool { return line.Message != searchIndexBM25RepackLine })
		if logged := len(lines) == 1; logged != row.logged {
			t.Errorf("a bm25 index that pg_textsearch %s built over rows logged %d repack lines; want one: %t", row.version, len(lines), row.logged)
		}
	}
}

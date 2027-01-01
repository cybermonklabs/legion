package searchcorpus

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const nearestKey = "nearest items fail at a search cut"

func NearestFilled(clock Clock) storetest.Filled {
	return storetest.Filled{
		Key: nearestKey, Snapshot: true,
		Fill: func(ctx context.Context, database *store.Store) error {
			if err := clock.Tick(ctx, database); err != nil {
				return err
			}
			// Start at the first event, as the normal fill does. Its cursor token must agree
			// between independently filled snapshots so the dump can include every mark.
			if _, err := database.Pool.Exec(ctx, `insert into public.search_text_versions_fill (id, event_id, rules, token)
				values (1, 0, $1, '93470000-0000-4000-8000-000000000001')
				on conflict (id) do nothing`, store.TextVersionsRules); err != nil {
				return fmt.Errorf("seed the nearest corpus's empty text history cursor: %w", err)
			}
			if err := BuildCutReadsCorpus(ctx, database, CutReadsCounts(), CutReadsOptions{}, clock); err != nil {
				return err
			}
			project, issues, cut, err := CutReadsPoint(ctx, database)
			if err != nil {
				return err
			}
			relations, err := nearestRelations(ctx, database)
			if err != nil {
				return err
			}
			buffers, err := nearestBuffers(ctx, database)
			if err != nil {
				return err
			}
			digest, err := Digest(ctx, database, nearestDigestTables)
			if err != nil {
				return err
			}
			return keepCensus(ctx, database, nearestKey, nearestCensus{
				Project: project, Issues: issues, Cut: cut.String(), Relations: relations, Buffers: buffers, Digest: digest,
			})
		},
	}
}

// NearestFewFilled is the archive of the nearest corpus with a restricted reader.
// Its builder applies the fill to a copy of NearestFilled's closed template.
func NearestFewFilled() storetest.Filled {
	return storetest.Filled{
		Key: nearestKey + ", reader who may see few", Snapshot: true,
		Fill: func(ctx context.Context, database *store.Store) error {
			return SetCutReadsFewItems(ctx, database, true)
		},
	}
}

// SetCutReadsFewItems prepares the reader states used by the nearest and search-at-a-cut cases.
func SetCutReadsFewItems(ctx context.Context, database *store.Store, few bool) error {
	if !few {
		if _, err := database.Pool.Exec(ctx, `delete from graph_nodes where source_event = -7`); err != nil {
			return err
		}
	} else {
		for _, part := range []struct{ kind, from string }{
			{"issue", "select key as id from public.issues"},
			{"artifact", "select ref_key as id from public.artifacts"},
			{"comment", "select id::text from public.comments"},
			{"ask", "select id::text from public.asks"},
			{"message", "select id::text from public.messages"},
		} {
			if _, err := database.Pool.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				select $1, s.id, $1, case when hashtext('visibility:' || s.id) % 10 = 0 then 'project' else 'author' end,
				       'live', now(), '{"kind":"user","id":"carol"}'::jsonb, -7
				  from (`+part.from+`) s on conflict (kind, id) do nothing`, part.kind); err != nil {
				return err
			}
		}
	}
	return testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public.graph_nodes")
}

type nearestCensus struct {
	Project   string
	Issues    int
	Cut       string
	Relations []nearestRelation
	Buffers   []nearestBufferRead
	Digest    string
}

type nearestRelation struct {
	Name       string
	Catalog    int64
	Size       int64
	AllVisible int64
}

type nearestBufferRead struct {
	Table  string
	Blocks int64
}

const nearestRelationsSQL = `
	with own as (
	  select c.oid, format('%I.%I', n.nspname, c.relname) as name, c.reltoastrelid
	    from pg_class c join pg_namespace n on n.oid = c.relnamespace
	   where n.nspname in ('public', 'corpus') and c.relkind in ('r', 'p', 'm')
	), relations(oid, name) as (
	  select oid, name from own
	  union all select i.indexrelid, own.name || ' index ' || c.relname from own
	    join pg_index i on i.indrelid = own.oid join pg_class c on c.oid = i.indexrelid
	  union all select reltoastrelid, name || ' TOAST' from own where reltoastrelid <> 0
	  union all select i.indexrelid, own.name || ' TOAST index' from own
	    join pg_index i on i.indrelid = own.reltoastrelid
	)
	select r.name, c.relpages, pg_relation_size(r.oid) / current_setting('block_size')::bigint, c.relallvisible
	  from relations r join pg_class c on c.oid = r.oid
	 order by r.name`

func nearestRelations(ctx context.Context, database *store.Store) ([]nearestRelation, error) {
	rows, err := database.Pool.Query(ctx, nearestRelationsSQL)
	if err != nil {
		return nil, fmt.Errorf("read the nearest corpus relations: %w", err)
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[nearestRelation])
	if err != nil {
		return nil, fmt.Errorf("read the nearest corpus relations: %w", err)
	}
	return relations, nil
}

var nearestReadHeaps = []string{
	"artifacts", "artifact_versions", "asks", "embeddings", "events", "graph_nodes", "issues", "messages", "projects", "search_text_versions",
}

var nearestDigestTables = slices.Concat(nearestReadHeaps, []string{
	"artifact_deletions", "comments", "document_blocks", "document_search", "graph_tuples",
	"meaning_vectors", "meaning_vectors_fill",
	"search_coverage_issues", "search_text_versions_fill", "search_text_versions_spec",
})

// Use the scan node's buffers so the check is independent of catalog cache warmth. Sequential
// scans reach every heap page even if a restored index or different planner statistics change the
// plan the oracle tests choose.
func nearestBuffers(ctx context.Context, database *store.Store) ([]nearestBufferRead, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local enable_indexscan = off;
		set local enable_indexonlyscan = off;
		set local enable_bitmapscan = off;
		set local max_parallel_workers_per_gather = 0`); err != nil {
		return nil, err
	}
	type scanNode struct {
		Type  string `json:"Node Type"`
		Table string `json:"Relation Name"`
		Hits  int64  `json:"Shared Hit Blocks"`
		Reads int64  `json:"Shared Read Blocks"`
	}
	reads := make([]nearestBufferRead, 0, len(nearestReadHeaps))
	for _, table := range nearestReadHeaps {
		var explain []struct {
			Plan struct{ Plans []scanNode }
		}
		sql := "explain (analyze, buffers, timing off, format json) select count(*) from only " + pgx.Identifier{"public", table}.Sanitize()
		if err := tx.QueryRow(ctx, sql).Scan(&explain); err != nil {
			return nil, fmt.Errorf("explain the restored corpus's %s scan: %w", table, err)
		}
		if len(explain) != 1 || len(explain[0].Plan.Plans) != 1 {
			return nil, fmt.Errorf("counting %s did not use a single scan", table)
		}
		scan := explain[0].Plan.Plans[0]
		if scan.Type != "Seq Scan" || scan.Table != table {
			return nil, fmt.Errorf("counting %s used a %s of %s, want a sequential scan of %s", table, scan.Type, scan.Table, table)
		}
		reads = append(reads, nearestBufferRead{Table: table, Blocks: scan.Hits + scan.Reads})
	}
	return reads, nil
}

// NearestFixtureDigest reads the independent fresh fixture for the archive verifier.
func NearestFixtureDigest(ctx context.Context, conn *pgx.Conn) (string, error) {
	return archiveDigest(ctx, conn, nearestDigestTables)
}

// CheckNearestArchive compares this clone with the fresh fixture for its reader scope.
func CheckNearestArchive(ctx context.Context, database *store.Store, few bool) error {
	if err := FromArchive(ctx, database); err != nil {
		return err
	}
	var expected string
	if err := database.Pool.QueryRow(ctx, `select coalesce(current_setting('legion_test.snapshot_fixture_digests', true), '')`).Scan(&expected); err != nil {
		return fmt.Errorf("read the independently verified nearest fixture digests: %w", err)
	}
	pristine, restricted, _ := strings.Cut(expected, ",")
	if len(pristine) != 64 || len(restricted) != 64 {
		return fmt.Errorf("the restored nearest fixture has no verified pristine and restricted digests")
	}
	want := pristine
	if few {
		want = restricted
	}
	got, err := archiveDigest(ctx, database.Pool, nearestDigestTables)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("nearest corpus content digest differs from the verified fresh fill: restored %s; fresh %s", got, want)
	}
	return nil
}

func CheckNearestRestored(ctx context.Context, database *store.Store) (string, int, asof.Cut, error) {
	project, issues, cut, err := checkNearestRestored(ctx, database)
	if err != nil {
		return "", 0, asof.Cut{}, err
	}
	database.TextVersionsReachMargin = CutReadsReachMargin
	return project, issues, cut, nil
}

func checkNearestRestored(ctx context.Context, database *store.Store) (string, int, asof.Cut, error) {
	var census nearestCensus
	if err := readCensus(ctx, database, nearestKey, &census); err != nil {
		return "", 0, asof.Cut{}, err
	}
	cut, err := asof.ParseCut(census.Cut)
	if err != nil {
		return "", 0, asof.Cut{}, fmt.Errorf("parse the stored nearest corpus cut: %w", err)
	}
	project, issues, restoredCut, err := CutReadsPoint(ctx, database)
	if err != nil {
		return "", 0, asof.Cut{}, err
	}
	if project != census.Project || issues != census.Issues || !cut.Time().Equal(restoredCut.Time()) {
		return "", 0, asof.Cut{}, fmt.Errorf("nearest corpus point differs from the census: restored %s, %d issues, %s; stored %s, %d issues, %s",
			project, issues, restoredCut, census.Project, census.Issues, cut)
	}
	relations, err := nearestRelations(ctx, database)
	if err != nil {
		return "", 0, asof.Cut{}, err
	}
	if !slices.Equal(census.Relations, relations) {
		for at := range min(len(census.Relations), len(relations)) {
			if census.Relations[at] != relations[at] {
				return "", 0, asof.Cut{}, fmt.Errorf("nearest corpus relation differs from the census: restored %+v; stored %+v", relations[at], census.Relations[at])
			}
		}
		return "", 0, asof.Cut{}, fmt.Errorf("nearest corpus relation count differs from the census: restored %d; stored %d", len(relations), len(census.Relations))
	}
	buffers, err := nearestBuffers(ctx, database)
	if err != nil {
		return "", 0, asof.Cut{}, err
	}
	if !slices.Equal(census.Buffers, buffers) {
		return "", 0, asof.Cut{}, fmt.Errorf("nearest corpus EXPLAIN buffers differ from the census: restored %v; stored %v", buffers, census.Buffers)
	}
	digest, err := Digest(ctx, database, nearestDigestTables)
	if err != nil {
		return "", 0, asof.Cut{}, err
	}
	if digest != census.Digest {
		return "", 0, asof.Cut{}, fmt.Errorf("nearest corpus content digest differs from the census: restored %s; stored %s", digest, census.Digest)
	}
	return census.Project, census.Issues, cut, nil
}

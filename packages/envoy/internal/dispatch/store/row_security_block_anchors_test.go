package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	blockAnchorDocument  = "a7100000-0000-4000-8000-000000000001"
	blockAnchorOther     = "a7100000-0000-4000-8000-000000000002"
	blockAnchorCondition = `anchor->>'artifact_id' = $1 and anchor->>'block_id' is not null and anchor->>'block_id' <> ''`
)

var blockAnchorTables = []struct {
	table           textSearchTable
	function, index string
}{
	{textSearchTables[0], "dispatch_ask_block_anchor_keys", "asks_anchor_block_id_idx"},
	{textSearchTables[1], "dispatch_comment_block_anchor_keys", "comments_anchor_block_id_idx"},
}

func anchorTextSearchRows(t *testing.T, database *Store, table, label, document string, rows int) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "alter table public."+table+" disable trigger user"); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), "update public."+table+` set anchor = jsonb_build_object('artifact_id', $2::text, 'block_id', 'passage')
			where id in (select md5($1::text || n)::uuid from generate_series(1, $3::int) n)`, label, document, rows); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), "alter table public."+table+" enable trigger user")
		return err
	}); err != nil {
		t.Fatalf("anchor the %s rows of %s: %v", label, table, err)
	}
}

func openBlockAnchorStore(t *testing.T) *Store {
	t.Helper()
	database := openTextSearchStore(t)
	for _, source := range blockAnchorTables {
		for _, protection := range textSearchProtections {
			if protection.held(source.table) {
				anchorTextSearchRows(t, database, source.table.name, protection.label, blockAnchorDocument, 1)
			}
		}
	}
	return database
}

func TestABlockAnchorFunctionGivesTheKeysItsPolicyAdmits(t *testing.T) {
	t.Parallel()
	database := openBlockAnchorStore(t)
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   []string
	}{
		{"a full member of the private project", Viewer{Sees: []string{"SEEDA", "SEEDB"}, Person: "dave", Open: true}, []string{"copied", "hidden", "open", "owned", "unfilled"}},
		{"a full member outside it", Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}, []string{"open", "owned", "unfilled"}},
		{"a limited member", Viewer{Sees: []string{"SEEDA"}, Person: "dave"}, []string{"open"}},
		{"the reader of a reserved item", Viewer{Sees: []string{"SEEDA"}, Person: "carol"}, []string{"open", "owned", "reserved"}},
		{"a session of the private project", Viewer{Sees: []string{"SEEDB"}, Session: "block-anchor-session"}, []string{"hidden"}},
		{"no viewer", Viewer{}, nil},
	} {
		for _, source := range blockAnchorTables {
			t.Run(reader.name+"/"+source.table.name, func(t *testing.T) {
				want := slices.DeleteFunc(slices.Clone(reader.want), func(label string) bool {
					return !slices.ContainsFunc(textSearchProtections, func(protection textSearchProtection) bool {
						return protection.label == label && protection.held(source.table)
					})
				})
				readAsTextSearcher(t, database, reader.viewer, func(tx pgx.Tx) {
					document := "'" + blockAnchorDocument + "'"
					if got := source.table.labels(t, tx, "public."+source.function+"("+document+")"); !slices.Equal(got, want) {
						t.Errorf("%s gives %v, want %v", source.function, got, want)
					}
					policed := "(select id from public." + source.table.name + " where " + strings.Replace(blockAnchorCondition, "$1", document, 1) + ")"
					if got := source.table.labels(t, tx, policed); !slices.Equal(got, want) {
						t.Errorf("the same anchors of %s under its policy give %v, want %v", source.table.name, got, want)
					}
					if got := source.table.labels(t, tx, "public."+source.function+"('not-a-document')"); len(got) != 0 {
						t.Errorf("%s gives %v for a document that no row names, want nothing", source.function, got)
					}
				})
			})
		}
	}
}

type blockAnchorRead struct {
	textSearchReads
	searches bool
}

func readBlockAnchors(t *testing.T, database *Store, asRequest bool, statement, table, index string, before ...string) blockAnchorRead {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}); err != nil {
		t.Fatal(err)
	}
	for _, setting := range append(before, "set local enable_seqscan = off", "set local max_parallel_workers_per_gather = 0") {
		if _, err := tx.Exec(t.Context(), setting); err != nil {
			t.Fatal(err)
		}
	}
	start := readsOfTable(t, tx, table, index)
	if asRequest {
		if _, err := tx.Exec(t.Context(), "set local role "+RequestRole); err != nil {
			t.Fatal(err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+statement, blockAnchorDocument).Scan(&raw); err != nil {
		t.Fatalf("explain %s as a request %t: %v", statement, asRequest, err)
	}
	if _, err := tx.Exec(t.Context(), "reset role"); err != nil {
		t.Fatal(err)
	}
	end := readsOfTable(t, tx, table, index)
	return blockAnchorRead{
		textSearchReads: textSearchReads{end.whole - start.whole, end.index - start.index, end.indexRows - start.indexRows},
		searches: slices.ContainsFunc(explaintest.IndexScans(t, explaintest.OnePlan(t, raw)), func(scan explaintest.IndexScan) bool {
			return scan.Index == index && strings.Contains(scan.Cond, "artifact_id")
		}),
	}
}

func TestABlockAnchorFunctionReadsTheAnchorsOfItsDocumentAlone(t *testing.T) {
	t.Parallel()
	database := openBlockAnchorStore(t)
	const others, few = 2000, 10
	for _, source := range blockAnchorTables {
		t.Run(source.table.name, func(t *testing.T) {
			table := source.table.name
			source.table.write(t, database, "other", "routine survey notes", "project_key = 'SEEDA'", []string{}, others)
			anchorTextSearchRows(t, database, table, "other", blockAnchorOther, others)
			changeRow(t, database, "analyze public."+table)

			direct := "select id from public." + table + " where " + blockAnchorCondition
			if owner := readBlockAnchors(t, database, false, direct, table, source.index); !owner.searches || owner.whole != 0 || owner.indexRows > few {
				t.Fatalf("the owner's own read of the anchors = %+v, want a search of %s and at most %d rows", owner, source.index, few)
			}
			if request := readBlockAnchors(t, database, true, direct, table, source.index); request.searches || request.whole == 0 && request.indexRows < others {
				t.Fatalf("the same read sent by a request = %+v, want no search of %s and every row, or the function serves no need", request, source.index)
			}

			keys := "select id from public." + source.function + "($1)"
			for _, asRequest := range []bool{false, true} {
				if got := readBlockAnchors(t, database, asRequest, keys, table, source.index); got.whole != 0 || got.index != 1 || got.indexRows == 0 || got.indexRows > few {
					t.Errorf("%s, called by a request %t, = %+v, want one scan of %s, no whole read and 1 to %d rows", source.function, asRequest, got, source.index, few)
				}
			}
			var definition string
			if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef($1::text::regprocedure)`, "public."+source.function+"(text)").Scan(&definition); err != nil {
				t.Fatal(err)
			}
			unindexed := strings.Replace(definition, "t.anchor->>'artifact_id' = document_id", "(t.anchor->>'artifact_id') || '' = document_id", 1)
			if unindexed == definition {
				t.Fatalf("%s does not compare the anchor's document, so the control changes nothing:\n%s", source.function, definition)
			}
			if got := readBlockAnchors(t, database, true, keys, table, source.index, unindexed); got.whole == 0 && got.indexRows < others {
				t.Errorf("the control, whose condition no index serves, = %+v, want every row", got)
			}
		})
	}
}

func TestOnlyARequestAndTheOwnerRunTheBlockAnchorFunctions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, source := range blockAnchorTables {
		var definer, stable, parallel, pinned, public, limited, request bool
		var result string
		var grantees []string
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 's', p.proparallel = 's',
			coalesce(p.proconfig = array['search_path=pg_catalog, public, pg_temp'], false),
			has_function_privilege('public'::name, p.oid, 'EXECUTE'), has_function_privilege($2::name, p.oid, 'EXECUTE'),
			has_function_privilege($3::name, p.oid, 'EXECUTE'), pg_get_function_result(p.oid),
			array(select distinct granted.grantee::regrole::text from aclexplode(p.proacl) granted where granted.grantee <> p.proowner)
			from pg_catalog.pg_proc p where p.oid = ('public.' || $1)::regprocedure`, source.function+"(text)", LimitedReaderRole, RequestRole).
			Scan(&definer, &stable, &parallel, &pinned, &public, &limited, &request, &result, &grantees); err != nil {
			t.Fatalf("%s: %v", source.function, err)
		}
		if !definer || !stable || !parallel || !pinned || public || limited || !request || !slices.Equal(grantees, []string{RequestRole}) {
			t.Errorf("%s: owner-run %t, stable %t, parallel safe %t, pinned %t, PUBLIC %t, read login %t, request %t, granted to %v; want true, true, true, true, false, false, true and the request role alone",
				source.function, definer, stable, parallel, pinned, public, limited, request, grantees)
		}
		if want := "TABLE(id uuid)"; result != want {
			t.Errorf("%s returns %s, want %s", source.function, result, want)
		}
	}
}

func TestBlockAnchorMigrationMatchesItsGenerator(t *testing.T) {
	up, err := RowSecurityBlockAnchorSQL(RowSecurityClasses)
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, "migrations/20261227063415_block_anchor_keys.up.sql", up)
	matchContentMigration(t, "migrations/20261227063415_block_anchor_keys.down.sql", RowSecurityBlockAnchorDownSQL())
}

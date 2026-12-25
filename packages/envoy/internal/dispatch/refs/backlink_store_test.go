package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type backlinkFunctionAttributes struct {
	Arguments, Result, Language, Volatility string
	Strict, SecurityDefiner, Leakproof      bool
	Cost, Rows                              float32
	Parallel                                string
	Config                                  []string
	Source                                  string
}

func backlinkFunctionAttributesOf(t *testing.T, q store.Queryer, signature string) (backlinkFunctionAttributes, bool) {
	t.Helper()
	var held backlinkFunctionAttributes
	err := q.QueryRow(context.Background(), `
		select pg_catalog.pg_get_function_arguments(p.oid), pg_catalog.pg_get_function_result(p.oid), l.lanname,
			p.provolatile::text, p.proisstrict, p.prosecdef, p.proleakproof, p.procost, p.prorows, p.proparallel::text,
			coalesce(p.proconfig, '{}'), p.prosrc
		from pg_catalog.pg_proc p join pg_catalog.pg_language l on l.oid = p.prolang
		where p.oid = pg_catalog.to_regprocedure($1)`, signature).Scan(&held.Arguments, &held.Result, &held.Language,
		&held.Volatility, &held.Strict, &held.SecurityDefiner, &held.Leakproof, &held.Cost, &held.Rows, &held.Parallel,
		&held.Config, &held.Source)
	if errors.Is(err, pgx.ErrNoRows) {
		return backlinkFunctionAttributes{}, false
	}
	if err != nil {
		t.Fatalf("read the attributes of %s: %v", signature, err)
	}
	return held, true
}

func requireBacklinkFunctionAttributes(t *testing.T, what string, held, want backlinkFunctionAttributes) {
	t.Helper()
	heldJSON, _ := json.MarshalIndent(held, "", "  ")
	wantJSON, _ := json.MarshalIndent(want, "", "  ")
	if string(heldJSON) != string(wantJSON) {
		t.Errorf("%s differs from what it must be: a migration must create it as the text Go renders\nheld: %s\nwant: %s", what, heldJSON, wantJSON)
	}
}

// TestTheStoredReadsFunctionsAreTheOnesGoRenders holds each function the stored read calls to its
// migration, on a database the build's migrations made. The keys function
// (backlinkKeysFunction) and G2's function (backlinkCatalogRowsFunction) exist under the name Go
// computes from its rendering, and everything after the name, as the catalog holds it (arguments,
// result, language, volatility, strictness, security, leakproofness, cost, rows, parallel safety,
// SET clauses and body), is what the same rendering makes of a temporary function. The fingerprint
// function keeps its body, and its only SET clause is the search path. A rendering changed with no
// migration of it is no function of the name, and a migration that leaves out the SET clause or
// changes an attribute differs from the temporary function.
func TestTheStoredReadsFunctionsAreTheOnesGoRenders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	for _, function := range []backlinkFunction{backlinkKeysFunction, backlinkCatalogRowsFunction} {
		t.Run(function.name, func(t *testing.T) {
			held, exists := backlinkFunctionAttributesOf(t, database.Pool, "public."+function.signature())
			if !exists {
				t.Fatalf("no function public.%s exists: the migrations create no function of the rendering Go names it by", function.signature())
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			execFixture(t, tx, "create the rendering as a temporary function", "create function pg_temp."+function.name+function.text)
			rendered, _ := backlinkFunctionAttributesOf(t, tx, "pg_temp."+function.signature())
			requireBacklinkFunctionAttributes(t, "public."+function.signature(), held, rendered)
		})
	}
	t.Run("issue_backlink_count_fingerprint_of", func(t *testing.T) {
		held, exists := backlinkFunctionAttributesOf(t, database.Pool, "public."+backlinkFingerprintSignature)
		if !exists {
			t.Fatalf("no function public.%s exists", backlinkFingerprintSignature)
		}
		var body string
		if err := database.Pool.QueryRow(ctx, `select pg_catalog.md5($1)`, held.Source).Scan(&body); err != nil {
			t.Fatal(err)
		}
		if body != "e633ce28182b6acebdbdb39f32a63fed" {
			t.Errorf("the fingerprint function's body has the md5 %s, want e633ce28182b6acebdbdb39f32a63fed, the body it hashes the catalog with", body)
		}
		want := held
		want.Arguments, want.Result, want.Language, want.Volatility = "relations text[], views text[], functions text[]", "text", "sql", "s"
		want.Strict, want.SecurityDefiner, want.Leakproof, want.Cost, want.Rows, want.Parallel = false, false, false, 100, 0, "u"
		want.Config = []string{"search_path=pg_catalog, public"}
		requireBacklinkFunctionAttributes(t, "public."+backlinkFingerprintSignature, held, want)
	})
}

func storeBacklinkParts(t *testing.T, tx pgx.Tx, issue, definition string, parts map[string]int) {
	t.Helper()
	for part, count := range parts {
		execFixture(t, tx, fmt.Sprintf("store %s's part %q under %s", issue, part, definition), `
			insert into issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
			values ($1, $2, $3, $4, now(), now(), 1)`, issue, definition, part, count)
	}
}

// TestTheStoredReadAnswersEachCase holds the stored read to the cases of the stored parts and the
// definition's stamps, each on an issue of its own, over a database the build's migrations made,
// with alice's author part and credential part and bob's author part read as the worker stores
// them (refstest.BacklinkReaderParts):
//
//   - no-parts: nothing stored answers no count;
//   - empty-part-zero: an empty part of 0 is a stored count of 0;
//   - empty-part-only: an empty part of 7 and no part of alice's answers 7;
//   - three-parts-and-an-unrelated-part: the empty part 7, alice's author part 3, alice's
//     credential part 5 and bob's author part 100 answer alice 15;
//   - private-parts-and-no-empty-part: alice's two parts with no empty part answer no count;
//   - catalog-rows-moved-fingerprint-matches: the three parts under a definition whose G2 stamp is
//     not the catalog's and whose fingerprint is answer 15;
//   - both-stamps-moved: the same under a definition whose fingerprint is not the catalog's either
//     answer no count;
//   - no-credential: a reader who proves no author, whose credential binds null, reads the three
//     parts' empty part alone, 7;
//   - scoped-author: with alice's scoped-author part 11 stored too, alice holding person scope
//     reads 26;
//   - scoped-author-without-scope: the same parts answer alice without person scope 15;
//   - scoped-author-wrong-author: the same parts answer carol, who holds person scope, 7.
func TestTheStoredReadAnswersEachCase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newBacklinkProcess(t, database, "backlink-stored-cases", thisBacklinkBuild())
	definition := process.current(t)
	author, credential := refstest.BacklinkReaderParts(t, database.Pool, VisibilityArg(backlinkAlice))
	other, _ := refstest.BacklinkReaderParts(t, database.Pool, VisibilityArg(backlinkBob))
	three := map[string]int{"": 7, author.Key: 3, credential.Key: 5, other.Key: 100}
	scoped := refstest.BacklinkReaderScopedPart(t, database.Pool, VisibilityArg(backlinkAlice))
	four := map[string]int{"": 7, author.Key: 3, credential.Key: 5, scoped.Key: 11, other.Key: 100}
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		for id, stamps := range map[string]string{
			"rows-moved": "catalog_rows = 'moved'",
			"both-moved": "catalog_rows = 'moved', catalog_fingerprint = 'moved'",
		} {
			execFixture(t, tx, "register the definition "+id, `
				insert into issue_backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
				select $1, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at
				from issue_backlink_count_definitions where id = $2`, id, definition.ID)
			execFixture(t, tx, "move the stamps of "+id, `update issue_backlink_count_definitions set `+stamps+` where id = $1`, id)
		}
	})
	stored := func(count int) *int { return &count }
	for _, row := range []struct {
		name, definition string
		parts            map[string]int
		reader           model.Actor
		want             *int
	}{
		{"no-parts", definition.ID, nil, backlinkAlice, nil},
		{"empty-part-zero", definition.ID, map[string]int{"": 0}, backlinkAlice, stored(0)},
		{"empty-part-only", definition.ID, map[string]int{"": 7}, backlinkAlice, stored(7)},
		{"three-parts-and-an-unrelated-part", definition.ID, three, backlinkAlice, stored(15)},
		{"private-parts-and-no-empty-part", definition.ID, map[string]int{author.Key: 3, credential.Key: 5}, backlinkAlice, nil},
		{"catalog-rows-moved-fingerprint-matches", "rows-moved", three, backlinkAlice, stored(15)},
		{"both-stamps-moved", "both-moved", three, backlinkAlice, nil},
		{"no-credential", definition.ID, three, backlinkNobody, stored(7)},
		{"scoped-author", definition.ID, four, model.BrowserActor("alice"), stored(26)},
		{"scoped-author-without-scope", definition.ID, four, backlinkAlice, stored(15)},
		{"scoped-author-wrong-author", definition.ID, four, model.BrowserActor("carol"), stored(7)},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := "CASE-" + row.name
			commitBacklinkWrite(t, database, func(tx pgx.Tx) { storeBacklinkParts(t, tx, issue, row.definition, row.parts) })
			read, err := ReadStoredBacklinkCount(context.Background(), database.Pool, issue, BacklinkDefinition{ID: row.definition}, row.reader)
			switch {
			case err != nil:
				t.Fatalf("the stored read of %s: %v", issue, err)
			case row.want == nil && read.Stored:
				t.Errorf("the stored read of %s answers the stored count %d, want none", issue, read.Count)
			case row.want != nil && read != (StoredBacklinkCount{Count: *row.want, Stored: true}):
				t.Errorf("the stored read of %s answers %s, want the stored count %d", issue, storedReadText(read), *row.want)
			}
		})
	}
}

// TestTheStoredReadProbesTheCountsByTheirKey holds the plan of the stored read at about the size
// of a production database: 26,000 issues under two definitions, each issue with its empty part,
// three in four with an author part and eleven in twenty with a credential part, 119,600 rows
// filled in one statement and analyzed. Its generic plan (EXPLAIN GENERIC_PLAN, as a prepared
// statement settles on) reads issue_backlink_counts by an index scan of its primary key whose
// index condition holds the reader's keys, the call of the keys function, so the read probes the
// reader's three parts and no other row of the issue. It logs the plan and how long it took.
func TestTheStoredReadProbesTheCountsByTheirKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	started := time.Now()
	database := storetest.Open(t)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "register two definitions", `
			insert into issue_backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
			select d, 'build', 'fingerprint', 'rows', '{}', now(), now() from (values ('plan-a'), ('plan-b')) v (d)`)
		execFixture(t, tx, "fill the counts", `
			insert into issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
			select 'PLAN-' || i, d, p.part, 1, now(), now(), 1
			from pg_catalog.generate_series(1, 26000) i
			cross join (values ('plan-a'), ('plan-b')) v (d)
			cross join lateral (
				select ''
				union all select 'author:{"id": "u' || i % 50 || '", "kind": "person"}' where i % 4 <> 0
				union all select 'credential:{"id": "u' || i % 50 || '", "kind": "user"}' where i % 20 < 11
			) p (part)`)
	})
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_backlink_counts`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows < 115000 || rows > 125000 {
		t.Fatalf("the fill stored %d rows, want about 120,000", rows)
	}
	if _, err := database.Pool.Exec(ctx, `analyze issue_backlink_count_definitions, issue_backlink_counts`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	results, err := conn.PgConn().Exec(ctx, "explain (format json, generic_plan) "+backlinkStoredSQL).ReadAll()
	if err != nil {
		t.Fatalf("explain the stored read's generic plan: %v", err)
	}
	plan := explaintest.OnePlan(t, results[0].Rows[0][0])
	call := backlinkKeysFunction.name + "("
	probed := slices.ContainsFunc(explaintest.IndexScans(t, plan), func(scan explaintest.IndexScan) bool {
		return scan.NodeType == "Index Scan" && scan.Relation == "issue_backlink_counts" && scan.Index == "issue_backlink_counts_pkey" &&
			strings.Contains(scan.Cond, "part = ANY (") && strings.Contains(scan.Cond, call)
	})
	if !probed {
		t.Errorf("the stored read's generic plan reads issue_backlink_counts by no index scan of issue_backlink_counts_pkey whose condition is part = ANY (%s...):\n%s", call, plan)
	}
	t.Logf("%d rows; the generic plan, %s after the start:\n%s", rows, time.Since(started).Round(time.Millisecond), plan)
}

func TestScopedBacklinkPartsUpgradePreservesThePreviousReaderAndWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := store.Open(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the upgrade database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	const previousMigration, migration = 20261224050014, 20261225212258
	if err := database.MigrateThrough(ctx, previousMigration); err != nil {
		t.Fatalf("migrate through the previous keys function: %v", err)
	}
	author, credential := refstest.BacklinkReaderParts(t, database.Pool, VisibilityArg(backlinkAlice))
	scoped := refstest.BacklinkReaderScopedPart(t, database.Pool, VisibilityArg(backlinkAlice))
	previous := map[string]int{"": 7, author.Key: 3, credential.Key: 5}
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		storeBacklinkParts(t, tx, "UPGRADE-1", "previous", previous)
	})
	readPrevious := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `
			select sum(count)::int from issue_backlink_counts
			where issue_key = 'UPGRADE-1' and definition_id = 'previous'
				and part = any(public.issue_backlink_count_keys_43c5aa757039($1::jsonb))
		`, VisibilityArg(model.BrowserActor("alice"))).Scan(&count); err != nil {
			t.Fatalf("read with the previous keys function: %v", err)
		}
		return count
	}
	if got := readPrevious(); got != 15 {
		t.Fatalf("before the upgrade the previous read = %d, want 15", got)
	}
	if err := database.MigrateThrough(ctx, migration); err != nil {
		t.Fatalf("apply the scoped-parts expansion: %v", err)
	}
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		storeBacklinkParts(t, tx, "UPGRADE-1", "current", map[string]int{
			"": 7, author.Key: 3, credential.Key: 5, scoped.Key: 11,
		})
		storeBacklinkParts(t, tx, "UPGRADE-2", "previous", previous)
	})
	if got := readPrevious(); got != 15 {
		t.Errorf("after the upgrade the previous read = %d, want its own three parts, 15", got)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, `
		select sum(count)::int from issue_backlink_counts
		where issue_key = 'UPGRADE-1' and definition_id = 'current' and part = any(`+
		backlinkKeysFunction.call("$1::jsonb")+`)`, VisibilityArg(model.BrowserActor("alice"))).Scan(&count); err != nil || count != 26 {
		t.Errorf("the upgraded scoped reader = %d (%v), want 26", count, err)
	}
	if err := database.MigrateThrough(ctx, previousMigration); err != nil {
		t.Fatalf("an earlier migration target over the expanded schema: %v", err)
	}
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		storeBacklinkParts(t, tx, "UPGRADE-3", "previous", previous)
	})
	if got := readPrevious(); got != 15 {
		t.Errorf("the previous read after returning to the earlier target = %d, want 15", got)
	}
}

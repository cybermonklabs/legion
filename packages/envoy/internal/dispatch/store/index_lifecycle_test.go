package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestIndexLifecycleNamesRoundTripWithoutCollisions(t *testing.T) {
	t.Parallel()
	rows := []struct {
		schema, index, entry string
	}{
		{"public", "ordinary", "public.ordinary"},
		{"a.b", "c", `["a.b","c"]`},
		{"a", "b.c", `["a","b.c"]`},
		{"public", "index with spaces", `["public","index with spaces"]`},
		{"public", `index"quoted`, `["public","index\"quoted"]`},
		{"public", "index ", `["public","index "]`},
		{"public", "index", "public.index"},
		{" schema\t", "index\n,[]\\", `[" schema\t","index\n,[]\\"]`},
	}
	seen := map[string]bool{}
	var text strings.Builder
	text.WriteString("# lifecycle entries\n\n")
	var want []string
	for _, row := range rows {
		got := IndexLifecycleName(row.schema, row.index)
		if got != row.entry {
			t.Errorf("IndexLifecycleName(%q, %q) = %q, want %q", row.schema, row.index, got, row.entry)
		}
		if seen[got] {
			t.Errorf("duplicate lifecycle identity %q", got)
		}
		seen[got] = true
		if schema, index, ok := ParseIndexLifecycleName(got); !ok || schema != row.schema || index != row.index {
			t.Errorf("ParseIndexLifecycleName(%q) = %q, %q, %t; want %q, %q, true", got, schema, index, ok, row.schema, row.index)
		}
		text.WriteString(row.entry + "\n")
		want = append(want, row.entry)
	}
	if got := NoLongerOwedIndexesIn(text.String()); !slices.Equal(got, want) {
		t.Errorf("the file round trip = %q, want %q", got, want)
	}
	if got := NoLongerOwedIndexesIn(" [ \"public\", \"index \" ] \n"); !slices.Equal(got, []string{`["public","index "]`}) {
		t.Errorf("a formatted JSON pair reads as %q, want the canonical identity with its trailing space", got)
	}
	for _, entry := range []string{"index", ".index", "public.", "a.b.c", " public.index", "public.index ", `public."index"`, `[]`, `["public"]`, `["public","index","other"]`, `["public",null]`, `["","index"]`} {
		if _, _, ok := ParseIndexLifecycleName(entry); ok {
			t.Errorf("ParseIndexLifecycleName(%q) accepted a malformed or ambiguous entry", entry)
		}
	}
}

func TestQuotedIndexLifecycleStopsOwingOnlyTheListedIdentity(t *testing.T) {
	t.Parallel()
	set := loadFiles(t,
		`create schema "a.b"; create schema a; create table "a.b".t (n int); create table a.t (n int); create table public.t (n int)`,
		string(markedBuildText(`c`, `"a.b".t (n)`)),
		string(markedBuildText(`"b.c"`, `a.t (n)`)),
		string(markedBuildText(`"index "`, `public.t (n)`)),
		string(markedBuildText(`"index"`, `public.t (n)`)),
		string(markedBuildText(`"index with ""quotes"`, `public.t (n)`)),
	)
	listed := NoLongerOwedIndexesIn(`["a.b","c"]
["public","index "]
["public","index with \"quotes"]
`)
	got := owableIn(set, listed)
	if len(got) != 2 || got[0].Schema != "a" || got[0].Index != "b.c" || got[1].Schema != "public" || got[1].Index != "index" {
		t.Fatalf("the listed set owes %+v, want only a / b.c and public / index", got)
	}
	for _, form := range []struct {
		name string
		list []string
		want int
	}{
		{"no release listed the index", nil, 3},
		{"the release lists each exact identity", listed, 0},
		{"a colliding display and a trimmed name do not list it", []string{`["a","b.c"]`, "public.index"}, 3},
	} {
		t.Run(form.name, func(t *testing.T) {
			retired := []string{`["a.b","c"]`, `["public","index "]`, `["public","index with \"quotes"]`}
			if refusals := ReleaseOrderRefusals(set, retired, form.list); len(refusals) != form.want {
				t.Errorf("retirements have %d refusals, want %d:\n%s", len(refusals), form.want, strings.Join(refusals, "\n"))
			}
		})
	}
}

func TestDeclaredIndexCleanupMatchesExactLifecycleNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	for _, sql := range []string{
		`create schema "a.b"`,
		`create schema a`,
		`create table "a.b".t (n int)`,
		`create table a.t (n int)`,
		`create table public.t (n int)`,
		indexBuildDeclarations,
	} {
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	rows := []struct{ schema, index string }{
		{"a.b", "c"}, {"a", "b.c"}, {"public", "index "}, {"public", "index"}, {"public", `index with "quotes`},
	}
	for i, row := range rows {
		if _, err := database.Pool.Exec(ctx, declareIndexBuild, i+1, row.schema, "t", row.index, false); err != nil {
			t.Fatal(err)
		}
	}
	database.noLongerOwed = NoLongerOwedIndexesIn(`["a.b","c"]
["public","index "]
["public","index with \"quotes"]
`)
	declared, err := database.DeclaredIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(declared) != 2 || declared[0].Schema != "a" || declared[0].Index != "b.c" || declared[1].Schema != "public" || declared[1].Index != "index" {
		t.Errorf("DeclaredIndexes = %+v, want only a / b.c and public / index", declared)
	}
	var remaining int
	if err := database.Pool.QueryRow(ctx, "select count(*) from public.index_build_declarations").Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 {
		t.Errorf("declaration cleanup kept %d rows, want 2", remaining)
	}
}

func TestDeclaredIndexBaselineDropLeavesTheBuildOwed(t *testing.T) {
	t.Parallel()
	for _, baseline := range []bool{true, false} {
		t.Run(fmt.Sprint(baseline), func(t *testing.T) {
			later := pgmigrate.Migration{Version: 2, SQL: "drop index ib_owed"}
			if baseline {
				later.Baseline = &pgmigrate.Baseline{}
			}
			if got := droppedAfter(&setTexts{set: []pgmigrate.Migration{later}}, 1, "public", "ib_owed"); got == baseline {
				t.Errorf("baseline %t: droppedAfter = %t, want %t", baseline, got, !baseline)
			}
		})
	}
}

func TestQuotedRetirementIdentityDoesNotMatchACollidingName(t *testing.T) {
	t.Parallel()
	index := retiredIndex{schema: "a.b", name: "c"}
	if got := index.lifecycleName(index.name); got != `["a.b","c"]` {
		t.Errorf("retirement identity = %q, want [\"a.b\",\"c\"]", got)
	}
	if indexListed([]string{`["a","b.c"]`}, index.schema, index.name) {
		t.Error("a different schema/index pair with the same display matched the retirement")
	}
	if got := (OwableIndex{Schema: "a.b", Table: "table ", Index: "c"}).qualifiedTable(); got != "a.b.table " {
		t.Errorf("alert table = %q, want unchanged raw schema.name", got)
	}
}

func TestDropCandidatesPreserveEveryReadableLiteralForm(t *testing.T) {
	t.Parallel()
	target := pgmigrate.RelationName{Name: "ib_spelled"}
	readsADrop := func(t *testing.T, sql string) bool {
		t.Helper()
		statements, err := pgmigrate.ReadStatements(sql)
		if err != nil {
			t.Fatalf("the authoritative reader refuses %q: %v", sql, err)
		}
		return slices.ContainsFunc(statements, func(st pgmigrate.Statement) bool {
			drop, ok := st.(pgmigrate.IndexDropStatement)
			return ok && slices.ContainsFunc(drop.Indexes, target.Same)
		})
	}
	for _, sql := range []string{
		"do $$ begin execute format('dr'\n'op index ib_spelled'); end $$",
		"do $$ begin execute format('drop in'\n'dex ib_spelled'); end $$",
		"do $$ begin execute format('drop index ib_'\n'spelled'); end $$",
		"do $$ begin execute format('dr'\n-- 'a joined literal'\n'op index ib_'\n'spelled'); end $$",
		"do 'begin drop index ib_spelled; end'",
		"do 'begin dr'\n'op index ib_spelled; end'",
		`do 'begin drop index U&"ib\005Fspelled"; end'`,
		`drop index U&"ib\005Fspelled"`,
		"create function f() returns void language plpgsql as 'begin dr'\n'op index ib_spelled; end'",
		"do $$ begin execute format('dr'\n'op index ib_spelled_other'); end $$",
		"do 'begin drop index ib_spelled_other; end'",
		"select 'drop index ib_spelled'",
		"insert into t (a, b) values ('x', 'y');\ncomment on table t is 'drop index ib_spelled_other'",
		"-- drop index ib_spelled\nselect 1",
		"drop table ib_spelled",
	} {
		t.Run(sql, func(t *testing.T) {
			want := readsADrop(t, sql)
			texts := &setTexts{set: []pgmigrate.Migration{{Version: 2, SQL: sql}}}
			if got := texts.dropsIndex(0, target); got != want {
				t.Errorf("the prefilter finds a drop of ib_spelled: %t; the authoritative reader: %t", got, want)
			}
			set := []pgmigrate.Migration{
				{Version: 1, NonTransactional: true, SQL: string(markedBuildText("ib_spelled", "t (n)"))},
				{Version: 2, SQL: sql},
			}
			if owed := owableIn(set, nil); (len(owed) == 0) != want {
				t.Errorf("the set owes %+v after the later migration; the authoritative reader drops it: %t", owed, want)
			}
		})
	}
	for _, split := range []string{
		"do $$ begin execute format('dr'\n'op index ib_spelled'); end $$",
		"do 'begin dr'\n'op index ib_spelled; end'",
		"do $$ begin execute format('drop index ib_'\n'spelled'); end $$",
	} {
		if !readsADrop(t, split) {
			t.Errorf("the authoritative reader reads no drop in %q, so no split keyword or name is covered", split)
		}
	}
}

func TestQuotedMarkedBuildListsThenRetiresThroughTheCatalog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	const name = `index with "quotes. `
	const key = `["public","index with \"quotes. "]`
	set := loadFiles(t, "create table lifecycle_t (n int)",
		string(markedBuildText(`"index with ""quotes. "`, "lifecycle_t (n)")))
	database.migrations = set
	database.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) {
		return database.LargeTableBytes() + 1, nil
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	owed, err := database.OwedIndexes(ctx)
	if err != nil || len(owed) != 1 || owed[0].Index != name {
		t.Fatalf("before listing, owed = %+v, %v; want the exact quoted name", owed, err)
	}
	listed := NoLongerOwedIndexesIn(key + "\n")
	listingRelease := &Store{Pool: database.Pool, migrations: set, noLongerOwed: listed}
	if owed, err := listingRelease.OwedIndexes(ctx); err != nil || len(owed) != 0 {
		t.Fatalf("after listing, owed = %+v, %v; want none", owed, err)
	}
	if declared, err := listingRelease.DeclaredIndexes(ctx); err != nil || len(declared) != 0 {
		t.Fatalf("after listing, declared = %+v, %v; want none", declared, err)
	}
	if refused := ReleaseOrderRefusals(set, []string{key}, nil); len(refused) != 1 {
		t.Fatalf("retirement without a listing release has %d refusals, want 1", len(refused))
	}
	if refused := ReleaseOrderRefusals(set, []string{key}, listed); len(refused) != 0 {
		t.Fatalf("retirement after listing is refused: %v", refused)
	}
	if _, err := database.Pool.Exec(ctx, set[1].SQL); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create index "index with ""quotes." on lifecycle_t (n)`); err != nil {
		t.Fatal(err)
	}
	conn := connectForTest(t, ctx, database)
	index := retiredIndex{schema: "public", table: "lifecycle_t", name: name,
		definition: "CREATE INDEX %I ON public.lifecycle_t USING btree (n)"}
	dropped, err := retireIndex(ctx, conn, database.locking, index, retirementHooks{})
	if err != nil || !slices.Equal(dropped, []string{key}) {
		t.Fatalf("retireIndex = %q, %v; want only %q", dropped, err, key)
	}
	var gone, kept bool
	if err := database.Pool.QueryRow(ctx, `select
		exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and c.relname = $1),
		exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and c.relname = $2)`,
		name, strings.TrimSuffix(name, " ")).Scan(&gone, &kept); err != nil {
		t.Fatal(err)
	}
	if gone || !kept {
		t.Errorf("after retirement, exact name stands %t and trimmed sibling stands %t; want false, true", gone, kept)
	}
}

func TestOwedBuildRetryOrderUsesLosslessLifecycleNames(t *testing.T) {
	t.Parallel()
	first := OwedIndex{OwableIndex: OwableIndex{Schema: "a.b", Index: "c", Version: 1}}
	colliding := OwedIndex{OwableIndex: OwableIndex{Schema: "a", Index: "b.c", Version: 2}}
	spaced := OwedIndex{OwableIndex: OwableIndex{Schema: "public", Index: "index ", Version: 3}}
	for _, row := range []struct {
		last []string
		want []int
	}{
		{[]string{`["a.b","c"]`}, []int{2, 3, 1}},
		{[]string{`["a","b.c"]`}, []int{1, 3, 2}},
		{[]string{`["public","index "]`}, []int{1, 2, 3}},
		{[]string{"public.index"}, []int{1, 2, 3}},
	} {
		ordered := inBuildOrder([]OwedIndex{first, colliding, spaced}, row.last)
		var versions []int
		for _, index := range ordered {
			versions = append(versions, index.Version)
		}
		if !slices.Equal(versions, row.want) {
			t.Errorf("last %q orders versions %v, want %v", row.last, versions, row.want)
		}
	}
}

func TestOwedBuildKeysPreserveQuotedNamesAndRawFailureFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	database.migrations = loadFiles(t,
		"create table lifecycle_jobs (n int); insert into lifecycle_jobs values (1), (1)",
		"-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists \"failed.name \" on lifecycle_jobs (n)",
		string(markedBuildText(`"failed.name"`, "lifecycle_jobs (n)")))
	database.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) {
		return database.LargeTableBytes() + 1, nil
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const failed, sibling = `["public","failed.name "]`, `["public","failed.name"]`
	var seen []string
	built, err := database.BuildOwedIndexes(ctx, func(name string) bool {
		seen = append(seen, name)
		return name == failed
	}, nil)
	if err != nil || !slices.Equal(built, []string{sibling}) || !slices.Equal(seen, []string{failed, sibling}) {
		t.Fatalf("build with one name left alone = %q, %v; callback saw %q, want only %q built and exact callback keys", built, err, seen, sibling)
	}
	_, err = database.BuildOwedIndexes(ctx, nil, nil)
	var failure *IndexBuildFailure
	if !errors.As(err, &failure) {
		t.Fatalf("the duplicate unique build returned %v, want IndexBuildFailure", err)
	}
	if failure.Index != "public.failed.name " || failure.Table != "public.lifecycle_jobs" || failure.LifecycleName != failed {
		t.Errorf("failure = %+v, want the raw display fields and lifecycle key %q", failure, failed)
	}
	missing := OwedIndex{OwableIndex: OwableIndex{Schema: "a.b", Table: "t", Index: "c", Version: 100}}
	_, err = database.buildOwed(ctx, owedRound{}, missing)
	var retry *OwedIndexRetry
	if !errors.As(err, &retry) || retry.Index != "a.b.c" || retry.LifecycleName != `["a.b","c"]` {
		t.Errorf("a missing migration retry = %+v, want raw a.b.c and the exact lifecycle key", err)
	}
}

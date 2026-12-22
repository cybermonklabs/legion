package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// scopeHistory writes the project TREES, whose issues take every shape the one tree step
// (legion.TreeAbove) and the scope walks' stopping rules turn on, beside the project OTHER:
//
//   - T-1 is a root with T-2 below it by the parent link and T-3 below T-2; T-4 has no parent and
//     the daemon reports it in T-1's tree, and T-5 stands below T-4 by its parent link;
//   - T-6's parent is T-2, and the daemon reports it in T-20's tree, so it leaves T-1's; T-7
//     stands below T-6 by its parent link, and T-17 is reported in the tree T-7 names, a tree
//     that is no root;
//   - T-8's parent is T-1, and the daemon reports T-8 as its own tree, so nothing stands above
//     it; T-9 stands below T-8;
//   - T-10 and T-11 are each other's parent, a chain that loops;
//   - T-12 is reported in a tree of another project (OTHER-1), and T-16's parent is OTHER-1;
//     T-18 is reported in that tree too, with T-19 below it by its parent link, so T-12, T-18
//     and T-19 are one tree whose root no issue of TREES holds, and T-16 is no issue of it;
//   - T-13's tree was T-1 and is now `null`, the daemon naming none any more; T-14's tree is a
//     JSON number and T-15's the empty string, which name no tree either: all three stand below
//     their parents (T-3, T-3 and T-2);
//   - OTHER-2's daemon names the tree T-1, under the project OTHER, which is no tree of TREES.
//
// Beside them stand unrelated TREES issues, U-<n>, under roots of their own, each with a reported
// tree and a phase, many times the rows of every tree above: what a read of the trees above must
// not read.
func scopeHistory(t *testing.T, unrelated int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('TREES', 'TREES', 'alice'), ('OTHER', 'OTHER', 'alice')`)
	number := 0
	issue := func(key, project, parent string) {
		t.Helper()
		number++
		var link *string
		if parent != "" {
			link = &parent
		}
		exec(`insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
			values ($1, $2, $3::int, $1, 'in_progress', lpad($3::int::text, 8, '0'), $4, '{"kind":"user","id":"alice"}'::jsonb, $5)`,
			key, project, number, link, after(float64(number)))
	}
	moment := 0
	observe := func(project, key, field, value string) {
		t.Helper()
		moment++
		exec(`insert into legion_observations (project, issue_key, field, value, observed_at) values ($1, $2, $3, $4::jsonb, $5)`,
			project, key, field, value, after(float64(moment)/60))
	}
	tree := func(key, value string) { observe("TREES", key, legion.FieldTree, value) }

	issue("OTHER-1", "OTHER", "")
	issue("OTHER-2", "OTHER", "OTHER-1")
	observe("OTHER", "OTHER-2", legion.FieldTree, `"T-1"`)
	for _, one := range []struct{ key, parent string }{
		{"T-1", ""}, {"T-2", "T-1"}, {"T-3", "T-2"}, {"T-4", ""}, {"T-5", "T-4"}, {"T-20", ""}, {"T-6", "T-2"},
		{"T-7", "T-6"}, {"T-17", ""}, {"T-8", "T-1"}, {"T-9", "T-8"}, {"T-10", ""}, {"T-11", "T-10"},
		{"T-12", ""}, {"T-13", "T-3"}, {"T-14", "T-3"}, {"T-15", "T-2"}, {"T-16", "OTHER-1"}, {"T-18", ""}, {"T-19", "T-18"},
	} {
		issue(one.key, "TREES", one.parent)
	}
	exec(`update issues set parent_key = 'T-11' where key = 'T-10'`)
	tree("T-4", `"T-1"`)
	tree("T-6", `"T-20"`)
	tree("T-17", `"T-7"`)
	tree("T-8", `"T-8"`)
	tree("T-12", `"OTHER-1"`)
	tree("T-18", `"OTHER-1"`)
	tree("T-13", `"T-1"`)
	tree("T-13", `null`)
	tree("T-14", `5`)
	tree("T-15", `""`)
	for _, key := range []string{"T-1", "T-2", "T-4", "T-7", "T-9", "T-13"} {
		observe("TREES", key, legion.FieldPhase, `"implementing"`)
	}
	exec(`
		insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
		select 'U-' || n, 'TREES', 1000 + n, 'An unrelated issue', 'in_progress', lpad((1000 + n)::text, 8, '0'),
			case when n % 2 = 0 then 'U-' || (n - 1) end, '{"kind":"user","id":"alice"}'::jsonb, $2
		from generate_series(1, $1::int) as n`, unrelated, after(-1))
	exec(`
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select 'TREES', 'U-' || n, field, value, $2
		from generate_series(1, $1::int) as n,
			lateral (values ('tree', to_jsonb('U-' || (n - (n + 1) % 2))), ('phase', '"testing"'::jsonb)) as observed (field, value)`,
		unrelated, after(-1))
	exec(`analyze issues, legion_current`)
	return database
}

// scopeSeeds is the seed sets the scope tests walk from: each issue of TREES alone, a key of
// another project and a key no project holds, and sets of several keys across trees.
func scopeSeeds(whole *Population) [][]string {
	seeds := [][]string{{"OTHER-1"}, {"NOPE-1"}, {"T-3", "T-9"}, {"T-7", "T-12"}, {"T-10", "T-16", "T-5"}}
	for _, key := range whole.Keys {
		if strings.HasPrefix(key, "T-") {
			seeds = append(seeds, []string{key})
		}
	}
	return seeds
}

// wholeLinks is every issue of a whole read by the issue its one tree step names (legion.TreeAbove),
// from what the whole read holds of it: the tests' own reading of the project's links.
func wholeLinks(whole *Population) map[string]string {
	links := map[string]string{}
	for _, key := range whole.Keys {
		issue := whole.Issues[key]
		links[key], _ = legion.TreeAbove(key, legion.TreeNode{Tree: issue.Tree, Parent: issue.Parent})
	}
	return links
}

// parentsAbove is every issue above keys by the parent link alone that the whole read holds, the
// issues a narrow read holds beside its scope for the depth of an issue in its tree (treeDepth).
func parentsAbove(whole *Population, keys []string) map[string]bool {
	above := map[string]bool{}
	for _, key := range keys {
		for at := whole.Issues[key].Parent; at != "" && !above[at]; {
			issue := whole.Issues[at]
			if issue == nil {
				break
			}
			above[at] = true
			at = issue.Parent
		}
	}
	return above
}

// TestTheScopeWalkInTheDatabaseIsTheScopeOfTheWholeProject: the one statement that walks a scope
// in the database (scopeWalk) answers the scope treeScopeKeys answers over every issue of the
// project, for every issue of a history of every shape the tree step and the walks' stopping rules
// turn on (scopeHistory), and for sets of several keys. metrics.ProjectTreeLinks, the links of the
// whole project the consumer reads where its keys are many, answers the whole read's links, and:
//
//   - metrics.TreeLinksOf answers the scope's issues, each with the issue the whole project's
//     links name above it, and no other issue;
//   - a narrow read (ReadIssues) holds the scope and the parents above it alone, and its own
//     treeScopeKeys, over the issues it holds, answers the same scope;
//   - a narrow read places every issue of the scope under the root the whole read places it under,
//     with the same children;
//   - a narrow read places every issue the whole read places under the root of an issue of the
//     scope under that root too, which keepTreeAsks and classify compare with the root of an issue
//     the narrow read may not hold: the issues of a tree whose root no issue of TREES holds (T-12,
//     T-18 and T-19 under OTHER-1) among them.
func TestTheScopeWalkInTheDatabaseIsTheScopeOfTheWholeProject(t *testing.T) {
	database := scopeHistory(t, 40)
	ctx := t.Context()
	whole, err := ReadProject(ctx, database.Pool, "TREES", after(48))
	if err != nil {
		t.Fatalf("read TREES whole: %v", err)
	}
	links := wholeLinks(whole)
	project, err := ProjectTreeLinks(ctx, database.Pool, "TREES")
	if err != nil {
		t.Fatalf("read TREES's links whole: %v", err)
	}
	if !maps.Equal(project, links) {
		t.Errorf("ProjectTreeLinks answers %v, and the whole read's links are %v", project, links)
	}
	for _, key := range []string{"T-12", "T-18", "T-19"} {
		if root := whole.TreeRoot(key); root != "OTHER-1" {
			t.Fatalf("the whole read puts %s under %s, want OTHER-1, so the history holds no tree whose root TREES does not hold", key, root)
		}
	}
	walked := 0
	for _, seeds := range scopeSeeds(whole) {
		want := whole.treeScopeKeys(seeds)
		got, err := TreeLinksOf(ctx, database.Pool, "TREES", seeds)
		if err != nil {
			t.Fatalf("read the links of %v: %v", seeds, err)
		}
		if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, slices.Sorted(slices.Values(want))) {
			t.Errorf("the links of %v hold %v, and the scope of the whole project is %v", seeds, keys, want)
		}
		for key, up := range got {
			if up != links[key] {
				t.Errorf("the links of %v put %q above %s, and the whole project's put %q", seeds, up, key, links[key])
			}
		}
		narrow, err := ReadIssues(ctx, database.Pool, "TREES", seeds, nil, after(48), nil)
		if err != nil {
			t.Fatalf("read %v narrowly: %v", seeds, err)
		}
		if scope := narrow.treeScopeKeys(seeds); !slices.Equal(scope, want) {
			t.Errorf("the narrow read of %v walks the scope %v, and the whole project's is %v", seeds, scope, want)
		}
		parents := parentsAbove(whole, want)
		for _, key := range narrow.Keys {
			if !slices.Contains(want, key) && !parents[key] {
				t.Errorf("the narrow read of %v holds %s, which is neither in its scope %v nor a parent above it", seeds, key, want)
			}
		}
		for key := range parents {
			if narrow.Issues[key] == nil {
				t.Errorf("the narrow read of %v holds no %s, a parent above its scope %v", seeds, key, want)
			}
		}
		for _, key := range want {
			if got, root := narrow.TreeRoot(key), whole.TreeRoot(key); got != root {
				t.Errorf("the narrow read of %v puts %s under %s, and the whole read under %s", seeds, key, got, root)
			}
			// A scope issue the narrow read does not hold is a failure to report, not a nil to
			// dereference: a panic would end the test binary and every test after this one.
			held := narrow.Issues[key]
			if held == nil {
				t.Errorf("the narrow read of %v holds no %s, an issue of its scope %v", seeds, key, want)
				continue
			}
			if got, children := held.Children, whole.Issues[key].Children; !slices.Equal(got, children) {
				t.Errorf("the narrow read of %v gives %s the children %v, and the whole read %v", seeds, key, got, children)
			}
		}
		roots := map[string]bool{}
		for _, key := range want {
			roots[whole.TreeRoot(key)] = true
		}
		for _, key := range whole.Keys {
			if root := whole.TreeRoot(key); roots[root] && narrow.TreeRoot(key) != root {
				t.Errorf("the whole read puts %s under %s, the root of an issue of the scope %v of %v, and the narrow read under %s",
					key, root, want, seeds, narrow.TreeRoot(key))
			}
		}
		walked += len(want)
		t.Logf("%v: the scope %v", seeds, want)
	}
	if walked == 0 {
		t.Fatal("every scope walked was empty, which compares nothing")
	}
}

// TestTheScopeWalkReadsTheTreesThroughTheirIndexes: the scope walk of a narrow read
// (scopeIssuesStatement) and of the facts consumer's links (scopeLinksStatement), from T-3, reads
// issues and legion_current through their indexes alone, under the plan for its values and the
// generic plan, both with sequential scans off, and reads no more rows of either than the walk's
// own probes answer: one probe of each table for each issue it reaches, and one range of each
// index of the step down for each issue of the scope. Beside the trees stand 400 unrelated issues
// of TREES, each with its reported tree and phase in legion_current, which a read of the project's
// rows would read.
//
// Control: the same statements with legion_current_tree_above dropped, in a rolled-back
// transaction, read the project's `tree` rows to find the issues each scope issue holds, and fail
// the bound. The drop reads `if exists`: on a database without the owable indexes
// (storetest.WithoutOwableIndexesEnv) no legion_current_tree_above stands.
func TestTheScopeWalkReadsTheTreesThroughTheirIndexes(t *testing.T) {
	const unrelated = 400
	database := scopeHistory(t, unrelated)
	ctx := t.Context()
	whole, err := ReadProject(ctx, database.Pool, "TREES", after(48))
	if err != nil {
		t.Fatalf("read TREES whole: %v", err)
	}
	seeds := []string{"T-3"}
	scope := whole.treeScopeKeys(seeds)
	held := len(scope) + len(parentsAbove(whole, scope))
	// Each issue reached costs a probe of issues and of legion_current twice over at most (the walk
	// up, the walk down and the final read each probe it once), and each scope issue a range of each
	// index of the step down, whose rows are the issues below it. Four times the issues held bounds
	// that whatever the walk revisits, and stays far below the 800 rows of the unrelated issues.
	bound := int64(4 * (held + 1))
	if bound*2 >= unrelated {
		t.Fatalf("the bound %d is no tenth of the %d unrelated issues, so it cannot tell a read of the trees from one of the project", bound, unrelated)
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	// Both statements take the project, the seeds and no filed issue: the same values, under the plan
	// for them and, as types and literals, under the generic plan.
	args := []any{"TREES", seeds, []string{}}
	types := []string{"text", "text[]", "text[]"}
	literals := []string{"'TREES'", pgTextArrayLiteral(seeds), "'{}'::text[]"}
	statements := []struct{ name, sql string }{
		{"scopeIssuesStatement", scopeIssuesStatement},
		{"scopeLinksStatement", scopeLinksStatement},
	}
	check := func(tb testing.TB, name, mode string, plan json.RawMessage) {
		tb.Helper()
		if unkeyed := explaintest.ScansWithoutIndexCond(tb, plan); len(unkeyed) > 0 {
			tb.Errorf("%s (%s): scans without an index condition: %v\n%s", name, mode, unkeyed, explaintest.Outline(tb, plan))
		}
		_, byTable := rowsReadByTable(tb, plan)
		for _, table := range []string{"issues", "legion_current"} {
			if byTable[table] > bound {
				tb.Errorf("%s (%s): read %d rows of %s, bound %d (four times the %d issues the walk holds)\n%s",
					name, mode, byTable[table], table, bound, held, explaintest.Outline(tb, plan))
			}
		}
	}
	for at, statement := range statements {
		custom := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, statement.sql, []string{"set local enable_seqscan = off"}, args...)
		check(t, statement.name, "the plan for its values", custom)
		generic := explaintest.AnalyzedGenericPlan(t, ctx, connection, fmt.Sprintf("scope_walk_%d", at), statement.sql,
			types, literals, "set local enable_seqscan = off")
		check(t, statement.name, "the generic plan", generic)
		_, read := rowsReadByTable(t, custom)
		t.Logf("%s from %v: the scope %v (%d issues held), read %d rows of issues and %d of legion_current, bound %d",
			statement.name, seeds, scope, held, read["issues"], read["legion_current"], bound)

		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the control's transaction: %v", err)
		}
		if _, err := tx.Exec(ctx, `drop index if exists legion_current_tree_above`); err != nil {
			t.Fatalf("drop legion_current_tree_above for the control: %v", err)
		}
		control := explaintest.AnalyzedPlanUnder(t, ctx, tx, statement.sql, []string{"set local enable_seqscan = off"}, args...)
		if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatalf("roll the control back: %v", err)
		}
		explaintest.RequireControlFails(t, statement.name+" with legion_current_tree_above dropped", "the control",
			"a walk down the reported trees through their index from one that reads every `tree` row of the project", control,
			func(tb testing.TB) { check(tb, statement.name, "the control", control) })
	}
}

// TestTheIntakeRecordsAReportedTreeOfAnyLength: the daemon's `tree` is any string it sends, and the
// index of the scope walk's step down (legion_current_tree_above) holds a hash of it, so an
// observation whose tree is 10,016 characters, beyond the 2,704 bytes a B-tree entry holds even
// once compressed, is recorded: its row stands in legion_observations and legion_current names the
// tree. A narrow read of the issue then puts the issue under no tree of the project, as a whole
// read does, since no issue has that key.
//
// Control, first, on the history before the write: the same write in a rolled-back transaction,
// with a B-tree of the project and the tree's text in place of the hash index, fails, as the
// intake's write would. Its drop of the hash index reads `if exists`, as the scope walk's control's
// does.
func TestTheIntakeRecordsAReportedTreeOfAnyLength(t *testing.T) {
	database := scopeHistory(t, 0)
	ctx := t.Context()
	const write = `insert into legion_observations (project, issue_key, field, value, observed_at)
		values ('TREES', 'T-9', 'tree', to_jsonb((select string_agg(md5(n::text), '') from generate_series(1, 313) as n)), $1)`
	func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the control's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `drop index if exists legion_current_tree_above`); err != nil {
			t.Fatalf("drop legion_current_tree_above for the control: %v", err)
		}
		if _, err := tx.Exec(ctx, `create index legion_current_tree_above on legion_current (project, (value #>> '{}')) where field = 'tree'`); err != nil {
			t.Fatalf("build the B-tree for the control: %v", err)
		}
		if _, err := tx.Exec(ctx, write, after(40)); err == nil {
			t.Fatal("the control recorded a tree of 10,016 characters under a B-tree of its text, so the test cannot tell the hash index from it")
		} else {
			t.Logf("the control's write under a B-tree of the tree's text fails as the intake's would: %v", err)
		}
	}()

	if _, err := database.Pool.Exec(ctx, write, after(40)); err != nil {
		t.Fatalf("record a tree of 10,016 characters: %v", err)
	}
	var length int
	if err := database.Pool.QueryRow(ctx, `select length(value #>> '{}') from legion_current
		where project = 'TREES' and issue_key = 'T-9' and field = 'tree'`).Scan(&length); err != nil || length != 10016 {
		t.Fatalf("legion_current holds T-9's tree as %d characters (%v), want the 10,016 recorded", length, err)
	}
	whole, err := ReadProject(ctx, database.Pool, "TREES", after(48))
	if err != nil {
		t.Fatalf("read TREES whole: %v", err)
	}
	narrow, err := ReadIssues(ctx, database.Pool, "TREES", []string{"T-9"}, nil, after(48), nil)
	if err != nil {
		t.Fatalf("read T-9 narrowly: %v", err)
	}
	if got, want := narrow.TreeRoot("T-9"), whole.TreeRoot("T-9"); got != want {
		t.Errorf("the narrow read puts T-9 under %.40q, and the whole read under %.40q", got, want)
	}
}

// TestTheDepthOfAnIssueCountsAParentOutsideItsTree: an issue's depth in its tree counts the parent
// links between it and its root (computation.treeDepth), and an issue the daemon reports in its
// root's tree can have a parent the daemon reports in another tree, which stands outside the
// scope. The corpus's child INFRA-2 is reported in INFRA-1's tree with the parent INFRA-9, which
// the daemon reports in INFRA-10's tree and whose parent is INFRA-1: two links. A narrow read of
// INFRA-2 holds INFRA-9 for that count (readScopeIssues), and answers the depth the whole read
// does.
func TestTheDepthOfAnIssueCountsAParentOutsideItsTree(t *testing.T) {
	database := corpus(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", sql, err)
		}
	}
	exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('INFRA-10', 'INFRA', 10, 'Another root', 'in_progress', 'u', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(-1))
	exec(`insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
		values ('INFRA-9', 'INFRA', 9, 'A middle issue', 'in_progress', 'v', 'INFRA-1', '{"kind":"user","id":"alice"}'::jsonb, $1)`, after(-1))
	exec(`update issues set parent_key = 'INFRA-9' where key = 'INFRA-2'`)
	exec(`insert into legion_observations (project, issue_key, field, value, observed_at)
		values ('INFRA', 'INFRA-9', $1, '"INFRA-10"'::jsonb, $2), ('INFRA', 'INFRA-2', $1, '"INFRA-1"'::jsonb, $2)`, legion.FieldTree, after(0.5))

	whole, err := ReadProject(ctx, database.Pool, "INFRA", after(24))
	if err != nil {
		t.Fatalf("read INFRA whole: %v", err)
	}
	narrow, err := ReadIssues(ctx, database.Pool, "INFRA", []string{"INFRA-2"}, nil, after(24), nil)
	if err != nil {
		t.Fatalf("read INFRA-2 narrowly: %v", err)
	}
	if scope := narrow.treeScopeKeys([]string{"INFRA-2"}); slices.Contains(scope, "INFRA-9") {
		t.Fatalf("INFRA-2's scope %v holds INFRA-9, so the parent this test is about is no parent outside the scope", scope)
	}
	want, got := factsAt(whole, nil)["INFRA-2"], factsAt(narrow, nil)["INFRA-2"]
	if want.Tree != "INFRA-1" || want.TreeDepth != 2 {
		t.Fatalf("the whole read puts INFRA-2 under %q at depth %d, want INFRA-1 at 2, so the history is not the one this test is about",
			want.Tree, want.TreeDepth)
	}
	if got.Tree != want.Tree || got.TreeDepth != want.TreeDepth {
		t.Errorf("the narrow read of INFRA-2 puts it under %q at depth %d, and the whole read under %q at depth %d",
			got.Tree, got.TreeDepth, want.Tree, want.TreeDepth)
	}
}

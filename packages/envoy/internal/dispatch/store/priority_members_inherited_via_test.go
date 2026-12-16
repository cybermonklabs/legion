package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// priorityMembersInheritedViaVersion is the first of the migrations of the projects each row of
// priority_members inherits its priority through: the column and the recompute that writes it, then
// the trigger that recomputes the rows below an issue moved to another project, with its twin, then
// the progress row of the fill of the rows stored before them.
const priorityMembersInheritedViaVersion = 20261216054449

// priorityMembersInheritedViaMigrationFiles are those three migrations, in the order a runner
// applies them: the column's takes ACCESS EXCLUSIVE on priority_members for its catalog write, the
// trigger's SHARE ROW EXCLUSIVE on issues, and the fill's progress row locks no existing table.
var priorityMembersInheritedViaMigrationFiles = []migrationLockSpec{
	{"20261216054449_priority_members_inherited_via.up.sql", map[string][]string{"priority_members": {"AccessExclusiveLock"}}, []string{"priority_members"}},
	{"20261216054450_priority_members_project_trigger.up.sql", map[string][]string{"issues": {"ShareRowExclusiveLock"}}, []string{"issues"}},
	{"20261216054451_priority_members_inherited_via_fill.up.sql", map[string][]string{}, []string{"priority_members_inherited_via_fill"}},
}

// TestPriorityMembersInheritedViaMigrationsLockOneTableEach holds the three migrations of
// inherited_via to locking one existing table each above ACCESS SHARE, in the exact modes
// priorityMembersInheritedViaMigrationFiles names, and to waiting for no reader of issues,
// priority_tuples or issue_components, the tables every writer of priority_members writes first
// (requireMigrationsTakeNoAccessExclusiveLock says how).
//
// Negative control: an `alter table issues add column zz int;` added to 20261216054449 asks ACCESS
// EXCLUSIVE on issues, which the reader holds, and the test fails naming issues and
// AccessExclusiveLock as soon as that request waits.
func TestPriorityMembersInheritedViaMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, priorityMembersInheritedViaVersion, priorityMembersInheritedViaMigrationFiles,
		[]string{"issues", "priority_tuples", "issue_components"})
}

// priorityMembersPageOrderIndexVersion is 20261216074806_priority_members_page_order, the
// concurrent build of the index of each priority's members in the listing's order that carries
// every column a page held to its caller tests.
const priorityMembersPageOrderIndexVersion = 20261216074806

// TestThePriorityPageCoveringIndexBuildHoldsOffNoWriteOfPriorityMembers holds the build of
// priority_members_page_order to what TestThePriorityPageIndexBuildHoldsOffNoWriteOfPriorityMembers
// holds of the build of priority_members_order (requireTheConcurrentBuildHoldsOffNoWrite): it waits
// behind a request's open write of priority_members holding SHARE UPDATE EXCLUSIVE and nothing
// above it, a write beside it commits while it waits, and once the open write commits the index is
// valid and ready.
//
// Negative control: the same statement without `concurrently` and without the marker asks SHARE on
// priority_members behind the open write, and the test fails naming ShareLock (granted false).
func TestThePriorityPageCoveringIndexBuildHoldsOffNoWriteOfPriorityMembers(t *testing.T) {
	t.Parallel()
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: priorityMembersPageOrderIndexVersion, index: "priority_members_page_order", table: "priority_members",
		seed: []string{
			`insert into projects (key, name, default_assignee) values ('PMPO', 'Priority page covering index build', 'alice@d.example')`,
			`insert into issues (key, project_key, number, title, status, created_by, rank)
			 values ('PMPO-1', 'PMPO', 1, 'Held by the older write', 'in_progress', '{"kind":"user","id":"alice"}', '00000001'),
			        ('PMPO-2', 'PMPO', 2, 'Written beside the build', 'todo', '{"kind":"user","id":"alice"}', '00000002')`,
			`insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			 values ('issue', 'PMPO-1', 'advances', 'priority', 'page-covering', now(), '{"kind":"user","id":"alice"}', 0, true),
			        ('issue', 'PMPO-2', 'advances', 'priority', 'page-covering', now(), '{"kind":"user","id":"alice"}', 0, true)`,
		},
		older: []string{
			`update issues set status = 'testing' where key = 'PMPO-1'`,
			`set constraints issues_priority_members_fields immediate`,
		},
		beside: `update issues set status = 'in_progress' where key = 'PMPO-2'`,
	})
}

// inheritedVia is a row of priority_members as the inherited_via test reads it: its flags and the
// projects it inherits through, joined with commas in their stored order, "-" for null.
type inheritedVia struct {
	own, inherited bool
	via            string
}

// readInheritedVia reads every row of priority_members of the priority, by its issue's key.
func readInheritedVia(t *testing.T, ctx context.Context, database *Store, priority string) map[string]inheritedVia {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select issue_key, own, inherited, coalesce(array_to_string(inherited_via, ','), '-')
		from priority_members where priority_id = $1`, priority)
	if err != nil {
		t.Fatalf("read priority_members of %s: %v", priority, err)
	}
	defer rows.Close()
	read := map[string]inheritedVia{}
	for rows.Next() {
		var key string
		var row inheritedVia
		if err := rows.Scan(&key, &row.own, &row.inherited, &row.via); err != nil {
			t.Fatalf("scan priority_members of %s: %v", priority, err)
		}
		read[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read priority_members of %s: %v", priority, err)
	}
	return read
}

// requireInheritedVia fails, at stage, on each row of the priority that is not want's.
func requireInheritedVia(t *testing.T, ctx context.Context, database *Store, stage, priority string, want map[string]inheritedVia) {
	t.Helper()
	got := readInheritedVia(t, ctx, database, priority)
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if got[key] != want[key] {
			t.Errorf("%s: the row of %s is %+v, want %+v", stage, key, got[key], want[key])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		if _, wanted := want[key]; !wanted {
			t.Errorf("%s: priority_members holds a row of %s, %+v, which no issue above it gives", stage, key, got[key])
		}
	}
}

// TestPriorityMembersInheritedViaHoldsTheProjectsUpToTheNearestStatingIssue writes one chain of
// issues across three projects under a priority two of its issues state, and holds each row's
// inherited_via to the projects of the issues from the one above its own up to the nearest issue
// that states the priority, that one included: as every recompute writes it (an issue's insert
// under a parent, a relation's write), after a move of an issue on the stretch to another project
// (issues_priority_members_project), after a retraction that makes a farther issue the nearest, and
// as the fill writes it (FillPriorityMembersInheritedVia) into rows that hold none, as the rows
// stored before 20261216054449 hold none.
//
// The chain: AV-1 states the priority; BV-1 under it, AV-2 under BV-1, AV-3 under AV-2, which states
// it too, AV-4 under AV-3, and CV-1 under AV-2.
//
// Negative control: 20261216054450 without its constraint trigger (its twin alone, which then twins
// nothing and fails TestEveryTriggerThatTakesThePriorityMembersLockExclusiveHasAFlagTwin too), and
// the move's stage fails naming AV-2, AV-3 and CV-1, which keep BV's project.
func TestPriorityMembersInheritedViaHoldsTheProjectsUpToTheNearestStatingIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, latestVersion)
	const priority = "via-p"
	execFixture(t, ctx, database, "seed projects", `insert into projects (key, name, default_assignee)
		values ('AV', 'Via A', 'alice@d.example'), ('BV', 'Via B', 'alice@d.example'), ('CV', 'Via C', 'alice@d.example')`)
	issue := func(key, project string, number int, parent string) {
		t.Helper()
		var parentKey any
		if parent != "" {
			parentKey = parent
		}
		execFixture(t, ctx, database, "seed "+key, `insert into issues (key, project_key, number, title, created_by, rank, parent_key)
			values ($1, $2, $3, $1, '{"kind":"user","id":"alice"}', $4, $5)`, key, project, number, fmt.Sprintf("%08d", number), parentKey)
	}
	states := func(key string, asserted bool) {
		t.Helper()
		execFixture(t, ctx, database, fmt.Sprintf("state %s asserted %t", key, asserted), `
			insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('issue', $1, 'advances', 'priority', $2, now(), '{"kind":"user","id":"alice"}', 0, $3)`, key, priority, asserted)
	}
	issue("AV-1", "AV", 1, "")
	states("AV-1", true)
	issue("BV-1", "BV", 1, "AV-1")
	issue("AV-2", "AV", 2, "BV-1")
	issue("AV-3", "AV", 3, "AV-2")
	states("AV-3", true)
	issue("AV-4", "AV", 4, "AV-3")
	issue("CV-1", "CV", 9, "AV-2")
	via := func(projects ...string) string { return strings.Join(projects, ",") }
	requireInheritedVia(t, ctx, database, "as written", priority, map[string]inheritedVia{
		"AV-1": {own: true, via: "-"},
		"BV-1": {inherited: true, via: via("AV")},
		"AV-2": {inherited: true, via: via("AV", "BV")},
		"AV-3": {own: true, inherited: true, via: via("AV", "BV")},
		"AV-4": {inherited: true, via: via("AV")},
		"CV-1": {inherited: true, via: via("AV", "BV")},
	})

	execFixture(t, ctx, database, "move BV-1 to CV", `update issues set project_key = 'CV' where key = 'BV-1'`)
	moved := map[string]inheritedVia{
		"AV-1": {own: true, via: "-"},
		"BV-1": {inherited: true, via: via("AV")},
		"AV-2": {inherited: true, via: via("AV", "CV")},
		"AV-3": {own: true, inherited: true, via: via("AV", "CV")},
		"AV-4": {inherited: true, via: via("AV")},
		"CV-1": {inherited: true, via: via("AV", "CV")},
	}
	requireInheritedVia(t, ctx, database, "after BV-1 moved to CV", priority, moved)

	states("AV-3", false)
	retracted := maps.Clone(moved)
	retracted["AV-3"] = inheritedVia{inherited: true, via: via("AV", "CV")}
	retracted["AV-4"] = inheritedVia{inherited: true, via: via("AV", "CV")}
	requireInheritedVia(t, ctx, database, "after AV-3 retracted", priority, retracted)

	execFixture(t, ctx, database, "clear the projects", `update priority_members set inherited_via = null`)
	if _, err := database.FillPriorityMembersInheritedVia(ctx); err != nil {
		t.Fatalf("fill inherited_via: %v", err)
	}
	requireInheritedVia(t, ctx, database, "after the fill", priority, retracted)
}

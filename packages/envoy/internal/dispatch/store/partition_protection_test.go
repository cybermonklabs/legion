//go:build testhooks

package store

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// vectorPartitionOfMain makes the partition of a project as a server of a release before row security makes it.
func vectorPartitionOfMain(t *testing.T, database *Store, project string) string {
	t.Helper()
	name := "meaning_vectors_p_" + strings.ToLower(project)
	changeRow(t, database, fmt.Sprintf(`create table public.%[1]s (like public.meaning_vectors including all);
		alter table public.%[1]s add constraint %[1]s_project_check check (project_key = '%[2]s');
		alter table public.meaning_vectors attach partition public.%[1]s for values in ('%[2]s')`, name, project))
	return name
}

func requireUnprotected(t *testing.T, database *Store, when string, want ...string) {
	t.Helper()
	partitions, err := unprotectedPartitions(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, partition := range partitions {
		names = append(names, partition.Name)
	}
	if !slices.Equal(names, want) {
		t.Errorf("%s the unprotected partitions are %q, want %q", when, names, want)
	}
}

func TestRowSecurityStaysOffWhileAPartitionIsOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	closeTheLaterTables(t, database)
	requireUnprotected(t, database, "in a migrated database")
	pass := func() {
		t.Helper()
		if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('MVOURS', 'Ours', 'alice@example.test')`)
	pass()
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('MVMAIN', 'Main', 'alice@example.test')`)
	ensure(t, database, 610)
	requireUnprotected(t, database, "once this release has made a partition of each table")

	vectors, trees := vectorPartitionOfMain(t, database, "MVMAIN"), "text_trees_v611"
	changeRow(t, database, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		values ('MVMAIN', 'issue', 'MVMAIN-1', 'MVMAIN-1', 'user', 'test', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536))`)
	changeRow(t, database, `create table public.text_trees_v611 (like public.text_trees including all);
		alter table public.text_trees attach partition public.text_trees_v611 for values from (611) to (612)`)
	insertTextTrees(t, database, 611, 1, "stored by the release before")
	requireReads := func(when, want string) {
		t.Helper()
		for _, table := range []string{vectors, trees} {
			for _, role := range requestRoles {
				var rows int
				err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "set local role "+role); err != nil {
						t.Fatal(err)
					}
					return tx.QueryRow(ctx, "select count(*) from public."+table).Scan(&rows)
				})
				got := fmt.Sprintf("%d row", rows)
				if refusedByPolicy(err) {
					got = "refused"
				} else if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Errorf("%s a read of %s as %s is answered %q, want %q", when, table, role, got, want)
				}
			}
		}
	}
	requireReads("before the pass", "1 row")

	open := []string{
		"the partition meaning_vectors_p_mvmain of meaning_vectors is open to requests: a running server of this release closes it",
		"the partition text_trees_v611 of text_trees is open to requests: a running server of this release closes it",
	}
	if _, missing, err := database.turnRowSecurityOn(ctx, []rowSecurityCondition{partitionsLeftOpen}); err != nil || !slices.Equal(missing, open) {
		t.Errorf("turning row security on beside open partitions is answered %q (%v), want %q", missing, err, open)
	}
	requireSwitch(t, database, "beside open partitions", "off")
	named := func(missing []string) bool {
		return slices.ContainsFunc(missing, func(line string) bool { return slices.Contains(open, line) })
	}
	if _, missing, err := database.TurnRowSecurityOn(ctx); err != nil || !named(missing) {
		t.Errorf("the command is answered %q (%v), want the open partitions named", missing, err)
	}

	pass()
	requireUnprotected(t, database, "after the pass")
	requireReads("after the pass", "refused")
	contentWant(t, database, `select (select count(*) from meaning_vectors where project_key = 'MVMAIN') || ' ' || (select count(*) from text_trees where version = 611)`, "1 1")
	if _, missing, err := database.TurnRowSecurityOn(ctx); err != nil || named(missing) {
		t.Errorf("after the pass the command is answered %q (%v), want no partition named", missing, err)
	}

	for _, opened := range []struct {
		name, change string
		want         []string
	}{
		{"row security off", `alter table public.meaning_vectors_p_mvmain disable row level security`, []string{vectors}},
		{"a policy missing", `drop policy dispatch_row_security on public.text_trees_v611`, []string{trees}},
		{"a policy that the table has not", `create policy opened on public.meaning_vectors_p_mvmain using (true)`, []string{vectors}},
		{"a policy that a later migration gives the table", `create policy later on public.meaning_vectors as restrictive for select to dispatch_app using (project_key <> '')`,
			[]string{"meaning_vectors_default", vectors, "meaning_vectors_p_mvours"}},
	} {
		changeRow(t, database, opened.change)
		requireUnprotected(t, database, "with "+opened.name, opened.want...)
		pass()
		requireUnprotected(t, database, "after the pass that follows "+opened.name)
	}

	if _, missing, err := database.turnRowSecurityOn(ctx, []rowSecurityCondition{partitionsLeftOpen}); err != nil || len(missing) > 0 {
		t.Errorf("turning row security on beside closed partitions is answered %q (%v), want it on", missing, err)
	}
	requireSwitch(t, database, "beside closed partitions", "on")
}

//nolint:paralleltest // it replaces the process-wide logger to check the lock-timeout level.
func TestALockedPartitionWaitsForTheNextPass(t *testing.T) {
	ctx := t.Context()
	database := openTestStore(t)
	closeTheLaterTables(t, database, "meaning_vectors", "meaning_vectors_default")
	locked, free := vectorPartitionOfMain(t, database, "MVA"), vectorPartitionOfMain(t, database, "MVB")
	requireUnprotected(t, database, "before the pass", locked, free)
	reader, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(ctx) }()
	if _, err := reader.Exec(ctx, `lock table public.meaning_vectors_p_mva in access share mode`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("a locked partition ended the pass: %v", err)
	}
	requireUnprotected(t, database, "after a pass beside a read of "+locked, locked)
	if written, want := logs.String(), `level=INFO msg="dispatch: partition protection timed out" partition=`+locked; !strings.Contains(written, want) || strings.Contains(written, "level=ERROR") {
		t.Errorf("the pass logged %s, want %s and no error", written, want)
	}
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	requireUnprotected(t, database, "after the next pass")
}

// TestAPartitionOnItsWayBackIsClosedToRequests takes the vectors of a project back into a partition, one vector at a
// time. The partition first stands beside its table, then in it with a table that keeps the place of the comparison.
// Requests get every right on a new table by default, so each step has to close what it makes.
func TestAPartitionOnItsWayBackIsClosedToRequests(t *testing.T) {
	t.Parallel()
	database := openLabelTestStore(t)
	closeTheLaterTables(t, database, "meaning_vectors", "meaning_vectors_default")
	p := seedPartitionedProject(t, database, "MVBACK", 3)
	p.attach(t)
	p.hide(t)
	p.record(t, "public", 2, "cancelled")
	var stood []string
	for unfinished := true; unfinished; {
		unfinished = p.takeSlice(t, 1)
		standing := strings.Join(p.rows(t, `select relname::text || case when relispartition then ' in its table' else '' end
			from pg_class where relkind = 'r' and starts_with(relname, $1) order by relname`, p.partition), ", ")
		if !slices.Contains(stood, standing) {
			stood = append(stood, standing)
		}
		requireUnprotected(t, database, "with "+standing)
		if strings.HasSuffix(standing, "_unchecked") {
			for role, want := range map[string]int{RequestRole: 0, OpenRole: 0, "pg_read_all_data": 1} {
				var rows int
				if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
					readerSQL(t, tx, "set local role "+role)
					return tx.QueryRow(t.Context(), `select count(*) from public.`+p.partition+`_unchecked`).Scan(&rows)
				}); err != nil || rows != want {
					t.Errorf("with %s, %s reads %d rows of the comparison's place (%v), want %d", standing, role, rows, err, want)
				}
			}
		}
		open, err := tablesLeftOpen(RowSecurityClasses)(t.Context(), database.Pool)
		if err != nil {
			t.Fatal(err)
		}
		if named := strings.Join(open, "; "); strings.Contains(named, p.partition) {
			t.Errorf("with %s a request reaches rows that no policy judges: %s", standing, named)
		}
	}
	want := []string{p.partition, p.partition + " in its table, " + p.partition + "_unchecked", p.partition + " in its table"}
	if !slices.Equal(stood, want) {
		t.Errorf("on the way back there stood %q, want %q", stood, want)
	}
}

// TestAPartitionThatAServerMakesHasTheSameRightsForBothRoles: a server makes a partition long after the last run.
func TestAPartitionThatAServerMakesHasTheSameRightsForBothRoles(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	closeTheLaterTables(t, database)
	seedContentProjects(t, database)
	ensure(t, database, 603)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	made := append(readNames(t, database.Pool, `select public.meaning_vectors_partition_name(key) from projects where key = 'SEEDA'`), "text_trees_v603")
	closed := closedRelations(t, database.Pool)
	for _, name := range made {
		if !slices.Contains(closed, name) {
			t.Errorf("%s is not closed to requests as its table is", name)
		}
	}
	if faults := closedRelationFaults(t, database.Pool); len(faults) != 0 {
		t.Errorf("a request keeps %q", faults)
	}
	changeRow(t, database, `create table public.later_by_hand (id bigserial)`)
	if differences := readNames(t, database.Pool, roleDifferencesSQL); len(differences) != 0 {
		t.Errorf("after a server made partitions and a table: %s", strings.Join(differences, "; "))
	}
	changeRow(t, database, `grant select on public.text_trees_v603 to dispatch_open`)
	if got, want := readNames(t, database.Pool, roleDifferencesSQL), []string{"the roles differ on text_trees_v603/SELECT"}; !slices.Equal(got, want) {
		t.Errorf("control: with a right on one partition the comparison finds %q, want %q", got, want)
	}
}

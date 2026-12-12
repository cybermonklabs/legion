package graphcensus

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCensusPriorityMembersReadsEachCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPriorityProject(t, database, "ACME")
	createPriorityNode(t, database, "copy-census")
	root := insertPriorityIssue(t, database, "ACME", 1, nil)
	writeAdvance(t, database, root, "copy-census", true)
	if _, err := database.Pool.Exec(ctx, `update priority_member_projects_fill set migration_xid = '0'::xid8`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.FillPriorityMemberProjects(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		var owed int
		if err := database.Pool.QueryRow(ctx, `select count(*) from priority_member_projects_owed`).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if owed == 0 {
			break
		}
		if _, err := database.DrainPriorityMemberProjects(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requirePriorityMembersEqual(t, database, "a correct copy")
	if _, err := database.Pool.Exec(ctx, `alter table priority_members disable trigger priority_members_copy;
		update priority_members set rule_projects = null;
		alter table priority_members enable trigger priority_members_copy`); err != nil {
		t.Fatal(err)
	}
	report, err := CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if report.Differences() != 1 || report.ProjectsDiffering != 1 || report.ProjectsUnfilled != 0 {
		t.Fatalf("a null copy after fill and drain: differences=%d projects=%d unfilled=%d", report.Differences(), report.ProjectsDiffering, report.ProjectsUnfilled)
	}
	var ignored int64
	if err := database.Pool.QueryRow(ctx, priorityMemberProjectsCensusTerms+`
		select count(*) from copies where not unfilled and rule_projects is not null`).Scan(&ignored); err != nil {
		t.Fatal(err)
	}
	if ignored != 0 {
		t.Fatalf("the non-null-only control did not miss the corrupt copy: %d", ignored)
	}
	if _, err := database.Pool.Exec(ctx, `update priority_member_projects_fill set done = false`); err != nil {
		t.Fatal(err)
	}
	report, err = CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if report.Differences() != 0 || report.ProjectsUnfilled != 1 {
		t.Fatalf("before fill: %+v", report)
	}
	if _, err := database.Pool.Exec(ctx, `update priority_member_projects_fill set done = true`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `select priority_members_owe($1)`, root); err != nil {
		t.Fatal(err)
	}
	report, err = CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if report.Differences() != 0 || report.ProjectsUnfilled != 1 {
		t.Fatalf("while owed: %+v", report)
	}
	if _, err := database.DrainPriorityMemberProjects(ctx); err != nil {
		t.Fatal(err)
	}
	report, err = CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Equal() || report.ProjectsUnfilled != 0 {
		t.Fatalf("after repair: %+v", report)
	}
	if _, err := database.Pool.Exec(ctx, `alter table priority_members disable trigger priority_members_copy;
		update priority_members set rule_projects=array['WRONG'];
		alter table priority_members enable trigger priority_members_copy`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `select priority_members_owe($1)`, root); err != nil {
		t.Fatal(err)
	}
	report, err = CensusPriorityMembers(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if report.ProjectsDiffering != 1 || report.ProjectsUnfilled != 0 {
		t.Fatalf("non-null stale debt must remain a difference: %+v", report)
	}

}

func drainPriorityMemberProjectCopies(t *testing.T, database *store.Store) {
	t.Helper()
	for {
		var pending bool
		if err := database.Pool.QueryRow(t.Context(), `select exists(select from public.priority_member_projects_owed)`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if !pending {
			return
		}
		if _, err := database.DrainPriorityMemberProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

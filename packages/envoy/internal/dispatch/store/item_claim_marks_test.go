package store

import (
	"context"
	"testing"
)

const repositoryItemClaimsVersion = 20261226234600

func TestItemClaimMarksDoNotReadAbsentObjectsBeforeTheirStage(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, repositoryItemClaimsVersion-1)
	if installed, err := database.ItemClaimMarksInstalled(t.Context()); err != nil || installed {
		t.Fatalf("before item stage installed=%t error=%v, want false", installed, err)
	}
	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatalf("prior schema drain read an uninstalled object: %v", err)
	}
	requests, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Close()
	ctx := WithViewer(t.Context(), Viewer{Person: "reader@example.com", Open: true})
	var one int
	if err := requests.QueryRow(ctx, `select 1`).Scan(&one); err != nil || one != 1 {
		t.Fatalf("prior schema request=%d error=%v, want one", one, err)
	}
}

func TestItemClaimMarksInstalledStageDoesNotHideMissingObjects(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `drop function public.settle_pull_request_item_claim_marks(text,integer,jsonb)`)
	changeRow(t, database, `insert into pull_request_item_claim_marks (repo,number) values ('acme/broken',1)`)
	if err := database.SettleItemClaimMarks(context.Background(), ""); err == nil {
		t.Fatal("installed stage with a missing settle function was silently treated as unavailable")
	}
}

func changeRow(t *testing.T, database *Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func seedContentProjects(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'alpha control', 'carol'), ('BETA', 'beta control', 'carol'), ('GAMMA', 'gamma control', 'carol'), ('SEEDA', 'seed alpha', 'carol'), ('SEEDB', 'seed beta', 'carol')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-1', 'SEEDA', 1, 'catalog source control', '00000000000000000001', '{"kind":"user","id":"carol"}'), ('KEYCASE-2', 'SEEDB', 2, 'other source control', '00000000000000000002', '{"kind":"user","id":"dave"}')`)
}

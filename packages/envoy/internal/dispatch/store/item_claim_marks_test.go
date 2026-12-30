package store

import (
	"context"
	"testing"
)

const repositoryItemClaimsVersion = 20261229080704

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

package store

import (
	"context"
	"testing"
)

func TestItemClaimMarksPreventKeyFillCompletion(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fill_control set paused = false`)
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Fatalf("before the mark KeyFillsDone=%t error=%v, want true", done, err)
	}
	changeRow(t, database, `insert into pull_request_item_claim_marks (repo,number) values ('acme/unfinished',1)`)
	if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
		t.Fatalf("with an open item mark KeyFillsDone=%t error=%v, want false", done, err)
	}
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Fatalf("after canonical FillKeys drained marks KeyFillsDone=%t error=%v, want true", done, err)
	}
}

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

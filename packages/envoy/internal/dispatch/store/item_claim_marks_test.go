//go:build testhooks

package store

import (
	"context"
	"strings"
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

func TestAnItemThatCannotBeSettledHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const broken = ItemClaimMarksBatch + 1
	changeRow(t, database, `create function refuse_broken_items() returns trigger language plpgsql as $$ begin raise exception 'this item cannot be stored'; end $$`)
	changeRow(t, database, `create trigger refuse_broken_items before insert on pull_request_items for each row when (new.repo = 'acme/broken') execute function refuse_broken_items()`)
	changeRow(t, database, `insert into pull_request_item_claim_marks (repo, number, head_sha) select 'acme/broken', n, '' from generate_series(1, $1::integer) n`, broken)
	changeRow(t, database, `insert into pull_request_item_claim_marks (repo, number, head_sha) values ('acme/marks', 1, '')`)
	require := func(when string, wantMarks, wantItems int) {
		t.Helper()
		var marks, items int
		if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from pull_request_item_claim_marks),
			(select count(*) from pull_request_items)`).Scan(&marks, &items); err != nil || marks != wantMarks || items != wantItems {
			t.Fatalf("%s: %d marks and %d items, err=%v; want %d and %d", when, marks, items, err, wantMarks, wantItems)
		}
	}

	err := database.SettleItemClaimMarks(t.Context(), "")
	if err == nil || strings.Count(err.Error(), "this item cannot be stored") != broken {
		t.Fatalf("a pass over %d broken items reports %v, want each of them", broken, err)
	}
	require("with the broken items in front", broken, 1)

	changeRow(t, database, `drop trigger refuse_broken_items on pull_request_items`)
	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	require("with nothing broken", 0, broken+1)
}

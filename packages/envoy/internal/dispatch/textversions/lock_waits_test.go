package textversions

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestTheKeywordFillLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), createCursorQuery, nil, RulesVersion); err != nil {
		t.Fatalf("create the fill cursor: %v", err)
	}
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the restore cursor", Hold: lockCursorRow, Wait: lockCursorRow},
		{
			Name: "the ask opening's rewrite",
			Hold: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, lockFillTableQuery)
				return err
			},
			Wait: func(ctx context.Context, tx pgx.Tx) error {
				return RewriteAskOpenedVersion(ctx, tx, "no-such-ask")
			},
		},
	})
}

func TestTheKeywordRestoreLeavesAnUnusedCursorAbsent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	result, err := RestoreSpecVectors(t.Context(), database)
	if err != nil || result.Written != 0 || result.Failed != 0 || result.Stale != 0 {
		t.Fatalf("restore before the fill wrote: %+v, %v; want no restored, failed or stale rows", result, err)
	}
	var cursors int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.search_text_versions_fill`).Scan(&cursors); err != nil {
		t.Fatal(err)
	}
	if cursors != 0 {
		t.Fatalf("restore created %d fill cursors; want none", cursors)
	}
}

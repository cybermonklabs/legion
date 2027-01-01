package store

import (
	"context"
	"testing"
)

func TestAnUntrackedQueryNeedsNoTrackingWrapper(t *testing.T) {
	t.Parallel()
	pool := openTestStore(t).Pool
	ctx := context.Background()
	rows, err := pool.Query(ctx, "select 1")
	if err != nil {
		t.Fatal(err)
	}
	if _, wrapped := rows.(*trackedRows); wrapped {
		rows.Close()
		t.Fatal("untracked query allocated a tracked rows wrapper")
	}
	rows.Close()
}

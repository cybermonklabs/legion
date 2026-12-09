package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := adminDatabaseURL(t)
	databaseURL := testdb.DatabaseOn(t, admin.String(), "", "dispatch_copy_policy")
	t.Run("ordinary opener", func(t *testing.T) {
		database, err := Open(ctx, databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Pool.Close()
		if database.Pool.Config().ShouldPing != nil {
			t.Fatal("without a copy policy ShouldPing is not nil")
		}
	})
}

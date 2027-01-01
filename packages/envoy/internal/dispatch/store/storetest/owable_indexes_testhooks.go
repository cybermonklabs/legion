//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var withoutOwableIndexes = os.Getenv(store.WithoutOwableIndexesEnv) == "1"

func dropOwableIndexes(ctx context.Context, database *store.Store) error {
	dropped, owable, err := database.DropOwableIndexesForTest(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "storetest: dropped %d of the %d owable indexes from %s\n", dropped, owable, database.Pool.Config().ConnConfig.Database)
	return nil
}

func checkNoOwableIndexStands(ctx context.Context, database *store.Store) error {
	return database.CheckNoOwableIndexStandsForTest(ctx)
}

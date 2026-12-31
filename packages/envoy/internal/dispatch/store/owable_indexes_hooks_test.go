//go:build testhooks

package store

import (
	"context"
	"fmt"
	"os"
	"testing"
)

var withoutOwableIndexes = os.Getenv(WithoutOwableIndexesEnv) == "1"

func dropOwableIndexesOfTemplate(t *testing.T, database *Store) {
	t.Helper()
	template := database.Pool.Config().ConnConfig.Database
	dropped, owable, err := database.DropOwableIndexesForTest(context.Background())
	if err != nil {
		t.Fatalf("the template %s: %v", template, err)
	}
	fmt.Fprintf(os.Stderr, "store test: dropped %d of the %d owable indexes from %s\n", dropped, owable, template)
}

func checkNoOwableIndexStands(ctx context.Context, database *Store) error {
	return database.CheckNoOwableIndexStandsForTest(ctx)
}

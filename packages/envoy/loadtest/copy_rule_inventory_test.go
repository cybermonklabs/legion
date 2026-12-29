package main

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireCopyRulesFitTheSchema(t *testing.T, database *store.Store, newest bool) {
	t.Helper()
	failures, err := copyCatalogRuleFailures(context.Background(), database.Pool, newest)
	if err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 {
		t.Fatalf("copy rule inventory failures (%d):\n%s", len(failures), strings.Join(failures, "\n"))
	}
}

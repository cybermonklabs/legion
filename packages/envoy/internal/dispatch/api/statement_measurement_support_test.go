package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func livePriorityIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	ids, err := readLivePriorityIDs(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

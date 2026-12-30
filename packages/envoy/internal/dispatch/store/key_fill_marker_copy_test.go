package store

import (
	"testing"
)

func markerCopyPass(t *testing.T, database *Store, statement string) int64 {
	t.Helper()
	var changed int64
	if err := database.Pool.QueryRow(t.Context(), statement, "(0,0)", "(4294967295,0)").Scan(&changed); err != nil {
		t.Fatal(err)
	}
	return changed
}

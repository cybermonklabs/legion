package api

import (
	"fmt"
	"math"
	"testing"
	"time"
)

// TestTesterFillVectors fills search_vectors as the server's maintenance pass does, in one pass
// without its bounds. It stands in the head with that table alone.
func TestTesterFillVectors(t *testing.T) {
	database, began := zOpen(t), time.Now()
	if err := fillSearchVectorsPass(t.Context(), database.Pool, 6*time.Hour, math.MaxInt64); err != nil {
		t.Fatalf("fill the search vectors: %v", err)
	}
	var ready bool
	var rows int64
	if err := database.Pool.QueryRow(t.Context(), `select public.search_vectors_ready(), (select count(*) from public.search_vectors)`).Scan(&ready, &rows); err != nil {
		t.Fatal(err)
	}
	if !ready {
		t.Fatalf("the pass ended and the copy of %d rows is not ready", rows)
	}
	fmt.Printf("ZZFILLED %d rows in %s\n", rows, time.Since(began).Round(time.Second))
}

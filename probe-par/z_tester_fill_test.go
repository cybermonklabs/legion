package api

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// TestTesterFillVectors fills search_vectors as the server's worker does, without its pauses. It
// stands in the head with that table alone.
func TestTesterFillVectors(t *testing.T) {
	database, began := zOpen(t), time.Now()
	written, err := FillSearchVectors(t.Context(), clock.Real(), database, MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64})
	if err != nil {
		t.Fatalf("fill the search vectors: %v", err)
	}
	fmt.Printf("ZZFILLED %d rows in %s\n", written, time.Since(began).Round(time.Second))
}

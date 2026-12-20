package mergebottest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Judgement numbers a fixture whose explicit decision time is passAt. Build and
// insert fixtures in the returned order: RecordGroup rejects older judgements.
// The time may be historical for a temporal-read test, but must not be missing.
// Production allocates both identity and time inside the window's lease instead.
func Judgement(t testing.TB, pool *store.Pool, passAt time.Time) int64 {
	t.Helper()
	if passAt.IsZero() {
		t.Fatal("a judged fixture needs a nonzero PassAt")
	}
	var id int64
	if err := pool.QueryRow(t.Context(), `select nextval('merge_window_judgements')`).Scan(&id); err != nil {
		t.Fatalf("allocate the fixture judgement: %v", err)
	}
	return id
}

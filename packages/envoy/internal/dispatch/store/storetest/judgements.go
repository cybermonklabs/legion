package storetest

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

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

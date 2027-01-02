package step3_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// TestStep3Ends runs the release's keyword fill alone on a given database, until every version stored before it has its end. No
// other part of a server runs, so nothing else of the database changes.
func TestStep3Ends(t *testing.T) {
	address := os.Getenv("STEP3_DSN")
	if address == "" {
		t.Skip("it is for a given database")
	}
	database, err := store.Open(t.Context(), address)
	if err != nil {
		t.Fatal(step3Told(err))
	}
	defer database.Pool.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	started, serving, done := time.Now(), make(chan struct{}), make(chan error, 1)
	close(serving)
	go func() {
		done <- textversions.Run(ctx, textversions.Config{
			Leases:   database.Pool,
			Horizon:  events.NewHorizon(database.Pool),
			Serving:  serving,
			Pause:    func(context.Context) error { return nil },
			EndsRest: func(time.Duration, int64) time.Duration { return 0 },
		})
	}()
	for written := false; !written; {
		select {
		case err := <-done:
			t.Fatalf("the fill ended before every version had its end: %v", step3Told(err))
		case <-time.After(5 * time.Second):
		}
		if err := database.Pool.QueryRow(ctx, `select ends_written from public.search_text_versions_fill where id = 1`).Scan(&written); err != nil {
			t.Fatal(step3Told(err))
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Errorf("stop the fill: %v", step3Told(err))
	}
	t.Logf("every version has its end after %.0f s", time.Since(started).Seconds())
}

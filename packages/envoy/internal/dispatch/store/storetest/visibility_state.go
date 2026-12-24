package storetest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ClockMicros(t testing.TB, database *store.Store) int64 {
	t.Helper()
	var micros int64
	if err := database.Pool.QueryRow(context.Background(), `select (extract(epoch from clock_timestamp()) * 1000000)::bigint`).Scan(&micros); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return micros
}

type VisibilityState struct {
	Closing      bool
	ClosingSince *time.Time
	Revision     int64
}

func (s VisibilityState) Equal(other VisibilityState) bool {
	return s.Closing == other.Closing && s.Revision == other.Revision &&
		(s.ClosingSince == nil) == (other.ClosingSince == nil) && (s.ClosingSince == nil || s.ClosingSince.Equal(*other.ClosingSince))
}

func (s VisibilityState) String() string {
	since := "null"
	if s.ClosingSince != nil {
		since = s.ClosingSince.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("closing %t, closing_since %s, revision %d", s.Closing, since, s.Revision)
}

func VisibilityStateOf(t testing.TB, database *store.Store, key string) VisibilityState {
	t.Helper()
	var state VisibilityState
	if err := database.Pool.QueryRow(context.Background(), `
		select closing, closing_since, visibility_revision from project_visibility_states where project_key = $1
	`, key).Scan(&state.Closing, &state.ClosingSince, &state.Revision); err != nil {
		t.Fatalf("read %s's state row: %v", key, err)
	}
	return state
}

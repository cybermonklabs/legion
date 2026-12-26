package pgmigrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/clock"
)

type phaseLogClock struct {
	clock.Clock
	now time.Time
}

func (c *phaseLogClock) Now() time.Time { return c.now }

func (c *phaseLogClock) Sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

func TestRetryLockTimeoutsLogsStructuredPhase(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	defer slog.SetDefault(previous)
	for _, row := range []struct {
		name     string
		timedOut LockTimeoutError
		want     string
	}{
		{"spoofed_filename", LockTimeoutError{Migration: "0001_(the first lock's copy).up.sql"}, "migration-SQL"},
		{"first", LockTimeoutError{FirstLock: true}, "first-lock"},
		{"build", LockTimeoutError{NonTransactional: true}, "index-build"},
		{"drop", LockTimeoutError{NonTransactional: true, Drop: true}, "concurrent-drop"},
	} {
		t.Run(row.name, func(t *testing.T) {
			output.Reset()
			row.timedOut.Timeout = LockTimeout
			row.timedOut.Err = &pgconn.PgError{Code: lockNotAvailable}
			c := &phaseLogClock{Clock: clock.Real(), now: time.Unix(0, 0)}
			err := (Locking{Clock: c, RetryBudget: 3 * time.Second}).RetryLockTimeouts(context.Background(), row.timedOut.Migration, func(context.Context) error {
				return fmt.Errorf("wrapped: %w", &row.timedOut)
			})
			var got *LockTimeoutError
			if !errors.As(err, &got) || got != &row.timedOut {
				t.Fatalf("retry error=%v, want original timeout", err)
			}
			lines := strings.Split(strings.TrimSpace(output.String()), "\n")
			if len(lines) != 2 {
				t.Fatalf("logs=%q, want retry and terminal records", output.String())
			}
			for _, line := range lines {
				var record struct {
					Phase string `json:"phase"`
				}
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				if record.Phase != row.want {
					t.Errorf("record=%s, want phase=%q", line, row.want)
				}
			}
		})
	}
}

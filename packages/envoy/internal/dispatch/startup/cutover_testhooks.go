//go:build testhooks

package startup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// CutoverTestHooks reports whether this build can hold a cutover before it commits.
const CutoverTestHooks = true

func announcementTimeout(dir string) time.Duration {
	if dir != "" {
		return 2 * time.Minute
	}
	return statementTimeout
}

// holdRankCutover gives the proof a chance to observe the earlier reader waiting on the
// cutover's table lock. On failure, the announcement rolls back rather than passing the hold.
func holdRankCutover(ctx context.Context, dir string) error {
	if err := os.WriteFile(filepath.Join(dir, "arrived"), nil, 0o600); err != nil {
		return fmt.Errorf("signal the delivery rank cutover hold: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	release := filepath.Join(dir, "release")
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(release); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read the delivery rank cutover release: %w", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return fmt.Errorf("wait for the delivery rank cutover release: %w", ctx.Err())
		}
	}
}

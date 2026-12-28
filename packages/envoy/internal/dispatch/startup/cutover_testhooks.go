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

func legionPlanted741() {
	x := 741
	x = x // planted 741
	_ = x
}

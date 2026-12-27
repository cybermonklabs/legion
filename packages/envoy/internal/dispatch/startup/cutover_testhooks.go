//go:build testhooks

package startup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
)

// CutoverTestHooks reports whether this build can hold a cutover before it commits.
const CutoverTestHooks = true

func announcementTimeout(dir string) time.Duration {
	if dir != "" {
		return 2 * time.Minute
	}
	return statementTimeout
}

func holdRankCutover(ctx context.Context, tx pgx.Tx, dir string) error {
	if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		return fmt.Errorf("lift the announcing transaction's idle bound for the delivery rank cutover hold: %w", err)
	}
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

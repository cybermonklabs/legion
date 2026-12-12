package pgmigrate

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func (l Locking) setConcurrentIndexLockTimeout(ctx context.Context, conn *pgx.Conn) error {
	bound, args := setConfig(false, []setting{{"lock_timeout", l.indexBuildTimeoutSetting()}})
	if _, err := conn.Exec(ctx, bound, args...); err != nil {
		return fmt.Errorf("set concurrent index lock_timeout: %w", err)
	}
	return nil
}

func setConcurrentIndexBuildSettings(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, indexBuildSettings, IndexBuildMaintenanceWorkMem); err != nil {
		return fmt.Errorf("set concurrent index build settings: %w", err)
	}
	return nil
}

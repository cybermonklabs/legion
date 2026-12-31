//go:build testhooks

package textversions

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func setBeforeServing(_ testing.TB, config *Config, hook func()) {
	config.beforeServing = hook
}

func setBeforeWait(_ testing.TB, config *Config, hook func(time.Duration)) {
	config.beforeWait = hook
}

func setBeforeSweepCommit(_ testing.TB, config *Config, hook func(context.Context, pgx.Tx, sweepResult)) {
	config.beforeSweepCommit = hook
}

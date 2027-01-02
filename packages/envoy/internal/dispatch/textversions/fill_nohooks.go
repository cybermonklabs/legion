//go:build !testhooks

package textversions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type fillHooks struct{}

func (fillHooks) runBeforeServing() {}

func (fillHooks) runBeforeWait(time.Duration) {}

func (fillHooks) runBeforeSweepCommit(context.Context, pgx.Tx, sweepResult) {}

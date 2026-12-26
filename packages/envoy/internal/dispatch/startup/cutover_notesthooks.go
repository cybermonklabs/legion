//go:build !testhooks

package startup

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// CutoverTestHooks reports whether this build can hold a cutover before it commits.
const CutoverTestHooks = false

func announcementTimeout(string) time.Duration { return statementTimeout }

func holdRankCutover(context.Context, pgx.Tx, string) error { return nil }

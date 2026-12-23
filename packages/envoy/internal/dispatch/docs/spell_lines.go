package docs

import (
	"log/slog"
	"strings"
	"time"
)

const (
	workBoundStopMessage = "dispatch: a write stopped at the work bound"
	holdBoundStopMessage = "dispatch: a write took the hold path at the hold bound"
	underLockMessage     = "dispatch: a request spelled under its issue's owner lock after three tries"
)

func logWorkBoundStop(logger *slog.Logger, artifactID, issue, path, writer, shape, block string) {
	logger.Warn(workBoundStopMessage,
		slog.String("artifact", artifactID), slog.String("issue", issue), slog.String("path", path),
		slog.String("cause", spellingEventWorkBound), slog.String("writer", writer), slog.String("shape", shape),
		slog.String("block", block))
}

func logHoldBoundStop(logger *slog.Logger, artifactID, issue, path string, blocks []string, passes int) {
	logger.Warn(holdBoundStopMessage,
		slog.String("artifact", artifactID), slog.String("issue", issue), slog.String("path", path),
		slog.String("cause", spellingEventHoldBound), slog.String("blocks", strings.Join(blocks, ",")),
		slog.Int("passes", passes))
}

func logUnderLock(logger *slog.Logger, artifactID, issue, path string, took time.Duration) {
	logger.Warn(underLockMessage,
		slog.String("artifact", artifactID), slog.String("issue", issue), slog.String("path", path),
		slog.Int64("duration_ms", took.Milliseconds()))
}

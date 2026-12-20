package docs

import (
	"log/slog"
	"strings"
	"time"
)

// The three lines of a spelling's bounds that the alert's log-match policies read: their messages,
// their level and their attributes, in this order, are a contract with those policies, which
// TestTheSpellingAlertLinesKeepTheirContract holds. Every caller writes them through these three
// functions, path being the write path's word the policies read (alertPath), or "read" for a read.
const (
	workBoundStopMessage = "dispatch: a write stopped at the work bound"
	holdBoundStopMessage = "dispatch: a write took the hold path at the hold bound"
	underLockMessage     = "dispatch: a request spelled under its issue's owner lock after three tries"
)

// logWorkBoundStop writes the line of one node a spelling stopped at the work bound left lossy
// unread: its writer, its shape and its block. Its cause is work-bound whatever the node's own
// loss cause, which the loss lines carry.
func logWorkBoundStop(logger *slog.Logger, artifactID, issue, path, writer, shape, block string) {
	logger.Warn(workBoundStopMessage,
		slog.String("artifact", artifactID), slog.String("issue", issue), slog.String("path", path),
		slog.String("cause", spellingEventWorkBound), slog.String("writer", writer), slog.String("shape", shape),
		slog.String("block", block))
}

// logHoldBoundStop writes the line of a spelling that reached H and took the hold path: each
// top-level block whose stored parse differs from the written block, comma-separated, "" for none,
// and the fallback passes the hold path took.
func logHoldBoundStop(logger *slog.Logger, artifactID, issue, path string, blocks []string, passes int) {
	logger.Warn(holdBoundStopMessage,
		slog.String("artifact", artifactID), slog.String("issue", issue), slog.String("path", path),
		slog.String("cause", spellingEventHoldBound), slog.String("blocks", strings.Join(blocks, ",")),
		slog.Int("passes", passes))
}

// logUnderLock writes the line of a request's spelling under its issue's owner lock after its
// tries, with how long that spelling took in whole milliseconds.
func logUnderLock(logger *slog.Logger, artifactID, issue, path string, took time.Duration) {
	logger.Warn(underLockMessage,
		slog.String("artifact", artifactID), slog.String("issue", issue), slog.String("path", path),
		slog.Int64("duration_ms", took.Milliseconds()))
}

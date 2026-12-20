package docs

import (
	"log/slog"
	"strings"
)

// logWorkBoundStop writes the line of one node a spelling's stop at the work bound left in its
// nearest spelling. Slice W's spell_lines.go defines it, with the lines INFRA-9375's alert reads.
func logWorkBoundStop(logger *slog.Logger, artifactID, issue, path, writer, shape, block string) {
	logTo(logger).Warn("dispatch: a write stopped at the work bound",
		"artifact", artifactID, "issue", issue, "path", path, "cause", spellingEventWorkBound,
		"writer", writer, "shape", shape, "block", block)
}

// logHoldBoundStop writes the line of a spelling that took the hold path at the hold bound.
func logHoldBoundStop(logger *slog.Logger, artifactID, issue, path string, blocks []string, passes int) {
	logTo(logger).Warn("dispatch: a write took the hold path at the hold bound",
		"artifact", artifactID, "issue", issue, "path", path, "cause", spellingEventHoldBound,
		"blocks", strings.Join(blocks, ","), "passes", passes)
}

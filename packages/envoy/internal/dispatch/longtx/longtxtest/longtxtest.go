// Package longtxtest holds what the transaction log's tests in more than one package hold a
// transaction's records to. It is an ordinary package rather than a _test.go file because Go
// cannot share test-only code across packages (see internal/logtest's identical reasoning).
package longtxtest

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// LateLookFaults is how lines, the records of one transaction a test knows ended before 5 s,
// differ from what the transaction watch may write of it. A transaction the watch's look before
// 5 s finds gone while the client's bound on its length is still within 5 s is proven short and
// has no record. That look is a deadline, never evidence (the store's README, "The transaction
// observer reads a candidate on each side of 5 s"), and a loaded runner can make it answer after
// the client's bound has passed 5 s. The watch then settles the transaction by its backend's
// state_change, in one short record bounded within 5 s, or, where no read finds the backend idle
// first, leaves it unresolved, in one coverage record whose bounds straddle 5 s. Each such record
// shows the lateness itself: the short record is written more than 5 s after the transaction's
// earliest start, and the coverage record's upper bound passes 5 s. A record that calls the
// transaction long is never the watch's.
func LateLookFaults(lines []longtx.Line) []string {
	if len(lines) == 0 || len(lines) == 1 && (settledLate(lines[0]) || Straddles(lines[0])) {
		return nil
	}
	return []string{fmt.Sprintf("records %+v of a transaction that ended before 5 s, want none, or, from a look before 5 s answered late, "+
		"one short record its backend's state_change bounds within 5 s or one unresolved record whose bounds straddle 5 s", lines)}
}

// Straddles is whether line is an unresolved coverage record whose bounds on its transaction's
// length lie on both sides of 5 s. A record's bounds are in whole milliseconds, cut down, so an
// upper bound just past 5 s reads 5000.
func Straddles(line longtx.Line) bool {
	after := longtx.After.Milliseconds()
	return line.Kind == longtx.CoverageLine && line.Reason == longtx.ReasonUnresolved && line.LengthMinMs <= after && line.LengthMs >= after
}

// settledLate is whether line is a short record that its backend's state_change bounds within
// 5 s, written more than 5 s after its transaction's earliest start. A record's time is to the
// millisecond, the earliest start to the nanosecond.
func settledLate(line longtx.Line) bool {
	return line.Kind == longtx.ShortLine && line.StateChange != "" && line.BoundMs <= longtx.After.Milliseconds() &&
		!line.EarliestStart.IsZero() && line.Time.Add(time.Millisecond).Sub(line.EarliestStart) > longtx.After
}

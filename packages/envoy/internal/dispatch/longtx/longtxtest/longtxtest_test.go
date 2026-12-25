package longtxtest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// The records of a transaction that ended before 5 s pass only as nothing, as the short record of a
// look that answered after 5 s, or as one unresolved record whose bounds straddle 5 s; a record
// that calls the transaction long, a short record written within 5 s of its earliest start, and
// bounds that do not straddle 5 s each fail.
func TestALateLookPassesOnlyAShortOrUnresolvedRecordWrittenPast5s(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	short := func(writtenMs, boundMs int64) longtx.Line {
		return longtx.Line{Kind: longtx.ShortLine, Time: start.Add(time.Duration(writtenMs) * time.Millisecond), EarliestStart: start,
			StateChange: "2026-12-21T00:00:04.8Z", BoundMs: boundMs}
	}
	unresolved := func(minMs, maxMs int64) longtx.Line {
		return longtx.Line{Kind: longtx.CoverageLine, Reason: longtx.ReasonUnresolved, LengthMinMs: minMs, LengthMs: maxMs}
	}
	open := longtx.Line{Kind: longtx.OpenLine, AgeMs: 5001}
	ended := longtx.Line{Kind: longtx.EndLine, LengthMinMs: 5001, LengthMs: 5100}
	for _, row := range []struct {
		name  string
		lines []longtx.Line
		pass  bool
	}{
		{"no record", nil, true},
		{"a short record written 5.2 s after the earliest start", []longtx.Line{short(5200, 4800)}, true},
		{"a short record written in the millisecond 5 s after the earliest start", []longtx.Line{short(5000, 4800)}, true},
		{"an unresolved record from 4.95 s to 5.1 s", []longtx.Line{unresolved(4950, 5100)}, true},
		{"an unresolved record whose upper bound, just past 5 s, reads 5000", []longtx.Line{unresolved(4973, 5000)}, true},
		{"an unresolved record with no lower bound", []longtx.Line{unresolved(0, 6500)}, true},
		{"an open line", []longtx.Line{open}, false},
		{"an open line and an end line", []longtx.Line{open, ended}, false},
		{"a short record written 4.99 s after the earliest start", []longtx.Line{short(4990, 4800)}, false},
		{"a short record bounded past 5 s", []longtx.Line{short(5200, 5001)}, false},
		{"a short record with no state_change", []longtx.Line{{Kind: longtx.ShortLine, Time: start.Add(5200 * time.Millisecond), EarliestStart: start}}, false},
		{"an unresolved record proven past 5 s", []longtx.Line{unresolved(5001, 5100)}, false},
		{"an unresolved record within 5 s", []longtx.Line{unresolved(4900, 4999)}, false},
		{"a failed read's record", []longtx.Line{{Kind: longtx.CoverageLine, Reason: longtx.ReasonFailed, LengthMinMs: -1, LengthMs: -1}}, false},
		{"two unresolved records", []longtx.Line{unresolved(4950, 5100), unresolved(4950, 5100)}, false},
	} {
		if faults := LateLookFaults(row.lines); (len(faults) == 0) != row.pass {
			t.Errorf("%s: faults %v, want a pass %t", row.name, faults, row.pass)
		}
	}
}

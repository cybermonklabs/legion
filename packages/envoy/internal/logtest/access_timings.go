package logtest

import (
	"regexp"
	"strconv"
	"testing"
)

// accessTimings is the run of an access-log line's fields from status on: status, elapsed_ms and
// bytes next to each other, as a production look reads them
// (packages/dispatch/e2e/acceptance/priorities-production.sh), then the four timings, then the
// line's end or its next field. It is written here rather than in accesslog, whose tests import
// this package.
var accessTimings = regexp.MustCompile(` status=\d+ elapsed_ms=\d+ bytes=\d+ db_ms=(\d+) db_calls=(\d+) db_wait_ms=(\d+) roster_wait_ms=(\d+)(?: |$)`)

// AccessTimings is the four timings an access-log line carries where the line writes them, in
// their order: db_ms, db_calls, db_wait_ms and roster_wait_ms. A line that does not carry them
// there fails t.
func AccessTimings(t testing.TB, line string) [4]int64 {
	t.Helper()
	match := accessTimings.FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("access-log line %q does not carry status, elapsed_ms, bytes, db_ms, db_calls, db_wait_ms and roster_wait_ms in one run", line)
	}
	var read [4]int64
	for index := range read {
		read[index], _ = strconv.ParseInt(match[index+1], 10, 64)
	}
	return read
}

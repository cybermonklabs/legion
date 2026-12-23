package main

import (
	"bytes"
	"testing"
	"time"
)

// A line's time is the clock's time in UTC to the microsecond, whatever zone the clock reads in,
// then the command's prefix; each sink gets the same line.
func TestNewLoggerWritesUTCWithMicroseconds(t *testing.T) {
	t.Parallel()
	india := time.FixedZone("UTC+05:30", 5*3600+30*60)
	fixed := time.Date(2026, 12, 2, 4, 59, 58, 123456789, india)
	var stepLog, stderr bytes.Buffer
	lg := newLoggerAt(func() time.Time { return fixed }, "run", &stderr, &stepLog)
	lg.Printf("config: step=%s", "base")
	lg.Print("window open")
	const want = "2026/12/01 23:29:58.123456 loadgen run: config: step=base\n" +
		"2026/12/01 23:29:58.123456 loadgen run: window open\n"
	if got := stepLog.String(); got != want {
		t.Errorf("the step log got\n%q\nwant\n%q", got, want)
	}
	if got := stderr.String(); got != want {
		t.Errorf("stderr got\n%q\nwant\n%q", got, want)
	}
}

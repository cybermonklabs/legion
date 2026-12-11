package duty_test

import "github.com/sjawhar/envoy/internal/logtest"

// markedLog is a log a test reads from a mark: Reset marks the end of what is logged so far, and
// String reads only what is logged after it. Writes share the embedded logtest.Buffer's mutex;
// Reset and String are called on the test goroutine alone.
type markedLog struct {
	logtest.Buffer
	from int
}

// Reset marks the current end of the log, so String reads only what is logged after it.
func (l *markedLog) Reset() { l.from = l.Buffer.Len() }

// String is what was logged since the log was made or last Reset.
func (l *markedLog) String() string { return l.Buffer.String()[l.from:] }

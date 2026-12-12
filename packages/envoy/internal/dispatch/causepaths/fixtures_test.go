package causepaths

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// hourStart is the hour the tests judge.
var hourStart = time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)

func rfc(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// The paths of the long transactions the tests write: an edit's (the version insert, R1), a title
// change's (a moved wait of the issue's owner), a transaction fixture's (no row names it) and a
// search by meaning's, as the transaction watch writes them.
const (
	editPath    = "dispatch/api.(*server).beginHolding server.go:2792 < dispatch/api.(*server).applyEditsIn < dispatch/api.(*server).applyEdits.func1 < dispatch/api.(*server).withPreparedWrite"
	patchPath   = "dispatch/api.(*server).writeIssue issue_patch.go:509 < dispatch/api.(*server).patchIssue < dispatch/api.(*server).patchIssue-fm < net/http.HandlerFunc.ServeHTTP"
	fixturePath = "dispatch/store.fixtureBeginOnPool transaction_fixture.go:221 < dispatch/store.(*Pool).RunTransactionFixture < dispatch/api.(*server).runTransactionFixture < net/http.HandlerFunc.ServeHTTP"
	meaningPath = "dispatch/api.(*server).beginSearchScan search.go:1230 < dispatch/api.(*server).beginMeaningScan < dispatch/api.(*server).runMeaningSearch < dispatch/api.(*server).search"
)

// logText is a local log of slog's TextHandler lines, as Dispatch writes them to stderr.
type logText struct{ strings.Builder }

func (l *logText) line(at time.Time, level, message string, attributes ...string) {
	fmt.Fprintf(l, "time=%s level=%s msg=%s", rfc(at), level, strconv.Quote(message))
	for _, attribute := range attributes {
		l.WriteString(" " + attribute)
	}
	l.WriteString("\n")
}

func (l *logText) request(at time.Time) {
	l.line(at, "INFO", RequestMessage, "method=GET", "route=/api/v1/issues", "path=/api/v1/issues", "status=200", "elapsed_ms=3")
}

// observed writes process's observer start at from and a covered record every 4 s after it, each
// naming the one before, through to.
func (l *logText) observed(process string, from, to time.Time) {
	l.line(from, "INFO", longtx.StartedMessage, "process="+process, "interval_ms=4000")
	previous := from
	for at := from.Add(longtx.CoverageInterval); !previous.After(to); at = at.Add(longtx.CoverageInterval) {
		l.line(at, "INFO", longtx.CoveredMessage, "process="+process, "from="+rfc(previous), "observations=1", "failures=0", "incomplete=0")
		previous = at
	}
}

func (l *logText) open(at time.Time, process, tx, path string, age time.Duration) {
	l.line(at, "WARN", longtx.OpenMessage, "process="+process, "tx="+tx, "path="+strconv.Quote(path), "pid=7",
		"backend_start="+rfc(at.Add(-time.Hour)), "vxid=3/4", "xact_start="+rfc(at.Add(-age)), "earliest_start="+rfc(at.Add(-age)),
		`application=""`, fmt.Sprintf("age_ms=%d", age.Milliseconds()))
}

func (l *logText) end(at time.Time, process, tx, path string, least time.Duration) {
	l.line(at, "WARN", longtx.EndMessage, "process="+process, "tx="+tx, "path="+strconv.Quote(path), "pid=7",
		"backend_start="+rfc(at.Add(-time.Hour)), "vxid=3/4", "xact_start="+rfc(at.Add(-least)), "earliest_start="+rfc(at.Add(-least)),
		`application=""`, fmt.Sprintf("length_min_ms=%d", least.Milliseconds()), fmt.Sprintf("length_ms=%d", least.Milliseconds()+100), "end=commit", "seen=ready")
}

func (l *logText) coverage(at time.Time, process, reason, tx, path string, from time.Time) {
	l.line(at, "WARN", longtx.CoverageMessage, "process="+process, "reason="+reason, "from="+rfc(from), "path="+strconv.Quote(path),
		"pid=7", `application=""`, "tx="+tx, "vxid=3/4", "length_min_ms=4800", "length_ms=5200")
}

// local is l as the reader's log of source.
func (l *logText) local(source string) longtx.Log {
	return longtx.Log{Source: source, Reader: strings.NewReader(l.String())}
}

// judged is the reader's verdict over [from, to] of logs, naming expected, and its run as the judge
// keeps it.
func judged(t *testing.T, from, to time.Time, expected []string, logs ...longtx.Log) ReaderRun {
	t.Helper()
	verdict, err := longtx.Judge(logs, from, to, expected)
	if err != nil {
		t.Fatal(err)
	}
	exit := 1
	if verdict.Pass {
		exit = 0
	}
	return ReaderRun{Command: []string{"envoy-dispatch", "long-transactions"}, Exit: exit, Verdict: verdict}
}

// enumeration is an enumeration of [from, to] that lists sources.
func enumeration(from, to time.Time, sources ...string) Enumeration {
	e := Enumeration{From: from, To: to, Logger: true, Processes: []Process{}}
	for _, source := range sources {
		e.Processes = append(e.Processes, Process{Source: source, Logger: true, Evidence: []string{"named by the test"}})
	}
	return e
}

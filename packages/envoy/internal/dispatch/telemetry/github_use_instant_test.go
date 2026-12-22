package telemetry_test

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// githubUseInstantReads are the reads of ClickHouse's clock the views of GitHub API use make, each
// with the text that reads the instant %s (UTC, to the nanosecond) in its place. ClickHouse reads
// the clock when it builds the function for a query, and it builds each view of a query apart, so
// two views of one query read the clock at two instants, in an order it does not fix.
var githubUseInstantReads = []struct{ read, fixed string }{
	{"now('UTC')", "toDateTime(toDateTime64('%s', 9, 'UTC'), 'UTC')"},
	{"now64(9, 'UTC')", "toDateTime64('%s', 9, 'UTC')"},
}

// githubUseAnyClock finds a call of any clock function of ClickHouse, in any case: a statement that
// holds one after githubUseViewAt reads a clock the test does not set.
var githubUseAnyClock = regexp.MustCompile(`(?i)\b(now|now64|nowInBlock|nowInBlock64|today|yesterday|current_timestamp|current_date|localtimestamp|utc_timestamp|utctimestamp|curdate|sysdate)\s*\(`)

// githubUseViewAt is the view's statement with each of its clock reads reading at instead, and how
// many reads it replaced; a clock read it cannot replace fails the test.
func githubUseViewAt(t *testing.T, view, statement, at string) (string, int) {
	t.Helper()
	reads := 0
	for _, clock := range githubUseInstantReads {
		reads += strings.Count(statement, clock.read)
		statement = strings.ReplaceAll(statement, clock.read, fmt.Sprintf(clock.fixed, at))
	}
	if found := githubUseAnyClock.FindString(statement); found != "" {
		t.Fatalf("events.%s reads the clock with %q, which the test does not set", view, found)
	}
	return statement, reads
}

// Each view of a query reads ClickHouse's clock apart, and events.github_refused_hourly reads
// events.github_use_hourly's hours, so its rows must be the rows of one instant whichever of the
// two views reads the clock first. An hour boundary B lies between the two views' reads, in each
// order: one view reads B less 1 ms, the other B. The fixture is a process whose one message,
// which leaves, is read in the hour 35 days and 1 hour before B, with 2 calls and 3 calls refused
// of planted_caller; and another process's message read at B, on a scope of its own, so the tables'
// newest hour is B and the window is the clock's. In each order, events.github_refused_hourly gives
// the rows it gives with every view reading one of the two instants: where github_use_hourly reads
// first, the window's oldest hour, the old process's, never reads 0 refused calls where its message
// holds 3. Controls: with every view at B less 1 ms, that hour reads its 3 refused calls; and every
// view at B gives other rows, so the comparison of each order can fail.
func TestGithubRefusedHourlyGivesTheRowsOfOneInstantWhicheverViewReadsTheClockFirst(t *testing.T) {
	store := migratedStore(t)
	boundary := store.Query(t, telemetrytest.Admin, "SELECT toString(toStartOfHour(now('UTC')))")
	b, err := time.ParseInLocation(time.DateTime, boundary, time.UTC)
	if err != nil {
		t.Fatalf("parse ClickHouse's hour %q: %v", boundary, err)
	}
	oldest := b.Add(-time.Hour).AddDate(0, 0, -35)
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	publish := func(process, scope string, readAt time.Time, calls []any, leaving bool) {
		t.Helper()
		var payload map[string]any
		if err := json.Unmarshal(githubUsePayload(t, process, stamp(readAt.Add(-time.Hour)), 1, stamp(readAt), nil, 0, []any{}, false), &payload); err != nil {
			t.Fatal(err)
		}
		payload["scope_id"], payload["installation_id"] = scope, json.Number(scope)
		payload["callers"] = []any{map[string]any{"caller": "planted_caller", "calls": calls}}
		payload["leaving"] = leaving
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "github-rate", Payload: data})
	}
	publish("oldest/1", "171974194", oldest.Add(10*time.Minute), []any{
		map[string]any{"resource": "core", "status_class": "2xx", "count": 2},
		map[string]any{"resource": "core", "status_class": "refused", "count": 3},
	}, true)
	publish("current/1", "171974195", b, []any{map[string]any{"resource": "core", "status_class": "2xx", "count": 1}}, false)
	store.Settle(t)
	if got := store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(notEmpty(malformed)) FROM events.github_rate FINAL"); got != "2\t0" {
		t.Fatalf("events.github_rate holds (messages, malformed) %q, want 2 messages in the form", got)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT toString(max(hour)) FROM events.github_rate_hour_callers"); got != boundary {
		t.Fatalf("the tables' newest hour is %q, want %s, so the window is the clock's", got, boundary)
	}

	views := githubUseViews(t)
	for view, statement := range views {
		if view == "github_use_hourly" || view == "github_refused_hourly" {
			continue
		}
		if _, reads := githubUseViewAt(t, view, statement, "1970-01-01 00:00:00"); reads != 0 {
			t.Fatalf("events.%s reads the clock %d times; the test sets the clock of github_use_hourly and github_refused_hourly alone", view, reads)
		}
	}
	admin := store.Client(telemetrytest.Admin)
	install := func(view, at string) {
		t.Helper()
		statement, reads := githubUseViewAt(t, view, views[view], at)
		if reads == 0 {
			t.Fatalf("UNKNOWN: events.%s reads no clock the test can set, so no hour can turn between the views' reads", view)
		}
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("events.%s reading %s: %v", view, at, err)
		}
	}
	const refused = "SELECT * FROM events.github_refused_hourly ORDER BY ALL"
	read := func(useAt, refusedAt string) string {
		t.Helper()
		install("github_use_hourly", useAt)
		install("github_refused_hourly", refusedAt)
		return store.Query(t, telemetrytest.Reader, refused)
	}
	before, at := b.Add(-time.Millisecond).Format("2006-01-02 15:04:05.000000000"), b.Format("2006-01-02 15:04:05.000000000")
	oldestRow := oldest.Format(time.DateTime) + "\tinstallation\t171974194\tdispatch\tplanted_caller\tcore\t3\tcollected"
	once := map[string]string{before: read(before, before), at: read(at, at)}
	if !strings.Contains(once[before], oldestRow) {
		t.Fatalf("control: with every view at %s, events.github_refused_hourly gives no row %q:\n%s", before, oldestRow, once[before])
	}
	if once[before] == once[at] {
		t.Fatalf("control: every view at %s and every view at %s give the same rows, so no order can fail:\n%s", before, at, once[at])
	}
	for _, order := range []struct{ name, useAt, refusedAt string }{
		{"github_use_hourly reads the clock first", before, at},
		{"github_refused_hourly reads the clock first", at, before},
	} {
		apart := read(order.useAt, order.refusedAt)
		if apart != once[before] && apart != once[at] {
			t.Errorf("%s, %s and %s: events.github_refused_hourly gives\n%s\nwhich is the rows of neither instant; with every view at %s it gives\n%s\nand at %s\n%s",
				order.name, order.useAt, order.refusedAt, apart, before, once[before], at, once[at])
			continue
		}
		t.Logf("%s, %s and %s: events.github_refused_hourly gives the rows of one instant:\n%s", order.name, order.useAt, order.refusedAt, apart)
	}
	for _, view := range []string{"github_use_hourly", "github_refused_hourly"} {
		if err := admin.Exec(t.Context(), views[view]); err != nil {
			t.Fatalf("put events.%s back: %v", view, err)
		}
	}
}

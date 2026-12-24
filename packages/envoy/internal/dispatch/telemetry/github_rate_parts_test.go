package telemetry_test

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/listenerwire"
)

func githubRateLargestMinute(at time.Time, scope githubrateevents.Scope) ([]githubrate.Window, []githubrate.CallerCalls, []githubrate.Hold) {
	var callers []githubrate.CallerCalls
	for i := range 60 {
		var calls []githubrate.CallCount
		for _, resource := range []string{"core", "graphql", "search"} {
			for _, class := range []string{"2xx", "304", "3xx", "4xx", "5xx", "error", "refused"} {
				calls = append(calls, githubrate.CallCount{Resource: resource, StatusClass: class, Count: 123456})
			}
		}
		callers = append(callers, githubrate.CallerCalls{Caller: fmt.Sprintf("a_long_caller_kind_name_%02d", i), Calls: calls})
	}
	var windows []githubrate.Window
	for _, resource := range []string{"core", "graphql", "search", "integration_manifest"} {
		windows = append(windows, githubrate.Window{Resource: resource, Limit: 15000, Remaining: 11234, Used: 3766, Reset: at.Add(30 * time.Minute)})
	}
	var holds []githubrate.Hold
	for i := range 20 {
		holds = append(holds, githubrate.Hold{HoldID: githubrate.HoldID("installation:"+scope.ID+"/core/"+strconv.Itoa(i), at),
			ScopeKind: githubrate.ScopeInstallation, ScopeID: scope.ID, Stops: githubrate.StopsResource, StopsName: "core", StartedAt: at,
			Until: at.Add(time.Duration(i+1) * time.Minute), Cause: githubrate.CauseSecondaryLimit, Detail: "You have exceeded a secondary rate limit; Retry-After 330"})
	}
	return windows, callers, holds
}

func TestGithubUseViewsGiveAMinuteInPartsTheTotalsOfItsOneMessage(t *testing.T) {
	store := migratedStore(t)
	at := time.Date(2026, 12, 18, 10, 30, 0, 0, time.UTC)
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "dispatch-0/1", StartedAt: at.Add(-time.Hour)}
	one := githubrateevents.InstallationScope(5341305, 171974194, "one-message")
	parted := githubrateevents.InstallationScope(5341305, 171974195, "in-parts")
	lost := githubrateevents.InstallationScope(5341305, 171974196, "part-lost")
	publish := func(envelopes ...listenerwire.Envelope) {
		t.Helper()
		for _, envelope := range envelopes {
			data, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.JS.Publish(envelope.Topic, data, nats.MsgId(envelope.SourceEventID)); err != nil {
				t.Fatalf("publish %s: %v", envelope.SourceEventID, err)
			}
		}
	}
	windows, callers, holds := githubRateLargestMinute(at, one)
	whole, err := githubrateevents.Envelope(identity, one, 1, at, nil, true, windows, callers, holds)
	if err != nil {
		t.Fatal(err)
	}
	if size, err := githubrateevents.StoredBytes(whole); err != nil || size <= githubrateevents.MaxStoredBytes {
		t.Fatalf("control: the minute as one message takes %d bytes (%v), within the cap, so its parts prove nothing", size, err)
	}
	publish(whole)
	minutes := map[githubrateevents.Scope][]listenerwire.Envelope{}
	for _, scope := range []githubrateevents.Scope{parted, lost} {
		windows, callers, holds := githubRateLargestMinute(at, scope)
		parts, err := githubrateevents.Envelopes(identity, scope, 1, at, nil, true, windows, callers, holds)
		if err != nil {
			t.Fatal(err)
		}
		if len(parts) < 2 {
			t.Fatalf("Envelopes made %d message of the minute, want parts", len(parts))
		}
		minutes[scope] = parts
	}
	publish(minutes[parted]...)
	publish(minutes[lost][:len(minutes[lost])-1]...)
	store.Settle(t)

	rows := strconv.Itoa(1 + len(minutes[parted]) + len(minutes[lost]) - 1)
	if got := store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(notEmpty(malformed)) FROM events.github_rate FINAL"); got != rows+"\t0" {
		t.Fatalf("events.github_rate holds (messages, malformed) %q, want %s messages, none malformed", got, rows)
	}
	reads := []struct{ name, query string }{
		{"calls", "SELECT hour, caller, resource, status_class, calls, state FROM events.github_use_hourly WHERE scope_id = '%s' " +
			"ORDER BY hour, caller, resource, status_class"},
		{"refused", "SELECT hour, caller, resource, refused, state FROM events.github_refused_hourly WHERE scope_id = '%s' ORDER BY hour, caller, resource"},
		{"quota", "SELECT read_at, resource, `limit`, remaining, used, reset FROM events.github_quota WHERE scope_id = '%s' ORDER BY read_at, resource"},
		{"holds", "SELECT replaceOne(hold_id, scope_id, '') AS hold, stops, stops_name, started_at, until, cause, detail, processes FROM events.github_holds " +
			"WHERE scope_id = '%s' ORDER BY hold"},
	}
	for _, read := range reads {
		want := store.Query(t, telemetrytest.Reader, fmt.Sprintf(read.query, one.ID))
		if want == "" {
			t.Fatalf("%s of the one message reads no row", read.name)
		}
		if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf(read.query, parted.ID)); got != want {
			t.Errorf("%s of the minute in %d parts differs from the one message's:\n%s\nwant\n%s", read.name, len(minutes[parted]), got, want)
		}
	}
	const totals = "SELECT sum(calls), uniqExact(caller), groupUniqArray(state) FROM events.github_use_hourly WHERE scope_id = '%s'"
	if got, want := store.Query(t, telemetrytest.Reader, fmt.Sprintf(totals, parted.ID)), strconv.Itoa(60*3*6*123456)+"\t60\t['collected']"; got != want {
		t.Errorf("the minute in parts reads (calls, callers, states) %q, want %q", got, want)
	}
	const refused = "SELECT sum(refused) FROM events.github_refused_hourly WHERE scope_id = '%s'"
	if got, want := store.Query(t, telemetrytest.Reader, fmt.Sprintf(refused, parted.ID)), strconv.Itoa(60*3*123456); got != want {
		t.Errorf("the minute in parts reads %s refused calls, want %s", got, want)
	}
	const quota = "SELECT count() FROM events.github_quota WHERE scope_id = '%s'"
	if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf(quota, parted.ID)); got != "4" {
		t.Errorf("the minute in parts reads %s quota readings, want its 4 windows once", got)
	}
	if got, want := store.Query(t, telemetrytest.Reader, fmt.Sprintf(totals, lost.ID)), store.Query(t, telemetrytest.Reader, fmt.Sprintf(totals, one.ID)); got == want {
		t.Errorf("control: the minute with its last part lost reads %q, the one message's totals, so the comparison cannot fail", got)
	} else {
		t.Logf("control: with its last part lost, the minute reads %q, not the one message's %q", strings.ReplaceAll(got, "\t", " "), strings.ReplaceAll(want, "\t", " "))
	}
}

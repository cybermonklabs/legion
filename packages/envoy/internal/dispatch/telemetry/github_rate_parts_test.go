package telemetry_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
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

func TestGithubUseViewsReadAMinuteInParts(t *testing.T) {
	store := migratedStore(t)
	at := time.Now().UTC().Truncate(time.Hour).Add(-80 * time.Minute)
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "parts-0/1", StartedAt: at.Add(-time.Hour)}
	one := githubrateevents.InstallationScope(5341305, 271974194, "one-message")
	parted := githubrateevents.InstallationScope(5341305, 271974195, "in-parts")
	stopped := githubrateevents.InstallationScope(5341305, 271974196, "stop-lost-part")
	publish := func(envelope listenerwire.Envelope) error {
		data, err := json.Marshal(envelope)
		if err != nil {
			return err
		}
		_, err = store.JS.Publish(envelope.Topic, data, nats.MsgId(envelope.SourceEventID))
		return err
	}
	windows, callers, holds := githubRateLargestMinute(at, one)
	whole, err := githubrateevents.Envelope(identity, one, 1, at, nil, true, windows, callers, holds)
	if err != nil {
		t.Fatal(err)
	}
	if size, err := githubrateevents.StoredBytes(whole); err != nil || size <= githubrateevents.MaxStoredBytes {
		t.Fatalf("control: the minute as one message takes %d bytes (%v), within the cap, so its parts prove nothing", size, err)
	}
	if err := publish(whole); err != nil {
		t.Fatal(err)
	}
	store.Settle(t)
	windows, callers, holds = githubRateLargestMinute(at, parted)
	parts, err := githubrateevents.Envelopes(identity, parted, 1, at, nil, true, windows, callers, holds)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) < 2 {
		t.Fatalf("Envelopes made %d message of the minute, want parts", len(parts))
	}
	for _, part := range parts {
		if err := publish(part); err != nil {
			t.Fatal(err)
		}
		store.Settle(t)
	}
	accumulator := githubrate.NewAccumulator()
	for _, caller := range callers {
		for _, call := range caller.Calls {
			accumulator.Record(githubrate.Call{Installation: stopped.ID, Caller: caller.Caller, Resource: call.Resource, StatusClass: call.StatusClass})
		}
	}
	refused := 0
	pass := githubrateevents.NewPass(githubrateevents.Config{Identity: identity, Accumulator: accumulator, Clock: clocktest.New(at),
		Scopes: func() []githubrateevents.Scope { return []githubrateevents.Scope{stopped} }, Log: slog.New(slog.DiscardHandler),
		StopBy: func() time.Time { return time.Now().Add(150 * time.Millisecond) },
		Publish: func(_ context.Context, envelope listenerwire.Envelope) error {
			if envelope.SourceEventID != githubrateevents.MessageID(identity, stopped, 1) {
				refused++
				return errors.New("the stream refused the stop's last part")
			}
			return publish(envelope)
		}})
	stop, cancel := context.WithCancel(t.Context())
	cancel()
	pass.Run(stop)
	if refused == 0 {
		t.Fatal("the stop sent its leaving minute as one message, so no part of it was lost")
	}
	store.Settle(t)

	scopes := fmt.Sprintf("('%s', '%s', '%s')", one.ID, parted.ID, stopped.ID)
	rows := strconv.Itoa(1 + len(parts) + 1)
	if got := store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(notEmpty(malformed)) FROM events.github_rate FINAL WHERE scope_id IN "+scopes); got != rows+"\t0" {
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
	wants := map[string]string{}
	for _, read := range reads {
		if wants[read.name] = store.Query(t, telemetrytest.Reader, fmt.Sprintf(read.query, one.ID)); wants[read.name] == "" {
			t.Fatalf("%s of the one message reads no row", read.name)
		}
	}
	compare := func(when string) {
		t.Helper()
		for _, read := range reads {
			if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf(read.query, parted.ID)); got != wants[read.name] {
				t.Errorf("%s: %s of the minute in %d parts differs from the one message's:\n%s\nwant\n%s", when, read.name, len(parts), got, wants[read.name])
			}
		}
	}
	compare("written once")
	const totals = "SELECT sum(calls), uniqExact(caller), groupUniqArray(state) FROM events.github_use_hourly WHERE scope_id = '%s'"
	if got, want := store.Query(t, telemetrytest.Reader, fmt.Sprintf(totals, parted.ID)), strconv.Itoa(60*3*6*123456)+"\t60\t['collected']"; got != want {
		t.Errorf("the minute in parts reads (calls, callers, states) %q, want %q", got, want)
	}
	const refusedCalls = "SELECT sum(refused) FROM events.github_refused_hourly WHERE scope_id = '%s'"
	if got, want := store.Query(t, telemetrytest.Reader, fmt.Sprintf(refusedCalls, parted.ID)), strconv.Itoa(60*3*123456); got != want {
		t.Errorf("the minute in parts reads %s refused calls, want %s", got, want)
	}
	const quota = "SELECT count() FROM events.github_quota WHERE scope_id = '%s'"
	if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf(quota, parted.ID)); got != "4" {
		t.Errorf("the minute in parts reads %s quota readings, want its 4 windows once", got)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.github_rate SELECT * FROM events.github_rate FINAL WHERE scope_id = '"+parted.ID+"'"); err != nil {
		t.Fatalf("write the parts again: %v", err)
	}
	compare("written twice")
	const states = "SELECT groupUniqArray(state) FROM events.github_use_hourly WHERE scope_id = '%s'"
	if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf(states, stopped.ID)); got != "['incomplete']" {
		t.Errorf("the minute whose last part the stop lost reads %s, want ['incomplete']: its calls are a part of the minute's", got)
	}
}

func TestGitHubOutboxCallsByMethod(t *testing.T) {
	start := time.Now()
	phase := func(name string) {
		t.Logf("OUTBOX_METHOD_PHASE %s elapsed_ns=%d", name, time.Since(start).Nanoseconds())
	}
	t.Cleanup(func() { phase("cleanup-complete") })
	store := migratedStore(t)
	phase("store-open")
	at := time.Now().UTC().Truncate(time.Hour).Add(-78 * time.Minute)
	identity := githubrateevents.Identity{
		Program: githubrateevents.ProgramDaemon, Deployment: "fixture", Process: "method-0/1", StartedAt: at.Add(-time.Hour),
	}
	scope := githubrateevents.InstallationScope(5341305, 271974197, "fixture")
	callers := []githubrate.CallerCalls{
		{Caller: "outbox", Calls: []githubrate.CallCount{
			{Resource: "core", Method: "GET", StatusClass: "2xx", Count: 3},
			{Resource: "core", Method: "PATCH", StatusClass: "2xx", Count: 2},
			{Resource: "core", StatusClass: "2xx", Count: 1},
			{Resource: "core", Method: "GET", StatusClass: "304", Count: 7},
			{Resource: "core", StatusClass: "refused", Count: 11},
		}},
		{Caller: "api", Calls: []githubrate.CallCount{{Resource: "core", Method: "GET", StatusClass: "2xx", Count: 5}}},
	}
	envelope, err := githubrateevents.Envelope(identity, scope, 1, at, nil, true, nil, callers, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.JS.Publish(envelope.Topic, data, nats.MsgId(envelope.SourceEventID)); err != nil {
		t.Fatal(err)
	}
	phase("published")
	store.Settle(t)
	phase("settled")
	const query = `SELECT if(method = '', 'UNKNOWN', method) AS method_name, sum(JSONExtractUInt(call_json, 'count'))
		FROM (
			SELECT arrayJoin(JSONExtractArrayRaw(caller_json, 'calls')) AS call_json,
				JSONExtractString(call_json, 'method') AS method
			FROM (
				SELECT arrayJoin(JSONExtractArrayRaw(payload, 'callers')) AS caller_json
				FROM events.github_rate FINAL
				WHERE scope_kind = 'installation' AND scope_id = '%s' AND program = 'legion-daemon' AND empty(malformed)
			)
			WHERE JSONExtractString(caller_json, 'caller') = 'outbox'
		)
		WHERE JSONExtractString(call_json, 'status_class') NOT IN ('304', 'refused', 'error')
		GROUP BY method_name ORDER BY method_name`
	if got, want := store.Query(t, telemetrytest.DispatchReader, fmt.Sprintf(query, scope.ID)), "GET\t3\nPATCH\t2\nUNKNOWN\t1"; got != want {
		t.Errorf("outbox method counts:\n%s\nwant\n%s", got, want)
	}
	phase("body-complete")
}

package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/experimenttest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	experimentsProject = "XA"
	experimentsHidden  = "XB"
)

var (
	experimentsSince     = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	experimentsUntil     = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	experimentsPublished = time.Date(2026, 12, 21, 6, 7, 8, 901234000, time.UTC)
)

var experimentsScope = telemetry.Scope{Project: experimentsProject, Visible: []string{experimentsProject}}

func experimentTime(day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC)
}

func experimentFixture(t *testing.T) (*telemetrytest.Store, *telemetry.Reader) {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	experimenttest.Public(t, store, experimentsProject, experimentsHidden)
	experimenttest.Create(t, store)
	experimenttest.WriteTies(t, store,
		experimenttest.Tie{IssueKey: "XA-1", Host: "h1", SessionID: "s-aaa", WorkerRole: "architect", FoundBy: "claim",
			StartedAt: experimentTime(14, 1, 0), Version: 7,
			Periods: []experimenttest.Period{{FromMS: 1797210000000, ToMS: 1797213600000}, {FromMS: 1797217200000, ToMS: 1797220800000}}},
		experimenttest.Tie{IssueKey: "XA-1", Host: "h2", SessionID: "s-bbb", WorkerRole: "prover", FoundBy: "assign",
			StartedAt: experimentTime(15, 2, 0).Add(time.Nanosecond), EndedAt: new(experimentTime(15, 5, 30).Add(3 * time.Nanosecond)), Version: 9,
			Periods: []experimenttest.Period{{FromMS: 1797300000000, ToMS: 1797312600000}}},
		experimenttest.Tie{IssueKey: "XA-2", Host: "h1", SessionID: "s-ccc", WorkerRole: "reviewer", FoundBy: "claim",
			StartedAt: experimentTime(16, 3, 0), EndedAt: new(experimentTime(16, 4, 0)), Version: 2,
			Periods: []experimenttest.Period{{FromMS: 1797390000000, ToMS: 1797393600000}}},
		experimenttest.Tie{IssueKey: "XB-1", Host: "h3", SessionID: "s-ddd", WorkerRole: "architect", FoundBy: "claim",
			StartedAt: experimentTime(14, 1, 0), Version: 1,
			Periods: []experimenttest.Period{{FromMS: 1797210000000, ToMS: 1797213600000}}})
	experimenttest.WriteHours(t, store,
		experimenttest.Hour{Host: "h1", SessionID: "s-aaa", HourUTC: experimentTime(14, 1, 0), OpenMS: 3600000,
			States:    []experimenttest.StateTime{{State: "model", MS: 1200000}, {State: "tool_work", MS: 600000}},
			Tools:     []experimenttest.ToolTime{{Class: "bash", MS: 30000, Starts: 3}, {Class: "read", MS: 5000, Starts: 2}},
			PricedUSD: new(0.25), ModelCalls: 4, Unpriced: 1, SessionBatch: 11, SetVersion: 5,
			ToolVersion: 6, UsageBatch: 12, PublishedAt: experimentsPublished},
		experimenttest.Hour{Host: "h1", SessionID: "s-aaa", HourUTC: experimentTime(14, 2, 0), OpenMS: 1800000,
			ModelCalls: 2, Unpriced: 2, SessionBatch: 11, SetVersion: 5, ToolVersion: 6, UsageBatch: 12,
			PublishedAt: experimentsPublished},
		experimenttest.Hour{Host: "h2", SessionID: "s-bbb", HourUTC: experimentTime(15, 2, 0), OpenMS: 3600000,
			States:    []experimenttest.StateTime{{State: "message_wait", MS: 3600000}},
			PricedUSD: new(1.5), ModelCalls: 1, SessionBatch: 13, SetVersion: 4, ToolVersion: 3,
			UsageBatch: 14, PublishedAt: experimentsPublished},
		experimenttest.Hour{Host: "h3", SessionID: "s-ddd", HourUTC: experimentTime(14, 1, 0), OpenMS: 3600000,
			States: []experimenttest.StateTime{{State: "model", MS: 3600000}}, PricedUSD: new(9.0),
			ModelCalls: 1, SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1, PublishedAt: experimentsPublished})
	return store, telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
}

func experimentTieLines(ties []telemetry.ExperimentSessionTie) string {
	lines := make([]string, len(ties))
	for i, tie := range ties {
		ended := "open"
		if tie.EndedAt != nil {
			ended = tie.EndedAt.UTC().Format(time.RFC3339Nano)
		}
		periods := make([]string, len(tie.Periods))
		for p, period := range tie.Periods {
			periods[p] = fmt.Sprintf("%d-%d", period.FromMS, period.ToMS)
		}
		lines[i] = fmt.Sprintf("%s %s %s %s %s %s %s v%d [%s]", tie.SessionID, tie.Host, tie.IssueKey, tie.WorkerRole,
			tie.FoundBy, tie.StartedAt.UTC().Format(time.RFC3339Nano), ended, tie.Version, strings.Join(periods, " "))
	}
	return strings.Join(lines, "\n")
}

func experimentSumLines(sums []telemetry.ExperimentSessionSum) string {
	lines := make([]string, len(sums))
	for i, sum := range sums {
		states := make([]string, len(sum.States))
		for s, state := range sum.States {
			states[s] = fmt.Sprintf("%s=%d", state.State, state.MS)
		}
		tools := make([]string, len(sum.Tools))
		for c, tool := range sum.Tools {
			tools[c] = fmt.Sprintf("%s=%d/%d", tool.Class, tool.MS, tool.Starts)
		}
		lines[i] = fmt.Sprintf("%s %s %s tie%d hours%d unmeasured%d open%d states[%s] tools[%s] pusd%s overflow%t nonfinite%d nullpusd%d calls%d unpriced%d published%s",
			sum.SessionID, sum.Host, sum.IssueKey, sum.TieVersion, sum.Hours, sum.Unmeasured, sum.OpenMS,
			strings.Join(states, " "), strings.Join(tools, " "), picoText(sum.PricedPUSD), sum.PUSDOverflow, sum.NonFiniteHours, sum.NullPUSDHours,
			sum.ModelCalls, sum.Unpriced, sum.PublishedAt.UTC().Format(time.RFC3339Nano))
	}
	return strings.Join(lines, "\n")
}

// picoText writes a pico-dollar sum exactly, and nil as nil, never as 0.
func picoText(pico *big.Int) string {
	if pico == nil {
		return "nil"
	}
	return pico.String()
}

// picoIs is whether a pico-dollar sum is known and exactly want.
func picoIs(pico *big.Int, want int64) bool {
	return pico != nil && pico.Cmp(big.NewInt(want)) == 0
}

func experimentIDs(ties []telemetry.ExperimentSessionTie) []string {
	ids := make([]string, len(ties))
	for i, tie := range ties {
		ids[i] = tie.SessionID
	}
	return ids
}

type experimentWireSent struct {
	statement string
	params    url.Values
}

func experimentWire(t *testing.T, store *telemetrytest.Store) (*telemetry.Reader, func() []experimentWireSent, func() []time.Duration) {
	t.Helper()
	target, err := url.Parse(store.URL)
	if err != nil {
		t.Fatalf("the store's URL %q does not parse: %v", store.URL, err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var mu sync.Mutex
	var statements []experimentWireSent
	var durations []time.Duration
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		started := time.Now()
		proxy.ServeHTTP(w, r)
		mu.Lock()
		statements = append(statements, experimentWireSent{statement: string(body), params: r.URL.Query()})
		durations = append(durations, time.Since(started))
		mu.Unlock()
	}))
	t.Cleanup(server.Close)
	sent := func() []experimentWireSent {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(statements)
	}
	took := func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(durations)
	}
	return telemetry.NewReader(telemetry.Config{URL: server.URL, Read: telemetrytest.DispatchReader}), sent, took
}

func experimentWholeSums(t *testing.T, store *telemetrytest.Store, login telemetry.Login, issue string, since, until time.Time) ([]telemetry.ExperimentSessionSum, error) {
	t.Helper()
	const layout = "2006-01-02 15:04:05.000"
	answer, err := store.Client(login).Query(t.Context(),
		"SELECT host, session_id, issue_key, tie_version, count() AS hours,\n"+
			"countIf(empty(states)) AS unmeasured, sum(open_ms) AS open_ms, groupArrayArray(states) AS all_states,\n"+
			"groupArrayArray(tools) AS all_tools, sum(ifNull(toInt128(priced_pusd), 0)) AS priced_pusd, max(pusd_overflow) AS pusd_overflow,\n"+
			"countIf(isNaN(ifNull(priced_usd, 0)) OR isInfinite(ifNull(priced_usd, 0))) AS nonfinite_hours,\n"+
			"sum(null_cost) AS null_pusd_hours, sum(model_calls) AS model_calls,\n"+
			"sum(unpriced) AS unpriced, toString(max(published_at)) AS published_at\nFROM (SELECT *, toUInt8(isNull(priced_pusd) AND model_calls > unpriced AND pusd_overflow = 0) AS null_cost FROM "+experimenttest.HoursView+
			"(issues = ['"+issue+"'], since = '"+since.UTC().Format(layout)+"', until = '"+until.UTC().Format(layout)+
			"', first_id = '', end_id = '', host_filter = ''))\nGROUP BY host, session_id, issue_key, tie_version\nORDER BY session_id, host, issue_key, tie_version\nFORMAT JSONEachRow")
	if err != nil {
		return nil, err
	}
	type row struct {
		Host        string            `json:"host"`
		SessionID   string            `json:"session_id"`
		IssueKey    string            `json:"issue_key"`
		TieVersion  uint64            `json:"tie_version"`
		Hours       uint64            `json:"hours"`
		Unmeasured  uint64            `json:"unmeasured"`
		OpenMS      uint64            `json:"open_ms"`
		States      []json.RawMessage `json:"all_states"`
		Tools       []json.RawMessage `json:"all_tools"`
		PricedPUSD  json.Number       `json:"priced_pusd"`
		Overflow    uint8             `json:"pusd_overflow"`
		NonFinite   uint64            `json:"nonfinite_hours"`
		NullPUSD    uint64            `json:"null_pusd_hours"`
		ModelCalls  uint64            `json:"model_calls"`
		Unpriced    uint64            `json:"unpriced"`
		PublishedAt string            `json:"published_at"`
	}
	var sums []telemetry.ExperimentSessionSum
	decoder := json.NewDecoder(strings.NewReader(answer))
	for decoder.More() {
		var decoded row
		if err := decoder.Decode(&decoded); err != nil {
			t.Fatalf("decode a sum of the hours view: %v", err)
		}
		published, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", decoded.PublishedAt, time.UTC)
		if err != nil {
			t.Fatalf("a publication time of the hours view, %q, does not parse: %v", decoded.PublishedAt, err)
		}
		pusd, whole := new(big.Int).SetString(decoded.PricedPUSD.String(), 10)
		if !whole {
			t.Fatalf("a cost of the hours view, %q, is no whole number of pico-dollars", decoded.PricedPUSD)
		}
		sum := telemetry.ExperimentSessionSum{Host: decoded.Host, SessionID: decoded.SessionID, IssueKey: decoded.IssueKey,
			TieVersion: decoded.TieVersion, Hours: decoded.Hours, Unmeasured: decoded.Unmeasured, OpenMS: decoded.OpenMS,
			PricedPUSD: pusd, PUSDOverflow: decoded.Overflow == 1, NonFiniteHours: decoded.NonFinite, NullPUSDHours: decoded.NullPUSD, ModelCalls: decoded.ModelCalls,
			Unpriced: decoded.Unpriced, PublishedAt: published}
		states, tools := map[string]uint64{}, map[string][2]uint64{}
		for _, raw := range decoded.States {
			var state struct {
				Name string
				MS   uint64
			}
			var pair []json.RawMessage
			if err := json.Unmarshal(raw, &pair); err != nil || len(pair) != 2 || json.Unmarshal(pair[0], &state.Name) != nil || json.Unmarshal(pair[1], &state.MS) != nil {
				t.Fatalf("a state of the hours view, %s, is no pair", raw)
			}
			states[state.Name] += state.MS
		}
		for _, raw := range decoded.Tools {
			var triple []json.RawMessage
			var class string
			var ms, starts uint64
			if err := json.Unmarshal(raw, &triple); err != nil || len(triple) != 3 || json.Unmarshal(triple[0], &class) != nil ||
				json.Unmarshal(triple[1], &ms) != nil || json.Unmarshal(triple[2], &starts) != nil {
				t.Fatalf("a tool class of the hours view, %s, is no triple", raw)
			}
			held := tools[class]
			tools[class] = [2]uint64{held[0] + ms, held[1] + starts}
		}
		for _, name := range slices.Sorted(func(yield func(string) bool) {
			for name := range states {
				if !yield(name) {
					return
				}
			}
		}) {
			sum.States = append(sum.States, telemetry.ExperimentStateTime{State: name, MS: states[name]})
		}
		for _, class := range slices.Sorted(func(yield func(string) bool) {
			for class := range tools {
				if !yield(class) {
					return
				}
			}
		}) {
			sum.Tools = append(sum.Tools, telemetry.ExperimentToolTime{Class: class, MS: tools[class][0], Starts: tools[class][1]})
		}
		sums = append(sums, sum)
	}
	return sums, nil
}

func experimentPage(first, end string) telemetry.ExperimentPage {
	return telemetry.ExperimentPage{FirstID: first, EndID: end}
}

func testExperimentTieRequestsBindTheExactWindow(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read statement: %v", err)
			return
		}
		statement := string(body)
		params := r.URL.Query()
		if params.Get("param_since") != "2026-12-24 20:00:00.000000002" || params.Get("param_until") != "2026-12-24 20:00:00.001000002" || params.Has("param_exact_since") {
			t.Errorf("bound window = %q to %q, extra lower cutoff present = %v", params.Get("param_since"), params.Get("param_until"), params.Has("param_exact_since"))
		}
		if !strings.Contains(statement, "{since:DateTime64(9, 'UTC')}") || !strings.Contains(statement, "{until:DateTime64(9, 'UTC')}") || !strings.Contains(statement, experimenttest.TiesView+"(") {
			t.Errorf("expected the fixed scale-9 ties statement, got %s", statement)
		}
		switch {
		case strings.Contains(statement, "count() OVER ()"):
			_, _ = io.WriteString(w, `{"session_id":"t-20","ids":2}`+"\n")
		case strings.Contains(statement, "row_number()"):
			_, _ = io.WriteString(w, `{"session_id":"t-10"}`+"\n")
		default:
			_, _ = io.WriteString(w, `{"session_id":"t-10","host":"host","issue_key":"XA-1","worker_role":"worker","found_by":"cwd","version":1,"started_at":"2026-12-24 19:59:59.999999999","ended_at":"2026-12-24 20:00:00.000000003","periods":[]}`+"\n")
		}
	}))
	t.Cleanup(server.Close)
	reader := telemetry.NewReader(telemetry.Config{URL: server.URL, Read: telemetry.Login{User: "fixture", Password: "fixture"}})
	from := time.Date(2026, 12, 24, 20, 0, 0, 2, time.UTC)
	to := from.Add(time.Millisecond)
	issues := []string{"XA-1"}
	pages, err := reader.ExperimentPageBounds(t.Context(), experimentsScope, issues, from, to, "host")
	if err != nil || !slices.Equal(pages, []telemetry.ExperimentPage{experimentPage("", "t-10"), experimentPage("t-10", "")}) {
		t.Fatalf("bounds = %v, %v", pages, err)
	}
	midpoint, count, err := reader.ExperimentPageMidpoint(t.Context(), experimentsScope, issues, from, to, pages[1], "host")
	if err != nil || count != 2 || midpoint != "t-20" {
		t.Fatalf("midpoint = %s, %d, %v", midpoint, count, err)
	}
	ties, err := reader.ExperimentSessionTies(t.Context(), experimentsScope, issues, from, to, pages[1], "host")
	if err != nil || len(ties) != 1 || ties[0].SessionID != "t-10" || ties[0].Periods == nil || len(ties[0].Periods) != 0 ||
		!ties[0].StartedAt.Equal(from.Add(-3*time.Nanosecond)) || ties[0].EndedAt == nil || !ties[0].EndedAt.Equal(from.Add(time.Nanosecond)) {
		t.Fatalf("ties = %+v, %v", ties, err)
	}
	if ties[0].UnattributedOverlap != nil || ties[0].FullyUnattributed != nil || ties[0].ScopeBinding != "" {
		t.Fatalf("the legacy row without attribution fields decoded as %+v", ties[0])
	}
	if requests.Load() != 3 {
		t.Fatalf("store requests = %d, want three", requests.Load())
	}
}

func TestExperimentAttributionReads(t *testing.T) {
	t.Run("held ties without attribution fields", testExperimentTieRequestsBindTheExactWindow)

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := requests.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read statement: %v", err)
			return
		}
		statement := string(body)
		params := r.URL.Query()
		for key, want := range map[string]string{
			"project": "XA", "visible": "['XA']", "issues": "['XA-1']",
			"since": "2026-12-24 20:00:00.000000002", "until": "2026-12-24 22:00:00.000000003",
			"first_id": "aaa", "end_id": "zzz", "host_filter": "host",
		} {
			if got := params.Get("param_" + key); got != want {
				t.Errorf("bound %s = %q, want %q", key, got, want)
			}
		}
		for _, fragment := range []string{
			"{since:DateTime64(9, 'UTC')}", "{until:DateTime64(9, 'UTC')}", "has({visible:Array(String)}, project)",
			"issues = {issues:Array(String)}", "first_id = {first_id:String}", "end_id = {end_id:String}", "host_filter = {host_filter:String}",
		} {
			if !strings.Contains(statement, fragment) {
				t.Errorf("missing from the fixed projection: %q", fragment)
			}
		}
		if params.Has("param_edge_since") || params.Has("param_exact_since") {
			t.Error("credited reads must bind the same window as ties")
		}
		var response, view string
		switch request {
		case 1, 2:
			view = experimenttest.TiesView
			if request == 2 {
				view = "events.experiment_session_ties_exact_public"
			}
			response = `{"issue_key":"XA-1","host":"host","session_id":"one","version":7,"worker_role":"worker","found_by":"claim","started_at":"2026-12-24 19:59:00","ended_at":null,"periods":[],"scope_binding":"scope-1","unattributed_overlap":0,"fully_unattributed":0}` + "\n" +
				`{"issue_key":"XA-1","host":"host","session_id":"two","version":8,"worker_role":"worker","found_by":"claim","started_at":"2026-12-24 19:59:00","ended_at":null,"periods":[],"scope_binding":"scope-2","unattributed_overlap":1,"fully_unattributed":1}`
		case 3:
			view = "events.experiment_session_hours_exact_public"
			response = `{"issue_key":"XA-1","host":"host","session_id":"one","scope_binding":"scope-1","hours":3,"observed_hours":2,"published_at":"2026-12-25 01:02:03.123456","measurement_bindings":["a","a","b"]}`
		case 4:
			view = experimenttest.HoursView
			response = `{"issue_key":"XA-1","host":"host","session_id":"one","tie_version":7,"scope_binding":"scope-1","hours":3,"edge_hours":1,"first_hour":"2026-12-24 20:00:00","last_hour":"2026-12-24 22:00:00","unmeasured":1,"open_ms":1500,"state_names":["model"],"state_ms":[600],"tool_names":["bash"],"tool_ms":[300],"tool_starts":[1],"priced_pusd":"9007199254740993","pusd_overflow":0,"nonfinite_hours":0,"null_pusd_hours":0,"model_calls":2,"unpriced":1,"published_at":"2026-12-25 01:02:03.123456","measured_published_at":"2026-12-25 00:02:03.123456","measurement_bindings":["a","a","b"],"duration_precise":1}`
		default:
			t.Errorf("unexpected Store projection: %s", statement)
			http.Error(w, "unexpected projection", http.StatusBadRequest)
			return
		}
		if !strings.Contains(statement, view+"(") {
			t.Errorf("request %d must read %s", request, view)
		}
		_, _ = io.WriteString(w, response+"\n")
	}))
	t.Cleanup(server.Close)
	cfg := telemetry.Config{URL: server.URL, Read: telemetry.Login{User: "fixture", Password: "fixture"}}
	from := time.Date(2026, 12, 24, 15, 0, 0, 2, time.FixedZone("UTC-5", -5*60*60))
	to := from.Add(2*time.Hour + time.Nanosecond)
	page := experimentPage("aaa", "zzz")
	issues := []string{"XA-1"}

	for _, exact := range []bool{false, true} {
		cfg.ExactExperimentHours = exact
		ties, err := telemetry.NewReader(cfg).ExperimentSessionTies(t.Context(), experimentsScope, issues, from, to, page, "host")
		if err != nil || len(ties) != 2 {
			t.Fatalf("exact=%v ties = %+v, %v", exact, ties, err)
		}
		for i, marker := range []uint8{0, 1} {
			tie := ties[i]
			if tie.ScopeBinding != fmt.Sprintf("scope-%d", i+1) || tie.UnattributedOverlap == nil || *tie.UnattributedOverlap != marker ||
				tie.FullyUnattributed == nil || *tie.FullyUnattributed != marker {
				t.Errorf("exact=%v tie %d did not preserve binding and marker values: %+v", exact, i, tie)
			}
		}
	}

	reader := telemetry.NewReader(cfg)
	bindings := []string{"a", "a", "b"}
	published := time.Date(2026, 12, 25, 1, 2, 3, 123456000, time.UTC)
	hours, err := reader.ExperimentCreditedHours(t.Context(), experimentsScope, issues, from, to, page, "host")
	if err != nil || len(hours) != 1 || hours[0].Hours != 3 || hours[0].ObservedHours != 2 || hours[0].ScopeBinding != "scope-1" ||
		!slices.Equal(hours[0].MeasurementBindings, bindings) || !hours[0].PublishedAt.Equal(published) {
		t.Fatalf("credited hours = %+v, %v", hours, err)
	}
	sums, err := reader.ExperimentCreditedSums(t.Context(), experimentsScope, issues, from, to, page, "host")
	if err != nil || len(sums) != 1 || sums[0].Hours != 3 || sums[0].Unmeasured != 1 || sums[0].EdgeHours != 1 ||
		sums[0].ScopeBinding != "scope-1" || sums[0].DurationPrecise != 1 || !slices.Equal(sums[0].MeasurementBindings, bindings) ||
		!sums[0].FirstHour.Equal(from.Truncate(time.Hour)) || !sums[0].LastHour.Equal(to.Truncate(time.Hour)) ||
		!sums[0].PublishedAt.Equal(published) || !sums[0].MeasuredPublishedAt.Equal(time.Date(2026, 12, 25, 0, 2, 3, 123456000, time.UTC)) {
		t.Fatalf("credited sums = %+v, %v", sums, err)
	}
	// A quoted Int64 above 2^53 reads exactly: a float step would answer 9007199254740992.
	if !picoIs(sums[0].PricedPUSD, 9007199254740993) {
		t.Errorf("credited sums read priced_pusd %s, want exactly 9007199254740993", picoText(sums[0].PricedPUSD))
	}
	foreignIssues := []string{"XB-1"}
	if _, err := reader.ExperimentCreditedHours(t.Context(), experimentsScope, foreignIssues, from, to, page, "host"); err == nil {
		t.Error("credited hours accepted an issue from another project")
	}
	if _, err := reader.ExperimentCreditedSums(t.Context(), experimentsScope, foreignIssues, from, to, page, "host"); err == nil {
		t.Error("credited sums accepted an issue from another project")
	}
	if requests.Load() != 4 {
		t.Errorf("Store requests = %d, want one per read", requests.Load())
	}
}

// TestPricedPUSDReadsABareOrAQuotedIntegerExactly holds the decoding of priced_pusd, the hours' sum
// of whole pico-dollars: a bare JSON integer and one in quotes, as the store writes a 64-bit or
// larger integer with output_format_json_quote_64bit_integers on, each read straight to the exact
// value, with no float64 step. 9,007,199,254,740,993 is 2^53 + 1, which a float64 holds as
// 9,007,199,254,740,992, and the Int128 maximum is past any 64-bit type. The controls are the texts
// that are not a non-negative whole number, each refused.
func TestPricedPUSDReadsABareOrAQuotedIntegerExactly(t *testing.T) {
	t.Parallel()
	for _, check := range []struct{ member, want string }{
		{`0`, "0"},
		{`"0"`, "0"},
		{`124500000`, "124500000"},
		{`"124500000"`, "124500000"},
		{`9007199254740993`, "9007199254740993"},
		{`"9007199254740993"`, "9007199254740993"},
		{`170141183460469231731687303715884105727`, "170141183460469231731687303715884105727"},
		{`"170141183460469231731687303715884105727"`, "170141183460469231731687303715884105727"},
	} {
		got, err := telemetry.DecodePricedPUSD(check.member)
		if err != nil || got == nil || got.String() != check.want {
			t.Errorf("priced_pusd %s reads %s (%v), want exactly %s", check.member, picoText(got), err, check.want)
		}
	}
	for _, member := range []string{`-1`, `"-1"`, `1.5`, `"1.5"`, `1e3`, `"1e3"`, `01`, `"01"`, `""`, `"+1"`, `null`, `true`, `"x"`} {
		if got, err := telemetry.DecodePricedPUSD(member); err == nil {
			t.Errorf("priced_pusd %s reads %s, want it refused", member, picoText(got))
		}
	}
}

// TestTheSumsReadRefusesARowWithoutItsCostSignals holds the sums read to the two signals that a
// cost is not known, which it must never read as 0: a row with no pusd_overflow, with one other
// than 0 or 1, or with no nonfinite_hours or null_pusd_hours, is a read error. The control is the
// same row with all three, which reads, with the flag and the counts as the store gave them.
func TestTheSumsReadRefusesARowWithoutItsCostSignals(t *testing.T) {
	t.Parallel()
	const row = `{"issue_key":"XA-1","host":"host","session_id":"one","tie_version":7,"hours":2,"first_hour":"2026-12-24 20:00:00",` +
		`"last_hour":"2026-12-24 21:00:00","unmeasured":0,"open_ms":1500,"state_names":["model"],"state_ms":[600],"tool_names":[],` +
		`"tool_ms":[],"tool_starts":[],"priced_pusd":5%s,"model_calls":2,"unpriced":0,"published_at":"2026-12-25 01:02:03.123456"}`
	read := func(signals string) ([]telemetry.ExperimentSessionSum, error) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, fmt.Sprintf(row, signals)+"\n")
		}))
		defer server.Close()
		reader := telemetry.NewReader(telemetry.Config{URL: server.URL, Read: telemetry.Login{User: "fixture", Password: "fixture"}})
		since := experimentTime(24, 20, 0)
		return reader.ExperimentSessionSums(t.Context(), experimentsScope, []string{"XA-1"}, since, since.Add(2*time.Hour), telemetry.ExperimentPage{}, "")
	}
	sums, err := read(`,"pusd_overflow":1,"nonfinite_hours":2,"null_pusd_hours":3`)
	if err != nil || len(sums) != 1 || !sums[0].PUSDOverflow || sums[0].NonFiniteHours != 2 || sums[0].NullPUSDHours != 3 || !picoIs(sums[0].PricedPUSD, 5) {
		t.Fatalf("control: the row with all three signals reads %+v (%v), want overflow, 2 hours not finite and 3 with a NULL cost", sums, err)
	}
	for _, signals := range []string{`,"nonfinite_hours":0,"null_pusd_hours":0`, `,"pusd_overflow":null,"nonfinite_hours":0,"null_pusd_hours":0`,
		`,"pusd_overflow":2,"nonfinite_hours":0,"null_pusd_hours":0`, `,"pusd_overflow":0,"null_pusd_hours":0`,
		`,"pusd_overflow":0,"nonfinite_hours":null,"null_pusd_hours":0`, `,"pusd_overflow":0,"nonfinite_hours":0`,
		`,"pusd_overflow":0,"nonfinite_hours":0,"null_pusd_hours":null`} {
		if sums, err := read(signals); err == nil {
			t.Errorf("a sums row with %s reads %+v, want a read error", signals, sums)
		}
	}
}

// TestANaNOrInfiniteCallCostMakesItsHourCostUnknown holds the stand-in hours view, over calls with
// their own costs (experimenttest.UseTimedCalls), to the store's rule for a call whose cost is a
// NaN or an infinity: the store counts it as priced, so not in unpriced, makes the hour's
// priced_pusd NULL, never the sum of the other calls, and its priced_usd, the sum of the calls'
// costs, a NaN or an infinity. The sums read counts such hours in NonFiniteHours, and again in
// NullPUSDHours as hours of a NULL priced_pusd beside priced calls, so the layer
// above knows the cost is not known, while unpriced counts only the call with no cost. The
// controls are an hour of finite costs, 0.0001245 USD and a negative price that counts as 0, which
// sums to 124,500,000 pico-dollars with no hour counted, and the same rule in Go,
// experimenttest.HourPUSD, over the same calls.
func TestANaNOrInfiniteCallCostMakesItsHourCostUnknown(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	experimenttest.Public(t, store, experimentsProject)
	experimenttest.Create(t, store)
	experimenttest.UseTimedCalls(t, store)
	hour := experimentTime(20, 1, 0)
	sessions := []struct {
		id                              string
		calls                           []experimenttest.ModelCall
		pusd, usd                       string
		nonFinite, modelCalls, unpriced uint64
	}{
		{"infinite", []experimenttest.ModelCall{{USD: math.Inf(1)}, {USD: 0.25}}, "NULL", "+Inf", 1, 2, 0},
		{"mixed", []experimenttest.ModelCall{{USD: 0.0001245}, {USD: math.NaN()}, {USD: math.Inf(1)}, {USD: math.Inf(-1)}, {USD: -1}}, "NULL", "NaN", 1, 5, 0},
		{"nocost", []experimenttest.ModelCall{{NoCost: true}}, "NULL", "NULL", 0, 1, 1},
		{"priced", []experimenttest.ModelCall{{USD: 0.0001245}, {USD: -1}}, "124500000", "finite", 0, 2, 0},
	}
	var want []string
	for _, session := range sessions {
		for index := range session.calls {
			session.calls[index].At = hour.Add(time.Duration(index+1) * time.Minute)
		}
		experimenttest.WriteTies(t, store, experimenttest.Tie{IssueKey: "XA-8", Host: "h8", SessionID: session.id,
			WorkerRole: "worker", FoundBy: "claim", StartedAt: hour, EndedAt: new(hour.Add(time.Hour)), Version: 1,
			Periods: []experimenttest.Period{{FromMS: hour.UnixMilli(), ToMS: hour.Add(time.Hour).UnixMilli()}}})
		experimenttest.WriteHours(t, store, experimenttest.Hour{Host: "h8", SessionID: session.id, HourUTC: hour,
			OpenMS: 3600000, States: []experimenttest.StateTime{{State: "model", MS: 1000}}, SessionBatch: 1,
			SetVersion: 1, ToolVersion: 1, UsageBatch: 1, PublishedAt: experimentsPublished, ModelFacts: session.calls})
		if pusd, overflow := experimenttest.HourPUSD(session.calls...); pusdText(pusd) != session.pusd || overflow {
			t.Errorf("UNKNOWN: Go's rule prices %s's calls at %s (overflow %v), want %s", session.id, pusdText(pusd), overflow, session.pusd)
		}
		want = append(want, fmt.Sprintf("%s\t%s\t%s\t0\t%d\t%d", session.id, session.pusd, session.usd, session.modelCalls, session.unpriced))
	}

	const layout = "2006-01-02 15:04:05.000"
	rows := store.Query(t, telemetrytest.DispatchReader, "SELECT session_id, ifNull(toString(priced_pusd), 'NULL'), "+pricedUSDClass("'finite'")+", "+
		"pusd_overflow, model_calls, unpriced\nFROM "+experimenttest.HoursView+"(issues = ['XA-8'], since = '"+hour.Format(layout)+
		"', until = '"+hour.Add(time.Hour).Format(layout)+"', first_id = '', end_id = '', host_filter = '')\nORDER BY session_id")
	if rows != strings.Join(want, "\n") {
		t.Errorf("the hours view answers\n%s\nwant\n%s", rows, strings.Join(want, "\n"))
	}
	reader := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
	sums, err := reader.ExperimentSessionSums(t.Context(), experimentsScope, []string{"XA-8"}, hour, hour.Add(time.Hour), telemetry.ExperimentPage{}, "")
	if err != nil || len(sums) != len(sessions) {
		t.Fatalf("UNKNOWN: the sums read answers %d sessions (%v), want %d", len(sums), err, len(sessions))
	}
	for index, session := range sessions {
		sum, pusd := sums[index], strings.Replace(session.pusd, "NULL", "0", 1)
		if sum.SessionID != session.id || picoText(sum.PricedPUSD) != pusd || sum.PUSDOverflow || sum.NonFiniteHours != session.nonFinite || sum.NullPUSDHours != session.nonFinite ||
			sum.ModelCalls != session.modelCalls || sum.Unpriced != session.unpriced {
			t.Errorf("the sums of %s are %s pico-dollars (overflow %v), %d hours not finite, %d with a NULL cost, over %d calls, %d unpriced; "+
				"want %s with %s, %d hours not finite and with a NULL cost, over %d calls, %d unpriced", sum.SessionID, picoText(sum.PricedPUSD), sum.PUSDOverflow,
				sum.NonFiniteHours, sum.NullPUSDHours, sum.ModelCalls, sum.Unpriced, session.id, pusd, session.nonFinite, session.modelCalls, session.unpriced)
		}
	}
}

// pricedUSDClass is a ClickHouse expression that writes an hour's priced_usd as NULL, NaN, +Inf or
// -Inf, and a finite value as finite, which is a ClickHouse expression: a quoted word, or the
// value's bits in hex.
func pricedUSDClass(finite string) string {
	return "multiIf(priced_usd IS NULL, 'NULL', isNaN(assumeNotNull(priced_usd)), 'NaN', isInfinite(assumeNotNull(priced_usd)), " +
		"if(assumeNotNull(priced_usd) > 0, '+Inf', '-Inf'), " + finite + ")"
}

// pusdCall is one model call of a store case: its usd as IEEE-754 bits, and whether every cost the
// store read for it was NULL.
type pusdCall struct {
	bits   uint64
	noCost bool
}

// pusdCallCases are the store's cases for one model call's price: each usd as its IEEE-754 bits
// (a NULL-cost call has noCost and the bits of 0.0), whether the call has a price, its whole
// pico-dollars and whether they are too large to count (an Int64 holds no y of 2^63 or more). A
// call with a NaN or infinite usd has no price, but the store counts it as priced, not unpriced.
var pusdCallCases = []struct {
	name           string
	bits           uint64
	noCost, priced bool
	pico           int64
	overflow       bool
}{
	{"zero", 0x0000000000000000, false, true, 0, false},
	{"negative zero", 0x8000000000000000, false, true, 0, false},
	{"negative", 0xbff4000000000000, false, true, 0, false},
	{"smallest positive subnormal", 0x0000000000000001, false, true, 0, false},
	{"NaN", 0x7ff8000000000000, false, false, 0, false},
	{"negative NaN", 0xfff8000000000000, false, false, 0, false},
	{"NaN with payload", 0x7ff0000000000001, false, false, 0, false},
	{"+Inf", 0x7ff0000000000000, false, false, 0, false},
	{"-Inf", 0xfff0000000000000, false, false, 0, false},
	{"NULL cost", 0x0000000000000000, true, false, 0, false},
	{"quarter dollar", 0x3fd0000000000000, false, true, 250000000000, false},
	{"tenth of a dollar", 0x3fb999999999999a, false, true, 100000000000, false},
	{"pi dollars", 0x400921f9f01b866e, false, true, 3141590000000, false},
	{"tie y = 0.5", 0x3d619799812dea11, false, true, 1, false},
	{"below tie y = 0.5", 0x3d619799812dea10, false, true, 0, false},
	{"above tie y = 0.5", 0x3d619799812dea12, false, true, 1, false},
	{"tie y = 1.5", 0x3d7a636641c4df1a, false, true, 2, false},
	{"below tie y = 1.5", 0x3d7a636641c4df19, false, true, 1, false},
	{"above tie y = 1.5", 0x3d7a636641c4df1b, false, true, 2, false},
	{"tie y = 2.5", 0x3d85fd7fe1796495, false, true, 3, false},
	{"below tie y = 2.5", 0x3d85fd7fe1796494, false, true, 2, false},
	{"above tie y = 2.5", 0x3d85fd7fe1796496, false, true, 3, false},
	{"tie y = 4.5", 0x3d93ca8cb153a753, false, true, 5, false},
	{"below tie y = 4.5", 0x3d93ca8cb153a752, false, true, 4, false},
	{"above tie y = 4.5", 0x3d93ca8cb153a754, false, true, 5, false},
	{"tie y = 123456.5", 0x3e8091eedbb2bf63, false, true, 123457, false},
	{"below tie y = 123456.5", 0x3e8091eedbb2bf62, false, true, 123456, false},
	{"above tie y = 123456.5", 0x3e8091eedbb2bf64, false, true, 123457, false},
	{"tie y = 999999.5", 0x3eb0c6f713f92184, false, true, 1000000, false},
	{"below tie y = 999999.5", 0x3eb0c6f713f92183, false, true, 999999, false},
	{"above tie y = 999999.5", 0x3eb0c6f713f92185, false, true, 1000000, false},
	{"tie y = 4503599627370492.5", 0x40b19799812dea0d, false, true, 4503599627370493, false},
	{"below tie y = 4503599627370492.5", 0x40b19799812dea0c, false, true, 4503599627370492, false},
	{"above tie y = 4503599627370492.5", 0x40b19799812dea0e, false, true, 4503599627370493, false},
	{"y = 2^52", 0x40b19799812dea11, false, true, 4503599627370496, false},
	{"y = 2^52 + 1", 0x40b19799812dea12, false, true, 4503599627370497, false},
	{"y = 2^53 + 2", 0x40c19799812dea12, false, true, 9007199254740994, false},
	{"y = 2^53 + 4", 0x40c19799812dea13, false, true, 9007199254740996, false},
	{"y above 2^60", 0x4132d687e4189375, false, true, 1234567891000000000, false},
	{"largest usd with y < 2^63", 0x41619799812dea10, false, true, 9223372036854773760, false},
	{"smallest usd with y >= 2^63", 0x41619799812dea11, false, true, 0, true},
	{"finite usd, finite y far above 2^63", 0x7c2485ce9e7a065f, false, true, 0, true},
	{"largest finite usd, y = +Inf", 0x7fefffffffffffff, false, true, 0, true},
}

// pusdHourCases are the store's cases for one hour: its calls, its priced_pusd (NULL or the exact
// sum), whether the hour is too large to count, its model_calls and unpriced, and its priced_usd,
// the calls' costs added in order from 0: NULL, NaN, +Inf, -Inf or the bits in hex. A call whose
// cost is a NaN or an infinity makes priced_pusd NULL with no overflow and priced_usd not finite,
// and counts in model_calls but not in unpriced.
var pusdHourCases = []struct {
	name                 string
	calls                []pusdCall
	pusd                 string
	overflow             bool
	modelCalls, unpriced uint64
	usd                  string
}{
	{"mixed priced and unpriced", []pusdCall{{0x3fd0000000000000, false}, {0x0000000000000000, true}, {0x3d7a636641c4df1a, false}, {0xbfe0000000000000, false}}, "250000000002", false, 4, 1, "bfcfffffffff2ce4"},
	{"priced with non-finite", []pusdCall{{0x3fd0000000000000, false}, {0x7ff0000000000000, false}, {0x0000000000000000, true}}, "NULL", false, 3, 1, "+Inf"},
	{"all NULL", []pusdCall{{0x0000000000000000, true}, {0x0000000000000000, true}}, "NULL", false, 2, 2, "NULL"},
	{"all non-finite", []pusdCall{{0x7ff8000000000000, false}, {0x7ff0000000000000, false}, {0xfff0000000000000, false}}, "NULL", false, 3, 0, "NaN"},
	{"priced zero cost", []pusdCall{{0x0000000000000000, false}, {0x8000000000000000, false}, {0x0000000000000000, true}}, "0", false, 3, 1, "0000000000000000"},
	{"negative only", []pusdCall{{0xc000000000000000, false}}, "0", false, 1, 0, "c000000000000000"},
	{"no calls", []pusdCall{}, "NULL", false, 0, 0, "NULL"},
	{"half micro-dollar", []pusdCall{{0x3f70624dd2f1a9fc, false}, {0x3ea0c6f7a0b5ed8d, false}}, "4000500000", false, 2, 0, "3f7062d40aaeafab"},
	{"per-call rounding, not hour rounding", []pusdCall{{0x3d619799812dea11, false}, {0x3d619799812dea11, false}}, "2", false, 2, 0, "3d719799812dea11"},
	{"sum above 2^53", []pusdCall{{0x40c19799812dea13, false}, {0x3d619799812dea11, false}}, "9007199254740997", false, 2, 0, "40c19799812dea13"},
	{"largest hour", []pusdCall{{0x41619799812dea10, false}, {0x3e2195668dfdc454, false}}, "9223372036854775807", false, 2, 0, "41619799812dea11"},
	{"overflow by one", []pusdCall{{0x41619799812dea10, false}, {0x3e219799812dea11, false}}, "NULL", true, 2, 0, "41619799812dea11"},
	{"overflow that wraps Int64 to a positive", []pusdCall{{0x41619799812dea10, false}, {0x41619799812dea10, false}, {0x41619799812dea10, false}}, "NULL", true, 3, 0, "417a636641c4df18"},
	{"priced with NaN", []pusdCall{{0x3fd0000000000000, false}, {0x7ff8000000000000, false}}, "NULL", false, 2, 0, "NaN"},
	{"priced with +Inf", []pusdCall{{0x3fd0000000000000, false}, {0x7ff0000000000000, false}}, "NULL", false, 2, 0, "+Inf"},
	{"priced with -Inf", []pusdCall{{0x3fd0000000000000, false}, {0xfff0000000000000, false}}, "NULL", false, 2, 0, "-Inf"},
	{"NaN with NULL cost", []pusdCall{{0x7ff8000000000000, false}, {0x0000000000000000, true}}, "NULL", false, 2, 1, "NaN"},
	{"NaN with overflow", []pusdCall{{0x7ff8000000000000, false}, {0x41619799812dea11, false}}, "NULL", true, 2, 0, "NaN"},
}

func (call pusdCall) model(at time.Time) experimenttest.ModelCall {
	return experimenttest.ModelCall{At: at, USD: math.Float64frombits(call.bits), NoCost: call.noCost}
}

// pusdText is an hour's priced_pusd as the store writes it in text: NULL, or the whole number.
func pusdText(pusd *int64) string {
	if pusd == nil {
		return "NULL"
	}
	return strconv.FormatInt(*pusd, 10)
}

// TestThePicoDollarRuleMatchesTheStoreCases holds the fixtures' price of a model call and of an
// hour, experimenttest.PicoUSD and HourPUSD, to the store's own cases, shared with the store and
// with Activity: the ties each side of y = n + 0.5, the largest usd whose y fits an Int64 and the
// smallest that does not, a finite usd whose y is infinite, the hours whose exact sum passes
// 2^63 - 1, by one or so far an Int64 sum would wrap to a positive, and the hours with a call whose
// cost is a NaN or an infinity. An hour too large to count answers no sum and overflow, and an
// hour with a cost that is not finite no sum, each never the sum of the other calls. The control
// is that the cases are there to check: 43 calls and 18 hours.
func TestThePicoDollarRuleMatchesTheStoreCases(t *testing.T) {
	t.Parallel()
	if len(pusdCallCases) != 43 || len(pusdHourCases) != 18 {
		t.Fatalf("UNKNOWN: %d call cases and %d hour cases, want the store's 43 and 18", len(pusdCallCases), len(pusdHourCases))
	}
	for _, check := range pusdCallCases {
		usd := math.Float64frombits(check.bits)
		if !check.noCost {
			pico, priced, overflow := experimenttest.PicoUSD(usd)
			if pico != check.pico || priced != check.priced || overflow != check.overflow {
				t.Errorf("call %q (%#016x): PicoUSD = %d priced %v overflow %v, want %d priced %v overflow %v",
					check.name, check.bits, pico, priced, overflow, check.pico, check.priced, check.overflow)
			}
		}
		want := "NULL"
		if check.priced && !check.overflow {
			want = strconv.FormatInt(check.pico, 10)
		}
		pusd, overflow := experimenttest.HourPUSD(experimenttest.ModelCall{USD: usd, NoCost: check.noCost})
		if got := pusdText(pusd); got != want || overflow != check.overflow {
			t.Errorf("an hour of call %q: HourPUSD = %s overflow %v, want %s overflow %v", check.name, got, overflow, want, check.overflow)
		}
	}
	for _, check := range pusdHourCases {
		calls := make([]experimenttest.ModelCall, len(check.calls))
		for index, call := range check.calls {
			calls[index] = call.model(time.Time{})
		}
		pusd, overflow := experimenttest.HourPUSD(calls...)
		if got := pusdText(pusd); got != check.pusd || overflow != check.overflow {
			t.Errorf("hour %q: HourPUSD = %s overflow %v, want %s overflow %v", check.name, got, overflow, check.pusd, check.overflow)
		}
	}
}

// TestTheStandInHoursViewFollowsTheStoreCostRule holds the stand-in hours view over calls with
// their own costs (experimenttest.UseTimedCalls) to the store's cases, one hour for each: its
// priced_pusd, NULL or the exact sum, its pusd_overflow, its model_calls and unpriced, and its
// priced_usd, the costs added in order, of which Dispatch reads whether it is finite. A call or an
// hour too large to count is NULL and 1, never 0 or the sum of the calls that fit, a call whose
// cost is a NaN or an infinity is priced but makes priced_pusd NULL and priced_usd not finite, and
// a NULL-cost call is unpriced whatever its usd. Each usd is written from its exact bits.
func TestTheStandInHoursViewFollowsTheStoreCostRule(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	experimenttest.Public(t, store, experimentsProject)
	experimenttest.Create(t, store)
	experimenttest.UseTimedCalls(t, store)
	hour := experimentTime(20, 1, 0)
	var ties []experimenttest.Tie
	var hours []experimenttest.Hour
	var want []string
	add := func(session string, calls []pusdCall, pusd string, overflow bool, modelCalls, unpriced uint64, usd string) {
		facts := make([]experimenttest.ModelCall, len(calls))
		for index, call := range calls {
			facts[index] = call.model(hour.Add(time.Duration(index+1) * time.Minute))
		}
		ties = append(ties, experimenttest.Tie{IssueKey: "XA-9", Host: "h9", SessionID: session, WorkerRole: "worker", FoundBy: "claim",
			StartedAt: hour, EndedAt: new(hour.Add(time.Hour)), Version: 1,
			Periods: []experimenttest.Period{{FromMS: hour.UnixMilli(), ToMS: hour.Add(time.Hour).UnixMilli()}}})
		hours = append(hours, experimenttest.Hour{Host: "h9", SessionID: session, HourUTC: hour, OpenMS: 3600000,
			States: []experimenttest.StateTime{{State: "model", MS: 1000}}, SessionBatch: 1, SetVersion: 1, ToolVersion: 1,
			UsageBatch: 1, PublishedAt: experimentsPublished, ModelFacts: facts})
		want = append(want, fmt.Sprintf("%s\t%s\t%d\t%d\t%d\t%s", session, pusd, map[bool]int{false: 0, true: 1}[overflow], modelCalls, unpriced, usd))
	}
	for index, check := range pusdCallCases {
		pusd, unpriced, usd := "NULL", uint64(0), "NULL"
		if check.priced && !check.overflow {
			pusd = strconv.FormatInt(check.pico, 10)
		}
		if check.noCost {
			unpriced = 1
		} else {
			// One call's priced_usd is its cost added to 0, so -0 reads as 0.
			sum := 0 + math.Float64frombits(check.bits)
			switch {
			case math.IsNaN(sum):
				usd = "NaN"
			case math.IsInf(sum, 1):
				usd = "+Inf"
			case math.IsInf(sum, -1):
				usd = "-Inf"
			default:
				usd = fmt.Sprintf("%016x", math.Float64bits(sum))
			}
		}
		add(fmt.Sprintf("call-%02d", index), []pusdCall{{check.bits, check.noCost}}, pusd, check.overflow, 1, unpriced, usd)
	}
	for index, check := range pusdHourCases {
		add(fmt.Sprintf("hour-%02d", index), check.calls, check.pusd, check.overflow, check.modelCalls, check.unpriced, check.usd)
	}
	experimenttest.WriteTies(t, store, ties...)
	experimenttest.WriteHours(t, store, hours...)

	const layout = "2006-01-02 15:04:05.000"
	rows := store.Query(t, telemetrytest.DispatchReader, "SELECT session_id, ifNull(toString(priced_pusd), 'NULL'), pusd_overflow, "+
		"model_calls, unpriced, "+pricedUSDClass("leftPad(lower(hex(reinterpretAsUInt64(assumeNotNull(priced_usd)))), 16, '0')")+
		"\nFROM "+experimenttest.HoursView+"(issues = ['XA-9'], since = '"+hour.Format(layout)+
		"', until = '"+hour.Add(time.Hour).Format(layout)+"', first_id = '', end_id = '', host_filter = '')\nORDER BY session_id")
	if rows == "" {
		t.Fatal("UNKNOWN: the hours view answers no hour")
	}
	got := strings.Split(rows, "\n")
	if len(got) != len(want) {
		t.Fatalf("the hours view answers %d hours, want %d:\n%s", len(got), len(want), rows)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("the hours view answers %q, want %q", got[index], want[index])
		}
	}
}

// TestExperimentSumsCountPastInt64ExactlyAndKeepAnHourTooLargeUnknown holds each read of a
// session's sums to an exact pico-dollar sum across its hours, to the hours' pusd_overflow and to
// the count of hours whose priced_usd is a NaN or an infinity: session wide has two hours of
// 2^63 - 1 pico-dollars, each the largest an Int64 holds, which sum to 2^64 - 2, not the -2 an
// Int64 sum wraps to; session over has an hour of 5 and an hour too large to count, whose
// priced_pusd is NULL, so its sum is 5 with overflow, and the flag alone says the cost is not
// known; session nan has an hour of 7 and an hour whose priced_usd is NaN, and session inf an hour
// whose priced_usd is +Inf, each with priced_pusd NULL and no overflow, so the count alone says
// the cost is not known; zero's hour costs 0 and none's has no price, each 0 with no overflow and
// no such hour. The reads are the plain sums, the sums with a fractional start (the edge rows,
// held and exact), and the credited sums. The control is each read's sessions: six, so each
// comparison has rows to fail on.
func TestExperimentSumsCountPastInt64ExactlyAndKeepAnHourTooLargeUnknown(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	experimenttest.Public(t, store, experimentsProject)
	experimenttest.Create(t, store)
	since, until := experimentTime(20, 0, 0), experimentTime(20, 4, 0)
	hour := func(session string, at int, pusd *int64, overflow bool) experimenttest.Hour {
		return experimenttest.Hour{Host: "h10", SessionID: session, HourUTC: experimentTime(20, at, 0), OpenMS: 3600000,
			States: []experimenttest.StateTime{{State: "model", MS: 1000}}, PricedPUSD: pusd, PUSDOverflow: overflow, ModelCalls: 1,
			SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1, PublishedAt: experimentsPublished}
	}
	notFinite := func(session string, at int, usd float64) experimenttest.Hour {
		row := hour(session, at, nil, false)
		row.PricedUSD = &usd
		return row
	}
	noPrice := func(session string, at int) experimenttest.Hour {
		row := hour(session, at, nil, false)
		row.Unpriced = 1
		return row
	}
	pico := func(value int64) *int64 { return &value }
	for _, session := range []string{"wide", "over", "nan", "inf", "zero", "none"} {
		experimenttest.WriteTies(t, store, experimenttest.Tie{IssueKey: "XA-10", Host: "h10", SessionID: session, WorkerRole: "worker",
			FoundBy: "claim", StartedAt: since, EndedAt: new(until), Version: 1,
			Periods: []experimenttest.Period{{FromMS: since.UnixMilli(), ToMS: until.UnixMilli()}}})
	}
	experimenttest.WriteHours(t, store, hour("wide", 1, pico(math.MaxInt64), false), hour("wide", 2, pico(math.MaxInt64), false),
		hour("over", 1, pico(5), false), hour("over", 2, nil, true), hour("nan", 1, pico(7), false), notFinite("nan", 2, math.NaN()),
		notFinite("inf", 1, math.Inf(1)), hour("zero", 1, pico(0), false), noPrice("none", 1))
	const want = "inf 0 false 1 1\nnan 7 false 1 1\nnone 0 false 0 0\nover 5 true 0 0\nwide 18446744073709551614 false 0 0\nzero 0 false 0 0"
	check := func(read string, sums []telemetry.ExperimentSessionSum, err error) {
		t.Helper()
		if err != nil || len(sums) != 6 {
			t.Fatalf("UNKNOWN: the %s read answers %d sessions (%v), want 6", read, len(sums), err)
		}
		lines := make([]string, len(sums))
		for index, sum := range sums {
			lines[index] = fmt.Sprintf("%s %s %t %d %d", sum.SessionID, picoText(sum.PricedPUSD), sum.PUSDOverflow, sum.NonFiniteHours, sum.NullPUSDHours)
		}
		if got := strings.Join(lines, "\n"); got != want {
			t.Errorf("the %s read sums\n%s\nwant\n%s", read, got, want)
		}
	}
	issues := []string{"XA-10"}
	held := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
	exact := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader, ExactExperimentHours: true})
	sums, err := held.ExperimentSessionSums(t.Context(), experimentsScope, issues, since, until, telemetry.ExperimentPage{}, "")
	check("plain", sums, err)
	sums, err = exact.ExperimentSessionSums(t.Context(), experimentsScope, issues, since, until, telemetry.ExperimentPage{}, "")
	check("plain exact", sums, err)
	edge := since.Add(500 * time.Microsecond)
	sums, err = held.ExperimentSessionSums(t.Context(), experimentsScope, issues, edge, until, telemetry.ExperimentPage{}, "")
	check("edge", sums, err)
	sums, err = exact.ExperimentSessionSums(t.Context(), experimentsScope, issues, edge, until, telemetry.ExperimentPage{}, "")
	check("exact edge", sums, err)
	experimenttest.UseExactViews(t, store, "", "", &experimenttest.CreditedHourFixture{
		Unattributed: experimentTime(19, 1, 0), Imprecise: experimentTime(19, 2, 0)})
	sums, err = held.ExperimentCreditedSums(t.Context(), experimentsScope, issues, since, until, telemetry.ExperimentPage{}, "")
	check("credited", sums, err)
}

// The experiment reads, over a fixture of two projects marked public, XA, which the viewer sees,
// and XB, which it does not, in the window 2026-12-14 to 2026-12-21. XA-1 holds two sessions, s-aaa
// on h1, still open, with two periods and two hours, and s-bbb on h2, ended, with one period and one
// hour; XA-2 holds s-ccc, which has no hour row; XB-1 holds s-ddd, whose hour XA's viewer must not
// read. s-aaa's second hour has an empty state list and an unpriced cost, and s-aaa itself has no
// end, so each unknown has a known row beside it. The test checks each column of the ties view and
// of the sessions' hours as the reader sums them in the store, the pages the key-discovery read
// splits the session ids into, the viewer's filter, the refusal of an issue key of another project,
// that each read sends a constant statement with its values as bound parameters, the counts the
// layer above needs to call a number unknown, the sums against one sum of the view's rows, and a
// page past the reader role's read limit, which the store refuses and whose halves at its midpoint
// each read whole. Each check has a control beside it that must hold for the check to be able to
// fail.
func TestExperimentReads(t *testing.T) {
	t.Run("tie requests bind the exact window", testExperimentTieRequestsBindTheExactWindow)
	store, reader := experimentFixture(t)
	ctx := t.Context()
	issues := []string{"XA-1", "XA-2"}

	t.Run("the reads answer the fixture's rows, every column decoded", func(t *testing.T) {
		ties, err := reader.ExperimentSessionTies(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Join([]string{
			"s-aaa h1 XA-1 architect claim 2026-12-14T01:00:00Z open v7 [1797210000000-1797213600000 1797217200000-1797220800000]",
			"s-bbb h2 XA-1 prover assign 2026-12-15T02:00:00.000000001Z 2026-12-15T05:30:00.000000003Z v9 [1797300000000-1797312600000]",
			"s-ccc h1 XA-2 reviewer claim 2026-12-16T03:00:00Z 2026-12-16T04:00:00Z v2 [1797390000000-1797393600000]",
		}, "\n")
		if got := experimentTieLines(ties); got != want {
			t.Errorf("the ties read answers\n%s\nwant\n%s", got, want)
		}
		sums, err := reader.ExperimentSessionSums(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		wantSums := strings.Join([]string{
			"s-aaa h1 XA-1 tie7 hours2 unmeasured1 open5400000 states[model=1200000 tool_work=600000] tools[bash=30000/3 read=5000/2] pusd250000000000 overflowfalse nonfinite0 nullpusd0 calls6 unpriced3 published2026-12-21T06:07:08.901234Z",
			"s-bbb h2 XA-1 tie9 hours1 unmeasured0 open3600000 states[message_wait=3600000] tools[] pusd1500000000000 overflowfalse nonfinite0 nullpusd0 calls1 unpriced0 published2026-12-21T06:07:08.901234Z",
		}, "\n")
		if got := experimentSumLines(sums); got != wantSums {
			t.Errorf("the summed hours read answers\n%s\nwant\n%s", got, wantSums)
		}
		if len(sums) != 2 || sums[0].FirstHour != experimentTime(14, 1, 0) || sums[0].LastHour != experimentTime(14, 2, 0) ||
			sums[1].FirstHour != experimentTime(15, 2, 0) || sums[1].LastHour != experimentTime(15, 2, 0) {
			t.Errorf("the summed hours have unexpected first and last UTC hour identities: %+v", sums)
		}
		pages, err := reader.ExperimentPageBounds(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 1 || pages[0] != (telemetry.ExperimentPage{}) {
			t.Errorf("the key-discovery read of 3 session ids answers pages %v, want one page of two empty ids", pages)
		}
		before := experimentsSince.AddDate(0, 0, -14)
		empty, err := reader.ExperimentSessionTies(ctx, experimentsScope, issues, before, experimentsSince, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(empty) != 0 {
			t.Errorf("control: a window before the fixture reads %d ties, so the reads above answer rows no window selects", len(empty))
		}
	})

	t.Run("a key of another project is refused", func(t *testing.T) {
		for _, read := range []string{"ties", "sums", "pages"} {
			var err error
			switch read {
			case "ties":
				_, err = reader.ExperimentSessionTies(ctx, experimentsScope, []string{"XB-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
			case "sums":
				_, err = reader.ExperimentSessionSums(ctx, experimentsScope, []string{"XB-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
			case "pages":
				_, err = reader.ExperimentPageBounds(ctx, experimentsScope, []string{"XB-1"}, experimentsSince, experimentsUntil, "")
			}
			if err == nil || !strings.Contains(err.Error(), "is not an issue key of project XA") {
				t.Errorf("the %s read of XB-1 as a viewer of XA answers %v, want a refusal of the key", read, err)
			}
		}
		if _, err := reader.ExperimentSessionTies(ctx, experimentsScope, []string{"XA-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, ""); err != nil {
			t.Errorf("control: the same read of XA-1 is refused too (%v), so the refusal above is not about the project of the key", err)
		}
		bad := telemetry.Scope{Project: "xa", Visible: []string{experimentsProject}}
		if _, err := reader.ExperimentSessionTies(ctx, bad, []string{"XA-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, ""); err == nil ||
			!strings.Contains(err.Error(), "is not a project key") {
			t.Errorf("a scope whose project is no project key answers %v, want a refusal", err)
		}
		hidden := telemetry.Scope{Project: experimentsProject, Visible: []string{"xb"}}
		if _, err := reader.ExperimentSessionTies(ctx, hidden, []string{"XA-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, ""); err == nil ||
			!strings.Contains(err.Error(), "is not a project key") {
			t.Errorf("a scope whose visible project is no project key answers %v, want a refusal", err)
		}
	})

	t.Run("no issue reads nothing", func(t *testing.T) {
		wire, sent, _ := experimentWire(t, store)
		ties, err := wire.ExperimentSessionTies(ctx, experimentsScope, nil, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil || len(ties) != 0 {
			t.Errorf("the ties read of no issue answers %d rows and %v, want no row and no error", len(ties), err)
		}
		sums, err := wire.ExperimentSessionSums(ctx, experimentsScope, []string{}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil || len(sums) != 0 {
			t.Errorf("the summed hours read of no issue answers %d rows and %v, want no row and no error", len(sums), err)
		}
		pages, err := wire.ExperimentPageBounds(ctx, experimentsScope, nil, experimentsSince, experimentsUntil, "")
		if err != nil || len(pages) != 0 {
			t.Errorf("the key-discovery read of no issue answers %v and %v, want no page and no error", pages, err)
		}
		middle, ids, err := wire.ExperimentPageMidpoint(ctx, experimentsScope, nil, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil || ids != 0 || middle != "" {
			t.Errorf("the midpoint read of no issue answers %q of %d ids and %v, want no id and no error", middle, ids, err)
		}
		if statements := sent(); len(statements) != 0 {
			t.Errorf("the reads of no issue send %d statements, want none: %v", len(statements), statements)
		}
		some, err := wire.ExperimentSessionTies(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if statements := sent(); len(some) == 0 || len(statements) != 1 {
			t.Errorf("control: the same read of XA-1 and XA-2 answers %d rows in %d statements, want rows in one, so the proxy cannot see a read",
				len(some), len(statements))
		}
	})

	t.Run("a viewer who does not see the project reads no session", func(t *testing.T) {
		unseen := telemetry.Scope{Project: experimentsHidden, Visible: []string{experimentsProject}}
		ties, err := reader.ExperimentSessionTies(ctx, unseen, []string{"XB-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		sums, err := reader.ExperimentSessionSums(ctx, unseen, []string{"XB-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(ties) != 0 || len(sums) != 0 {
			t.Errorf("a viewer who sees XA alone reads %d ties and %d sums of XB, want none", len(ties), len(sums))
		}
		seen := telemetry.Scope{Project: experimentsHidden, Visible: []string{experimentsHidden}}
		theirs, err := reader.ExperimentSessionSums(ctx, seen, []string{"XB-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(theirs) != 1 {
			t.Errorf("control: a viewer who sees XB reads %d sums of XB, want 1, so XB has hours to hide", len(theirs))
		}
	})

	t.Run("each read is a constant statement whose values travel as parameters", func(t *testing.T) {
		wire, sent, _ := experimentWire(t, store)
		ties, err := wire.ExperimentSessionTies(ctx, experimentsScope, []string{"XA-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "h1")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wire.ExperimentSessionSums(ctx, experimentsScope, []string{"XA-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "h1"); err != nil {
			t.Fatal(err)
		}
		if _, err := wire.ExperimentPageBounds(ctx, experimentsScope, []string{"XA-1"}, experimentsSince, experimentsUntil, "h1"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := wire.ExperimentPageMidpoint(ctx, experimentsScope, []string{"XA-1"}, experimentsSince, experimentsUntil, experimentPage("s-a", "s-c"), "h1"); err != nil {
			t.Fatal(err)
		}
		first := sent()
		if len(first) != 4 {
			t.Fatalf("the four reads of XA-1 send %d statements, want one each, so the check below reads an unknown set", len(first))
		}
		want := map[string]string{
			"param_issues": "['XA-1']", "param_project": "XA", "param_visible": "['XA']",
			"param_host_filter": "h1",
		}
		values := []string{"XA", "2026-12-14", "2026-12-21", "s-a", "s-c", "h1"}
		wantKeys := []string{"param_end_id", "param_first_id", "param_host_filter", "param_issues", "param_project", "param_since", "param_until", "param_visible"}
		for i, one := range first {
			if one.statement != telemetry.ExperimentStatements[[]int{2, 3, 0, 1}[i]] {
				t.Errorf("read %d sends a statement that is none of the reader's constants: %s", i, one.statement)
			}
			if !strings.Contains(one.statement, "host_filter = {host_filter:String}") {
				t.Errorf("read %d does not pass host_filter as a named String view argument: %s", i, one.statement)
			}
			since, until := "2026-12-14 00:00:00.000000000", "2026-12-21 00:00:00.000000000"
			if i == 1 {
				since, until = "2026-12-14 00:00:00.000", "2026-12-21 00:00:00.000"
			}
			want["param_since"], want["param_until"] = since, until
			var keys []string
			for key := range one.params {
				if strings.HasPrefix(key, "param_") {
					keys = append(keys, key)
				}
			}
			expectedKeys := wantKeys
			if i == 2 {
				expectedKeys = slices.Insert(slices.Clone(wantKeys), 5, "param_rank")
			}
			slices.Sort(keys)
			if !slices.Equal(keys, expectedKeys) {
				t.Errorf("read %d binds keys %q, want %q", i, keys, expectedKeys)
			}
			for name, value := range want {
				if got := one.params[name]; !slices.Equal(got, []string{value}) {
					t.Errorf("read %d binds %s = %q, want one %q", i, name, got, value)
				}
			}
			for _, value := range values {
				if strings.Contains(one.statement, value) {
					t.Errorf("read %d holds the value %q in its text: %s", i, value, one.statement)
				}
			}
		}
		if got := first[3].params; got.Get("param_first_id") != "s-a" || got.Get("param_end_id") != "s-c" {
			t.Errorf("the midpoint's read binds the page [%q, %q), want [s-a, s-c)", got.Get("param_first_id"), got.Get("param_end_id"))
		}
		if len(ties) == 0 {
			t.Fatal("the read of XA-1 alone answers no row, so it names no key at all")
		}
		for _, tie := range ties {
			if tie.IssueKey != "XA-1" {
				t.Errorf("the read of XA-1 alone names %s of session %s", tie.IssueKey, tie.SessionID)
			}
		}
		both, err := wire.ExperimentSessionTies(ctx, experimentsScope, issues, experimentsSince.Add(time.Hour+time.Nanosecond), experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(both, func(tie telemetry.ExperimentSessionTie) bool { return tie.IssueKey == "XA-2" }) {
			t.Error("control: the read of XA-1 and XA-2 names no XA-2 row either, so the check above cannot fail")
		}
		if slices.Contains(experimentIDs(both), "s-aaa") {
			t.Error("the later read includes s-aaa, whose null end compares at its start one nanosecond before the window")
		}
		last := sent()[4]
		if last.statement != first[0].statement || last.params.Get("param_issues") != "['XA-1','XA-2']" || last.params.Get("param_since") != "2026-12-14 01:00:00.000000001" {
			t.Errorf("control: the ties read of XA-1 and XA-2 sends %s with %v, want the same text with both keys and the exact later start bound",
				last.statement, last.params)
		}
		if got := last.params["param_host_filter"]; !slices.Equal(got, []string{""}) {
			t.Errorf("the cross-host ties read binds host_filter %q, want one explicit empty value", got)
		}
		const absentHost = "h\\ost\twith\nspace"
		none, err := wire.ExperimentSessionTies(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, absentHost)
		if err != nil || len(none) != 0 {
			t.Fatalf("the unknown host %q returns %d ties (%v), want none", absentHost, len(none), err)
		}
		escaped := sent()[5]
		if got := escaped.params["param_host_filter"]; !slices.Equal(got, []string{`h\\ost\twith\nspace`}) || escaped.statement != first[0].statement {
			t.Errorf("the unknown host binds host_filter %q in %s, want the escaped host and the same fixed statement", got, escaped.statement)
		}
	})

	t.Run("a missing hour and an empty state list are counted for the layer above", func(t *testing.T) {
		sums, err := reader.ExperimentSessionSums(ctx, experimentsScope, []string{"XA-2"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(sums) != 0 {
			t.Errorf("s-ccc, a session with no hour row, reads %d sums, want none", len(sums))
		}
		ties, err := reader.ExperimentSessionTies(ctx, experimentsScope, []string{"XA-2"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(ties) != 1 {
			t.Errorf("control: s-ccc reads %d ties, want 1, so its reading no sum is a missing hour and not a missing session", len(ties))
		}
		ofOne, err := reader.ExperimentSessionSums(ctx, experimentsScope, []string{"XA-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(ofOne) != 2 {
			t.Fatalf("XA-1 reads %d sums, want 2", len(ofOne))
		}
		if open := ofOne[0]; open.Hours != 2 || open.Unmeasured != 1 || open.Unpriced != 3 {
			t.Errorf("s-aaa sums %d hours, %d of them unmeasured, and %d unpriced calls; want 2, 1 and 3: the layer above reads unknown from them",
				open.Hours, open.Unmeasured, open.Unpriced)
		}
		if ended := ofOne[1]; ended.Unmeasured != 0 || ended.Unpriced != 0 || ended.Hours != 1 {
			t.Errorf("control: s-bbb sums %d hours, %d unmeasured and %d unpriced calls, want 1, 0 and 0, so the counts above are not what every sum gives",
				ended.Hours, ended.Unmeasured, ended.Unpriced)
		}
		if ties[0].EndedAt == nil {
			t.Error("control: s-ccc, an ended session, reads no end either, so a nil end is not the fixture's open session")
		}
		open, err := reader.ExperimentSessionTies(ctx, experimentsScope, []string{"XA-1"}, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(open) == 0 || open[0].EndedAt != nil {
			t.Errorf("s-aaa, a session the store has seen no end of, reads the end %v, want none", open[0].EndedAt)
		}
	})

	t.Run("presence-only hours supply identities without contributing metrics", func(t *testing.T) {
		hour := experimentTime(16, 9, 0)
		experimenttest.WriteTies(t, store, experimenttest.Tie{
			IssueKey: "XA-7", Host: "h7", SessionID: "edge", WorkerRole: "worker", FoundBy: "cwd",
			StartedAt: hour.Add(-time.Hour), EndedAt: new(hour.Add(time.Hour)), Version: 5,
		})
		experimenttest.WriteHours(t, store,
			experimenttest.Hour{Host: "h7", SessionID: "edge", HourUTC: hour.Add(-time.Hour), OpenMS: 1, ModelCalls: 1, PublishedAt: experimentsPublished},
			experimenttest.Hour{Host: "h7", SessionID: "edge", HourUTC: hour, OpenMS: 1, PublishedAt: experimentsPublished},
			experimenttest.Hour{Host: "h7", SessionID: "edge", HourUTC: hour.Add(time.Hour), OpenMS: 30, PublishedAt: experimentsPublished})
		issues := []string{"XA-7"}
		from, to := hour.Add(-time.Nanosecond), hour.Add(time.Nanosecond)
		wire, sent, _ := experimentWire(t, store)
		sums, err := wire.ExperimentSessionSums(ctx, experimentsScope, issues, from, to, telemetry.ExperimentPage{}, "h7")
		if err != nil || len(sums) != 1 {
			t.Fatalf("straddling sums = %+v, %v", sums, err)
		}
		got := sums[0]
		if got.IssueKey != "XA-7" || got.TieVersion != 5 || got.Hours != 2 || got.EdgeHours != 1 ||
			got.FirstHour != hour.Add(-time.Hour) || got.LastHour != hour || got.OpenMS != 1 || got.ModelCalls != 0 {
			t.Errorf("straddling sums = %+v, want two UTC hour identities with only the later hour measured", got)
		}
		presence, err := wire.ExperimentSessionSums(ctx, experimentsScope, issues, from.Add(-time.Nanosecond), from, telemetry.ExperimentPage{}, "h7")
		if err != nil || len(presence) != 1 {
			t.Fatalf("presence-only sums = %+v, %v", presence, err)
		}
		got = presence[0]
		if got.Hours != 1 || got.EdgeHours != 1 || got.FirstHour != hour.Add(-time.Hour) || got.LastHour != got.FirstHour || got.OpenMS != 0 || got.ModelCalls != 0 {
			t.Errorf("presence-only sums = %+v, want the previous UTC hour with no metrics", got)
		}
		requests := sent()
		if len(requests) != 2 {
			t.Fatalf("two sums send %d requests, want one per sum", len(requests))
		}
		for i, wantUntil := range []string{"2026-12-16 09:00:00.001", "2026-12-16 09:00:00.000"} {
			got := requests[i].params
			if got.Get("param_edge_since") != "2026-12-16 08:59:59.999" || got.Get("param_since") != "2026-12-16 09:00:00.000" || got.Get("param_until") != wantUntil {
				t.Errorf("sums request %d binds %v, want the floor edge and ceiled metric bounds at millisecond precision", i, got)
			}
		}
	})

	t.Run("the pages of more session ids than one page holds", func(t *testing.T) {
		fill := experimenttest.Fill{Count: telemetry.ExperimentPageRank + 1, Digits: 5, Prefix: "p-",
			Tie: experimenttest.Tie{IssueKey: "XA-3", Host: "h9", WorkerRole: "worker", FoundBy: "claim",
				StartedAt: experimentTime(17, 0, 0), EndedAt: new(experimentTime(17, 1, 0)), Version: 1,
				Periods: []experimenttest.Period{{FromMS: 1797465600000, ToMS: 1797469200000}}},
			Hour: experimenttest.Hour{Host: "h9", HourUTC: experimentTime(17, 0, 0), OpenMS: 3600000,
				States:    []experimenttest.StateTime{{State: "model", MS: 3600000}},
				PricedUSD: new(0.5), ModelCalls: 1, SessionBatch: 1, SetVersion: 1, ToolVersion: 1,
				UsageBatch: 1, PublishedAt: experimentsPublished}}
		experimenttest.WriteSessions(t, store, fill)
		paged := []string{"XA-3"}
		pages, err := reader.ExperimentPageBounds(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) < 2 {
			t.Fatalf("%d session ids answer %v, want more than one page", fill.Count, pages)
		}
		if pages[0].FirstID != "" || pages[len(pages)-1].EndID != "" {
			t.Errorf("the pages %v do not start and end at an empty id", pages)
		}
		for i := 1; i < len(pages); i++ {
			if pages[i].FirstID != pages[i-1].EndID {
				t.Errorf("page %d starts at %q where page %d ends at %q, want one half-open range after the other",
					i, pages[i].FirstID, i-1, pages[i-1].EndID)
			}
		}
		whole, err := reader.ExperimentSessionTies(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(whole) != fill.Count {
			t.Fatalf("the read with empty bounds answers %d ties, want the fixture's %d", len(whole), fill.Count)
		}
		var union []string
		for i, page := range pages {
			started := time.Now()
			rows, err := reader.ExperimentSessionTies(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, page, "")
			if err != nil {
				t.Fatal(err)
			}
			took := time.Since(started)
			startedSums := time.Now()
			sums, err := reader.ExperimentSessionSums(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, page, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(sums) != len(rows) {
				t.Errorf("page %d answers %d ties and %d sums, want one sum a session", i, len(rows), len(sums))
			}
			t.Logf("page %d [%q, %q): %d ties in %s, %d sums in %s", i, page.FirstID, page.EndID, len(rows), took, len(sums), time.Since(startedSums))
			if last := i == len(pages)-1; !last && len(rows) != telemetry.ExperimentPageRank || last && len(rows) > telemetry.ExperimentPageRank {
				t.Errorf("page %d of %d answers %d session ids, want %d on each page but the last and at most that on the last",
					i, len(pages), len(rows), telemetry.ExperimentPageRank)
			}
			union = append(union, experimentIDs(rows)...)
		}
		if got, want := strings.Join(union, "\n"), strings.Join(experimentIDs(whole), "\n"); got != want {
			t.Errorf("the pages read %d session ids, the read with empty bounds %d, and they differ", len(union), len(whole))
		}
		seen := map[string]int{}
		for _, id := range union {
			seen[id]++
		}
		if len(seen) != fill.Count {
			t.Errorf("the pages read %d distinct session ids, want the fixture's %d", len(seen), fill.Count)
		}
		for id, times := range seen {
			if times != 1 {
				t.Errorf("the pages read session %s %d times, want once", id, times)
			}
		}
		short := pages[1:]
		var dropped []string
		for _, page := range short {
			rows, err := reader.ExperimentSessionTies(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, page, "")
			if err != nil {
				t.Fatal(err)
			}
			dropped = append(dropped, experimentIDs(rows)...)
		}
		if len(dropped) == len(whole) {
			t.Errorf("control: %d pages of %d read the same %d ids as all of them, so the cover check cannot fail", len(short), len(pages), len(dropped))
		}
		small, err := reader.ExperimentPageBounds(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(small) != 1 {
			t.Errorf("control: the 3 session ids of XA-1 and XA-2 answer %v, want one page, so more than one page is not what every fixture gives", small)
		}
		distractor := fill.Tie
		distractor.Host, distractor.SessionID = "h8", "p-"
		experimenttest.WriteTies(t, store, distractor)
		broad, err := reader.ExperimentPageBounds(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, "")
		if err != nil {
			t.Fatal(err)
		}
		wantBroad := []telemetry.ExperimentPage{experimentPage("", "p-11999"), experimentPage("p-11999", "")}
		if !slices.Equal(broad, wantBroad) {
			t.Errorf("with the distractor host, cross-host rank discovery yields %v, want %v", broad, wantBroad)
		}
		scoped, err := reader.ExperimentPageBounds(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, "h9")
		if err != nil {
			t.Fatal(err)
		}
		wantScoped := []telemetry.ExperimentPage{experimentPage("", "p-12000"), experimentPage("p-12000", "")}
		if !slices.Equal(scoped, wantScoped) {
			t.Errorf("rank discovery for h9 yields %v, want %v", scoped, wantScoped)
		}
		defer experimenttest.Create(t, store)
		experimenttest.UseLegacyViews(t, store)
		legacy, err := reader.ExperimentPageBounds(ctx, experimentsScope, paged, experimentsSince, experimentsUntil, "h9")
		if err != nil || !slices.Equal(legacy, wantScoped) {
			t.Errorf("legacy-view rank discovery for h9 yields %v (%v), want %v", legacy, err, wantScoped)
		}
	})

	t.Run("the tuple columns decode as objects too", func(t *testing.T) {
		periods := "SELECT periods\nFROM " + experimenttest.TiesView + "(issues = ['XA-1'], since = '2026-12-14 00:00:00.000000000'," +
			" until = '2026-12-21 00:00:00.000000000', first_id = '', end_id = '', host_filter = '')\nORDER BY session_id, host\nLIMIT 1"
		asArrays, err := store.Client(telemetrytest.DispatchReader).Query(ctx, periods+"\nFORMAT JSONEachRow")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(asArrays, "from_ms") {
			t.Errorf("control: the views the store's own bodies build write %s, which already names the tuple's elements", asArrays)
		}
		experimenttest.CreateNamedTuples(t, store)
		asObjects, err := store.Client(telemetrytest.DispatchReader).Query(ctx, periods+"\nFORMAT JSONEachRow")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(asObjects, "from_ms") {
			t.Fatalf("control: the views with each tuple cast to its declared element names write %s, which names no element, so the two forms are the same", asObjects)
		}
		t.Logf("the tuple columns on the wire: %s as arrays, %s as objects", strings.TrimSpace(asArrays), strings.TrimSpace(asObjects))
		ties, err := reader.ExperimentSessionTies(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Join([]string{
			"s-aaa h1 XA-1 architect claim 2026-12-14T01:00:00Z open v7 [1797210000000-1797213600000 1797217200000-1797220800000]",
			"s-bbb h2 XA-1 prover assign 2026-12-15T02:00:00.000000001Z 2026-12-15T05:30:00.000000003Z v9 [1797300000000-1797312600000]",
			"s-ccc h1 XA-2 reviewer claim 2026-12-16T03:00:00Z 2026-12-16T04:00:00Z v2 [1797390000000-1797393600000]",
		}, "\n")
		if got := experimentTieLines(ties); got != want {
			t.Errorf("the ties read of the named tuples answers\n%s\nwant\n%s", got, want)
		}
		sums, err := reader.ExperimentSessionSums(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(sums) != 2 || len(sums[0].States) != 2 || len(sums[0].Tools) != 2 ||
			sums[0].States[1] != (telemetry.ExperimentStateTime{State: "tool_work", MS: 600000}) ||
			sums[0].Tools[0] != (telemetry.ExperimentToolTime{Class: "bash", MS: 30000, Starts: 3}) {
			t.Errorf("the summed hours read of the named tuples answers %s", experimentSumLines(sums))
		}
		experimenttest.Create(t, store)
	})

	t.Run("the reader's row limit is its role's, and a page's sums are within it", func(t *testing.T) {
		const setting = "SELECT getSetting('max_result_rows')"
		if got, want := store.Query(t, telemetrytest.DispatchReader, setting), strconv.Itoa(telemetry.DispatchReaderRowLimit); got != want {
			t.Errorf("legion_dispatch_reader's max_result_rows is %s, want telemetry.DispatchReaderRowLimit, %s", got, want)
		}
		if got := store.Query(t, telemetrytest.Admin, setting); got == strconv.Itoa(telemetry.DispatchReaderRowLimit) {
			t.Errorf("control: the admin's max_result_rows is %s too, so the check above reads no role's setting", got)
		}
		if telemetry.ExperimentPageRank > telemetry.DispatchReaderRowLimit {
			t.Errorf("a page of %d sessions sums to more rows than one read's %d", telemetry.ExperimentPageRank, telemetry.DispatchReaderRowLimit)
		}
	})

	t.Run("the sums of a window with partial hours equal one sum of the view's rows", func(t *testing.T) {
		fill := experimenttest.Fill{Count: 40, Digits: 3, Hours: 31, Prefix: "w-",
			Tie: experimenttest.Tie{IssueKey: "XA-5", Host: "h5", WorkerRole: "worker", FoundBy: "claim",
				StartedAt: experimentTime(18, 0, 0), EndedAt: new(experimentTime(19, 7, 0)), Version: 3},
			Hour: experimenttest.Hour{Host: "h5", HourUTC: experimentTime(18, 0, 0), OpenMS: 1800000,
				States:    []experimenttest.StateTime{{State: "model", MS: 600000}, {State: "parked", MS: 1200000}},
				Tools:     []experimenttest.ToolTime{{Class: "bash", MS: 60000, Starts: 1}},
				PricedUSD: new(0.75), ModelCalls: 3, Unpriced: 1, SessionBatch: 2, SetVersion: 2, ToolVersion: 2,
				UsageBatch: 2, PublishedAt: experimentsPublished}}
		experimenttest.WriteSessions(t, store, fill)
		since, until := experimentTime(18, 3, 30), experimentTime(19, 6, 15)
		whole, err := experimentWholeSums(t, store, telemetrytest.DispatchReader, "XA-5", since, until)
		if err != nil {
			t.Fatal(err)
		}
		touched := int(until.Add(time.Hour-1).Truncate(time.Hour).Sub(since.Truncate(time.Hour)) / time.Hour)
		if len(whole) != fill.Count || whole[0].Hours != uint64(touched) {
			t.Fatalf("one sum of the window answers %d sessions, the first of %d hours, want the fixture's %d sessions of the %d hours the window touches, so the sums below compare an unknown set",
				len(whole), whole[0].Hours, fill.Count, touched)
		}
		sums, err := reader.ExperimentSessionSums(ctx, experimentsScope, []string{"XA-5"}, since, until, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := experimentSumLines(sums), experimentSumLines(whole); got != want {
			t.Errorf("the reader's sums of the window differ from one sum of its rows:\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("a page past the read limit is refused, and its halves at its midpoint each read whole", func(t *testing.T) {
		// Keep the physical reads comparable while calibrating and enforcing the byte limit.
		admin := store.Client(telemetrytest.Admin)
		for _, table := range []string{experimenttest.TiesTable, experimenttest.HoursTable} {
			if err := admin.Exec(t.Context(), "SYSTEM STOP MERGES "+table); err != nil {
				t.Fatalf("stop merges on %s: %v", table, err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := admin.Exec(ctx, "SYSTEM START MERGES "+table); err != nil {
					t.Errorf("restart merges on %s: %v", table, err)
				}
			})
		}

		const hours = 8
		since, until := experimentTime(20, 0, 0), experimentTime(20, hours, 0)
		fill := experimenttest.Fill{Count: 1024, Digits: 4, Prefix: "o-", Hours: hours,
			Tie: experimenttest.Tie{IssueKey: "XA-6", Host: "h6", WorkerRole: "worker", FoundBy: "claim",
				StartedAt: since, EndedAt: new(until), Version: 1},
			Hour: experimenttest.Hour{Host: "h6", HourUTC: since, OpenMS: 3600000,
				States:    []experimenttest.StateTime{{State: "model", MS: 1200000}, {State: "tool_work", MS: 900000}, {State: "message_wait", MS: 600000}},
				Tools:     []experimenttest.ToolTime{{Class: "bash", MS: 700000, Starts: 12}, {Class: "edit", MS: 200000, Starts: 4}},
				PricedUSD: new(0.75), ModelCalls: 40, SessionBatch: 1, SetVersion: 1, ToolVersion: 1, UsageBatch: 1,
				PublishedAt: experimentsPublished}}
		experimenttest.WriteSessions(t, store, fill)
		paged := []string{"XA-6"}
		var whole []telemetry.ExperimentSessionSum
		bytes := experimenttest.ReadBytes(t, store, telemetrytest.DispatchReader, experimenttest.HoursView, func() {
			var err error
			whole, err = reader.ExperimentSessionSums(ctx, experimentsScope, paged, since, until, telemetry.ExperimentPage{}, "")
			if err != nil || len(whole) != fill.Count {
				t.Fatalf("UNKNOWN: the reader's sums of the page answer %d sessions (%v), want the fixture's %d", len(whole), err, fill.Count)
			}
		})
		middle, ids, err := reader.ExperimentPageMidpoint(ctx, experimentsScope, paged, since, until, telemetry.ExperimentPage{}, "")
		if err != nil {
			t.Fatal(err)
		}
		if ids != uint64(fill.Count) || middle != fill.ID(fill.Count/2) {
			t.Fatalf("the page's midpoint is %q of %d ids, want %q of %d", middle, ids, fill.ID(fill.Count/2), fill.Count)
		}
		halves := []telemetry.ExperimentPage{experimentPage("", middle), experimentPage(middle, "")}
		var most uint64
		for _, half := range halves {
			most = max(most, experimenttest.ReadBytes(t, store, telemetrytest.DispatchReader, experimenttest.HoursView, func() {
				rows, err := reader.ExperimentSessionSums(ctx, experimentsScope, paged, since, until, half, "")
				if err != nil || len(rows) != fill.Count/2 {
					t.Fatalf("unrestricted half [%q, %q) answers %d sessions (%v), want %d", half.FirstID, half.EndID, len(rows), err, fill.Count/2)
				}
			}))
		}
		if most >= bytes {
			t.Fatalf("UNKNOWN: a half of the page reads %d bytes and the page %d, so no read limit refuses the page and passes both halves", most, bytes)
		}
		limit := most + (bytes-most)/2
		within := experimenttest.LimitedReader(t, store, limit)
		limited := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: within})
		if _, err := limited.ExperimentSessionSums(ctx, experimentsScope, paged, since, until, telemetry.ExperimentPage{}, ""); !telemetry.IsCode(err, 307) {
			t.Fatalf("control: the page, which reads %d bytes, answers %v to a reader within %d, want ClickHouse's refusal past the read limit (code 307), so its halves prove nothing",
				bytes, err, limit)
		}
		if again, count, err := limited.ExperimentPageMidpoint(ctx, experimentsScope, paged, since, until, telemetry.ExperimentPage{}, ""); err != nil || again != middle || count != ids {
			t.Fatalf("the page's midpoint under the limit is %q of %d ids (%v), want %q of %d ids", again, count, err, middle, ids)
		}
		var sums []telemetry.ExperimentSessionSum
		for _, half := range halves {
			var got []telemetry.ExperimentSessionSum
			read := experimenttest.ReadBytes(t, store, within, experimenttest.HoursView, func() {
				var err error
				got, err = limited.ExperimentSessionSums(ctx, experimentsScope, paged, since, until, half, "")
				if err != nil {
					t.Fatalf("the half [%q, %q) of the refused page, under the same limit: %v", half.FirstID, half.EndID, err)
				}
			})
			t.Logf("the half [%q, %q) sums %d sessions in %d bytes, under the limit %d that refuses the page's %d", half.FirstID, half.EndID, len(got),
				read, limit, bytes)
			sums = append(sums, got...)
		}
		if got, want := experimentSumLines(sums), experimentSumLines(whole); got != want {
			t.Errorf("the two halves sum\n%s\nwant one read of the page by the reader's own login\n%s", got, want)
		}
		lone, ids, err := reader.ExperimentPageMidpoint(ctx, experimentsScope, paged, since, until, experimentPage(fill.ID(7), fill.ID(8)), "")
		if err != nil || ids != 1 || lone != fill.ID(7) {
			t.Errorf("the midpoint of a page of one id is %q of %d ids (%v), want %q of 1, which splits nothing", lone, ids, err, fill.ID(7))
		}
	})

	t.Run("a host limits page contents and still sees competing ties from other issues", func(t *testing.T) {
		page := experimentPage("s-aaa", "s-ccc")
		competing := experimenttest.Tie{
			IssueKey: "XB-1", Host: "h2", SessionID: "s-aaa", WorkerRole: "worker", FoundBy: "assign",
			StartedAt: experimentTime(14, 1, 0), EndedAt: new(experimentTime(14, 2, 0)), Version: 1,
		}
		experimenttest.WriteTies(t, store, competing)

		middle, ids, err := reader.ExperimentPageMidpoint(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, page, "")
		if err != nil || middle != "s-bbb" || ids != 2 {
			t.Fatalf("cross-host midpoint is %q of %d ids (%v), want s-bbb of 2", middle, ids, err)
		}
		middle, ids, err = reader.ExperimentPageMidpoint(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, page, "h1")
		if err != nil || middle != "s-aaa" || ids != 1 {
			t.Errorf("h1 midpoint is %q of %d ids (%v), want s-aaa of 1", middle, ids, err)
		}
		ties, err := reader.ExperimentSessionTies(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, page, "h1")
		if err != nil || len(ties) != 1 || ties[0].SessionID != "s-aaa" || ties[0].Host != "h1" {
			t.Errorf("h1 ties are %v (%v), want only s-aaa", ties, err)
		}
		sums, err := reader.ExperimentSessionSums(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, page, "h1")
		if err != nil || len(sums) != 1 || sums[0].SessionID != "s-aaa" || sums[0].Host != "h1" || sums[0].Hours != 2 {
			t.Errorf("h1 hour sums are %v (%v), want two hours for s-aaa alone", sums, err)
		}
		t.Run("legacy view still limits the midpoint to h1", func(t *testing.T) {
			defer experimenttest.Create(t, store)
			experimenttest.UseLegacyViews(t, store)
			legacy, count, err := reader.ExperimentPageMidpoint(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, page, "h1")
			if err != nil || legacy != "s-aaa" || count != 1 {
				t.Errorf("legacy-view midpoint for h1 is %q of %d ids (%v), want s-aaa of 1", legacy, count, err)
			}
		})

		competing.Host = "h1"
		experimenttest.WriteTies(t, store, competing)
		ties, err = reader.ExperimentSessionTies(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, page, "h1")
		if err != nil || len(ties) != 0 {
			t.Errorf("with a competing tie on h1 to XB-1, h1 ties are %v (%v), want none", ties, err)
		}
		sums, err = reader.ExperimentSessionSums(ctx, experimentsScope, issues, experimentsSince, experimentsUntil, page, "h1")
		if err != nil || len(sums) != 0 {
			t.Errorf("with a competing tie on h1 to XB-1, h1 hour sums are %v (%v), want none", sums, err)
		}
	})
}

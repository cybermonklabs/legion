package github_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/metrics"
)

// requestLineFields are the field names of the merge-group canceller's request line (requestLine,
// internal/dispatch/mergewindow/cancel/github.go), which each call line holds, and no other but
// the log's own time, level and msg.
var requestLineFields = []string{"answer", "app_id", "auth", "call", "installation", "method", "rate_limit", "rate_remaining", "rate_reset", "rate_resource", "rate_used", "template"}

// rateFields are the fields of a call line read from GitHub's x-ratelimit-* headers.
var rateFields = []string{"rate_limit", "rate_remaining", "rate_reset", "rate_resource", "rate_used"}

// stateEntry is one key of envoy_intake_state as a StateReader answers it.
type stateEntry struct {
	key   string
	value []byte
}

func (e stateEntry) Bucket() string             { return "envoy_intake_state" }
func (e stateEntry) Key() string                { return e.key }
func (e stateEntry) Value() []byte              { return e.value }
func (e stateEntry) Revision() uint64           { return 1 }
func (e stateEntry) Created() time.Time         { return time.Time{} }
func (e stateEntry) Delta() uint64              { return 0 }
func (e stateEntry) Operation() nats.KeyValueOp { return nats.KeyValuePut }

// state is envoy_intake_state as a map, read as a StateReader.
type state map[string][]byte

func (s state) Get(key string) (nats.KeyValueEntry, error) {
	value, ok := s[key]
	if !ok {
		return nil, nats.ErrKeyNotFound
	}
	return stateEntry{key: key, value: value}, nil
}

// counted is each series of name in registry's exposition, by its labels, with its value.
func counted(t testing.TB, registry *metrics.Registry, name string) map[string]int {
	t.Helper()
	series := map[string]int{}
	scanner := bufio.NewScanner(strings.NewReader(string(registry.Text(name))))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, name+"{") {
			continue
		}
		labels, value, _ := strings.Cut(strings.TrimPrefix(line, name), " ")
		n, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("the series %s does not read: %v", line, err)
		}
		series[labels] = n
	}
	return series
}

// Each GitHub call of the processor is one call line and is counted (R13). The inventory of the
// callers: each caller of Calls makes one call with an installation's token on an account the hook
// list's installations name, answered with GitHub's rate headers, and one with the App's JSON Web
// Token, answered with none; one more call goes to an account they do not name. Each line holds
// requestLine's field names and no other; an installation token's call names its account's
// installation, and the App's call and the unlisted account's name none; each rate field is
// unknown where the answer carried none, never zero. Each call is counted in
// envoy_intake_github_calls_total by caller and status; the processor's own calls are counted by
// installation and caller, and the github_rate_reading line of the installation it reads carries
// them, written through githubrate.Write. A call with the App's token while the App's backoff
// (sweep.AppBackoffKey) holds is sent to nobody.
func TestEachProcessorGitHubCallIsLoggedAndCounted(t *testing.T) {
	t.Parallel()
	t.Run("Actions and currentness routes", testActionsCallAccounting)
	var mu sync.Mutex
	var reached []string
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/proofs/commits/head/status":
			serveCapture(t, w, readCapture(t, "ratelimit-200.txt"), "")
		case "/app/hook/deliveries", "/repos/nobody/proofs":
			_, _ = w.Write([]byte(`[]`))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	start := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	clk := clocktest.New(start)
	registry := metrics.New()
	log := &lineLog{}
	backoff := state{}
	recorder := github.NewRecorder(github.RecorderConfig{
		AppID: "123456", Installations: rigInstallations, State: backoff, Clock: clk, Logger: log.Logger(),
		Metrics: github.NewMetrics(registry), Process: "intake-processor-test",
	})
	call := func(caller, auth, path string) error {
		client, err := github.NewClient(github.ClientConfig{Transport: recorder.Transport(server.Client().Transport, caller, auth), APIBase: server.URL, Clock: clk})
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Get(context.Background(), github.Template(path), "", path)
		return err
	}
	for _, caller := range github.Calls() {
		if err := call(caller, github.AuthInstallationToken, "/repos/acme/proofs/commits/head/status"); err != nil {
			t.Fatalf("%s's installation call: %v", caller, err)
		}
		if err := call(caller, github.AuthAppJWT, "/app/hook/deliveries"); err != nil {
			t.Fatalf("%s's App call: %v", caller, err)
		}
	}
	if err := call(github.CallRead, github.AuthInstallationToken, "/repos/nobody/proofs"); err != nil {
		t.Fatal(err)
	}

	lines := log.Lines(t, github.CallLine, "")
	if len(lines) != 2*len(github.Calls())+1 {
		t.Fatalf("wrote %d call lines for %d calls", len(lines), 2*len(github.Calls())+1)
	}
	for _, line := range lines {
		fields := slices.Sorted(maps.Keys(line))
		fields = slices.DeleteFunc(fields, func(name string) bool { return name == "time" || name == "level" || name == "msg" })
		if !slices.Equal(fields, requestLineFields) {
			t.Fatalf("a call line holds %v, want requestLine's fields %v", fields, requestLineFields)
		}
		if line["app_id"] != float64(123456) || line["method"] != http.MethodGet {
			t.Errorf("a call line names the App %v and the method %v", line["app_id"], line["method"])
		}
		switch {
		case line["auth"] == github.AuthAppJWT:
			if line["installation"] != github.Unknown || line["template"] != "/app/hook/deliveries" {
				t.Errorf("the App's call names the installation %v and the template %v, want none and its route", line["installation"], line["template"])
			}
			for _, field := range rateFields {
				if line[field] != github.Unknown {
					t.Errorf("the App's call, answered with no rate header, writes %s %v, want unknown", field, line[field])
				}
			}
		case line["template"] == "/repos/{owner}/{repo}":
			if line["installation"] != github.Unknown || line["rate_limit"] != github.Unknown {
				t.Errorf("the unlisted account's call names the installation %v and the limit %v, want unknown", line["installation"], line["rate_limit"])
			}
		default:
			if line["installation"] != float64(1) || line["auth"] != github.AuthInstallationToken || line["answer"] != float64(200) ||
				line["template"] != "/repos/{owner}/{repo}/commits/{ref}/status" || line["rate_resource"] != "core" ||
				line["rate_limit"] != float64(15000) || line["rate_remaining"] != float64(10793) || line["rate_used"] != float64(4207) || line["rate_reset"] != float64(1796642593) {
				t.Errorf("an installation's call wrote %v", line)
			}
		}
	}

	calls := counted(t, registry, github.CallsMetric)
	for _, caller := range github.Calls() {
		key := `{call="` + caller + `",answer="200"}`
		want := 2
		if caller == github.CallRead {
			want = 3
		}
		if calls[key] != want {
			t.Errorf("%s counts %d, want %d (%v)", key, calls[key], want, calls)
		}
	}
	want := map[string]int{github.CallReconcile: 1, github.CallRead: 1, github.CallSweep: 1, github.CallAdmin: 1}
	if own := recorder.Own("1"); !maps.Equal(own, want) {
		t.Errorf("the processor's own calls on installation 1 are %v, want %v", own, want)
	}

	// The next reading, readingEvery on, carries every caller's own calls.
	clk.Advance(5 * time.Minute)
	if err := call(github.CallRead, github.AuthInstallationToken, "/repos/acme/proofs/commits/head/status"); err != nil {
		t.Fatal(err)
	}
	readings := log.Lines(t, githubrate.Msg, "")
	if len(readings) != 2 {
		t.Fatalf("wrote %d readings, want the first call's and the one past readingEvery", len(readings))
	}
	last := readings[len(readings)-1]
	own, _ := last["core_own"].(map[string]any)
	if last["installation_id"] != "1" || last["owner"] != "acme" || last["core_limit"] != float64(15000) || last["core_used"] != float64(4207) ||
		own[github.CallReconcile] != float64(1) || own[github.CallRead] != float64(2) || own[github.CallSweep] != float64(1) || own[github.CallAdmin] != float64(1) {
		t.Errorf("the reading is %v, want installation 1's counter with each caller's own calls", last)
	}

	// The App's backoff holds the App's calls, which reach nobody and write no line.
	until := clk.Now().Add(time.Hour)
	value, err := json.Marshal(map[string]time.Time{"until": until})
	if err != nil {
		t.Fatal(err)
	}
	backoff[sweep.AppBackoffKey] = value
	mu.Lock()
	before := len(reached)
	mu.Unlock()
	transport := recorder.Transport(server.Client().Transport, github.CallSweep, github.AuthAppJWT)
	request, err := http.NewRequest(http.MethodGet, server.URL+"/app/hook/deliveries", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = transport.RoundTrip(request)
	var limited *github.LimitedError
	if !errors.As(err, &limited) || !limited.Until.Equal(until) {
		t.Fatalf("the App's call under its backoff answered %v, want the backoff until %s", err, until)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reached) != before || len(log.Lines(t, github.CallLine, "")) != 2*len(github.Calls())+2 {
		t.Fatal("the App's call under its backoff reached GitHub or wrote a line")
	}
}

// Both jobs pages, the filtered lookup, identified run and Repair-C currentness use the read
// caller's existing installation-token recorder. Each page has its own line and counter charge.
func testActionsCallAccounting(t *testing.T) {
	routes := []struct{ path, template string }{
		{"/repos/acme/proofs/actions/runs?check_suite_id=22&head_sha=head&per_page=100&page=1", "/repos/{owner}/{repo}/actions/runs"},
		{"/repos/acme/proofs/actions/runs/33", "/repos/{owner}/{repo}/actions/runs/{run_id}"},
		{"/repos/acme/proofs/actions/runs/33/attempts/2/jobs?per_page=100&page=1", "/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}/jobs"},
		{"/repos/acme/proofs/actions/runs/33/attempts/2/jobs?per_page=100&page=2", "/repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt_number}/jobs"},
		{"/repos/acme/proofs/pulls/44", "/repos/{owner}/{repo}/pulls/{pull_number}"},
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		known := slices.ContainsFunc(routes, func(route struct{ path, template string }) bool { return route.path == r.URL.RequestURI() })
		if !known {
			githubtest.Unexpected(t, w, r)
			return
		}
		serveCapture(t, w, readCapture(t, "ratelimit-200.txt"), "")
	}})
	log := &lineLog{}
	registry := metrics.New()
	clk := clocktest.New(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: rigInstallations,
		Clock: clk, Logger: log.Logger(), Metrics: github.NewMetrics(registry)})
	client, err := github.NewClient(github.ClientConfig{Transport: recorder.Transport(server.Client().Transport, github.CallRead, github.AuthInstallationToken), APIBase: server.URL, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	for i, route := range routes {
		if i == len(routes)-1 {
			clk.Advance(5 * time.Minute)
		}
		path, _, _ := strings.Cut(route.path, "?")
		if template := github.Template(path); template != route.template {
			t.Fatalf("route %s logged as %s, want %s", path, template, route.template)
		}
		if _, err := client.Get(t.Context(), github.Template(path), "acme", route.path); err != nil {
			t.Fatal(err)
		}
	}
	lines := log.Lines(t, github.CallLine, "")
	if len(lines) != len(routes) {
		t.Fatalf("Actions/currentness call lines=%d, want %d", len(lines), len(routes))
	}
	for i, line := range lines {
		if line["template"] != routes[i].template || line["auth"] != github.AuthInstallationToken || line["installation"] != float64(1) || line["call"] != github.CallRead || line["answer"] != float64(200) || line["rate_limit"] != float64(15000) {
			t.Errorf("call %d has wrong route/auth/accounting: %v", i, line)
		}
		fields := slices.Sorted(maps.Keys(line))
		fields = slices.DeleteFunc(fields, func(name string) bool { return name == "time" || name == "level" || name == "msg" })
		if !slices.Equal(fields, requestLineFields) {
			t.Errorf("Actions call fields=%v, want %v", fields, requestLineFields)
		}
	}
	if got := counted(t, registry, github.CallsMetric)[`{call="read",answer="200"}`]; got != len(routes) {
		t.Errorf("Actions calls counted=%d, want %d", got, len(routes))
	}
	if got := recorder.Own("1")[github.CallRead]; got != len(routes) {
		t.Errorf("installation own calls=%d, want %d", got, len(routes))
	}
	readings := log.Lines(t, githubrate.Msg, "")
	if len(readings) != 2 {
		t.Fatalf("rate readings=%d, want two", len(readings))
	}
	own, _ := readings[1]["core_own"].(map[string]any)
	if own[github.CallRead] != float64(len(routes)) {
		t.Errorf("rate reading omitted Actions/currentness pages: %v", readings[1])
	}
}

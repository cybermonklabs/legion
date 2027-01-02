package mlflowgrades

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

const run = "0123456789abcdef0123456789abcdef"

const accountToken = "id-token-of-the-account"

type fakeServer struct {
	mu       sync.Mutex
	requests []string
	bearers  []string
	runs     int
	history  map[string]string
	tags     string
	delay    time.Duration
	status   int
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(body))
	f.bearers = append(f.bearers, r.Header.Get("Authorization"))
	f.mu.Unlock()
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-r.Context().Done():
			return
		}
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	switch r.URL.Path {
	case "/api/2.0/mlflow/runs/search":
		runs := make([]string, f.runs)
		for i := range runs {
			runs[i] = `{"info":{"run_id":"` + run + `"},"data":{"tags":[` + f.tags + `]}}`
		}
		_, _ = io.WriteString(w, `{"runs":[`+strings.Join(runs, ",")+`]}`)
	case "/api/2.0/mlflow/metrics/get-history":
		key := r.URL.Query().Get("metric_key")
		_, _ = io.WriteString(w, `{"metrics":[`+f.history[key]+`]}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func metric(key string, value float64, step, timestamp int64) string {
	data, _ := json.Marshal(map[string]any{"key": key, "value": value, "step": step, "timestamp": timestamp})
	return string(data)
}

type fakeTokens struct {
	mu    sync.Mutex
	asked int
	err   error
}

func (f *fakeTokens) Token(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.err != nil {
		return "", f.err
	}
	return accountToken, nil
}

func start(t *testing.T, f *fakeServer) *Client {
	t.Helper()
	return startWith(t, f, &fakeTokens{})
}

func startWith(t *testing.T, f *fakeServer, tokens IDTokens) *Client {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	client, err := New(server.URL, "347", tokens)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

const push1, push2, push3 = int64(1798761600000), int64(1798765200000), int64(1798768800000)

func twoGrades() *fakeServer {
	return &fakeServer{runs: 1, tags: `{"key":"experiment.id","value":"x86-machcsl-boot"},{"key":"ci.not_graded.` +
		"1798768800000" + `","value":"the collector's evidence is not ok"},{"key":"ci.not_graded.x","value":"no step"}`,
		history: map[string]string{
			"checked.score": metric("checked.score", 0.4, push1, 1) + "," + metric("checked.score", 0.6, push2, 2),
			"checked.points": metric("checked.points", 4, push1, 1) + "," + metric("checked.points", 3, push2, 2) + "," +
				metric("checked.points", 5, push2, 3),
			"total.points":         metric("total.points", 8, push1, 1) + "," + metric("total.points", 8, push2, 2),
			"ci.not_graded":        metric("ci.not_graded", 1, push3, 4),
			"functions.judged":     metric("functions.judged", 1, push1, 1),
			"functions.proved":     metric("functions.proved", 1700, push1, 1),
			"functions.linked":     metric("functions.linked", 35, push1, 1),
			"functions.unmeasured": metric("functions.unmeasured", 12, push1, 1),
			"total.functions":      metric("total.functions", 10794, push1, 1) + "," + metric("total.functions", 10794, push2, 2),
			"checked.functions":    metric("checked.functions", 99, push1, 1),
		}}
}

// TestTheClientReadsTheGradesOfOneExperimentWithTwoRequestShapes reads hand-made MLflow answers:
// each step of any key is one reading, the newest value of a key at a step wins, a key the run
// does not log at a step is nil, the not-graded tag of a step gives its reason, and the client sends
// one runs/search for the experiment's tag and one get-history for each of the nine keys, nothing
// else: no checked.functions and no key that starts with reported.
func TestTheClientReadsTheGradesOfOneExperimentWithTwoRequestShapes(t *testing.T) {
	t.Parallel()
	fake := twoGrades()
	client := start(t, fake)
	got, err := client.ExperimentGrades(context.Background(), "x86-machcsl-boot")
	if err != nil {
		t.Fatal(err)
	}
	want := []activity.ExperimentGrade{
		{At: time.UnixMilli(push1).UTC(), Scored: true, Score: 0.4, Points: new(4), PointsTotal: new(8), Judged: true,
			Proved: new(1700), Linked: new(35), Unmeasured: new(12), FunctionsTotal: new(10794)},
		{At: time.UnixMilli(push2).UTC(), Scored: true, Score: 0.6, Points: new(5), PointsTotal: new(8), FunctionsTotal: new(10794)},
		{At: time.UnixMilli(push3).UTC(), NotGraded: true, NotGradedWhy: "the collector's evidence is not ok"},
	}
	if !reflect.DeepEqual(got.Readings, want) {
		t.Errorf("the readings are %+v, want %+v", got.Readings, want)
	}
	if got.ReadAt.IsZero() {
		t.Error("the record gives no time of reading")
	}
	wantRequests := []string{
		"POST /api/2.0/mlflow/runs/search? " + `{"experiment_ids":["347"],"filter":"tags.` + "`experiment.id`" + ` = 'x86-machcsl-boot'","max_results":2}`,
	}
	for _, key := range []string{"checked.score", "checked.points", "total.points", "ci.not_graded", "functions.judged",
		"functions.proved", "functions.linked", "functions.unmeasured", "total.functions"} {
		wantRequests = append(wantRequests, "GET /api/2.0/mlflow/metrics/get-history?max_results=1000&metric_key="+key+"&run_id="+run+" ")
	}
	if !reflect.DeepEqual(fake.requests, wantRequests) {
		t.Errorf("the client sent\n%s\nwant\n%s", strings.Join(fake.requests, "\n"), strings.Join(wantRequests, "\n"))
	}
	for i, bearer := range fake.bearers {
		if bearer != "Bearer "+accountToken {
			t.Errorf("request %d carries the authorization %q, want the account's ID token", i, bearer)
		}
	}
	if _, err := client.ExperimentGrades(context.Background(), "x86-machcsl-boot"); err != nil || len(fake.requests) != len(wantRequests) {
		t.Errorf("a second read within the kept minutes sent %d requests (%v), want none", len(fake.requests)-len(wantRequests), err)
	}
	client.now = func() time.Time { return time.Now().Add(6 * time.Minute) }
	if _, err := client.ExperimentGrades(context.Background(), "x86-machcsl-boot"); err != nil || len(fake.requests) != 2*len(wantRequests) {
		t.Errorf("a read after the kept minutes sent %d requests (%v), want %d", len(fake.requests)-len(wantRequests), err, len(wantRequests))
	}
}

// TestAHostileExperimentIDReachesNoRequest gives IDs that would change the search filter (a quote,
// an OR, an upper-case or overlong word): each is refused and MLflow hears nothing.
func TestAHostileExperimentIDReachesNoRequest(t *testing.T) {
	t.Parallel()
	fake := twoGrades()
	client := start(t, fake)
	for _, id := range []string{"x' OR tags.`experiment.id` != 'x", "alpha-01' OR '1'='1", "Alpha-01", "a", "alpha 01",
		"alpha-01\\", strings.Repeat("a", 31)} {
		if _, err := client.ExperimentGrades(context.Background(), id); !errors.Is(err, errNotExperiment) {
			t.Errorf("the ID %q answers %v, want a refusal", id, err)
		}
	}
	if len(fake.requests) != 0 {
		t.Errorf("hostile IDs reached MLflow: %q", fake.requests)
	}
}

// TestNoRunTwoRunsASlowServerOrABadAnswerGiveAnError: each gives an error and no grade, and the
// slow server is left after the client's timeout.
func TestNoRunTwoRunsASlowServerOrABadAnswerGiveAnError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(*fakeServer)
		want error
		text string
	}{
		{"no run", func(f *fakeServer) { f.runs = 0 }, RunMissing, ""},
		{"two runs", func(f *fakeServer) { f.runs = 2 }, RunAmbiguous, ""},
		{"an answer of 503", func(f *fakeServer) { f.status = http.StatusServiceUnavailable }, nil, "answered 503"},
		{"a slow server", func(f *fakeServer) { f.delay = time.Second }, context.DeadlineExceeded, ""},
		{"a fraction of a point", func(f *fakeServer) { f.history["checked.points"] = metric("checked.points", 4.5, push1, 1) }, nil, "is no count"},
		{"a negative total", func(f *fakeServer) { f.history["total.points"] = metric("total.points", -1, push1, 1) }, nil, "is no count"},
		{"another key in a history", func(f *fakeServer) { f.history["checked.points"] = metric("reported.points", 7, push1, 1) }, nil, "reported.points"},
		{"a mark that is not 0 or 1", func(f *fakeServer) { f.history["functions.judged"] = metric("functions.judged", 2, push1, 1) }, nil, "neither 0 nor 1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := twoGrades()
			row.edit(fake)
			client := start(t, fake)
			client.timeout = 200 * time.Millisecond
			began := time.Now()
			grades, err := client.ExperimentGrades(context.Background(), "x86-machcsl-boot")
			if grades.Readings != nil || err == nil || (row.want != nil && !errors.Is(err, row.want)) || !strings.Contains(err.Error(), row.text) {
				t.Errorf("answers %v, %v; want no grade and %v %q", grades, err, row.want, row.text)
			}
			var status *Status
			if got := errors.As(err, &status); got != (fake.status != 0) || (got && status.Code != fake.status) {
				t.Errorf("answers %v, whose Status is %v, want one only for an answer of %d", err, status, fake.status)
			}
			if elapsed := time.Since(began); elapsed > 900*time.Millisecond {
				t.Errorf("the read took %v, past the client's timeout", elapsed)
			}
		})
	}
}

// TestNewRefusesAURLOrExperimentItCannotUse: a URL with a path, a query or a user, another scheme,
// plain http off this machine, a grade experiment that is not a number, and no token source are
// refused.
func TestNewRefusesAURLOrExperimentItCannotUse(t *testing.T) {
	t.Parallel()
	for _, row := range [][2]string{{"https://mlflow.example/api", "347"}, {"https://mlflow.example?x=1", "347"},
		{"https://u:p@mlflow.example", "347"}, {"file:///x", "347"}, {"mlflow.example:5000", "347"},
		{"http://mlflow.example:5000", "347"}, {"http://10.0.0.7:5000", "347"}, {"http://LOCALHOST:5000", "347"},
		{"https://mlflow.example", "linux"}, {"https://mlflow.example", ""}} {
		if _, err := New(row[0], row[1], &fakeTokens{}); err == nil {
			t.Errorf("New(%q, %q) answers no error", row[0], row[1])
		}
	}
	for _, base := range []string{"https://mlflow.example", "http://127.0.0.1:5000", "http://localhost:5000"} {
		if _, err := New(base, "347", &fakeTokens{}); err != nil {
			t.Errorf("New(%q): %v", base, err)
		}
	}
	if _, err := New("https://mlflow.example", "347", nil); err == nil {
		t.Error("New with no token source answers no error")
	}
}

// TestARedirectTakesTheTokenNowhere: the client follows no redirect, so when MLflow answers 307 to
// another server on the same host, the read fails and that server hears nothing.
func TestARedirectTakesTheTokenNowhere(t *testing.T) {
	t.Parallel()
	elsewhere := twoGrades()
	other := httptest.NewServer(elsewhere)
	t.Cleanup(other.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)
	client, err := New(server.URL, "347", &fakeTokens{})
	if err != nil {
		t.Fatal(err)
	}
	if grades, err := client.ExperimentGrades(context.Background(), "x86-machcsl-boot"); err == nil || grades.Readings != nil {
		t.Errorf("a redirect answers %v, %v; want no grade and an error", grades, err)
	}
	elsewhere.mu.Lock()
	defer elsewhere.mu.Unlock()
	if len(elsewhere.requests) != 0 {
		t.Errorf("the redirect's target heard %q with the bearers %q, want nothing", elsewhere.requests, elsewhere.bearers)
	}
}

// TestNoIdentityTokenSendsNoRequest: when the token source fails, the read fails and MLflow hears
// nothing, so a request never goes out without the account's token.
func TestNoIdentityTokenSendsNoRequest(t *testing.T) {
	t.Parallel()
	fake := twoGrades()
	tokens := &fakeTokens{err: errors.New("generateIdToken refused")}
	client := startWith(t, fake, tokens)
	grades, err := client.ExperimentGrades(context.Background(), "x86-machcsl-boot")
	if grades.Readings != nil || !errors.Is(err, NoToken) || !strings.Contains(err.Error(), "generateIdToken refused") {
		t.Errorf("answers %v, %v; want no grade and the token's error", grades, err)
	}
	if len(fake.requests) != 0 || tokens.asked != 1 {
		t.Errorf("MLflow heard %q after %d token asks, want nothing after one", fake.requests, tokens.asked)
	}
}

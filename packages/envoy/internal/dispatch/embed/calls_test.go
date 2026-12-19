package embed

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// hedgeDeployment is the second deployment a test's hedge calls, as production's
// eval-embed-v-4-0 serves the same model and version as embed-v-4-0.
const hedgeDeployment = "eval-embed-v-4-0"

// azureRequest is what a stand-in for Azure reads of each call: the deployment its body names, its
// input and its key.
type azureRequest struct {
	Model     string   `json:"model"`
	Input     []string `json:"input"`
	InputType string   `json:"input_type"`
	key       string
}

// readAzureRequest decodes r's body as AzureClient sends it.
func readAzureRequest(r *http.Request) azureRequest {
	var request azureRequest
	_ = json.NewDecoder(r.Body).Decode(&request)
	request.key = r.Header.Get("api-key")
	return request
}

// A client ForDeployment makes calls the other deployment on the same endpoint with the same
// credential, and names it in its identity; FirstOf over the two sends one call to each, whose
// bodies name the two deployments, and answers as the primary. The stand-in answers neither call
// until both have come, so the one FirstOf does not take has been sent before FirstOf ends it.
func TestForDeploymentCallsTheOtherDeploymentWithTheSameCredential(t *testing.T) {
	t.Parallel()
	requests := make(chan azureRequest, 2)
	both := make(chan struct{})
	var arrived atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- readAzureRequest(r)
		if arrived.Add(1) == 2 {
			close(both)
		}
		<-both
		_, _ = w.Write(azureAnswer(0))
	}))
	defer server.Close()
	primary := testAzureClient(t, server, AzureConfig{})
	hedge := primary.ForDeployment(hedgeDeployment)
	host := strings.TrimPrefix(server.URL, "http://")
	if want := "azure:" + host + "/" + hedgeDeployment; hedge.Identity() != want || hedge.Limits() != primary.Limits() {
		t.Errorf("the hedge client names %q and %+v, want %q and the primary's %+v", hedge.Identity(), hedge.Limits(), want, primary.Limits())
	}
	first := FirstOf(primary, hedge)
	if first.Identity() != primary.Identity() {
		t.Errorf("FirstOf over the two names %q, want the primary's %q", first.Identity(), primary.Identity())
	}
	if _, err := first.Embed(t.Context(), []string{"sextant"}, InputQuery); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	var models []string
	for range 2 {
		request := testwait.Receive(t, "each of the two calls to reach the stand-in", requests)
		if request.key != testAzureKey {
			t.Errorf("the call to %s sent the key %q, want the primary's", request.Model, request.key)
		}
		models = append(models, request.Model)
	}
	slices.Sort(models)
	if want := []string{"embed-v-4-0", hedgeDeployment}; !slices.Equal(models, want) {
		t.Errorf("the two calls' bodies named %v, want %v", models, want)
	}
}

// routingAnswer answers one call as Azure answers one it served, with the routing headers a Call
// keeps, an x-request-id longer than it keeps, and two headers whose names alone it keeps.
func routingAnswer(w http.ResponseWriter, status int) {
	w.Header().Set("apim-request-id", "6c975de6-d65d-4dba-9bb6-c98af4d2af6f")
	w.Header().Set("x-ms-region", "East US 2")
	w.Header().Set("x-request-id", strings.Repeat("r", 100))
	w.Header().Set("x-envoy-upstream-service-time", "381")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if status == http.StatusOK {
		_, _ = w.Write(azureAnswer(0))
	}
}

// routingHeaders are the headers a Call keeps of routingAnswer's: the allow-list's, each cut.
var routingHeaders = map[string]string{
	"apim-request-id": "6c975de6-d65d-4dba-9bb6-c98af4d2af6f",
	"x-ms-region":     "East US 2",
	"x-request-id":    strings.Repeat("r", CallHeaderMax),
}

// requireOtherHeaders fails t unless call keeps, of routingAnswer's other headers, the names it set
// and those net/http adds (date, and content-length where the body is short), sorted, without their
// values and with no name of the allow-list.
func requireOtherHeaders(t *testing.T, what string, call Call) {
	t.Helper()
	names := slices.DeleteFunc(slices.Clone(call.OtherHeaders), func(name string) bool { return name == "content-length" })
	if want := []string{"content-type", "date", "x-envoy-upstream-service-time"}; !slices.Equal(names, want) || !slices.IsSorted(call.OtherHeaders) {
		t.Errorf("%s keeps the other headers %v, want the sorted names %v, content-length beside them or not", what, call.OtherHeaders, want)
	}
}

// A Call keeps, of every header but the allow-list's, the name alone: lower-cased and sorted, each
// cut to CallHeaderMax bytes, at most CallOtherHeadersMax of them, and no more of them than fit in
// CallOtherHeaderBytes.
func TestACallKeepsTheNamesOfTheAnswersOtherHeadersWithinItsBounds(t *testing.T) {
	t.Parallel()
	header := http.Header{}
	header.Set("Apim-Request-Id", "6c975de6-d65d-4dba-9bb6-c98af4d2af6f")
	header.Set("X-Envoy-Upstream-Service-Time", "381")
	header["date"] = []string{"Fri, 18 Dec 2026 22:16:20 GMT"}
	kept, others := callHeadersOf(header)
	if !maps.Equal(kept, map[string]string{"apim-request-id": "6c975de6-d65d-4dba-9bb6-c98af4d2af6f"}) ||
		!slices.Equal(others, []string{"date", "x-envoy-upstream-service-time"}) {
		t.Errorf("kept %v and the names %v, want apim-request-id's value and the two other names, lower-cased and sorted", kept, others)
	}

	many := http.Header{}
	for index := range CallOtherHeadersMax + 10 {
		many.Set(fmt.Sprintf("x-h%02d", index), "v")
	}
	if _, others := callHeadersOf(many); len(others) != CallOtherHeadersMax || others[0] != "x-h00" || others[len(others)-1] != fmt.Sprintf("x-h%02d", CallOtherHeadersMax-1) {
		t.Errorf("of %d short names it kept %v, want the first %d in order", CallOtherHeadersMax+10, others, CallOtherHeadersMax)
	}

	long := http.Header{}
	for index := range CallOtherHeadersMax {
		long.Set(fmt.Sprintf("x-%02d-%s", index, strings.Repeat("n", 2*CallHeaderMax)), "v")
	}
	_, others = callHeadersOf(long)
	size := 0
	for _, name := range others {
		size += len(name)
		if len(name) != CallHeaderMax {
			t.Errorf("kept the long name %q of %d bytes, want it cut to %d", name, len(name), CallHeaderMax)
		}
	}
	if want := CallOtherHeaderBytes / CallHeaderMax; len(others) != want || size > CallOtherHeaderBytes {
		t.Errorf("of %d long names it kept %d, %d bytes, want the %d that fit in %d bytes", CallOtherHeadersMax, len(others), size, want, CallOtherHeaderBytes)
	}
	if _, others := callHeadersOf(nil); others != nil {
		t.Errorf("with no answer it kept the names %v, want none", others)
	}
}

// A Call's kept header values stay valid UTF-8 within their byte limit after JSON encodes and
// decodes them, even when the limit falls inside a character or a header carries invalid bytes.
func TestACallKeepsStorableHeaderValuesWithinItsByteLimit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value string
		want  string
	}{
		"a character across the cut": {value: strings.Repeat("a", 39) + "€", want: strings.Repeat("a", 39)},
		"an invalid byte at the cut": {value: strings.Repeat("a", 38) + "\xff", want: strings.Repeat("a", 38)},
		"an invalid byte inside":     {value: "a\xffb", want: "a\uFFFDb"},
		"a null byte":                {value: "a\x00b", want: "a\uFFFDb"},
	} {
		t.Run(name, func(t *testing.T) {
			header := http.Header{}
			header.Set("x-request-id", tc.value)
			kept, _ := callHeadersOf(header)
			got := kept["x-request-id"]
			if got != tc.want || !utf8.ValidString(got) || strings.ContainsRune(got, 0) || len(got) > CallHeaderMax {
				t.Fatalf("kept %q (%d bytes), want %q as storable UTF-8 within %d bytes", got, len(got), tc.want, CallHeaderMax)
			}
			encoded, err := json.Marshal(kept)
			if err != nil {
				t.Fatalf("encode the kept headers: %v", err)
			}
			var stored map[string]string
			if err := json.Unmarshal(encoded, &stored); err != nil {
				t.Fatalf("decode the stored headers: %v", err)
			}
			if value := stored["x-request-id"]; value != tc.want || len(value) > CallHeaderMax {
				t.Errorf("stored %q (%d bytes), want %q within %d bytes", value, len(value), tc.want, CallHeaderMax)
			}
		})
	}
}

// requireCall fails t unless call is want, its idle time compared by value.
func requireCall(t *testing.T, what string, call, want Call) {
	t.Helper()
	idle := func(d *time.Duration) string {
		if d == nil {
			return "none"
		}
		return d.String()
	}
	if call.Deployment != want.Deployment || call.Duration != want.Duration || call.Outcome != want.Outcome || call.Taken != want.Taken ||
		idle(call.Idle) != idle(want.Idle) || !maps.Equal(call.Headers, want.Headers) {
		t.Errorf("%s: listed {%s %s %s taken %v idle %s %v}, want {%s %s %s taken %v idle %s %v}", what,
			call.Deployment, call.Duration, call.Outcome, call.Taken, idle(call.Idle), call.Headers,
			want.Deployment, want.Duration, want.Outcome, want.Taken, idle(want.Idle), want.Headers)
	}
}

// Each call an AzureClient sends is listed in the CallLog its context carries: the deployment, its
// time and outcome on the client's clock, whether FirstOf took its answer, the routing headers of
// Azure's answer, and its idle time, how long the endpoint's host had had no call from this process
// when its embedding began, which every call of one embedding shares. The idle clock is the
// host's, so a call of any client of the endpoint counts, one that carries no log among them, as
// the embedding queue's background calls do.
func TestAzureListsEachCallWithItsDeploymentTimeOutcomeHeadersAndIdleTime(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	var hold atomic.Bool
	arrived := make(chan string, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := readAzureRequest(r)
		arrived <- request.Model
		switch {
		case request.Model == "embed-v-4-0" && hold.Load():
			<-r.Context().Done()
			return
		case request.Model == hedgeDeployment:
			<-release
		}
		routingAnswer(w, http.StatusOK)
	}))
	defer server.Close()
	primary := testAzureClient(t, server, AzureConfig{Clock: fake})
	hedge := primary.ForDeployment(hedgeDeployment)
	ctx := t.Context()

	// The process's first call to the host: no call has ended before it, so it has no idle time.
	var first CallLog
	if _, err := primary.Embed(WithCallLog(ctx, &first), []string{"sextant"}, InputQuery); err != nil {
		t.Fatalf("the first call: %v", err)
	}
	testwait.Receive(t, "the first call to reach the stand-in", arrived)
	calls := first.Calls(ctx)
	if len(calls) != 1 {
		t.Fatalf("the first call's log lists %d calls, want 1", len(calls))
	}
	requireCall(t, "the first call", calls[0], Call{Deployment: "embed-v-4-0", Outcome: CallOK, Headers: routingHeaders})

	// Seven seconds later FirstOf sends one call to each deployment: the primary's runs until FirstOf
	// ends it, and the hedge's answers 386 ms after both began. The embedding began 7 s after the
	// host's last call ended, and each of its calls is listed with that idle time, the one that
	// began beside the other's call among them.
	fake.Advance(7 * time.Second)
	hold.Store(true)
	var pair CallLog
	answered := make(chan error, 1)
	go func() {
		_, err := FirstOf(primary, hedge).Embed(WithCallLog(ctx, &pair), []string{"sextant"}, InputQuery)
		answered <- err
	}()
	testwait.Receive(t, "one call of the pair to reach the stand-in", arrived)
	testwait.Receive(t, "the other call of the pair to reach the stand-in", arrived)
	fake.Advance(386 * time.Millisecond)
	close(release)
	if err := testwait.Receive(t, "FirstOf to answer with the hedge's vector", answered); err != nil {
		t.Fatalf("FirstOf: %v", err)
	}
	calls = pair.Calls(ctx)
	if len(calls) != 2 {
		t.Fatalf("the pair's log lists %d calls, want 2", len(calls))
	}
	byDeployment := map[string]Call{}
	var idles []time.Duration
	for _, call := range calls {
		byDeployment[call.Deployment] = call
		if call.Idle == nil {
			t.Fatalf("the call to %s has no idle time, though a call to the host ended before it", call.Deployment)
		}
		idles = append(idles, *call.Idle)
	}
	slices.Sort(idles)
	if want := []time.Duration{7 * time.Second, 7 * time.Second}; !slices.Equal(idles, want) {
		t.Errorf("the pair's idle times are %v, want %v: each call lists the host's idle time when their embedding began", idles, want)
	}
	taken, ended := byDeployment[hedgeDeployment], byDeployment["embed-v-4-0"]
	taken.Idle, ended.Idle = nil, nil
	requireCall(t, "the hedge's call", taken, Call{Deployment: hedgeDeployment, Duration: 386 * time.Millisecond, Outcome: CallOK, Taken: true, Headers: routingHeaders})
	requireOtherHeaders(t, "the hedge's call", taken)
	requireCall(t, "the primary's call", ended, Call{Deployment: "embed-v-4-0", Duration: 386 * time.Millisecond, Outcome: CallCanceled})
	if ended.OtherHeaders != nil {
		t.Errorf("the primary's call, which had no answer, keeps the other headers %v, want none", ended.OtherHeaders)
	}

	// A call that carries no log, as the embedding queue's do, still moves the host's idle clock:
	// the hedge client's next call, 3 s after it, had the host idle for 3 s, not 5.
	hold.Store(false)
	fake.Advance(2 * time.Second)
	if _, err := primary.Embed(ctx, []string{"a background batch"}, InputDocument); err != nil {
		t.Fatalf("the unlogged call: %v", err)
	}
	testwait.Receive(t, "the unlogged call to reach the stand-in", arrived)
	fake.Advance(3 * time.Second)
	var third CallLog
	if _, err := hedge.Embed(WithCallLog(ctx, &third), []string{"sextant"}, InputQuery); err != nil {
		t.Fatalf("the third call: %v", err)
	}
	testwait.Receive(t, "the third call to reach the stand-in", arrived)
	calls = third.Calls(ctx)
	if len(calls) != 1 {
		t.Fatalf("the third call's log lists %d calls, want 1", len(calls))
	}
	requireCall(t, "the third call", calls[0], Call{Deployment: hedgeDeployment, Outcome: CallOK, Idle: new(3 * time.Second), Headers: routingHeaders})
}

// pairAnswers is a stand-in for Azure that answers a call at once, except while pair is set, when
// it answers no call until two have come, so both calls of an embedding are in flight together.
type pairAnswers struct {
	pair    atomic.Bool
	arrived atomic.Int32
	both    chan struct{}
}

func (p *pairAnswers) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	if p.pair.Load() {
		if p.arrived.Add(1) == 2 {
			close(p.both)
		}
		<-p.both
	}
	_, _ = w.Write(azureAnswer(0))
}

// requireIdleTimes fails t unless log lists n calls, each with the idle time want.
func requireIdleTimes(t *testing.T, what string, log *CallLog, n int, want time.Duration) {
	t.Helper()
	calls := log.Calls(t.Context())
	if len(calls) != n {
		t.Fatalf("%s: the log lists %d calls, want %d", what, len(calls), n)
	}
	for index, call := range calls {
		if call.Idle == nil || *call.Idle != want {
			got := "none"
			if call.Idle != nil {
				got = call.Idle.String()
			}
			t.Errorf("%s: call %d to %s lists the idle time %s, want %s", what, index, call.Deployment, got, want)
		}
	}
}

// A query embedding with no second deployment set sends both its calls to the one deployment
// (FirstOf over the primary twice), and both are in flight at once. Each is listed with the
// host's idle time when the embedding began, 300 ms after the host's last call ended: neither
// reads 0 for beginning while the other was in flight.
func TestBothCallsOfAnEmbeddingListTheHostsIdleTimeWhenItBegan(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
	stand := &pairAnswers{both: make(chan struct{})}
	server := httptest.NewServer(stand)
	defer server.Close()
	primary := testAzureClient(t, server, AzureConfig{Clock: fake})
	if _, err := primary.Embed(t.Context(), []string{"a background batch"}, InputDocument); err != nil {
		t.Fatalf("the host's earlier call: %v", err)
	}
	fake.Advance(300 * time.Millisecond)
	stand.pair.Store(true)
	var log CallLog
	if _, err := FirstOf(primary, primary).Embed(WithCallLog(t.Context(), &log), []string{"sextant"}, InputQuery); err != nil {
		t.Fatalf("FirstOf: %v", err)
	}
	requireIdleTimes(t, "an embedding of two calls to one deployment", &log, 2, 300*time.Millisecond)
}

// heldSignIn is a TokenSource that, while hold is set, says on entered that a call is signing in
// and answers its token only once release is closed.
type heldSignIn struct {
	hold    atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (s *heldSignIn) Token(ctx context.Context) (string, error) {
	if s.hold.Load() {
		s.entered <- struct{}{}
		select {
		case <-s.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "token", nil
}

// A call's idle time is the host's when its embedding began, before either call signed in, not
// when the call posted: here the embedding begins 300 ms after the host's last call ended, and
// both calls post 200 ms later, once their sign-in answers, and each is listed idle 300 ms.
func TestAnEmbeddingsCallsListTheIdleTimeWhenTheEmbeddingBeganNotWhenTheyPosted(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
	server := httptest.NewServer(&pairAnswers{both: make(chan struct{})})
	defer server.Close()
	signIn := &heldSignIn{entered: make(chan struct{}, 2), release: make(chan struct{})}
	primary := testAzureClient(t, server, AzureConfig{Clock: fake, Tokens: signIn})
	hedge := primary.ForDeployment(hedgeDeployment)
	if _, err := primary.Embed(t.Context(), []string{"a background batch"}, InputDocument); err != nil {
		t.Fatalf("the host's earlier call: %v", err)
	}
	fake.Advance(300 * time.Millisecond)
	signIn.hold.Store(true)
	var log CallLog
	answered := make(chan error, 1)
	go func() {
		_, err := FirstOf(primary, hedge).Embed(WithCallLog(t.Context(), &log), []string{"sextant"}, InputQuery)
		answered <- err
	}()
	testwait.Receive(t, "one call of the embedding to sign in", signIn.entered)
	testwait.Receive(t, "the other call of the embedding to sign in", signIn.entered)
	fake.Advance(200 * time.Millisecond)
	close(signIn.release)
	if err := testwait.Receive(t, "FirstOf to answer", answered); err != nil {
		t.Fatalf("FirstOf: %v", err)
	}
	requireIdleTimes(t, "an embedding whose calls posted 200 ms after it began", &log, 2, 300*time.Millisecond)
}

// A call Azure refuses is listed failed, with the routing headers of the refusal, and one whose
// caller's deadline had passed is listed timed_out, with none.
func TestAzureListsAFailedCallAndOneItsDeadlineEnded(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		routingAnswer(w, http.StatusInternalServerError)
	}))
	defer server.Close()
	client := testAzureClient(t, server, AzureConfig{Clock: clocktest.New(time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC))})
	var refused CallLog
	if _, err := client.Embed(WithCallLog(t.Context(), &refused), []string{"sextant"}, InputQuery); err == nil {
		t.Fatal("a call Azure answered 500 succeeded")
	}
	calls := refused.Calls(t.Context())
	if len(calls) != 1 {
		t.Fatalf("the refused call's log lists %d calls, want 1", len(calls))
	}
	requireCall(t, "the refused call", calls[0], Call{Deployment: "embed-v-4-0", Outcome: CallFailed, Idle: calls[0].Idle, Headers: routingHeaders})

	late, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	var timedOut CallLog
	if _, err := client.Embed(WithCallLog(late, &timedOut), []string{"sextant"}, InputQuery); err == nil {
		t.Fatal("a call whose deadline had passed succeeded")
	}
	calls = timedOut.Calls(t.Context())
	if len(calls) != 1 {
		t.Fatalf("the late call's log lists %d calls, want 1", len(calls))
	}
	requireCall(t, "the late call", calls[0], Call{Deployment: "embed-v-4-0", Outcome: CallTimedOut, Idle: calls[0].Idle})
}

// panickingTransport panics on every round trip, as a faulty transport might.
type panickingTransport struct{}

func (panickingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	panic("the transport broke")
}

// A call whose exchange panics is still ended: its log lists it failed, and the host's record counts
// no call in flight after it, so the keep-warm and the next call's idle time read the host as idle
// again. The panic goes on to the call's caller.
func TestAzureEndsACallWhoseTransportPanics(t *testing.T) {
	t.Parallel()
	client, err := NewAzure(AzureConfig{Endpoint: "https://embed.example/models", Deployment: "embed-v-4-0", TokensPerMinute: 300_000,
		APIKey: testAzureKey, HTTPClient: &http.Client{Transport: panickingTransport{}}})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	var log CallLog
	recovered := func() (recovered any) {
		defer func() { recovered = recover() }()
		_, _ = client.Embed(WithCallLog(t.Context(), &log), []string{"sextant"}, InputQuery)
		return nil
	}()
	if recovered != "the transport broke" {
		t.Fatalf("Embed raised %v, want the transport's panic raised to its caller", recovered)
	}
	if _, quiet := client.activity.quiet(); !quiet {
		t.Error("the host's record still counts the panicked call in flight")
	}
	ended, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if calls := log.Calls(ended); len(calls) != 1 || calls[0].Outcome != CallFailed {
		t.Errorf("the log lists %+v, want the one call failed", calls)
	}
}

// A call keeps the deployment's name made storable and cut to CallDeploymentMax bytes at a whole
// character, however long the configured name, so the worst search record's bound holds for any
// DISPATCH_AZURE_EMBED_DEPLOYMENT; the body still names the whole deployment.
func TestACallKeepsTheDeploymentNameWithinItsByteLimit(t *testing.T) {
	t.Parallel()
	named := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		named <- readAzureRequest(r).Model
		_, _ = w.Write(azureAnswer(0))
	}))
	defer server.Close()
	long := strings.Repeat("d", CallDeploymentMax-1) + "€" + strings.Repeat("e", 40)
	client := testAzureClient(t, server, AzureConfig{Deployment: long})
	var log CallLog
	if _, err := client.Embed(WithCallLog(t.Context(), &log), []string{"sextant"}, InputQuery); err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if body := testwait.Receive(t, "the call to reach the stand-in", named); body != long {
		t.Errorf("the call's body named %q, want the whole deployment %q", body, long)
	}
	calls := log.Calls(t.Context())
	if len(calls) != 1 {
		t.Fatalf("the log lists %d calls, want 1", len(calls))
	}
	if want := strings.Repeat("d", CallDeploymentMax-1); calls[0].Deployment != want {
		t.Errorf("the call keeps the deployment %q (%d bytes), want its first %d bytes cut before the character the limit falls in, %q",
			calls[0].Deployment, len(calls[0].Deployment), CallDeploymentMax-1, want)
	}
}

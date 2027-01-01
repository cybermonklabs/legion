package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

func TestRevocationPhaseRejectsLateSend(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, row := range []struct {
		late time.Duration
		want bool
	}{
		{0, true}, {200 * time.Millisecond, true}, {201 * time.Millisecond, false}, {700 * time.Millisecond, false}, {-time.Millisecond, false},
	} {
		r := revocation{intended: now, sent: now.Add(row.late)}
		end := endOf(io.ErrUnexpectedEOF)
		end.at = r.sent.Add(time.Second)
		if got := endedOnTime(r, end); got != row.want {
			t.Errorf("send offset %s: accepted %t, want %t", row.late, got, row.want)
		}
	}
	// Even at the latest permitted phase and widest permitted upgrade, the 16-second watch's
	// next read is beyond the response bound. A late send cannot make that control pass.
	remaining := 16*time.Second - upgradeWindowBound - revokeAfterRead - revokeTolerance
	if remaining <= carriedBound {
		t.Fatalf("16-second watch can meet bound: remaining %s", remaining)
	}
}

func TestSocketMustLiveAtRevocation(t *testing.T) {
	t.Parallel()
	now := time.Now()
	r := revocation{sent: now, intended: now}
	end := endOf(io.ErrUnexpectedEOF)
	end.at = now.Add(-time.Millisecond)
	if endedOnTime(r, end) {
		t.Fatal("socket that ended before revocation passed")
	}
}

func TestSocketCloseFramesAreNotCuts(t *testing.T) {
	t.Parallel()
	for _, code := range []int{1000, 1001, 1005, 1008, 1011, 3000} {
		end := endOf(&websocket.CloseError{Code: code})
		if end.cut() {
			t.Errorf("received close code %d classified as a transport cut", code)
		}
	}
	if !endOf(&websocket.CloseError{Code: websocket.CloseAbnormalClosure}).cut() {
		t.Fatal("transport EOF's synthetic 1006 was not a cut")
	}
	if endOf(fmt.Errorf("websocket: invalid close frame")).cut() {
		t.Fatal("protocol failure classified as a transport cut")
	}
}

// TestSocketWatchRecordsEarlyEnd holds the watch to reading the socket from the moment it is made:
// the server's close lands, the revocation's send is taken after it, and only then is the watch
// awaited. A reader that reads the socket only inside await sees the end after that send.
func TestSocketWatchRecordsEarlyEnd(t *testing.T) {
	t.Parallel()
	cut, closed := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		<-cut
		conn.Close()
		close(closed)
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	watch := watchSocket(conn)
	close(cut)
	<-closed
	// The watch's read returns a moment after the close lands, and the watch records the end then;
	// a watch that reads only inside await records nothing here, and the wait runs out.
	until(context.Background(), 5*time.Second, time.Millisecond, func() bool { return len(watch.ended) > 0 })
	sent := time.Now()
	end := watch.await(sent.Add(time.Second))
	if !end.cut() || !end.at.Before(sent) {
		t.Fatalf("early end not observed before send: %s, read %s after the send", end, end.at.Sub(sent))
	}
	if endedOnTime(revocation{sent: sent, intended: sent}, end) {
		t.Fatal("early end passed the row")
	}
}

func TestBaselineRefusalRequiresActiveAnswerWithoutValidity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		direct  directAnswer
		outcome string
	}{
		{directAnswer{status: 401}, "broker_unreachable"}, {directAnswer{status: 429}, "broker_unreachable"},
		{directAnswer{status: 503}, "broker_unreachable"}, {directAnswer{}, "broker_unreachable"},
		{directAnswer{status: 200}, "broker_unreachable"}, {directAnswer{status: 200, active: true, validFor: true}, "broker_unreachable"},
		{directAnswer{status: 200, active: true}, "verified"},
	} {
		if baselineRefused(row.direct, row.outcome) {
			t.Errorf("baseline answer %+v with holder outcome %q accepted as missing-validity witness", row.direct, row.outcome)
		}
	}
	if !baselineRefused(directAnswer{status: 200, active: true}, "broker_unreachable") {
		t.Fatal("active answer without validity did not establish refusal")
	}
}

func TestTheExhaustedRowPassesOnlyOnARanOutAnswerThatCarriedValidity(t *testing.T) {
	t.Parallel()
	ranOut := fmt.Errorf("%w: %s", ciphertoken.ErrBrokerUnreachable, ranOutText)
	otherCause := fmt.Errorf("%w: the introspection's context ended", ciphertoken.ErrBrokerUnreachable)
	unwrapped := errors.New(ranOutText)
	carried := flight{active: true, validFor: 8 * time.Second, hasValid: true}
	bare := flight{active: true}
	inactive := flight{validFor: 8 * time.Second, hasValid: true}
	for _, row := range []struct {
		name    string
		flights []flight
		errs    []error
		passed  bool
	}{
		{"a ran-out refusal of each request after an answer that carried valid_for", []flight{carried}, []error{ranOut, ranOut, ranOut, ranOut}, true},
		{"an answer with no valid_for, refused for another cause", []flight{bare}, []error{otherCause, otherCause, otherCause, otherCause}, false},
		{"an answer with no valid_for, each request refused as run out", []flight{bare}, []error{ranOut, ranOut, ranOut, ranOut}, false},
		{"an answer that carried valid_for, refused for another cause", []flight{carried}, []error{otherCause, otherCause, otherCause, otherCause}, false},
		{"three ran-out refusals of four", []flight{carried}, []error{ranOut, ranOut, ranOut, nil}, false},
		{"two introspections, each request refused as run out", []flight{carried, carried}, []error{ranOut, ranOut, ranOut, ranOut}, false},
		{"an inactive answer, each request refused as run out", []flight{inactive}, []error{ranOut, ranOut, ranOut, ranOut}, false},
		{"ran-out text on refusals that are not the broker unreachable", []flight{carried}, []error{unwrapped, unwrapped, unwrapped, unwrapped}, false},
	} {
		if got := exhaustedOf(row.flights, row.errs).passed(len(row.errs)); got != row.passed {
			t.Errorf("%s: the exhausted row passed = %t, want %t", row.name, got, row.passed)
		}
	}
}

func TestBucketControlsRequireSuccessStatuses(t *testing.T) {
	t.Parallel()
	for _, statuses := range [][3]int{{401, 200, 302}, {200, 403, 302}, {200, 404, 302}, {200, 200, 404}, {200, 200, 429}} {
		if approvalControlsAnswered(statuses[0], statuses[1], statuses[2]) {
			t.Errorf("failed control statuses %v accepted", statuses)
		}
	}
	if !approvalControlsAnswered(200, 200, 302) {
		t.Fatal("successful controls refused")
	}
}

// TestDrainOverBoundCountsEach200AtItsArrival holds tokens.bucket.bounded's arithmetic at its
// edge, with a burst of 4 and a rate of 2 a second: by the i-th 200 at a_i, at most 4 + 2*a_i.
// Arrivals in any order answer as they do sorted.
func TestDrainOverBoundCountsEach200AtItsArrival(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	for _, row := range []struct {
		name     string
		arrivals []time.Duration
		worst    float64
		index    int
		at       time.Duration
		within   bool
	}{
		{"no arrivals", nil, 0, 0, 0, false},
		{"one at 500 ms", []time.Duration{500 * ms}, -4, 1, 500 * ms, true},
		{"four at 0", []time.Duration{0, 0, 0, 0}, 0, 4, 0, true},
		{"five at 0", []time.Duration{0, 0, 0, 0, 0}, 1, 5, 0, false},
		{"four at 0 and one at 500 ms", []time.Duration{0, 0, 0, 0, 500 * ms}, 0, 4, 0, true},
		{"four at 0 and one at 400 ms", []time.Duration{0, 0, 0, 0, 400 * ms}, 0.2, 5, 400 * ms, false},
		{"one at 500 ms and four at 0", []time.Duration{500 * ms, 0, 0, 0, 0}, 0, 4, 0, true},
		{"one at 400 ms among four at 0", []time.Duration{0, 400 * ms, 0, 0, 0}, 0.2, 5, 400 * ms, false},
	} {
		worst, index, at, count := drainOverBound(row.arrivals, 4, 2)
		if math.Abs(worst-row.worst) > 1e-9 || index != row.index || at != row.at || count != len(row.arrivals) {
			t.Errorf("%s: worst excess %g at 200 number %d, %v in, of %d; want %g at %d, %v in, of %d",
				row.name, worst, index, at, count, row.worst, row.index, row.at, len(row.arrivals))
		}
		if within := count > 0 && worst <= 0; within != row.within {
			t.Errorf("%s: within the bound with at least one 200 %t, want %t", row.name, within, row.within)
		}
	}
}

func TestLastAdmissionReportNamesNoTimeForASampleNeverAdmitted(t *testing.T) {
	t.Parallel()
	sent := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	at := func(ms int, admitted bool) decision {
		decided := sent.Add(time.Duration(ms) * time.Millisecond)
		return decision{started: decided.Add(-50 * time.Millisecond), decided: decided, admitted: admitted}
	}
	for _, row := range []struct {
		name     string
		seen     []decision
		found    bool
		contains string
		value    any
	}{
		{"a sample never admitted", []decision{at(-2000, false), at(100, false), at(7900, false)}, false, "never admitted", nil},
		{"an admission 7.9 s after the send", []decision{at(-2000, true), at(7900, true), at(8000, false)}, true, "7.900 s after the send", 7.9},
	} {
		last, found := (&prober{seen: row.seen}).lastAdmission()
		if found != row.found {
			t.Fatalf("%s: lastAdmission found %t, want %t", row.name, found, row.found)
		}
		words, value := lastAdmissionReport(last, found, sent)
		if !strings.Contains(words, row.contains) {
			t.Errorf("%s: words %q, want them to contain %q", row.name, words, row.contains)
		}
		if !found && strings.ContainsAny(words, "0123456789") {
			t.Errorf("%s: words %q name a number, want none", row.name, words)
		}
		if value != row.value {
			t.Errorf("%s: detail value %#v, want %#v", row.name, value, row.value)
		}
	}
}

func TestApprovalRedirectErrorsContainNoCredentials(t *testing.T) {
	t.Parallel()
	for _, failAt := range []string{"authorization", "callback"} {
		t.Run(failAt, func(t *testing.T) {
			const code, state = "private-code-canary", "private-state-canary"
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/approve/record":
					w.Header().Set("Location", server.URL+"/authorization?state="+state)
					w.WriteHeader(http.StatusFound)
				case "/authorization":
					if failAt != "authorization" {
						w.Header().Set("Location", server.URL+"/callback?code="+code+"&state="+state)
						w.WriteHeader(http.StatusFound)
						return
					}
					fallthrough
				default:
					conn, _, _ := w.(http.Hijacker).Hijack()
					conn.Close()
				}
			}))
			defer server.Close()
			b := newBroker(brokerRole{URL: server.URL})
			err := b.approveOnPage(context.Background(), "record")
			if err == nil {
				t.Fatal("transport failure did not return an error")
			}
			if want := "the sign-in's " + failAt; !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("the error does not start with %q, so another request failed: %v", want, err)
			}
			path := filepath.Join(t.TempDir(), "rows.jsonl")
			rep, errOpen := newReport("airlock", "", path)
			if errOpen != nil {
				t.Fatal(errOpen)
			}
			observation := errText(err)
			rep.add("airlock.mint.approved-release", false, "approval succeeds", observation, nil)
			rep.close()
			data, errRead := os.ReadFile(path)
			if errRead != nil {
				t.Fatal(errRead)
			}
			for _, secret := range []string{code, state, "code=", "state="} {
				if strings.Contains(observation, secret) || strings.Contains(string(data), secret) {
					t.Errorf("%s error or summary exposes credential query: %q", failAt, observation)
				}
			}
		})
	}
}

func TestProductionMonitoringFollowsEveryPage(t *testing.T) {
	t.Parallel()
	wants := []struct{ metricType, kind string }{
		{"prometheus.googleapis.com/broker_airlock_carried_calls/gauge", "GAUGE"},
		{"prometheus.googleapis.com/broker_airlock_carried_grants/gauge", "GAUGE"},
		{"prometheus.googleapis.com/broker_airlock_value_entries/gauge", "GAUGE"},
		{"prometheus.googleapis.com/broker_airlock_github_calls_total/counter", "CUMULATIVE"},
	}
	if len(productionMetrics) != len(wants) {
		t.Fatalf("production mode reads %d metrics, want the %d named here", len(productionMetrics), len(wants))
	}
	const filter = `resource.type="prometheus_target"`
	for i, want := range wants {
		t.Run(strings.Split(want.metricType, "/")[1], func(t *testing.T) {
			pages := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pages++
				if r.Header.Get("Authorization") != "" {
					t.Error("stand-in received a credential")
				}
				if r.URL.Path != "/v3/projects/test/timeSeries" {
					t.Errorf("read %s, want the project's timeSeries", r.URL.Path)
				}
				if got := r.URL.Query().Get("filter"); got != `metric.type="`+want.metricType+`" AND (`+filter+`)` {
					t.Errorf("filter %q, want the typed metric %s", got, want.metricType)
				}
				if r.URL.Query().Get("pageToken") == "" {
					fmt.Fprint(w, `{"nextPageToken":"second"}`)
					return
				}
				fmt.Fprintf(w, `{"timeSeries":[{"metric":{"type":%q},"metricKind":%q,"points":[{"interval":{"endTime":"2026-12-01T12:00:00Z"},"value":{"int64Value":"7"}}]}]}`, want.metricType, want.kind)
			}))
			defer server.Close()
			m, err := newProductionMonitoring(context.Background(), productionInputs{monitoring: server.URL, project: "test", filter: filter})
			if err != nil {
				t.Fatal(err)
			}
			defer m.client.CloseIdleConnections()
			got, err := m.read(context.Background(), i)
			if err != nil || got.points != 1 || pages != 2 || got.pages != 2 {
				t.Fatalf("read %+v after %d pages: %v", got, pages, err)
			}
		})
	}
}

func TestProductionRequiresEveryInput(t *testing.T) {
	for _, absent := range productionRequired {
		t.Run(absent, func(t *testing.T) {
			for _, name := range productionRequired {
				t.Setenv(name, "present")
			}
			t.Setenv(absent, "")
			_, err := productionEnvironment()
			if err == nil || !strings.Contains(err.Error(), absent) {
				t.Fatalf("missing %s: %v", absent, err)
			}
		})
	}
}

// TestProductionRequiresTheProxysPort refuses, at the input check and with exit 2, a
// CIPHER_CHECK_PROXY_URL that names no port: the probe dials the proxy at the address the URL
// names, as written.
func TestProductionRequiresTheProxysPort(t *testing.T) {
	for _, row := range []struct {
		proxy   string
		refused bool
	}{
		{"http://proxy.example", true}, {"http://proxy.example:", true}, {"http://proxy.example/", true},
		{"http://proxy.example:3128", false}, {"http://127.0.0.1:8080/", false}, {"http://[::1]:8080", false},
	} {
		for name, value := range map[string]string{
			"CIPHER_CHECK_API_URL": "https://broker.example", "CIPHER_CHECK_PROXY_URL": row.proxy,
			"CIPHER_CHECK_SESSION_DIR": t.TempDir(), "CIPHER_CHECK_SECRET": "GITHUB_READ",
			"CIPHER_MONITORING_PROJECT": "test", "CIPHER_MONITORING_FILTER": `resource.type="prometheus_target"`,
			"CIPHER_MONITORING_API_URL": "", "CIPHER_CHECK_GITHUB_HOST": "", "CIPHER_CHECK_GITHUB_PATH": "",
		} {
			t.Setenv(name, value)
		}
		p, err := productionEnvironment()
		if !row.refused {
			if err != nil || p.proxy != row.proxy {
				t.Errorf("proxy %s refused: %v", row.proxy, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "CIPHER_CHECK_PROXY_URL") {
			t.Errorf("proxy %s with no port accepted at the input check: %v", row.proxy, err)
			continue
		}
		summary := filepath.Join(t.TempDir(), "production.jsonl")
		if exit := run([]string{"production", "--dir", t.TempDir(), "--summary", summary}); exit != 2 {
			t.Errorf("proxy %s with no port: exit %d, want 2", row.proxy, exit)
		}
		if _, err := os.Stat(summary); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("proxy %s with no port: the refusal wrote a summary (%v)", row.proxy, err)
		}
	}
}

// Keep the wire shape in this check explicit; no credentials are reported from an answer body.
func TestDirectAnswerReadsValidityPresence(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"active":true}`, `{"active":true,"valid_for":null}`, `{"active":true,"valid_for":8}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
		got, err := readDirect(context.Background(), newBroker(brokerRole{URL: server.URL}), "token", "account")
		server.Close()
		var raw map[string]json.RawMessage
		json.Unmarshal([]byte(body), &raw)
		_, named := raw["valid_for"]
		if err != nil || got.validFor != named || got.activeWithoutValidity() != !named {
			t.Fatalf("validity presence read incorrectly: %+v, %v", got, err)
		}
	}
}

func TestBucketDrainContinuesDuringControls(t *testing.T) {
	// Not parallel: it changes the broker package's process-wide default to prove the probe's
	// acceptance threshold does not follow that configuration.
	configured := api.DefaultIntrospectionLimit
	api.DefaultIntrospectionLimit.Burst = 64
	t.Cleanup(func() { api.DefaultIntrospectionLimit = configured })
	var reads atomic.Int64
	var flowing atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth/device_authorization":
			fmt.Fprint(w, `{"device_code":"test-device","user_code":"BCDF-GHJK"}`)
		case "/v1/oauth/introspect":
			reads.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			before := reads.Load()
			until(r.Context(), 100*time.Millisecond, time.Millisecond, func() bool { return reads.Load() > before })
			if reads.Load() > before {
				flowing.Add(1)
			}
			switch {
			case r.URL.Path == "/v1/pending" && r.URL.Query().Get("approver") == "":
				w.WriteHeader(http.StatusBadRequest)
			case strings.HasPrefix(r.URL.Path, "/approve/"):
				w.WriteHeader(http.StatusFound)
			default:
				w.WriteHeader(http.StatusOK)
			}
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "rows.jsonl")
	rep, err := newReport("tokens", "", path)
	if err != nil {
		t.Fatal(err)
	}
	w := &tokensWorld{candidate: newBroker(brokerRole{URL: server.URL}), rep: rep}
	w.bucketRows(context.Background())
	rep.close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var result row
		if err := json.Unmarshal([]byte(line), &result); err != nil {
			t.Fatal(err)
		}
		if result.Row == "tokens.bucket.drained" && (result.Pass || result.Detail["burst"] != float64(22400)) {
			t.Errorf("drain threshold followed broker configuration: pass %t, burst %v; want failure against literal 22400", result.Pass, result.Detail["burst"])
		}
	}
	if flowing.Load() != 4 {
		t.Fatalf("drain continued during %d of 4 control requests, want every control", flowing.Load())
	}
}

// TestCorruptSignatureKeepsTheClaimsAndBreaksTheSignature holds the edge rows' corruption to the
// shared table's "bad signature" row: the first bit of the signature flipped and nothing else, so
// the gate's compact parse still reads the object's login_hint and jti while full verification
// refuses it.
func TestCorruptSignatureKeepsTheClaimsAndBreaksTheSignature(t *testing.T) {
	t.Parallel()
	const audience, hint = "http://edge.broker.example", "ada@example.com"
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	form, err := deviceForm(key, audience, hint, edgeHost)
	if err != nil {
		t.Fatal(err)
	}
	compact := form.Get("request")
	corrupted, err := corruptSignature(compact)
	if err != nil {
		t.Fatal(err)
	}
	was, now := strings.Split(compact, "."), strings.Split(corrupted, ".")
	if len(now) != 3 || now[0] != was[0] || now[1] != was[1] {
		t.Fatal("the corruption changed the protected header or the payload")
	}
	signed, errSigned := base64.RawURLEncoding.DecodeString(was[2])
	flipped, errFlipped := base64.RawURLEncoding.DecodeString(now[2])
	if errSigned != nil || errFlipped != nil || len(flipped) != len(signed) || flipped[0] != signed[0]^0x80 || !bytes.Equal(flipped[1:], signed[1:]) {
		t.Fatal("the corruption is not the signature's first bit flipped alone")
	}
	if back, err := corruptSignature(corrupted); err != nil || back != compact {
		t.Fatalf("flipping the bit again = %v, want the signed object back", err)
	}
	if jti := proofJTI(corrupted); jti == "" || jti != proofJTI(compact) {
		t.Fatal("the corrupted object does not carry the signed object's jti")
	}
	if got := record.ClaimedLoginHint(corrupted); got != hint {
		t.Fatalf("the gate's compact parse reads %q from the corrupted object, want %q", got, hint)
	}
	if _, err := record.VerifyRequestObject(compact, audience, time.Minute, time.Now()); err != nil {
		t.Fatalf("the signed control does not verify: %v", err)
	}
	if _, err := record.VerifyRequestObject(corrupted, audience, time.Minute, time.Now()); !errors.Is(err, record.ErrRequestInvalid) || !strings.Contains(err.Error(), "signature does not verify") {
		t.Fatalf("full verification of the corrupted object = %v, want ErrRequestInvalid naming the signature", err)
	}
	again, err := deviceForm(key, audience, hint, edgeHost)
	if err != nil || proofJTI(again.Get("request")) == proofJTI(compact) {
		t.Fatalf("two request objects share a jti: %v", err)
	}
	for _, input := range []string{"", "a.b", "a.b.c.d", "a.b.", "a.b.!!!"} {
		if _, err := corruptSignature(input); err == nil {
			t.Errorf("corruptSignature(%q) answered no error", input)
		}
	}
}

func TestEdgeRowPredicates(t *testing.T) {
	t.Parallel()
	if got := edgeForwardedFor("203.0.113.21"); got != "203.0.113.21, 10.0.0.1" {
		t.Fatalf("X-Forwarded-For %q, want the client second-to-last", got)
	}
	const page = "http://dispatch.edge.broker.example/credentials/machine"
	answerOf := func(status int, body string) answer {
		return answer{status: status, body: []byte(body), parsed: &parsedBody{}}
	}
	for name, row := range map[string]struct {
		got                       answer
		workspace, forged, opened bool
	}{
		"the gate's Workspace refusal":           {answerOf(400, `{"error":"invalid_request","code":"EDGE_WORKSPACE_LOGIN"}`), true, false, false},
		"full verification's refusal":            {answerOf(400, `{"error":"invalid_request","code":"REQUEST_INVALID","error_description":"REQUEST_INVALID: request object invalid: signature does not verify"}`), false, true, false},
		"a device authorization":                 {answerOf(200, `{"device_code":"d","user_code":"BCDF-GHJK","verification_uri":"`+page+`"}`), false, false, true},
		"429 RATE_LIMITED":                       {answerOf(429, `{"error":"invalid_request","code":"RATE_LIMITED"}`), false, false, false},
		"the Workspace code on 403":              {answerOf(403, `{"error":"invalid_request","code":"EDGE_WORKSPACE_LOGIN"}`), false, false, false},
		"the Workspace code under another error": {answerOf(400, `{"error":"access_denied","code":"EDGE_WORKSPACE_LOGIN"}`), false, false, false},
		"the form gate's REQUEST_INVALID":        {answerOf(400, `{"error":"invalid_request","code":"REQUEST_INVALID","error_description":"REQUEST_INVALID: no X-Forwarded-For line"}`), false, false, false},
		"200 without a device code":              {answerOf(200, `{"user_code":"BCDF-GHJK","verification_uri":"`+page+`"}`), false, false, false},
		"200 with a user code of another shape":  {answerOf(200, `{"device_code":"d","user_code":"bcdf-ghjk","verification_uri":"`+page+`"}`), false, false, false},
		"200 naming the API's page":              {answerOf(200, `{"device_code":"d","user_code":"BCDF-GHJK","verification_uri":"http://127.0.0.1/credentials/machine"}`), false, false, false},
		"no answer":                              {answer{}, false, false, false},
	} {
		if got := edgeWorkspaceRefused(row.got); got != row.workspace {
			t.Errorf("%s: read as the Workspace refusal %t, want %t", name, got, row.workspace)
		}
		if got := edgeForgedRefused(row.got); got != row.forged {
			t.Errorf("%s: read as full verification's refusal %t, want %t", name, got, row.forged)
		}
		if got := edgeAuthorized(row.got, page); got != row.opened {
			t.Errorf("%s: read as a device authorization %t, want %t", name, got, row.opened)
		}
	}
	if edgeAuthorized(answerOf(200, `{"device_code":"d","user_code":"BCDF-GHJK"}`), "") {
		t.Error("a 200 naming no page passed for a broker with no edge page")
	}

	before := map[string]tableState{"audit": {}, "credential_requests": {rows: 2, digest: "a"}, servingTable: {rows: 1}}
	if changed := changedTables(before, maps.Clone(before)); len(changed) != 0 {
		t.Errorf("an unchanged snapshot read as changed: %v", changed)
	}
	after := maps.Clone(before)
	delete(after, "audit")
	after["credential_requests"] = tableState{rows: 2, digest: "b"}
	after["oauth_device_codes"] = tableState{rows: 1, digest: "c"}
	want := []string{"audit (0 rows -> absent)", "credential_requests (2 rows, md5 a -> 2 rows, md5 b)", "oauth_device_codes (absent -> 1 rows, md5 c)"}
	if changed := changedTables(before, after); !slices.Equal(changed, want) {
		t.Errorf("changed tables %q, want %q", changed, want)
	}
	if got := (edgeTrial{before: before, after: after}).rose("oauth_device_codes"); got != 1 {
		t.Errorf("oauth_device_codes rose by %d, want 1", got)
	}
}

func TestBrokerReadsItsEdgeFromBrokersJSON(t *testing.T) {
	t.Parallel()
	var stack stackFile
	if err := json.Unmarshal([]byte(`{"brokers": {
		"candidate": {"url": "http://127.0.0.1:1", "edge": "http://127.0.0.1:2/", "edge_url": "http://edge.broker.example",
			"edge_machine_login_url": "http://dispatch.edge.broker.example/credentials/machine"},
		"baseline": {"url": "http://127.0.0.1:3", "edge": "", "edge_url": "", "edge_machine_login_url": ""}}}`), &stack); err != nil {
		t.Fatal(err)
	}
	candidate, baseline := newBroker(stack.Brokers["candidate"]), newBroker(stack.Brokers["baseline"])
	if candidate.edge != "http://127.0.0.1:2" || candidate.edgeURL != "http://edge.broker.example" ||
		candidate.edgeLoginURL != "http://dispatch.edge.broker.example/credentials/machine" {
		t.Fatalf("the candidate's edge read as %q %q %q", candidate.edge, candidate.edgeURL, candidate.edgeLoginURL)
	}
	if baseline.edge != "" {
		t.Fatalf("the baseline read an edge %q", baseline.edge)
	}
	if _, err := baseline.edgeDeviceAuthorization(context.Background(), edgeOutsideClient, nil); err == nil {
		t.Fatal("a broker with no edge sent to one")
	}
}

// edgeStand is a stand-in for the broker's edge device route as the edge rows meet it. Its gate
// reads the client from X-Forwarded-For and refuses a Workspace hint (record.ClaimedLoginHint)
// before the client's bucket of edgeBurst is spent; its handler verifies the request object in
// full (record.VerifyRequestObject) before it records a credential request and a device code. A
// control makes it that control's broker: edge-gate-verify reads the hint only of an object that
// verifies, and edge-trust-hint opens a device authorization for any hint without verifying the
// object. It notes each request the rows should never send: not the load balancer's form, or a
// jti sent before.
type edgeStand struct {
	control, audience, page string

	mu              sync.Mutex
	spent           map[string]int
	jtis            map[string]bool
	requests, codes int64
	faults          []string
}

func (s *edgeStand) serve(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, body map[string]string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	refuse := func(status int, code, words string) {
		reply(status, map[string]string{"error": "invalid_request", "code": code, "error_description": code + ": " + words})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ", ")
	if r.Method != http.MethodPost || r.URL.Path != deviceAuthorizationPath || len(hops) != 2 || hops[1] != edgeBalancer || r.ParseForm() != nil {
		s.faults = append(s.faults, fmt.Sprintf("%s %s from %q", r.Method, r.URL.Path, r.Header.Get("X-Forwarded-For")))
		refuse(http.StatusBadRequest, "REQUEST_INVALID", "not the edge's form")
		return
	}
	compact := r.PostForm.Get("request")
	if jti := proofJTI(compact); jti == "" || s.jtis[jti] {
		s.faults = append(s.faults, "a request object with no jti or a jti sent before")
	} else {
		s.jtis[jti] = true
	}
	_, invalid := record.VerifyRequestObject(compact, s.audience, time.Minute, time.Now())
	hint := record.CanonicalLogin(record.ClaimedLoginHint(compact))
	if s.control == controlEdgeGateVerify && invalid != nil {
		hint = ""
	}
	if strings.HasSuffix(hint, "@example.com") {
		refuse(http.StatusBadRequest, "EDGE_WORKSPACE_LOGIN", "a person of the Workspace")
		return
	}
	s.spent[hops[0]]++
	if s.spent[hops[0]] > edgeBurst {
		refuse(http.StatusTooManyRequests, "RATE_LIMITED", "too many requests")
		return
	}
	if s.control != controlEdgeTrustHint || hint == "" {
		if invalid != nil {
			refuse(http.StatusBadRequest, "REQUEST_INVALID", invalid.Error())
			return
		}
		s.requests++
	}
	s.codes++
	reply(http.StatusOK, map[string]string{"device_code": randomText(8), "user_code": "BCDF-GHJK", "verification_uri": s.page})
}

func (s *edgeStand) snapshot(context.Context) (map[string]tableState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]tableState{
		"credential_requests": {rows: s.requests, digest: fmt.Sprint(s.requests)},
		"oauth_device_codes":  {rows: s.codes, digest: fmt.Sprint(s.codes)},
		servingTable:          {rows: 1},
	}, nil
}

// TestEdgeRowsFailEachControl drives the four edge rows against a stand-in edge: all pass on the
// edge as it is, a gate that verifies the signature fails the corrupted-signature Workspace row
// (and the burst after it, whose bucket that row spent), and a handler that trusts the gate's
// hint fails the forged-hint row (and the valid outside row, which then records no credential
// request).
func TestEdgeRowsFailEachControl(t *testing.T) {
	t.Parallel()
	const audience, page = "http://edge.broker.example", "http://dispatch.edge.broker.example/credentials/machine"
	rows := []string{"tokens.edge.workspace-corrupt", "tokens.edge.workspace-valid", "tokens.edge.outside-forged", "tokens.edge.outside-valid"}
	for _, run := range []struct {
		name, control string
		failing       []string
	}{
		{"no control", controlNone, nil},
		{controlEdgeGateVerify, controlEdgeGateVerify, rows[:2]},
		{controlEdgeTrustHint, controlEdgeTrustHint, rows[2:]},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			stand := &edgeStand{control: run.control, audience: audience, page: page, spent: map[string]int{}, jtis: map[string]bool{}}
			server := httptest.NewServer(http.HandlerFunc(stand.serve))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "rows.jsonl")
			rep, err := newReport("tokens", run.control, path)
			if err != nil {
				t.Fatal(err)
			}
			w := &tokensWorld{rep: rep, snapshot: stand.snapshot,
				candidate: newBroker(brokerRole{URL: "http://127.0.0.1:1", Edge: server.URL, EdgeURL: audience, EdgeMachineLoginURL: page})}
			w.edgeRows(context.Background())
			rep.close()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			passed := map[string]bool{}
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				var result row
				if err := json.Unmarshal([]byte(line), &result); err != nil {
					t.Fatal(err)
				}
				passed[result.Row] = result.Pass
			}
			if len(passed) != len(rows) {
				t.Fatalf("the edge rows reported %v, want each of %v once", passed, rows)
			}
			for _, id := range rows {
				if want := !slices.Contains(run.failing, id); passed[id] != want {
					t.Errorf("%s passed %t, want %t", id, passed[id], want)
				}
			}
			stand.mu.Lock()
			defer stand.mu.Unlock()
			if len(stand.faults) != 0 {
				t.Errorf("the rows sent requests the edge rows never send: %v", stand.faults)
			}
		})
	}
}

type probeRoundTripper func(*http.Request) (*http.Response, error)

func (f probeRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type observedRequestBody struct {
	io.ReadCloser
	reads int
}

func (b *observedRequestBody) Read(p []byte) (int, error) {
	b.reads++
	return b.ReadCloser.Read(p)
}

func TestBatchObservationsMatchTheRequestWithoutReadingItAgain(t *testing.T) {
	t.Parallel()
	tokens := []string{`first"token`, "second\\token", `first"token`}
	transport := newHolderTransport()
	transport.measure = newTransportMeasure()
	for _, token := range tokens {
		transport.track(token)
	}
	var observed []string
	transport.inject = func(got []string) fault {
		observed = slices.Clone(got)
		return noFault
	}
	held := transport.hold(func(got []string) bool { return slices.Equal(got, tokens) })
	close(held.release)
	var body *observedRequestBody
	transport.base = probeRoundTripper(func(r *http.Request) (*http.Response, error) {
		if body.reads != 0 {
			t.Errorf("the harness read its own batch request %d times before the underlying transport", body.reads)
		}
		var sent struct {
			Tokens []string `json:"tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(sent.Tokens, tokens) || !slices.Equal(observed, sent.Tokens) {
			t.Fatalf("request tokens %q, observed %q, want %q in order with duplicates", sent.Tokens, observed, tokens)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(`{"results":[{"answer":{"active":true,"valid_for":6}},{"answer":{"active":true,"valid_for":6}},{"answer":{"active":true,"valid_for":6}}]}`))}, nil
	})
	renewer := newRenewer("http://broker.example", "account", transport, tokens, newLedger())
	renewer.client.Transport = probeRoundTripper(func(r *http.Request) (*http.Response, error) {
		body = &observedRequestBody{ReadCloser: r.Body}
		r.Body = body
		return transport.RoundTrip(r)
	})
	out := renewer.renew(t.Context(), 0)
	if out.err != nil || out.live != 3 || out.positions != 3 {
		t.Fatalf("batch renewal = %+v, want three live positions", out)
	}
	select {
	case <-held.written:
	default:
		t.Error("the hold did not match the request's ordered tokens")
	}
	if len(transport.flights) != 3 {
		t.Fatalf("recorded %d flights, want each of three positions", len(transport.flights))
	}
	for i, token := range tokens {
		if transport.flights[i].token != tokenKey(token) {
			t.Errorf("flight %d records another token", i)
		}
	}
	if _, counts, _, _ := transport.measure.summary(); counts["6"] != 3 {
		t.Errorf("validity observations = %v, want three positions", counts)
	}
}

func TestBatchRenewalReportsTimeOutsideTheTransport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		transport := newHolderTransport()
		transport.inject = func([]string) fault {
			time.Sleep(30 * time.Millisecond)
			return noFault
		}
		transport.setDelay(40 * time.Millisecond)
		transport.base = probeRoundTripper(func(r *http.Request) (*http.Response, error) {
			time.Sleep(50 * time.Millisecond)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
				Body: io.NopCloser(strings.NewReader(`{"results":[{"answer":{"active":true,"valid_for":6}}]}`))}, nil
		})
		renewer := newRenewer("http://broker.example", "account", transport, []string{"one"}, newLedger())
		out := renewer.renew(t.Context(), 0)
		if out.err != nil || out.live != 1 {
			t.Fatalf("batch renewal = %+v, want one live position", out)
		}
		if out.beforeTransport != 30*time.Millisecond || out.roundTrip != 50*time.Millisecond || out.afterBody != 40*time.Millisecond {
			t.Errorf("timings: pre-transport %s, transport %s, post-body %s; want 30 ms, 50 ms, 40 ms",
				out.beforeTransport, out.roundTrip, out.afterBody)
		}
		if out.arrived.Sub(out.sent) != 120*time.Millisecond {
			t.Errorf("send to decoded answers = %s, want 120 ms", out.arrived.Sub(out.sent))
		}
		if until := renewer.ledger.kept["one"].until; !until.Equal(out.sent.Add(6 * time.Second)) {
			t.Errorf("answer deadline = %s after send, want 6 s", until.Sub(out.sent))
		}
	})
}

func TestBatchTransportRefusesMissingObservationTokens(t *testing.T) {
	t.Parallel()
	transport := newHolderTransport()
	transport.base = probeRoundTripper(func(*http.Request) (*http.Response, error) {
		t.Fatal("a batch without observation metadata reached the broker")
		return nil, nil
	})
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://broker.example"+batchPath, strings.NewReader(`{"tokens":["one"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transport.RoundTrip(request); err == nil {
		t.Error("a batch without observation metadata was not refused")
	}
}

func TestTheReportFailsAWarmUpWithARefusalAndRenewalsWithoutADelay(t *testing.T) {
	t.Parallel()
	const warmUp, renewals = "tenfold.warmup", "tenfold.normal.batch.renewals"
	for name, row := range map[string]struct {
		refused, notHeld int
		fails            string
	}{
		"every-check-admitted-and-seven-of-eight-answers-held": {refused: 0, notHeld: 1},
		"one-check-of-the-warm-up-refused":                     {refused: 1, notHeld: 0, fails: warmUp},
		"no-answer-held":                                       {refused: 0, notHeld: 8, fails: renewals},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "rows.jsonl")
			rep, err := newReport("tenfold", "", path)
			if err != nil {
				t.Fatal(err)
			}
			begins := time.Now()
			world := &tenfoldWorld{o: options{scalarCycle: 6 * time.Second}, rep: rep, unheldAt: map[string]int{"normal": 0}}
			for i := range world.verifiers {
				transport := newHolderTransport()
				transport.measure = newTransportMeasure()
				world.transports = append(world.transports, transport)
				if world.verifiers[i], err = newVerifier("http://broker.example", "account", transport, tenfoldValidation); err != nil {
					t.Fatal(err)
				}
			}
			for i, phase := range []string{"warm-up", "normal", "failover"} {
				world.stats = append(world.stats, &phaseStats{name: phase, start: begins.Add(time.Duration(i) * checkSteady), end: begins.Add(time.Duration(i+1) * checkSteady)})
			}
			world.stats[0].offered.Store(checkPopulation)
			world.stats[0].succeeded.Store(int64(checkPopulation - row.refused))
			for i := range 32 {
				held := i%4 == 3
				world.calls = append(world.calls, renewalCall{phase: 1, heldBelow: held, renewOutcome: renewOutcome{
					sent: world.stats[1].start.Add(time.Second), status: http.StatusOK, positions: checkPopulation / 2, live: checkPopulation / 2,
					holdPassed: held && i/4 < row.notHeld}})
			}
			world.report(map[string][2]map[int]int{}, 0, 0, make([][2]*sample, 2), 0, 0, 0, 0, 0, nil)
			rep.close()
			written, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			passes := map[string]bool{}
			for line := range strings.Lines(string(written)) {
				var got struct {
					Row  string `json:"row"`
					Pass bool   `json:"pass"`
				}
				if err := json.Unmarshal([]byte(line), &got); err != nil {
					t.Fatal(err)
				}
				passes[got.Row] = got.Pass
			}
			for _, id := range []string{warmUp, renewals} {
				if pass, reported := passes[id]; !reported || pass != (id != row.fails) {
					t.Errorf("the row %s passes: %t (reported %t), want %t", id, pass, reported, id != row.fails)
				}
			}
		})
	}
}

func TestEachIntervalSchedulesTheValidationsThatTheReportAsksFor(t *testing.T) {
	for cycle, inAPhase := range map[time.Duration]int{8 * time.Second: 173600, 6 * time.Second: 231467} {
		if warm := scheduledBefore(cycle, cycle, checkPopulation); warm != checkPopulation {
			t.Errorf("a warm-up of %s schedules %d validations, want each of the %d tokens once", cycle, warm, checkPopulation)
		}
		for phase := range tenfoldPhases {
			begins := cycle + time.Duration(phase)*checkSteady
			if got := scheduledBefore(begins+checkSteady, cycle, checkPopulation) - scheduledBefore(begins, cycle, checkPopulation); got != inAPhase {
				t.Errorf("at one validation every %s the %s phase schedules %d, want %d", cycle, tenfoldPhases[phase], got, inAPhase)
			}
		}
	}
	for tokens, want := range map[int]float64{checkPopulation: 2712.5, 43400: 5425, 200: 25} {
		if rate := checkRate(defaultScalarCycle, tokens); rate != want {
			t.Errorf("a run of %d tokens that names no interval offers %g validations a second, want %g", tokens, rate, want)
		}
	}
}

func TestTheReportTakesAPhaseThatPlacesItsWholeScheduleAlone(t *testing.T) {
	const shortSteady = 56 * time.Second
	for _, cycle := range checkCycles {
		for _, tokens := range []int{checkPopulation, 43400, 200} {
			for phase := range tenfoldPhases {
				begins := cycle + time.Duration(phase)*checkSteady
				whole := scheduledBefore(begins+checkSteady, cycle, tokens) - scheduledBefore(begins, cycle, tokens)
				short := scheduledBefore(begins+shortSteady, cycle, tokens) - scheduledBefore(begins, cycle, tokens)
				for scheduled, want := range map[int]bool{whole: true, whole - 2: false, whole + 2: false, short: false} {
					if got := placesTheCheck(scheduled, cycle, tokens); got != want {
						t.Errorf("%d tokens, each every %s: %d validations in the %s phase pass: %t, want %t (the check asks for %g)",
							tokens, cycle, scheduled, tenfoldPhases[phase], got, want, checkValidations(cycle, tokens))
					}
				}
			}
		}
	}
}

func TestALossRowPassesOnlyWhenTheTokenEndsInTime(t *testing.T) {
	t.Parallel()
	at := time.Now()
	answers := func(from, until, passesUntil time.Duration, refusal string) []decision {
		var seen []decision
		for sent := from; sent <= until; sent += 100 * time.Millisecond {
			d := decision{started: at.Add(sent), decided: at.Add(sent + time.Millisecond), admitted: sent <= passesUntil}
			if !d.admitted {
				d.why = refusal
			}
			seen = append(seen, d)
		}
		return seen
	}
	const before, watched = -time.Second, lossWatched
	for name, row := range map[string]struct {
		seen []decision
		at   time.Time
		last time.Duration
		says string
	}{
		"in time":                {answers(before, watched, 9*time.Second, "401"), at, 9*time.Second + time.Millisecond, ""},
		"a request passes late":  {answers(before, watched, 10*time.Second, "401"), at, 10*time.Second + time.Millisecond, "later than"},
		"the token never ends":   {answers(before, watched, watched, "401"), at, watched + time.Millisecond, "later than"},
		"another refusal":        {answers(before, watched, 9*time.Second, "503"), at, 9*time.Second + time.Millisecond, "neither 200 nor 401"},
		"nothing passed before":  {answers(before, watched, before-time.Second, "401"), at, 0, "passed before the loss"},
		"the requests end early": {answers(before, 9*time.Second, 5*time.Second, "401"), at, 5*time.Second + time.Millisecond, "no request was sent"},
		"no loss":                {answers(before, watched, watched, "401"), time.Time{}, 0, "never committed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			last, wrong := lossJudged(row.seen, row.at)
			if last != row.last {
				t.Errorf("the last request passed %s after the loss, want %s", last, row.last)
			}
			if said := strings.Join(wrong, "; "); (row.says == "") != (said == "") || !strings.Contains(said, row.says) {
				t.Errorf("the row fails with %q, want words with %q", said, row.says)
			}
		})
	}
}

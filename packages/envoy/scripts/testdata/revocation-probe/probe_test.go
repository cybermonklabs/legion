package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/cipher/api"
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

func TestSocketWatchRecordsEarlyEnd(t *testing.T) {
	t.Parallel()
	cut := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		<-cut
		conn.Close()
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	watch := watchSocket(conn)
	close(cut)
	end := watch.await(time.Now().Add(time.Second))
	sent := time.Now()
	if !end.cut() || !end.at.Before(sent) {
		t.Fatalf("early end not observed before send: %s", end)
	}
	if endedOnTime(revocation{sent: sent, intended: sent}, end) {
		t.Fatal("early end passed the row")
	}
}

func TestBaselineRefusalRequiresActiveAnswerWithoutValidity(t *testing.T) {
	t.Parallel()
	for _, row := range []directAnswer{
		{status: 401}, {status: 429}, {status: 503}, {}, {status: 200}, {status: 200, active: true, validFor: true},
	} {
		if baselineRefused(row, "broker_unreachable") {
			t.Errorf("baseline answer %+v accepted as missing-validity witness", row)
		}
	}
	if !baselineRefused(directAnswer{status: 200, active: true}, "broker_unreachable") {
		t.Fatal("active answer without validity did not establish refusal")
	}
}

func TestBucketControlsRequireSuccessStatuses(t *testing.T) {
	t.Parallel()
	if introspectionBurst != 22400 {
		t.Fatalf("burst %d, want literal 22400", introspectionBurst)
	}
	for _, statuses := range [][3]int{{401, 200, 302}, {200, 403, 302}, {200, 404, 302}, {200, 200, 404}, {200, 200, 429}} {
		if approvalControlsAnswered(statuses[0], statuses[1], statuses[2]) {
			t.Errorf("failed control statuses %v accepted", statuses)
		}
	}
	if !approvalControlsAnswered(200, 200, 302) {
		t.Fatal("successful controls refused")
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
	for i, metric := range productionMetrics {
		t.Run(metric.name, func(t *testing.T) {
			pages := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pages++
				if r.Header.Get("Authorization") != "" {
					t.Error("stand-in received a credential")
				}
				if want := fmt.Sprintf("metric.type=%q AND (resource.type=\"prometheus_target\")", "prometheus.googleapis.com/"+metric.name+"/"+metric.suffix); r.URL.Query().Get("filter") != want {
					t.Error("incorrect typed metric filter")
				}
				if r.URL.Query().Get("pageToken") == "" {
					fmt.Fprint(w, `{"nextPageToken":"second"}`)
					return
				}
				fmt.Fprintf(w, `{"timeSeries":[{"metric":{"type":%q},"metricKind":%q,"points":[{"interval":{"endTime":"2026-12-01T12:00:00Z"},"value":{"int64Value":"7"}}]}]}`, "prometheus.googleapis.com/"+metric.name+"/"+metric.suffix, metric.kind)
			}))
			defer server.Close()
			m := &productionMonitoring{base: server.URL, project: "test", filter: `resource.type="prometheus_target"`, client: server.Client()}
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

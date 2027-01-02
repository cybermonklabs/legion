package startup

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

// If this test fails because it is brittle, delete it.
func TestStartingGate_Closed_Returns503(t *testing.T) {
	t.Parallel()
	handler := NewGate("v1", logging.NewWithWriter("test", io.Discard))

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest("GET", "/v1/roles/deploy", nil))

	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if body := rr.Body.String(); body != "{\"code\":\""+listenerwire.CodeServiceStarting+"\",\"error\":\"service starting\"}\n" {
		t.Fatalf("unexpected body: %q", body)
	}
}

func TestStartingGateLogsEachRefusedRequest(t *testing.T) {
	t.Parallel()
	var buf parttest.MarkedLog
	gate := NewGate("v1", logging.NewWithWriter("test", &buf))

	rr := httptest.NewRecorder()
	gate.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/messages/send", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed gate: status %d, want 503", rr.Code)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("one refused request logged %d lines, want 1:\n%s", len(lines), buf.String())
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("the refusal line is not JSON: %v\n%s", err, lines[0])
	}
	for field, want := range map[string]string{
		"msg":    "request refused while starting",
		"level":  "WARN",
		"gate":   "v1",
		"method": http.MethodPost,
		"path":   "/v1/messages/send",
	} {
		if record[field] != want {
			t.Fatalf("the refusal line's %s = %v, want %q: %s", field, record[field], want, lines[0])
		}
	}

	buf.Reset()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages/send", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	gate.Open(mux)
	rr = httptest.NewRecorder()
	gate.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/messages/send", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("open gate: status %d, want 200", rr.Code)
	}
	if buf.Len() != 0 {
		t.Fatalf("a request the open gate served logged:\n%s", buf.String())
	}
}

func TestFullMux_StartingState(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle("/v1/", NewGate("v1", logging.NewWithWriter("test", io.Discard)))

	for _, request := range []struct{ method, path, code, retryAfter string }{
		{http.MethodGet, "/v1/sessions", listenerwire.CodeRefilling, "5"},
		{http.MethodPost, "/v1/messages/send", listenerwire.CodeServiceStarting, ""},
		{http.MethodPost, "/v1/roles/set", listenerwire.CodeServiceStarting, ""},
		{http.MethodPut, "/v1/legion/agents", listenerwire.CodeServiceStarting, ""},
		{http.MethodGet, listenerwire.CheckWaitPath, listenerwire.CodeServiceStarting, ""},
	} {
		t.Run(request.method+" "+request.path+" answers "+request.code, func(t *testing.T) {
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, httptest.NewRequest(request.method, request.path, nil))
			var body listenerwire.APIError
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || rr.Code != http.StatusServiceUnavailable || body.Code != request.code {
				t.Fatalf("status %d body %q, want 503 with code %q", rr.Code, rr.Body, request.code)
			}
			if retryAfter := rr.Header().Get("Retry-After"); retryAfter != request.retryAfter {
				t.Fatalf("Retry-After = %q, want %q", retryAfter, request.retryAfter)
			}
		})
	}
}

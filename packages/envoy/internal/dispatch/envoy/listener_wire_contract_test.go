package envoy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/testcheckout"
)

// targetedDeliveryFixture is the targeted frame the contracts hold for every reader of a delivery
// frame (packages/contracts/fixtures), whose delivery.mode is btw.
const targetedDeliveryFixture = "packages/contracts/fixtures/dispatch-targeted-delivery.json"

// readTargetedDelivery is targetedDeliveryFixture's bytes.
func readTargetedDelivery(t *testing.T) []byte {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), targetedDeliveryFixture))
	if err != nil {
		t.Fatalf("read the targeted delivery fixture: %v", err)
	}
	return payload
}

// throughProxy serves the listener at server behind an HTTP server of the test's own, which hands
// see each request's body and the listener's answer before the client reads it, and answers that
// server's URL.
func throughProxy(t *testing.T, server *listenerservertest.Server, see func(r *http.Request, body string, answer *httptest.ResponseRecorder)) string {
	t.Helper()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse the listener's URL %s: %v", server.URL, err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request to %s: %v", r.URL.Path, err)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, r)
		see(r, string(body), recorder)
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	}))
	t.Cleanup(front.Close)
	return front.URL
}

// TestDispatchClientSendUsesListenerWireContract keeps Dispatch's client and the listener's real
// send route on the same JSON boundary. In particular, payload is an opaque JSON string on this
// HTTP API, rather than an embedded JSON value. Dispatch sends on its own identity to the real
// listener (listenerservertest), which names Dispatch's principal, the one caller whose send may
// carry source dispatch.
func TestDispatchClientSendUsesListenerWireContract(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	server.Register(t, "ses_target", "planner", "btw")

	wires := make(chan string, 1)
	listener := throughProxy(t, server, func(r *http.Request, body string, _ *httptest.ResponseRecorder) {
		if r.URL.Path == "/v1/messages/send" {
			wires <- body
		}
	})
	payload := string(readTargetedDelivery(t))

	result, err := New(listener, WithAccountTokenFile(server.AccountTokenFile(t))).Send(context.Background(), SendInput{
		TargetSession:  "ses_target",
		Message:        "Can this ship?",
		Payload:        json.RawMessage(payload),
		IdempotencyKey: "message-1:1",
		ExpectsReply:   "required",
	})
	if err != nil {
		t.Fatalf("Dispatch send through listener: %v", err)
	}
	if result.Recipient != "ses_target" || result.EnvelopeID == "" {
		t.Fatalf("send result = %#v, want listener envelope for ses_target", result)
	}
	wire := testwait.Receive(t, "the send Dispatch made", wires)
	var request struct {
		Payload      string  `json:"payload"`
		Urgency      *string `json:"urgency"`
		ExpectsReply string  `json:"expects_reply"`
	}
	if err := json.Unmarshal([]byte(wire), &request); err != nil {
		t.Fatalf("decode captured Dispatch wire request: %v", err)
	}
	if request.Payload != payload || request.Urgency != nil || request.ExpectsReply != "required" {
		t.Fatalf("captured Dispatch wire request = %s", wire)
	}
	t.Logf("targeted Dispatch send wire: %s", wire)
}

// TestDispatchClientSendFrameModeIsGuardedEndToEnd proves the listener's guard reads the mode from
// a real Dispatch client Send call, using the targeted-delivery fixture the wire-contract test uses
// (delivery.mode "btw"), through the real listener (listenerservertest), not a synthetic minimal
// payload, so the parsing is proven against production shape. Dispatch sends on its own identity
// to a listener that names its principal, so the refusal is the guard's and not the source's.
func TestDispatchClientSendFrameModeIsGuardedEndToEnd(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	server.Register(t, "ses_target", "planner", "aside")

	result, sendErr := New(server.URL, WithAccountTokenFile(server.AccountTokenFile(t))).Send(context.Background(), SendInput{
		TargetSession: "ses_target",
		Message:       "Can this ship?",
		Payload:       readTargetedDelivery(t),
	})
	if sendErr == nil {
		t.Fatalf("Dispatch send through listener = %#v, want a refusal: the fixture's mode is btw and ses_target only advertises aside", result)
	}
	if sendErr.Error() != "session ses_target (planner) does not advertise btw" {
		t.Fatalf("send error = %q, want the standard does-not-advertise shape", sendErr.Error())
	}
}

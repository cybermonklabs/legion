package storeaudit_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const auditHolder = "storeaudit-holder"

type listenerAPI struct {
	server  *httptest.Server
	claimed atomic.Bool
	taken   atomic.Int64
}

func newListenerAPI(t testing.TB) *listenerAPI {
	t.Helper()
	api := &listenerAPI{}
	answer := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("answer Dispatch's call of the listener: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/roles/"+auditRole, func(w http.ResponseWriter, _ *http.Request) {
		if !api.claimed.Load() {
			answer(w, http.StatusServiceUnavailable, map[string]string{"error": "the hub holds no role claims"})
			return
		}
		answer(w, http.StatusOK, listenerwire.RoleHolder{
			Role: auditRole, Holder: auditHolder, HolderState: session.Live, Capabilities: []string{"aside", "btw", "steer"},
		})
	})
	mux.HandleFunc("POST /v1/messages/send", func(w http.ResponseWriter, r *http.Request) {
		var sent listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent.TargetSession != auditHolder {
			t.Errorf("Dispatch sent to the session %q, %v; want %q", sent.TargetSession, err, auditHolder)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		api.taken.Add(1)
		answer(w, http.StatusOK, listenerwire.SendResponse{
			Envelope: listenerwire.Envelope{EventID: "storeaudit-envelope"}, Recipient: auditHolder, RecipientState: session.Live,
		})
	})
	api.server = httptest.NewServer(mux)
	t.Cleanup(api.server.Close)
	return api
}

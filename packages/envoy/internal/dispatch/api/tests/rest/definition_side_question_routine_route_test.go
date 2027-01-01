//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	routineSideQuestion       = "What is word 1?"
	routineSideQuestionWriter = "s1"
	routineSendRoute          = "/v1/messages/send/routine-v1"
	routineDeliveryHeader     = "Envoy-Routine-Delivery"
)

type strandedRoutineSideQuestion struct {
	rig    *testserver.RewriteRig
	id     string
	resume func()
}

func strandRoutineSideQuestion(t *testing.T, envoyURL string) strandedRoutineSideQuestion {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoyURL, ControllerDeliveryGate: true})
	testserver.CreateTestIssue(t, handler, "WORD", "An owed side question")
	document := testserver.CreateProjectDocument(t, handler, "WORD", "Glossary", "# Glossary\n\nA word.\n").ID
	id := testserver.SweepRig{T: t, Database: database}.StrandSideQuestions(document, 1, "10 seconds")[0]
	ctx := t.Context()
	return strandedRoutineSideQuestion{
		rig: &testserver.RewriteRig{T: t, Database: database},
		id:  id,
		resume: func() {
			t.Helper()
			if err := api.ServerResumeSideQuestionForTest(served, ctx, ctx, id); err != nil {
				t.Fatalf("resume the side question: %v", err)
			}
		},
	}
}

func (q strandedRoutineSideQuestion) requireOwed(t *testing.T, when string) {
	t.Helper()
	if stored := q.rig.StoredSideQuestion(q.id); !stored.Owed || !stored.Asks(routineSideQuestionWriter, routineSideQuestion) {
		t.Fatalf("%s: %v, want %s's side question %q still owed", when, stored, routineSideQuestionWriter, routineSideQuestion)
	}
}

func routineRouteListener(t *testing.T, delivered *atomic.Int32) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == routineSendRoute {
			w.Header().Set(routineDeliveryHeader, "1")
		}
		if r.Method != http.MethodPost || r.URL.Path != routineSendRoute {
			t.Errorf("the side question used %s %s, want POST %s", r.Method, r.URL.Path, routineSendRoute)
			core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		var send listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
			t.Errorf("decode the side question's send: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if send.Source != "dispatch" || send.TargetSession != routineSideQuestionWriter || send.Message != routineSideQuestion ||
			send.ControllerDelivery != contracts.ControllerDeliveryRoutine || !send.GuardAutomaticDelivery {
			t.Errorf("send = %+v, want the guarded routine Dispatch side question to %s", send, routineSideQuestionWriter)
		}
		delivered.Add(1)
		core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "ev-side-question", "recipient": routineSideQuestionWriter})
	})
}

func heldListenerPort(t *testing.T) (string, func(http.Handler)) {
	t.Helper()
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("make the socket that holds the listener's port: %v", err)
	}
	file := os.NewFile(uintptr(fd), "the listener's held port")
	t.Cleanup(func() { _ = file.Close() })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatalf("bind the listener's port: %v", err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatalf("read the listener's port: %v", err)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(name.(*syscall.SockaddrInet4).Port))
	return address, func(handler http.Handler) {
		t.Helper()
		if err := syscall.Listen(fd, 128); err != nil {
			t.Fatalf("listen on the listener's port: %v", err)
		}
		listener, err := net.FileListener(file)
		if err != nil {
			t.Fatalf("take the listener's port: %v", err)
		}
		server := httptest.NewUnstartedServer(handler)
		_ = server.Listener.Close()
		server.Listener = listener
		server.Start()
		t.Cleanup(server.Close)
	}
}

func TestASideQuestionStaysOwedWhenTheListenerLacksTheRoutineRoute(t *testing.T) {
	t.Parallel()
	var unguarded, refused atomic.Int32
	earlier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/publish"):
			unguarded.Add(1)
			core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "ev-unguarded", "recipient": routineSideQuestionWriter})
		default:
			refused.Add(1)
			core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		}
	}))
	t.Cleanup(earlier.Close)
	question := strandRoutineSideQuestion(t, earlier.URL)
	question.resume()
	if unguarded.Load() != 0 {
		t.Fatalf("the routine side question reached an earlier listener's send or publish route %d times, want none", unguarded.Load())
	}
	if refused.Load() != 1 {
		t.Fatalf("the earlier listener refused %d requests, want the one routine send", refused.Load())
	}
	question.requireOwed(t, "after an earlier listener's 404 on the routine route")
}

func TestASideQuestionStaysOwedWhileTheListenerRefusesConnections(t *testing.T) {
	t.Parallel()
	address, admit := heldListenerPort(t)
	question := strandRoutineSideQuestion(t, "http://"+address)
	question.resume()
	question.requireOwed(t, "while the listener refuses connections")
	var delivered atomic.Int32
	admit(routineRouteListener(t, &delivered))
	for range 2 {
		question.resume()
	}
	if delivered.Load() != 1 {
		t.Fatalf("the admitted listener took %d sends of the side question, want exactly one", delivered.Load())
	}
	if stored := question.rig.StoredSideQuestion(question.id); stored.Owed || !stored.Asks(routineSideQuestionWriter, routineSideQuestion) {
		t.Fatalf("after the admitted listener's send: %v, want the same writer and question with the debt settled", stored)
	}
}

func TestASideQuestionStaysOwedWhenAGatewayAnswersWithoutTheRoutineHeader(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			var answered atomic.Int32
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				answered.Add(1)
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(status)
				_, _ = w.Write([]byte("no healthy upstream"))
			}))
			t.Cleanup(gateway.Close)
			question := strandRoutineSideQuestion(t, gateway.URL)
			question.resume()
			if answered.Load() != 1 {
				t.Fatalf("the gateway answered %d requests, want the one routine send", answered.Load())
			}
			question.requireOwed(t, "after a gateway's "+strconv.Itoa(status)+" without the routine header")
		})
	}
	t.Run("control: a listener's uncoded 503 with the routine header settles the question unsent", func(t *testing.T) {
		t.Parallel()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(routineDeliveryHeader, "1")
			w.Header().Set("Retry-After", "1")
			core.WriteJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: "the listener is still starting"})
		}))
		t.Cleanup(listener.Close)
		question := strandRoutineSideQuestion(t, listener.URL)
		question.resume()
		if stored := question.rig.StoredSideQuestion(question.id); stored.Owed || !stored.Cleared() {
			t.Fatalf("after a listener's uncoded 503 with the routine header: %v, want the question and writer cleared", stored)
		}
	})
}

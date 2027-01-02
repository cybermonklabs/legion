package envoy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

const terminalClaim = "legion-infra-infra-1-implementer"

func terminalQuery() listenerwire.AnswerTerminalQuery {
	return listenerwire.AnswerTerminalQuery{
		Origin: listenerwire.AnswerOrigin{Recipient: "role:" + terminalClaim, Delivery: "delivery-1",
			Route: listenerwire.AnswerMessageReply, Origin: "7d0e5a5e-4b1c-4a43-9d34-1d2b3c4d5e6f"},
		Session: "s1", Principal: "person:ada@example.com", Attempt: 1, Claim: terminalClaim,
		Challenge: "AbCdEfGhIjKlMnOpQrStUv",
	}
}

func terminalResult(query listenerwire.AnswerTerminalQuery) listenerwire.AnswerTerminalResult {
	return listenerwire.AnswerTerminalResult{
		Status: http.StatusOK,
		Response: &listenerwire.AnswerTerminalResponse{
			Request: listenerwire.AnswerTerminalRequest{
				Subject: listenerwire.AnswerTerminalSubject{Assignment: "assignment-1", Revision: "7", Question: "question-1",
					Claim: query.Claim, Session: query.Session, Principal: query.Principal, Attempt: query.Attempt, Origin: query.Origin},
				Challenge: query.Challenge, Operation: listenerwire.AnswerTerminalRead,
			},
			ExitedWithoutRequest: true,
		},
		ClaimRevision: "7",
	}
}

type terminalStand struct {
	mu        sync.Mutex
	presented []string
	bodies    [][]byte
	status    int
	body      string
}

func (s *terminalStand) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != listenerwire.AnswerTerminalPath {
			t.Errorf("the read asked %s %s, want POST %s", r.Method, r.URL.RequestURI(), listenerwire.AnswerTerminalPath)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		var body bytes.Buffer
		_, _ = body.ReadFrom(r.Body)
		s.mu.Lock()
		s.presented = append(s.presented, r.Header.Get("Authorization"))
		s.bodies = append(s.bodies, body.Bytes())
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = w.Write([]byte(s.body))
	}
}

func (s *terminalStand) calls() ([]string, [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.presented...), append([][]byte(nil), s.bodies...)
}

// ReadAnswerTerminal POSTs the query on Dispatch's account token and returns the listener's 200 as
// it is, the daemon's own status in it (a 409 included), for the caller to judge. Every other
// answer wraps ErrUnavailable and returns no result. Faults caught: a client that reads the
// listener's 504 (no answer by the deadline) or a refusal as an answer, that takes another 2xx or
// an answer that does not decode as the listener's result, or that sends the query to another
// route or in another form; and a read that logs no line with its status.
func TestAnAnswerTerminalReadReturnsTheListenersAnswerAndRefusesEveryOther(t *testing.T) {
	t.Parallel()
	query := terminalQuery()
	answered := terminalResult(query)
	encoded, err := json.Marshal(answered)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		status int
		body   string
		want   *listenerwire.AnswerTerminalResult
	}{
		{name: "the daemon's answer", status: http.StatusOK, body: string(encoded), want: &answered},
		{name: "the daemon's 409, as the listener gave it", status: http.StatusOK, body: `{"status":409}`,
			want: &listenerwire.AnswerTerminalResult{Status: http.StatusConflict}},
		{name: "the listener's 504 at the deadline", status: http.StatusGatewayTimeout, body: `{"error":"the daemon did not answer"}`},
		{name: "a read that is not Dispatch's", status: http.StatusForbidden, body: `{"error":"only Dispatch reads answer terminal evidence"}`},
		{name: "an invalid query", status: http.StatusBadRequest, body: `{"error":"invalid query"}`},
		{name: "a 202", status: http.StatusAccepted, body: string(encoded)},
		{name: "a 200 that does not decode", status: http.StatusOK, body: `{"status":`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stand := &terminalStand{status: row.status, body: row.body}
			listener := httptest.NewServer(stand.serve(t))
			defer listener.Close()
			var logged bytes.Buffer
			client := New(listener.URL, sendIdentity(t), withLogger(slog.New(slog.NewJSONHandler(&logged, nil))))
			got, err := client.ReadAnswerTerminal(context.Background(), query)
			presented, bodies := stand.calls()
			if len(presented) != 1 || presented[0] != "Bearer "+testAccountToken {
				t.Fatalf("the read presented %q, want Dispatch's account token once", presented)
			}
			var sent listenerwire.AnswerTerminalQuery
			if err := json.Unmarshal(bodies[0], &sent); err != nil || sent != query {
				t.Fatalf("the read sent %s (%v), want the query %+v", bodies[0], err, query)
			}
			if !strings.Contains(logged.String(), `"msg":"dispatch: answer terminal evidence read"`) ||
				!strings.Contains(logged.String(), `"status":`+jsonInt(row.status)) {
				t.Errorf("the read logged %q, want one line naming the listener's status %d", logged.String(), row.status)
			}
			if row.want != nil {
				if err != nil || !reflect.DeepEqual(got, *row.want) {
					t.Fatalf("the listener's %d %s gave %+v, %v; want %+v", row.status, row.body, got, err, *row.want)
				}
				return
			}
			if !errors.Is(err, ErrUnavailable) || !reflect.DeepEqual(got, listenerwire.AnswerTerminalResult{}) {
				t.Fatalf("the listener's %d %s gave %+v, %v; want ErrUnavailable and no result", row.status, row.body, got, err)
			}
		})
	}
}

func jsonInt(n int) string {
	encoded, _ := json.Marshal(n)
	return string(encoded)
}

// A terminal read is made on Dispatch's own identity alone: a listener that refuses that identity
// on both tries gets no third try on the shared token, and a client that presents no identity makes
// no call. Faults caught: a read that falls back to the shared bearer, which any holder of that
// token could answer for the daemon, or that is made with no identity at all.
func TestAnAnswerTerminalReadIsMadeOnDispatchsIdentityAlone(t *testing.T) {
	t.Parallel()
	const shared = "sharedEnvoyToken0123"
	t.Run("a refused identity", func(t *testing.T) {
		t.Parallel()
		stand := &terminalStand{status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`}
		listener := httptest.NewServer(stand.serve(t))
		defer listener.Close()
		client := New(listener.URL, WithToken(shared), sendIdentity(t), withLogger(slog.New(slog.DiscardHandler)))
		_, err := client.ReadAnswerTerminal(context.Background(), terminalQuery())
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("a read the listener refused twice = %v, want ErrUnavailable", err)
		}
		presented, _ := stand.calls()
		if len(presented) != 2 {
			t.Fatalf("the read was made %d times (%q), want the two tries of Dispatch's identity", len(presented), presented)
		}
		for _, bearer := range presented {
			if bearer != "Bearer "+testAccountToken {
				t.Fatalf("the read presented %q, want Dispatch's account token on each try and never the shared token", presented)
			}
		}
	})
	t.Run("no identity", func(t *testing.T) {
		t.Parallel()
		stand := &terminalStand{status: http.StatusOK, body: `{"status":200}`}
		listener := httptest.NewServer(stand.serve(t))
		defer listener.Close()
		client := New(listener.URL, WithToken(shared), withLogger(slog.New(slog.DiscardHandler)))
		_, err := client.ReadAnswerTerminal(context.Background(), terminalQuery())
		if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrNoListenerIdentity) {
			t.Fatalf("a read with no identity = %v, want ErrUnavailable and ErrNoListenerIdentity", err)
		}
		if presented, _ := stand.calls(); len(presented) != 0 {
			t.Fatalf("a client with no identity made the read %d times (%q), want none", len(presented), presented)
		}
	})
}

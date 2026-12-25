package envoy

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

func reachAccount(t *testing.T) (Option, string) {
	t.Helper()
	token := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour))
	file := filepath.Join(t.TempDir(), "account-token")
	writeAccountToken(t, file, token)
	return WithAccountTokenFile(file), "Bearer " + token
}

func TestSessionReachDistinguishesProvedScopeFromMissingAndUnavailable(t *testing.T) {
	t.Parallel()
	identity, authorization := reachAccount(t)
	const proved = `{"session_id":"ses_a","projects":[],"roles":[],"revision":"proof-a","topics":[],"interest_revision":0}`
	for _, tc := range []struct {
		name string
		code int
		body string
		want error
	}{
		{"proved empty projects", 200, proved, nil},
		{"missing on a supporting listener", 404, `{"code":"dispatch_reach_not_found","error":"no session registration found"}`, ErrNotFound},
		{"old listener", 400, `{"error":"unknown registry view"}`, ErrUnavailable},
		{"routing error", 404, `{"error":"unknown route"}`, ErrUnavailable},
		{"outage", 503, `{"error":"record unreadable"}`, ErrUnavailable},
		{"different recipient", 200, `{"session_id":"ses_b","projects":[],"roles":[],"revision":"proof-a","topics":[],"interest_revision":0}`, ErrUnavailable},
		{"old success shape", 200, `{"session_id":"ses_a","roles":[]}`, ErrUnavailable},
		{"unknown projects", 200, `{"session_id":"ses_a","projects":null,"roles":[],"revision":"proof-a","topics":[],"interest_revision":0}`, ErrUnavailable},
		{"duplicate scope", 200, `{"session_id":"ses_a","projects":["PRIV"],"projects":[],"roles":[],"revision":"proof-a","topics":[],"interest_revision":0}`, ErrUnavailable},
		{"trailing value", 200, proved + ` {}`, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/registry/ses_a?view=dispatch_reach" || r.Header.Get("Authorization") != authorization {
					t.Errorf("reach request %s %s, wanted a registry GET on the Dispatch account", r.Method, r.URL.RequestURI())
				}
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := New(server.URL, identity, WithToken("loose"))
			got, err := client.SessionReach(t.Context(), "ses_a")
			if !errors.Is(err, tc.want) || tc.want != ErrNotFound && errors.Is(err, ErrNotFound) {
				t.Fatalf("reach returned %+v, %v; wanted %v", got, err, tc.want)
			}
			if tc.want == nil && (got.SessionID != "ses_a" || got.Revision != "proof-a" || got.Projects == nil || len(got.Projects) != 0 || got.Topics == nil) {
				t.Fatalf("explicit empty scope was lost: %+v", got)
			}
		})
	}
}

func TestSessionUnsubscribeRequiresDispatchIdentityAndMatchingReceipt(t *testing.T) {
	t.Parallel()
	identity, authorization := reachAccount(t)
	request := listenerwire.GuardedUnsubscribeRequest{OperationID: 42, SessionID: "ses_a", Topics: []string{"notifications.example"}, ScopeRevision: "proof-a", InterestRevision: 23}
	for _, tc := range []struct {
		name string
		code int
		body string
		want error
	}{
		{"matching receipt", 200, `{"applied":true,"operation_id":42,"scope_revision":"proof-a"}`, nil},
		{"confirmed no match", 200, `{"applied":false,"operation_id":42,"scope_revision":"proof-a"}`, ErrNotFound},
		{"different operation", 200, `{"applied":true,"operation_id":43,"scope_revision":"proof-a"}`, ErrUnavailable},
		{"different proof", 200, `{"applied":false,"operation_id":42,"scope_revision":"proof-b"}`, ErrUnavailable},
		{"older listener", 404, `{"error":"unknown route"}`, ErrUnavailable},
		{"store outage", 503, `{"error":"operation unanswered"}`, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/dispatch/subscribers/unsubscribe" || r.Header.Get("Authorization") != authorization {
					t.Errorf("unsubscribe request %s %s, wanted a guarded POST on the Dispatch account", r.Method, r.URL.RequestURI())
				}
				var got listenerwire.GuardedUnsubscribeRequest
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got.OperationID != 42 || got.SessionID != "ses_a" || got.ScopeRevision != "proof-a" || got.InterestRevision != 23 || len(got.Topics) != 1 || got.Topics[0] != "notifications.example" {
					t.Errorf("guarded request = %+v, %v", got, err)
				}
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := New(server.URL, identity, WithToken("loose"))
			got, err := client.SessionUnsubscribe(t.Context(), request)
			if !errors.Is(err, tc.want) || tc.want == nil && !got.Applied {
				t.Fatalf("unsubscribe returned %+v, %v; wanted %v", got, err, tc.want)
			}
		})
	}
	loose := New("http://unused.example", WithToken("loose"))
	if _, err := loose.SessionUnsubscribe(t.Context(), request); !errors.Is(err, ErrNoListenerIdentity) {
		t.Fatalf("guarded unsubscribe without identity returned %v", err)
	}
	if _, err := loose.SessionReach(t.Context(), "ses_a"); !errors.Is(err, ErrNoListenerIdentity) {
		t.Fatalf("reach without identity returned %v", err)
	}
}

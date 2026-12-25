package envoy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionAccessNeverInfersCredentialFromARegistryAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		known      bool
		refused    bool
	}{
		{"receiving credential", `{"session_id":"recipient","registration":"current","credential":{"person":"alice@example.com","projects":["P"],"broker":true}}`, true, false},
		{"old registry metadata", `{"session_id":"recipient","projects":["P"],"principal":"alice@example.com"}`, false, false},
		{"known without receiver", `{"session_id":"recipient","credential":null}`, false, false},
		{"unbound credential", `{"session_id":"recipient","credential":{"person":"alice@example.com","projects":["P"],"broker":true}}`, false, true},
		{"wrong session", `{"session_id":"other","registration":"current","credential":{"person":"alice@example.com","projects":["P"],"broker":true}}`, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/registry/recipient" || r.URL.Query().Get("view") != listenerwire.SessionAccessView {
					t.Errorf("unexpected receiving read: %s", r.URL)
				}
				_, _ = w.Write([]byte(row.body))
			}))
			defer listener.Close()
			registration, err := New(listener.URL).SessionAccess(t.Context(), "recipient")
			if (err != nil) != row.refused {
				t.Fatalf("receiving credential read: %+v %v; refused=%t", registration, err, row.refused)
			}
			if row.known && (registration.Credential == nil || registration.Credential.Person != "alice@example.com") {
				t.Errorf("receiving credential: %+v", registration)
			}
			if !row.known && registration.Credential != nil {
				t.Errorf("unproved registry answer authorized a receiving credential: %+v", registration)
			}
		})
	}
}

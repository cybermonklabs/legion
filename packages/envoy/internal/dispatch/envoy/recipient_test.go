package envoy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionAccessNeverInfersCredentialFromARegistryAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		status     int
		known      bool
		refused    bool
	}{
		{"receiving credential", `{"session_id":"recipient","registration":"current","registered_at":37,"transcript_sources":{ "kind":"sessions", "sessions":["origin"] },"transcript_sources_at":37,"credential":{"person":"alice@example.com","projects":["P"],"broker":true,"session_use":{"number":0,"kind":"use","session":"recipient","principal":"original-principal","person":"Alice@Example.com","service":null,"held_for":"Original Holder","project_scope":"read-person","projects":[],"first_token_at":null}}}`, http.StatusOK, true, false},
		{"old registry metadata", `{"session_id":"recipient","projects":["P"],"principal":"alice@example.com"}`, http.StatusOK, false, false},
		{"known without receiver", `{"session_id":"recipient","credential":null}`, http.StatusOK, false, false},
		{"unbound credential", `{"session_id":"recipient","credential":{"person":"alice@example.com","projects":["P"],"broker":true}}`, http.StatusOK, false, true},
		{"wrong session", `{"session_id":"other","registration":"current","credential":{"person":"alice@example.com","projects":["P"],"broker":true}}`, http.StatusOK, false, true},
		{"a listener that does not know the view", `{"error":"view must be registration","field":"view"}`, http.StatusBadRequest, false, true},
		{"a caller that is not Dispatch", `{"error":"only Dispatch can read a session's receiving credential"}`, http.StatusForbidden, false, true},
		{"a session that the listener does not hold", `{"error":"unknown session"}`, http.StatusNotFound, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/registry/recipient" || r.URL.Query().Get("view") != listenerwire.SessionAccessView {
					t.Errorf("unexpected receiving read: %s", r.URL)
				}
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.body))
			}))
			defer listener.Close()
			registration, err := New(listener.URL).SessionAccess(t.Context(), "recipient")
			if (err != nil) != row.refused || errors.Is(err, ErrNotFound) != (row.status == http.StatusNotFound) {
				t.Fatalf("receiving credential read: %+v %v; refused=%t, and an unknown session only by a 404", registration, err, row.refused)
			}
			if row.known && (registration.Credential == nil || registration.Credential.Person != "alice@example.com") {
				t.Fatalf("receiving credential: %+v", registration)
			}
			if row.known {
				want := &oauthwire.NumberedUse{
					Kind: oauthwire.UseRecord, Session: "recipient", Principal: new("original-principal"),
					TokenUse: oauthwire.TokenUse{
						Person: new("Alice@Example.com"), HeldFor: new("Original Holder"),
						ProjectScope: new("read-person"), Projects: new([]string{}),
					},
				}
				if !reflect.DeepEqual(registration.Credential.SessionUse, want) ||
					registration.RegisteredAt != 37 || registration.TranscriptSourcesAt != 37 ||
					string(registration.TranscriptSources) != `{ "kind":"sessions", "sessions":["origin"] }` {
					t.Errorf("receiving credential lost exact evidence or transcript provenance: %+v", registration)
				}
			}
			if !row.known && registration.Credential != nil {
				t.Errorf("unproved registry answer authorized a receiving credential: %+v", registration)
			}
		})
	}
}

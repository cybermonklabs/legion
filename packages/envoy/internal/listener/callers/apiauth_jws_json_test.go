package callers

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestRedTeamUnlistedGoogleIdentityAsJWSJSON(t *testing.T) {
	t.Parallel()
	google := newGoogleStandIn(t, callerstest.GoogleAccount)
	cluster := callerstest.NewClusterIssuer(t)
	genuine := google.Token(t, callerstest.GoogleOtherAccount, true, callerstest.GoogleAudience)
	parts := strings.Split(genuine, ".")
	forgedClaims, _ := json.Marshal(map[string]any{
		"iss":            google.Issuer.URL(),
		"email":          callerstest.GoogleAccount,
		"email_verified": true,
	})
	envelope, _ := json.Marshal(map[string]string{
		"protected": parts[0], "payload": parts[1], "signature": parts[2],
		"x": "." + base64.RawURLEncoding.EncodeToString(forgedClaims) + ".",
	})
	forged := string(envelope)

	for _, tc := range []struct {
		name string
		auth Auth
	}{
		{"Google identities alone", Auth{Google: google.identities}},
		{"beside a listed projected-token verifier and the shared token", Auth{Token: "expected-token", Verifier: cluster.Verifier, accounts: []string{callerstest.ListedSubject}, Google: google.identities}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			met := metrics.New()
			auth := tc.auth
			auth.Logger = logging.NewWithWriter("test-machine", &logged)
			auth.requests = newListenerRequests(met)

			control := httptest.NewRecorder()
			Admit(auth, callerstest.NoContent).ServeHTTP(control, callerstest.BearerRequest("/v1/sessions", "Bearer "+genuine))
			if control.Code != http.StatusUnauthorized {
				t.Fatalf("control: the unlisted account's compact token got %d, want 401", control.Code)
			}

			recorder := httptest.NewRecorder()
			Admit(auth, callerstest.NoContent).ServeHTTP(recorder, callerstest.BearerRequest("/v1/sessions", "Bearer "+forged))
			if recorder.Code != http.StatusUnauthorized {
				var scrape bytes.Buffer
				met.Handler().ServeHTTP(&responseBuffer{header: http.Header{}, body: &scrape}, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				t.Fatalf("EXPLOIT: the unlisted account's token as JWS JSON got %d; log: %s; metrics: %s", recorder.Code, logged.String(), scrape.String())
			}
		})
	}
}

type responseBuffer struct {
	header http.Header
	body   *bytes.Buffer
}

func (r *responseBuffer) Header() http.Header { return r.header }

func (r *responseBuffer) Write(b []byte) (int, error) { return r.body.Write(b) }

func (r *responseBuffer) WriteHeader(int) {}

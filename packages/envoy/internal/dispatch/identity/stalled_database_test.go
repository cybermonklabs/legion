package identity

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/admission"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// cookieRequestOn is cookieRequest with a method of its own: what the server answers a stalled
// identity lookup turns on, as it does everywhere else (admission.Reads).
func cookieRequestOn(t *testing.T, method, email string, generation int64) *http.Request {
	t.Helper()
	request := cookieRequest(t, email, generation)
	request.Method = method
	return request
}

// Resolving the caller reads the session's generation on the request pool, outside any
// transaction, so a database that stops answering that statement leaves the store naming an
// outcome nobody knows (store.ErrStatementOutcomeUnknown). That is no unknown outcome for the
// request: the statement is a read and commits nothing. A read is answered 503 DATABASE_BUSY
// with Retry-After, as every other read a stalled database meets is, and a write - whose
// renewal of a lapsed membership does write the person's row outside a transaction - is
// answered 500 COMMIT_OUTCOME_UNKNOWN with none.
func TestAStalledIdentityLookupIsAnsweredAsEveryOtherStallIs(t *testing.T) {
	const email = "sami@example.com"
	for _, test := range []struct {
		name   string
		method string
		code   apicode.Code
	}{
		{"a read is told to send it again", http.MethodGet, apicode.DatabaseBusy},
		{"a write is told the outcome is unknown", http.MethodPost, apicode.CommitOutcomeUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			socket := storetest.NewStalledSocket(store.RequestsPool)
			stalled := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.DialFunc = socket.Dial
			})
			generation, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(t.Context(), email)
			if err != nil {
				t.Fatalf("record the person's session generation: %v", err)
			}
			request := cookieRequestOn(t, test.method, email, generation)

			socket.StallAfter(email)
			_, err = CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(stalled.Pool)}.Login(request)
			if err == nil {
				t.Fatal("the session generation was read, so the socket stalled nothing")
			}
			if !socket.Fired() {
				t.Fatalf("the socket never timed out; the lookup failed with: %v", err)
			}
			response := httptest.NewRecorder()
			WriteError(response, request, err)

			if response.Code != test.code.V1Status() || !strings.Contains(response.Body.String(), `"code":"`+test.code.V1Name()+`"`) {
				t.Fatalf("status=%d body=%s, want %s", response.Code, response.Body.String(), test.code)
			}
			retry := response.Header().Get("Retry-After")
			if test.code == apicode.DatabaseBusy && retry != admission.RetryAfter {
				t.Fatalf("Retry-After = %q, want %s: the read committed nothing", retry, admission.RetryAfter)
			}
			if test.code == apicode.CommitOutcomeUnknown && retry != "" {
				t.Fatalf("Retry-After = %q, want none: the statement may have committed", retry)
			}
		})
	}
}

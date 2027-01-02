// Package cipher makes Dispatch's client of the secrets broker.
package cipher

import (
	"cmp"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

// TokenFileSetting names the file with Dispatch's own ServiceAccount token.
const TokenFileSetting = "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"

// CallTimeout outlasts cipherwire.RelayedDeadline by cipherwire.CallerMargin or more, so a broker that
// stalls answers with its own failure before Dispatch gives up.
const CallTimeout = 5 * time.Second

// New is the client of the broker at baseURL. Once the broker has done a write for a request of
// Dispatch, the request's later waits for a database connection have no bound: a refused wait would
// tell its caller to send again what the broker has done. Every POST but the lookup of a machine login
// is such a write.
func New(baseURL, tokenFile string) *ciphercontrol.Approver {
	return over(baseURL, tokenFile, nil)
}

func over(baseURL, tokenFile string, transport http.RoundTripper) *ciphercontrol.Approver {
	account := ciphertoken.NewAccountToken(TokenFileSetting, tokenFile)
	return ciphercontrol.NewApprover(baseURL, account.Read, &http.Client{
		Timeout: CallTimeout, Transport: requestMarks{cmp.Or(transport, http.DefaultTransport)},
	})
}

type requestMarks struct{ broker http.RoundTripper }

func (marks requestMarks) RoundTrip(call *http.Request) (*http.Response, error) {
	accesslog.NoteOutsideCall(call.Context())
	answer, err := marks.broker.RoundTrip(call)
	if err == nil && answer.StatusCode/100 == 2 && call.Method == http.MethodPost && !strings.HasSuffix(call.URL.Path, "/lookup") {
		connwait.Unbound(call.Context())
	}
	return answer, err
}

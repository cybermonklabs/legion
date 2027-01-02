// Package cipher makes Dispatch's client of the secrets broker.
package cipher

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/ciphercontrol"
	"github.com/sjawhar/envoy/ciphertoken"
)

// TokenFileSetting names the file with Dispatch's own ServiceAccount token.
const TokenFileSetting = "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"

// CallTimeout outlasts cipherwire.RelayedDeadline by cipherwire.CallerMargin or more, so a broker that
// stalls answers with its own failure before Dispatch gives up.
const CallTimeout = 5 * time.Second

func New(baseURL, tokenFile string) *ciphercontrol.Approver {
	return over(baseURL, tokenFile, nil)
}

func over(baseURL, tokenFile string, transport http.RoundTripper) *ciphercontrol.Approver {
	account := ciphertoken.NewAccountToken(TokenFileSetting, tokenFile)
	return ciphercontrol.NewApprover(baseURL, account.Read, &http.Client{Timeout: CallTimeout, Transport: transport})
}

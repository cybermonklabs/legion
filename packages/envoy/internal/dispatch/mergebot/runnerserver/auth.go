package runnerserver

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/oidc"
)

// identityBudget bounds the whole check of a caller's token against the issuer: the wait for its
// discovery document and for its key set together. Each read alone can take 10 s on an issuer that
// accepts and never answers; within the budget the caller gets 503 with Retry-After rather than a
// held request, as the listener answers Dispatch (cmd/listener's identityBudget).
const identityBudget = 4 * time.Second

// admit serves next to a caller whose bearer is a projected token verifier verifies, from the
// cluster's issuer for the runner's audience, naming a subject accounts lists. A token the issuer
// could not be read to check answers 503 with Retry-After, a fault of the runner's and not of the
// token; every other refusal is 401. A refusal logs its reason, never the token.
func admit(verifier *oidc.LazyVerifier, accounts []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			refuseCaller(w, r, "no_token", "", nil)
			return
		}
		// A bearer of no token's shape is refused without a read of the issuer.
		if !oidc.LooksLikeJWT(raw) {
			refuseCaller(w, r, "malformed", "", nil)
			return
		}
		claims, err := oidc.CheckWithin(r.Context(), clock.Real(), identityBudget, verifier, verifier.Verify, raw)
		switch {
		case err != nil:
			refuseCaller(w, r, oidc.Reason(err), "", err)
		case !slices.Contains(accounts, claims.Subject):
			refuseCaller(w, r, "not_listed", claims.Subject, nil)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func refuseCaller(w http.ResponseWriter, r *http.Request, reason, account string, err error) {
	attrs := []any{"reason", reason, "path", r.URL.Path}
	if account != "" {
		attrs = append(attrs, "account", account)
	}
	slog.Warn("merge bot runner: a caller was refused", attrs...)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		w.Header().Set("Retry-After", "1")
		writeError(w, &runner.APIError{Status: http.StatusServiceUnavailable, Code: runner.CodeIdentityUnchecked, Message: "the caller's token could not be checked; try again"})
		return
	}
	writeError(w, &runner.APIError{Status: http.StatusUnauthorized, Code: runner.CodeUnauthorized, Message: "a token of an account this runner admits is required"})
}

package identity

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const IAPAssertionHeader = "X-Goog-IAP-JWT-Assertion"

func HasIAPAssertion(r *http.Request) bool {
	return r.Header.Get(IAPAssertionHeader) != ""
}

type IAPIdentity struct {
	Verifier *oidc.IAPVerifier
	Rule     SignInRule
	People   auth.PeopleStore
	Cache    *Cache
}

func (i IAPIdentity) Login(r *http.Request) (string, error) {
	email, _, err := i.verify(r)
	if err != nil {
		return "", err
	}
	return recordPerson(r.Context(), i.People, i.Cache, email)
}

// Stands reports whether the assertion that r carries still names a person of the sign-in rule. It
// reads no database and records no request.
func (i IAPIdentity) Stands(r *http.Request) error {
	_, _, err := i.verify(r)
	return err
}

func (i IAPIdentity) verify(r *http.Request) (string, oidc.Claims, error) {
	raw := r.Header.Get(IAPAssertionHeader)
	if raw == "" {
		return "", oidc.Claims{}, ErrNoIdentity
	}
	claims, err := i.Verifier.Verify(r.Context(), raw)
	var expired *oidc.IAPExpiredError
	switch {
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		return "", oidc.Claims{}, fmt.Errorf("%w: %w", ErrSignInUnavailable, err)
	case errors.As(err, &expired):
		claims = expired.Claims
	case err != nil:
		slog.Warn("dispatch: IAP assertion refused", "reason", oidc.Reason(err))
		return "", oidc.Claims{}, ErrNoIdentity
	}
	email, refused := i.Rule.Person(claims)
	if refused != nil {
		slog.Warn("dispatch: IAP person refused", append(i.Rule.RefusalLogFields(claims), "reason", RefusalReason(refused))...)
		return "", oidc.Claims{}, ErrNoIdentity
	}
	if expired != nil {
		slog.Debug("dispatch: IAP assertion expired", "error", err)
		return "", oidc.Claims{}, ErrCredentialExpired
	}
	return email, claims, nil
}

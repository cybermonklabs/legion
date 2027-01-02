package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

var ErrNoIdentity = errors.New("no identity")

var ErrCredentialExpired = fmt.Errorf("%w: the credential has expired", ErrNoIdentity)

// ErrSignInReplaced is a membership check that wrote nothing, since the sign-in it judged no longer
// stands: a newer one may, so it is no evidence that the person's membership ended.
var ErrSignInReplaced = fmt.Errorf("%w: the sign-in that was judged no longer stands", ErrNoIdentity)

var ErrSignInUnavailable = errors.New("the sign-in issuer cannot be reached")

type Identity interface {
	Login(r *http.Request) (email string, err error)
}

type CookieIdentity struct {
	SigningKey    auth.SigningKeys
	Frontend      auth.SignInFrontend
	Sessions      auth.SessionStore
	Membership    *Membership
	RecordRequest func(context.Context, string) error
	Cache         *Cache
	Principals    auth.PrincipalStore
}

func (i CookieIdentity) Login(r *http.Request) (string, error) {
	session, ok := i.SignedSession(r)
	if !ok {
		return "", ErrNoIdentity
	}
	if i.Sessions == nil {
		return "", ErrNoIdentity
	}
	held, err := i.fromEntry(session)
	if !held {
		key := cacheKey{kind: sessionEntry, login: session.Login}
		_, err = i.Cache.join(r.Context(), key, session.Generation, func(ctx context.Context, read Read) (any, error) {
			if held, err := i.fromEntry(session); held {
				return nil, err
			}
			return nil, i.readSession(ctx, session, read)
		}, nil)
	}
	if err != nil {
		return "", err
	}
	return session.Login, nil
}

func (i CookieIdentity) fromEntry(session auth.Session) (held bool, err error) {
	kept, held := i.Cache.Session(session.Login)
	switch {
	case !held || session.Generation > kept:
		return false, nil
	case session.Generation < kept:
		return true, ErrNoIdentity
	}
	return true, nil
}

func (i CookieIdentity) readSession(ctx context.Context, session auth.Session, read Read) error {
	generation, found, err := i.Sessions.CurrentSessionGeneration(ctx, session.Login)
	if err != nil {
		return err
	}
	if !found || generation != session.Generation {
		return ErrNoIdentity
	}
	stands := IdentityCacheTTL
	if i.Membership != nil {
		if stands, err = i.Membership.Confirm(ctx, session.Login); err != nil {
			return err
		}
	} else if i.RecordRequest != nil {
		if err := i.RecordRequest(ctx, session.Login); err != nil {
			return err
		}
	}
	i.Cache.KeepSession(session.Login, generation, read, stands)
	return nil
}

func (i CookieIdentity) SessionMatchesGeneration(r *http.Request, login string, generation int64) bool {
	session, ok := i.SignedSession(r)
	return ok && session.Login == login && session.Generation == generation
}

// SignedSession is the request's session cookie when it verifies under i's signing keys and is
// bound to i's sign-in frontend (auth.SignInFrontend.Owns). A cookie of another frontend reads as
// none: this frontend's store, membership check and issuer never see it.
func (i CookieIdentity) SignedSession(r *http.Request) (auth.Session, bool) {
	session, ok := auth.SessionFromRequest(r, i.SigningKey)
	if !ok || !i.Frontend.Owns(session.Issuer) {
		return auth.Session{}, false
	}
	return session, true
}

const UserHeader = "X-Dispatch-User"

type HeaderIdentity struct {
	People auth.PeopleStore
	Cache  *Cache
}

func (i HeaderIdentity) Login(r *http.Request) (string, error) {
	email := strings.ToLower(strings.TrimSpace(r.Header.Get(UserHeader)))
	if email == "" {
		return "", ErrNoIdentity
	}
	return recordPerson(r.Context(), i.People, i.Cache, email)
}

func recordPerson(ctx context.Context, people auth.PeopleStore, cache *Cache, email string) (string, error) {
	if !cache.Recorded(email) {
		key := cacheKey{kind: personEntry, login: email}
		if _, err := cache.join(ctx, key, 0, func(ctx context.Context, read Read) (any, error) {
			if cache.Recorded(email) {
				return nil, nil
			}
			if err := people.Record(ctx, email); err != nil {
				return nil, err
			}
			cache.KeepRecorded(email, read)
			return nil, nil
		}, nil); err != nil {
			return "", err
		}
	}
	return email, nil
}

type NoBrowserIdentity struct{}

func (NoBrowserIdentity) Login(*http.Request) (string, error) {
	return "", ErrNoIdentity
}

const signInUnavailableMessage = "the sign-in issuer cannot be reached; try again in a minute"

func Refusal(err error) (apicode.Code, string) {
	switch {
	case errors.Is(err, ErrNoIdentity):
		return apicode.NoIdentity, "unauthorized"
	case errors.Is(err, ErrSignInUnavailable):
		return apicode.SigninUnavailable, signInUnavailableMessage
	}
	return apicode.IdentityError, "identity resolution failed"
}

func WriteError(w http.ResponseWriter, r *http.Request, form refusalform.Form, err error) {
	WriteErrorWithFields(w, r, form, err, nil)
}

// ErrorFields includes the former host information in an identity error response.
type ErrorFields struct {
	Former  bool     `json:"former"`
	Origins []string `json:"origins"`
}

// WriteErrorWithFields includes route-specific fields in the identity error response.
func WriteErrorWithFields(w http.ResponseWriter, r *http.Request, form refusalform.Form, err error, fields *ErrorFields) {
	code, message := Refusal(err)
	apirefusal.WriteBody(w, r, form, code, 0, func(name string) any {
		return struct {
			Code  string `json:"code"`
			Error string `json:"error"`
			*ErrorFields
		}{Code: name, Error: message, ErrorFields: fields}
	})
}

func init() {
	apirefusal.Forwards(WriteError, WriteErrorWithFields)
}

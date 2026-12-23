// Package identity resolves the person attached to a Dispatch request, named by lowercase email.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// ErrNoIdentity means the request did not prove a person: no cookie or header, a cookie whose
// session has ended, or a person whose membership could not be confirmed.
var ErrNoIdentity = errors.New("no identity")

// ErrCredentialExpired means a request's credential has expired and nothing else is wrong with it:
// an Identity-Aware Proxy assertion past its exp that IAP signed, whose signature IAP's key set
// verifies, for this deployment's audience, naming a person Rule still admits (IAPIdentity,
// oidc.IAPExpiredError). An expired assertion wrong in any other way is plain ErrNoIdentity. It is
// ErrNoIdentity to every caller, so WriteError answers it 401 NO_IDENTITY and it admits nobody. A
// websocket's credential check (api.whileCallerResolves, every api.Deps.CredentialCheck) re-checks
// the assertion its upgrade verified, and reads this as the end of that assertion's life rather
// than of the person's: the socket closes with a code on which the page reopens it at once, and
// the reopened socket's fresh assertion is judged again.
var ErrCredentialExpired = fmt.Errorf("%w: the credential has expired", ErrNoIdentity)

// ErrSignInUnavailable means a sign-in needed the sign-in issuer and could not reach it: a sign-in
// starting or completing before this process has discovered the issuer, or a lapsed confirmation
// the issuer could not renew (Membership), whose person stays signed in. Its error chain keeps the
// issuer's own failure. It is the sign-in issuer's alone: a service-account token's issuer being
// down is the API's OIDC_ISSUER_UNAVAILABLE, never this.
var ErrSignInUnavailable = errors.New("the sign-in issuer cannot be reached")

// Identity resolves the person a request comes from, by lowercase email.
type Identity interface {
	Login(r *http.Request) (email string, err error)
}

// CookieIdentity resolves a signed Dispatch session cookie, signed with any key of SigningKey.
type CookieIdentity struct {
	SigningKey auth.SigningKeys
	Sessions   auth.SessionStore
	// Membership confirms, at least hourly, that the person a cookie names may still use Dispatch,
	// and ends their session when the sign-in issuer no longer says so. It is nil only on the local
	// dev sign-in server, whose people never signed in through an issuer: a cookie server with no
	// sign-in configured gets NoBrowserIdentity instead, never a CookieIdentity of its own.
	Membership *Membership
	// RecordRequest updates request activity on a successful cache miss when Membership is nil.
	RecordRequest func(context.Context, string) error
	// Cache is the process's identity cache, which keeps the generation a cookie resolved under
	// and how long its confirmation stands; nil keeps nothing.
	Cache *Cache
	// Principals reads the durable browser principals of the people a cookie names (Principal);
	// nil names no principal for any cookie, as on a server whose people store keeps none.
	// Login reads nothing of it.
	Principals auth.PrincipalStore
}

// Login returns the email of a valid session cookie whose generation is current and whose person
// is still a member; otherwise ErrNoIdentity, an error matching ErrSignInUnavailable when a lapsed
// confirmation could not be renewed (Membership.Confirm), or the store's own error.
//
// While the cache holds an entry for the cookie's login, the cookie is judged against it with no
// statement (fromEntry): a cookie of the entry's generation resolves, and one of an older
// generation is ErrNoIdentity, since generations only advance. A cookie of a newer generation
// reads through and replaces the entry: it was signed after a sign-out or a sign-in under another
// account that another process wrote, and would otherwise be refused until the entry ran out. A
// read keeps its answer only when the cookie resolved, for as long as the confirmation stands
// (Membership.Confirm), cut to IdentityCacheTTL; a lapsed confirmation goes to the issuer as it
// always has. Concurrent misses on one cookie, its login and generation, share one read
// (Cache.join).
func (i CookieIdentity) Login(r *http.Request) (string, error) {
	session, ok := auth.SessionFromRequest(r, i.SigningKey)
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

// fromEntry judges session by the entry the cache holds for its login, as Login says. held is
// false where no entry stands or the cookie is of a newer generation than the entry's, which reads
// through.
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

// readSession reads the session generation of session's login and confirms its person, and keeps
// the answer from read when the cookie resolves: ErrNoIdentity where the database holds no session
// of the cookie's generation, Membership.Confirm's error, or the store's own.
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

// SessionMatchesGeneration prevents a browser request authorized just before a sign-out from
// registering for pushes under the newer generation that ended its own session.
func (i CookieIdentity) SessionMatchesGeneration(r *http.Request, login string, generation int64) bool {
	session, ok := auth.SessionFromRequest(r, i.SigningKey)
	return ok && session.Login == login && session.Generation == generation
}

// UserHeader is the one header HeaderIdentity reads a person from. It is fixed, not a setting, so
// header identity can never read a credential header (Authorization, Cookie) as a person: the
// login it yields reaches the request's access line and the errors that name their caller, and a
// header named by a setting could carry a bearer token or a session cookie there.
// DISPATCH_IDENTITY=header:X-Dispatch-User selects it, and boot refuses any other header name.
const UserHeader = "X-Dispatch-User"

// HeaderIdentity resolves the person a test or local harness names in UserHeader, by email.
// Every person it resolves is recorded as having signed in, once for each entry Cache keeps of
// them; a nil Cache records them on every request.
type HeaderIdentity struct {
	People auth.PeopleStore
	Cache  *Cache
}

// Login returns the header's person, lowercased, or ErrNoIdentity when the header is absent.
func (i HeaderIdentity) Login(r *http.Request) (string, error) {
	email := strings.ToLower(strings.TrimSpace(r.Header.Get(UserHeader)))
	if email == "" {
		return "", ErrNoIdentity
	}
	return recordPerson(r.Context(), i.People, i.Cache, email)
}

// recordPerson records email in people as having signed in, skipping the write while cache holds a
// live record entry for them, and answers email on success. Concurrent misses on one person share
// one write (Cache.join).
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

// NoBrowserIdentity is the identity of a cookie server with no sign-in configured: nobody can sign
// in there, and a cookie minted while sign-in was on must not outlive that configuration, since
// the key signing it is the deployment's and lives on. Every request that needs a person is
// then 401 NO_IDENTITY and the agent-token API is all the server serves.
type NoBrowserIdentity struct{}

// Login always returns ErrNoIdentity: no request names a person on a server nobody signs in to.
func (NoBrowserIdentity) Login(*http.Request) (string, error) {
	return "", ErrNoIdentity
}

// signInUnavailableMessage is what Refusal answers, with the code SIGNIN_UNAVAILABLE, a request
// that needs the sign-in issuer while the issuer cannot be reached.
const signInUnavailableMessage = "the sign-in issuer cannot be reached; try again in a minute"

// Refusal is the code and message an Identity error, or a sign-in's, is refused with: 401
// NO_IDENTITY for ErrNoIdentity; 503 SIGNIN_UNAVAILABLE for ErrSignInUnavailable (Membership: the
// person stays signed in, and the first request after the issuer answers is served); and 500
// IDENTITY_ERROR for anything else. The API's routes answer its NO_IDENTITY and
// SIGNIN_UNAVAILABLE through their own error writer, in their version, and any other identity
// error as their 500 INTERNAL (writeAuthenticationError); WriteError answers each on the
// /auth routes and the GitHub proxy, and a document socket answers SIGNIN_UNAVAILABLE through it
// and every other identity error as a plain 401.
func Refusal(err error) (apicode.Code, string) {
	switch {
	case errors.Is(err, ErrNoIdentity):
		return apicode.NoIdentity, "unauthorized"
	case errors.Is(err, ErrSignInUnavailable):
		return apicode.SigninUnavailable, signInUnavailableMessage
	}
	return apicode.IdentityError, "identity resolution failed"
}

// WriteError renders an Identity error, or a sign-in's, as Dispatch's JSON error response: the
// code and message of Refusal, under the name and status /api/v1 answers that code with, which
// are the /auth routes' and a document socket's too.
func WriteError(w http.ResponseWriter, err error) {
	WriteErrorWithFields(w, err, nil)
}

// WriteErrorWithFields includes route-specific fields in the identity error response.
// It takes ownership of fields so the refusal can reuse the same JSON object.
func WriteErrorWithFields(w http.ResponseWriter, err error, fields map[string]any) {
	if fields == nil {
		fields = make(map[string]any, 2)
	}
	code, message := Refusal(err)
	fields["code"] = code.V1Name()
	fields["error"] = message
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code.V1Status())
	_ = json.NewEncoder(w).Encode(fields)
}

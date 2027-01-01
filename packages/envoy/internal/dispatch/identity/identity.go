package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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
	Sessions      auth.SessionStore
	Membership    *Membership
	RecordRequest func(context.Context, string) error
	Cache         *Cache
	Principals    auth.PrincipalStore
}

func (i CookieIdentity) Login(r *http.Request) (string, error) {
	session, ok := auth.SessionFromRequest(r, i.SigningKey)
	if !ok {
		return "", ErrNoIdentity
	}
	if i.Sessions == nil {
		return "", ErrNoIdentity
	}
	// A deletion on another replica must invalidate the very next passkey request. Bypass
	// both cached generations and in-flight reads that could predate that deletion.
	if session.Passkey {
		i.Cache = nil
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
	stands := IdentityCacheTTL
	if i.Membership != nil {
		if err := i.sessionStands(ctx, session); err != nil {
			return err
		}
		var err error
		if stands, err = i.confirmSession(ctx, session); err != nil {
			return err
		}
	} else {
		if err := i.sessionStands(ctx, session); err != nil {
			return err
		}
		if i.RecordRequest != nil {
			if err := i.RecordRequest(ctx, session.Login); err != nil {
				return err
			}
		}
	}
	i.Cache.KeepSession(session.Login, session.Generation, read, stands)
	return nil
}

// sessionStands answers ErrNoIdentity unless session's generation is its login's current one.
func (i CookieIdentity) sessionStands(ctx context.Context, session auth.Session) error {
	generation, found, err := i.Sessions.CurrentSessionGeneration(ctx, session.Login)
	if err != nil {
		return err
	}
	if !found || generation != session.Generation {
		return ErrNoIdentity
	}
	return nil
}

// confirmSession confirms the membership of session's address, and then that session's generation
// is its login's current one, and answers how much of the confirmation is left. A session that a
// passkey signed in is confirmed by the passkey's own confirmation alone: a Google confirmation of the
// same address says nothing of the passkey's invitation. An end of the session (the end of the
// address's passkey account, a sign-out) moves its generation, and the same transaction can take away
// what would have rechecked the confirmation, such as the address's passkey account: an answer that
// the address's membership still stands says nothing of this cookie. So the generation is read after
// the membership's read and any refresh, and where the confirmation must refresh (ask the issuer or
// recheck a passkey) it is read before that as well, so that an ended cookie asks nothing. The read
// after waits on the database, so the confirmation's end is measured after it, on the Membership's
// clock: where the end came during the read, the session is confirmed and read once more, and
// refused where the confirmation ended again.
func (i CookieIdentity) confirmSession(ctx context.Context, session auth.Session) (time.Duration, error) {
	generationRead := false
	beforeRefresh := func(ctx context.Context) error {
		if generationRead {
			return nil
		}
		generationRead = true
		return i.sessionStands(ctx, session)
	}
	for range 2 {
		until, _, err := i.Membership.confirm(ctx, session.Login, false, session.Passkey, beforeRefresh)
		if err != nil {
			return 0, err
		}
		if err := i.sessionStands(ctx, session); err != nil {
			return 0, err
		}
		generationRead = true
		if left := until.Sub(i.Membership.now()); left > 0 {
			return left, nil
		}
	}
	return 0, fmt.Errorf("%w: the membership's confirmation ended before the session's generation was read", ErrSignInUnavailable)
}

func (i CookieIdentity) SessionMatchesGeneration(r *http.Request, login string, generation int64) bool {
	session, ok := auth.SessionFromRequest(r, i.SigningKey)
	return ok && session.Login == login && session.Generation == generation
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
	case errors.Is(err, ErrInvitationsUnreadable):
		return apicode.MembershipUnreadable, ErrInvitationsUnreadable.Error()
	}
	return apicode.IdentityError, "identity resolution failed"
}

func WriteError(w http.ResponseWriter, r *http.Request, form apirefusal.Form, err error) {
	WriteErrorWithFields(w, r, form, err, nil)
}

// ErrorFields includes the former host information in an identity error response.
type ErrorFields struct {
	Former  bool     `json:"former"`
	Origins []string `json:"origins"`
}

// WriteErrorWithFields includes route-specific fields in the identity error response.
func WriteErrorWithFields(w http.ResponseWriter, r *http.Request, form apirefusal.Form, err error, fields *ErrorFields) {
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

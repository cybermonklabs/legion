// Package peoplestore holds the people and session stores of Dispatch's sign-in, on Postgres.
package peoplestore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RefreshTokenRevoker revokes a refresh token at the sign-in pool that issued it; *oidc.CodeFlow
// is the one Dispatch uses. Its error never carries the token.
type RefreshTokenRevoker interface {
	Revoke(ctx context.Context, refreshToken string) error
}

// PgPeopleStore records the people who have signed in to Dispatch and each sign-in's membership
// (migration 0068), its refresh token sealed (refreshTokenSeal), with the Google account that last
// signed in to the address for a Workspace domain (migration 0112). Its errors say what failed and
// never whose row it was, as Record's does: a caller that logs one and means to name the person
// names the address beside it, as the sign-in routes' lines do, and one that logs it alone names
// nobody.
type PgPeopleStore struct {
	pool    *store.Pool
	seal    refreshTokenSeal
	revoker RefreshTokenRevoker
}

// NewPgPeopleStore returns a PeopleStore backed by pool that seals each refresh token under a key
// derived from the current key of keys, the keys session cookies are signed with
// (DISPATCH_SIGNING_KEY), opens one sealed under any of them, and retires one stored in plain text
// by revoking it through revoker, the sign-in pool's code flow; a nil revoker (no sign-in pool)
// revokes nothing, so such a token stays. keys must not be empty.
func NewPgPeopleStore(pool *store.Pool, keys auth.SigningKeys, revoker RefreshTokenRevoker) *PgPeopleStore {
	return &PgPeopleStore{pool: pool, seal: newRefreshTokenSeal(keys), revoker: revoker}
}

const lastRequestIsStale = `(last_request_at is null or last_request_at < now() - interval '1 hour')`

// Record notes that email has signed in, keeping any membership it already holds. Its error does
// not name email: a header identity (identity.HeaderIdentity) passes the request's own header
// value here, and the error reaches the operator's log through writeHandlerError, which writes no
// value a request's header carries (CodeQL go/clear-text-logging).
//
// The server calls it each time it resolves the person again, and it stores a request once an hour
// at most. So one statement creates the row where there is none and answers whether a row that
// stood owes a request, and only that opens a transaction and waits for the row's lock
// (writeStaleRequest), whose write asks again, since two requests can both read an old row. That
// transaction is no part of the request's own change (store.AsideFromRequest), so the limit on the
// request's waits for its turn stays in force. The create can wait only for another transaction that
// creates the same person or for a lock on the table, as a migration takes. It does work of its own,
// so it keeps the role's default bound.
func (s *PgPeopleStore) Record(ctx context.Context, email string) error {
	var stale bool
	err := s.pool.QueryRow(ctx, `
		with created as (
			insert into people (email, last_request_at)
			select $1, now() where not exists (select 1 from people where email = $1)
			on conflict (email) do nothing
		)
		select exists (select 1 from people where email = $1 and `+lastRequestIsStale+`)
	`, email).Scan(&stale)
	if err == nil && stale {
		err = s.writeStaleRequest(ctx, email)
	}
	if err != nil {
		return fmt.Errorf("record the person a request names: %w", err)
	}
	return nil
}

// RecordRequest only updates the existing person: sign-in records the person before issuing a cookie.
// It waits for the row under the role's default bound, since the joined identity read that calls it
// has a shorter bound of its own.
func (s *PgPeopleStore) RecordRequest(ctx context.Context, email string) error {
	if _, err := s.pool.Exec(ctx, `
		update people set last_request_at = now() where email = $1 and `+lastRequestIsStale, email); err != nil {
		return fmt.Errorf("record the last authenticated request: %w", err)
	}
	return nil
}

func (s *PgPeopleStore) writeStaleRequest(ctx context.Context, email string) error {
	return s.writeRow(store.AsideFromRequest(ctx), email, lockStaleRequestRow, `
		update people set last_request_at = now() where email = $1 and `+lastRequestIsStale, email)
}

func lockPersonRow(ctx context.Context, tx pgx.Tx, email string) error {
	if err := store.ExecLockWait(ctx, tx, `select 1 from people where email = $1 for no key update`, email); err != nil {
		return fmt.Errorf("lock a person's row: %w", err)
	}
	return nil
}

func lockStaleRequestRow(ctx context.Context, tx pgx.Tx, email string) error {
	if err := store.ExecLockWait(ctx, tx, `select 1 from people where email = $1 and `+lastRequestIsStale+` for no key update`, email); err != nil {
		return fmt.Errorf("lock a person's row: %w", err)
	}
	return nil
}

func (s *PgPeopleStore) writeRow(ctx context.Context, email string, lock func(context.Context, pgx.Tx, string) error, write string, args ...any) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lock(ctx, tx, email); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, write, args...)
		return err
	})
}

func (s *PgPeopleStore) retirePlainBeforeSignIn(ctx context.Context, email string) error {
	var stored *string
	err := s.pool.QueryRow(ctx, `select refresh_token from people where email = $1`, email).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the refresh token a sign-in replaces: %w", err)
	}
	if stored != nil && !strings.HasPrefix(*stored, sealedRefreshTokenPrefix) {
		switch err := s.retire(ctx, email, *stored); {
		case store.EndedByClient(ctx, err):
			return err
		case errors.Is(err, errNotRevoked):
			slog.Error("dispatch: a sign-in replaced a refresh token the pool did not revoke; sign this person out at the pool", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
		case err != nil:
			return err
		}
	}
	return nil
}

// MaxPersonNameRunes is the most Unicode code points a stored person name keeps.
const MaxPersonNameRunes = 256

// safePersonName is the name a sign-in stores, which every token reads from the directory. It
// drops control characters (Cc) and invisible format characters (Cf, which include the bidi
// controls and the tag characters that can carry hidden text), keeping the zero-width
// non-joiner and joiner that names and emoji use, and then keeps at most MaxPersonNameRunes
// code points.
func safePersonName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || (unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d') {
			return -1
		}
		return r
	}, name)
	count := 0
	for i := range name {
		if count == MaxPersonNameRunes {
			return name[:i]
		}
		count++
	}
	return name
}

// SignIn records a sign-in through a Cognito sign-in pool, replacing any membership email held
// before (auth.PeopleStore.SignIn), confirmed at the database's now(); the stored subject is
// neither read nor written. A refresh token the row holds in plain text is retired first
// (retirePlainBeforeSignIn), so the replacement never forgets one the pool still accepts. name is
// the verified name claim, which an empty name leaves as it was stored. It binds no browser
// principal (SignInPrincipal does), and its write of signed_in_at moves the address's sign-in
// epoch, so a principal bound before it binds no browser after it.
func (s *PgPeopleStore) SignIn(ctx context.Context, email, refreshToken, name string) error {
	_, err := s.signIn(ctx, email, nil, refreshToken, name, nil, false)
	return err
}

// SignInSubject records a sign-in for a Workspace domain in one transaction
// (auth.PeopleStore.SignInSubject), replacing any membership email held before and confirmed at
// the database's now(); a refresh token the row holds in plain text is retired first
// (retirePlainBeforeSignIn), as SignIn's. It creates email's row when there is none and then locks
// it, so two sign-ins to one address take turns, two first sign-ins included: the second waits on
// the first's insert, then reads the subject it committed. A row this sign-in's own insert just
// created has no session to end, however its subject reads. For a row that already existed, when
// its recorded subject is not subject (Google gave the address to another account, or the row
// recorded no Google account at all: a Cognito-era, header- or dev-recorded row, which may hold a
// cookie from before a switch to domain mode) it ends every session of email
// before it records subject with the refresh token. A revoke that fails rolls the sign-in back,
// leaving the old subject for the next sign-in to revoke again; one that commits is logged at WARN
// with the address. It stores name, the verified name claim, keeps the stored name where the
// subject is unchanged and name is empty, and otherwise clears it. Like SignIn it binds no browser
// principal and moves the sign-in epoch.
func (s *PgPeopleStore) SignInSubject(ctx context.Context, email, subject, refreshToken, name string) error {
	_, err := s.signIn(ctx, email, &subject, refreshToken, name, nil, false)
	return err
}

// signIn records a sign-in of email in one transaction, the write SignIn, SignInSubject and the
// principal sign-ins (SignInPrincipal, SignInSubjectPrincipal) share: subject is the Workspace
// account a domain sign-in records (SignInSubject's), nil for a sign-in that neither reads nor
// writes people.sub; name is the verified name claim, written as SignIn or SignInSubject writes
// it (safePersonName); principal, where it is not nil, is the verified account the sign-in binds
// to email's browsers (bindPrincipal), and the answer is that binding's run, "" for none. It
// retires a refresh token the row holds in plain text first (retirePlainBeforeSignIn). Then it
// takes the address's passkey lock as a lock wait (store.LockPasskeyAddress): a first passkey
// sign-in of the address (access.PrepareInvitedMember) takes it before it creates the person's
// row, which it holds uncommitted through its whole transaction, whose link lock waits past the
// role's default statement_timeout, so this sign-in waits there past that default, and not on that
// row under it. Then it creates email's row when there is none and takes it for no key update
// (lockPersonRow), reading its subject and its sign-in epoch, so two sign-ins to one address take
// turns; ends every session of the address under a domain sign-in whose subject another account
// held (SignInSubject); binds the principal; and writes the sign-in, whose write of signed_in_at
// moves the epoch (migration 20261208222018), all in that one transaction, the locks in that order:
// the address's passkey lock, people, user_sessions, browser_principals.
//
// invited is a Google sign-in an invitation admits (SignInInvited): right after the passkey lock it
// settles the person under their invitation (access.PrepareInvitedMember), which creates a new
// person's row as a restricted member and takes their locks in its order, and answers
// access.ErrNotInvited where no invitation stands, and access.ErrFullMemberStays for a full member
// whom no admin registered, either changing nothing. The update records invited,
// so the hourly check knows which rule admitted the sign-in. A row no sign-in stamped
// (access.UnstampedSQL) that this sign-in's settlement or an admin's registration made holds no
// session, so it ends none, as a row this sign-in's own insert made ends none.
func (s *PgPeopleStore) signIn(ctx context.Context, email string, subject *string, refreshToken, name string, principal *auth.Principal, invited bool) (string, error) {
	if err := s.retirePlainBeforeSignIn(ctx, email); err != nil {
		return "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("record a sign-in: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockPasskeyAddress(ctx, tx, email); err != nil {
		return "", fmt.Errorf("record a sign-in: %w", err)
	}
	if invited {
		settled, err := access.PrepareInvitedMember(ctx, tx, email, nil)
		if err != nil {
			return "", err
		}
		if !settled {
			return "", access.ErrNotInvited
		}
	}
	inserted, err := tx.Exec(ctx, `insert into people (email) values ($1) on conflict (email) do nothing`, email)
	if err != nil {
		return "", fmt.Errorf("record a sign-in: %w", err)
	}
	var stored string
	var epoch int64
	var unstamped, registered bool
	if err := lockPersonRow(ctx, tx, email); err != nil {
		return "", err
	}
	if err := tx.QueryRow(ctx, `select coalesce(sub, ''), signin_epoch, `+access.UnstampedSQL+`, registered_at is not null from people where email = $1`, email).
		Scan(&stored, &epoch, &unstamped, &registered); err != nil {
		return "", fmt.Errorf("read the subject a sign-in replaces: %w", err)
	}
	fresh := inserted.RowsAffected() != 0 || (unstamped && (invited || registered))
	revoked := subject != nil && !fresh && stored != *subject
	if revoked {
		if err := store.RevokeBrowserSessionsIn(ctx, tx, email); err != nil {
			return "", fmt.Errorf("end the sessions of an address another Google account signs in to now: %w", err)
		}
	}
	var run string
	if principal != nil {
		if run, err = bindPrincipalRun(ctx, tx, email, epoch, *principal); err != nil {
			return "", err
		}
	}
	sealed := s.seal.seal(email, refreshToken)
	var signedIn pgx.Row
	if subject == nil {
		signedIn = tx.QueryRow(ctx, `
			update people
			set signed_in_at = now(), refresh_token = $2, confirmed_at = now(), name = coalesce(nullif($3, ''), name),
			    invited_sign_in = false
			where email = $1
			returning signin_epoch
		`, email, sealed, safePersonName(name))
	} else {
		signedIn = tx.QueryRow(ctx, `
			update people
			set signed_in_at = now(), refresh_token = $2, confirmed_at = now(), sub = $3,
			    name = case when $5 then coalesce(nullif($4, ''), name) else nullif($4, '') end,
			    invited_sign_in = $6
			where email = $1
			returning signin_epoch
		`, email, sealed, *subject, safePersonName(name), stored == *subject, invited)
	}
	if err := signedIn.Scan(&epoch); err != nil {
		return "", fmt.Errorf("record a sign-in: %w", err)
	}
	if principal != nil {
		if err := writePrincipal(ctx, tx, email, run, epoch, *principal); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("record a sign-in: %w", err)
	}
	if revoked {
		slog.Warn("dispatch: a sign-in under another Google account ended every session of the address", "email", email)
	}
	return run, nil
}

// Membership reads email's membership; found is false for a person who never signed in. The
// confirmation's age is the database's: clock_timestamp() minus confirmed_at, both on its clock, so no server
// process's clock takes part and every process judges a confirmation alike. A refresh token that
// does not open (sealed under no key of the signing key set, for another person, or stored in plain
// text) is no refresh token: the read answers none, so the person signs in again, and logs that
// without the value. The read writes nothing: the next boot retires a token stored in plain text
// (RetirePlainRefreshTokens), and the person's next sign-in replaces whatever the row holds. The
// subject is read whatever the refresh token holds.
func (s *PgPeopleStore) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	return s.MembershipOn(ctx, s.pool, email)
}

// MembershipOn reads the same confirmation on the caller's connection.
func (s *PgPeopleStore) MembershipOn(ctx context.Context, q RowQuerier, email string) (auth.PersonMembership, bool, error) {
	var sealed *string
	var age, passkeyAge *time.Duration
	membership := auth.PersonMembership{}
	err := q.QueryRow(ctx, `select refresh_token, clock_timestamp() - confirmed_at, coalesce(sub, ''),
		clock_timestamp() - passkey_confirmed_at, invited_sign_in
		from people where email = $1`, email).Scan(&sealed, &age, &membership.Subject, &passkeyAge, &membership.InvitedSignIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.PersonMembership{}, false, nil
	}
	if err != nil {
		return auth.PersonMembership{}, false, fmt.Errorf("read a person's membership: %w", err)
	}
	if passkeyAge != nil {
		membership.PasskeyConfirmed, membership.PasskeyConfirmedAge = true, *passkeyAge
	}
	if sealed == nil {
		return membership, true, nil
	}
	refreshToken, err := s.seal.open(email, *sealed)
	if err != nil {
		slog.Warn("dispatch: a stored refresh token did not open; the person signs in again", "email", email, "reason", err.Error())
		return membership, true, nil
	}
	membership.RefreshToken, membership.Confirmed, membership.ConfirmedAge = refreshToken, true, *age
	return membership, true, nil
}

// ConfirmJudged records a refresh that confirmed email's membership at the database's now(), with
// the refresh token to use next, only while its row, which it locks, still holds the refresh token
// and the Google account of judged, and answers whether it did. It opens the stored token to compare
// it, since two seals of one token differ. What replaced that sign-in while the issuer answered
// stands: a newer sign-in, another process's confirmation or a sign-out.
func (s *PgPeopleStore) ConfirmJudged(ctx context.Context, email string, judged auth.PersonMembership, refreshToken string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("confirm a person's membership: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if stands, err := s.judgedStands(ctx, tx, email, judged); err != nil || !stands {
		return false, err
	}
	if _, err := tx.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1`, email, s.seal.seal(email, refreshToken)); err != nil {
		return false, fmt.Errorf("confirm a person's membership: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("confirm a person's membership: %w", err)
	}
	return true, nil
}

// Invited reads whether an invitation stands for email (access.Invited): an access list names it,
// directly or through a group, or an admin registered it.
func (s *PgPeopleStore) Invited(ctx context.Context, email string) (bool, error) {
	return access.Invited(ctx, s.pool, email)
}

// SignInInvited records a Google sign-in that an invitation admits, as SignInSubject records one
// the Workspace admits, in one transaction with the settlement of the person under that invitation
// (signIn's invited). principal, where it is not nil, is bound as SignInSubjectPrincipal binds it,
// and the answer is that binding's run. Its refusals are access's: access.ErrNotInvited, a
// *access.MemberOwns for a full member who owns a project or a group and would become restricted,
// and an *access.InvitationReadError.
func (s *PgPeopleStore) SignInInvited(ctx context.Context, email, subject, refreshToken, name string, principal *auth.Principal) (string, error) {
	return s.signIn(ctx, email, &subject, refreshToken, name, principal, true)
}

// ConfirmInvitedJudged confirms an invited sign-in, as ConfirmJudged confirms one, only while its
// row still holds the sign-in judged was read from and an invitation still stands, both read in
// one transaction under the row's lock. Where the row no longer holds that sign-in, it changes
// nothing and answers neither. Where no invitation stands, it ends the sign-in as EndJudged does
// (store.RevokeBrowserSessionsIn, then the refresh token and confirmation forgotten) and answers
// ended. A failed read of the invitation changes nothing and returns its error.
func (s *PgPeopleStore) ConfirmInvitedJudged(ctx context.Context, email string, judged auth.PersonMembership, refreshToken string) (confirmed, ended bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, false, fmt.Errorf("confirm an invited sign-in: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if stands, err := s.judgedStands(ctx, tx, email, judged); err != nil || !stands {
		return false, false, err
	}
	invited, err := access.Invited(ctx, tx, email)
	if err != nil {
		return false, false, err
	}
	if !invited {
		if err := store.RevokeBrowserSessionsIn(ctx, tx, email); err != nil {
			return false, false, fmt.Errorf("end the sessions of a sign-in: %w", err)
		}
		if _, err := tx.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
			return false, false, fmt.Errorf("end a person's membership: %w", err)
		}
	} else if _, err := tx.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1`, email, s.seal.seal(email, refreshToken)); err != nil {
		return false, false, fmt.Errorf("confirm an invited sign-in: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, false, fmt.Errorf("confirm an invited sign-in: %w", err)
	}
	return invited, !invited, nil
}

// End forgets email's refresh token and confirmation, keeping the person.
func (s *PgPeopleStore) End(ctx context.Context, email string) error {
	if err := s.writeRow(ctx, email, lockPersonRow, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
		return fmt.Errorf("end a person's membership: %w", err)
	}
	return nil
}

// RetirePlainRefreshTokens retires every refresh token people holds in plain text (retire): one
// stored before Dispatch sealed them, or by a task of that earlier release since, during a roll or
// after a rollback. It returns how many the pool revoked and how many it did not. It logs each
// failure at ERROR naming the person, and leaves the token for another pass. Once ctx is done,
// each token not yet revoked fails at once. A database error stops the sweep.
//
// A retirement ends the person's sign-in where an earlier release confirmed it within the hour,
// since it forgets the confirmation with the token, so forget, unless nil, is called with each
// retired login once its write has committed, or failed after the pool revoked the token: the
// caller drops what it keeps of that sign-in (identity.Cache.ForgetLogin).
func (s *PgPeopleStore) RetirePlainRefreshTokens(ctx context.Context, forget func(login string)) (retired, failed int, err error) {
	rows, err := s.pool.Query(ctx, `select email, refresh_token from people where refresh_token is not null and refresh_token not like '`+sealedRefreshTokenPrefix+`%' order by email`)
	if err != nil {
		return 0, 0, fmt.Errorf("read the refresh tokens stored in plain text: %w", err)
	}
	type plain struct{ email, token string }
	tokens, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (plain, error) {
		var p plain
		return p, row.Scan(&p.email, &p.token)
	})
	if err != nil {
		return 0, 0, fmt.Errorf("read the refresh tokens stored in plain text: %w", err)
	}
	for _, p := range tokens {
		switch err := s.retire(ctx, p.email, p.token); {
		case errors.Is(err, errNotRevoked):
			slog.Error("dispatch: the sign-in pool did not revoke a refresh token stored in plain text", "email", p.email, "error", err)
			failed++
		case err != nil:
			// The pool revoked the token, and the write that forgets it failed but may have landed.
			if forget != nil {
				forget(p.email)
			}
			return retired, failed, err
		default:
			retired++
			if forget != nil {
				forget(p.email)
			}
		}
	}
	return retired, failed, nil
}

var errNotRevoked = errors.New("the sign-in pool did not revoke the refresh token stored in plain text")

var errNoSignInPool = errors.New("no sign-in pool is configured (DISPATCH_SIGNIN_*) to revoke it at")

// retire revokes plain, a refresh token email's row holds in plain text, at the sign-in pool, then
// forgets it with its confirmation while the row still holds it, so a sign-in recorded since keeps
// its own. Anyone holding a copy of a plain token (a database backup, say) can redeem it with the
// client's secret until the pool revokes it, which forgetting alone never does. A revocation that
// fails leaves the row as it is and returns errNotRevoked wrapping the pool's error, which never
// carries the token; the caller logs it. Only a value without the sealed format's prefix reaches
// it: a sealed one is never sent to the pool.
func (s *PgPeopleStore) retire(ctx context.Context, email, plain string) error {
	if s.revoker == nil {
		return fmt.Errorf("%w: %w", errNotRevoked, errNoSignInPool)
	}
	if err := s.revoker.Revoke(ctx, plain); err != nil {
		return fmt.Errorf("%w: %w", errNotRevoked, err)
	}
	if err := s.writeRow(ctx, email, lockPersonRow, `update people set refresh_token = null, confirmed_at = null where email = $1 and refresh_token = $2`, email, plain); err != nil {
		return fmt.Errorf("forget a revoked refresh token: %w", err)
	}
	return nil
}

var _ auth.PeopleStore = (*PgPeopleStore)(nil)

func (s *PgPeopleStore) judgedStands(ctx context.Context, tx pgx.Tx, email string, judged auth.PersonMembership) (bool, error) {
	if err := lockPersonRow(ctx, tx, email); err != nil {
		return false, err
	}
	var stored, subject string
	err := tx.QueryRow(ctx, `select coalesce(refresh_token, ''), coalesce(sub, '') from people where email = $1`, email).Scan(&stored, &subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the sign-in a membership check judged: %w", err)
	}
	token, err := s.seal.open(email, stored)
	return err == nil && token == judged.RefreshToken && subject == judged.Subject, nil
}

// EndJudged ends email's sign-in, under a group or a domain, only while its row still holds the
// sign-in judged was read from, compared as ConfirmJudged compares it, and answers whether it did.
// It advances the session generation (store.RevokeBrowserSessionsIn) and forgets the refresh token
// and confirmation in one transaction.
func (s *PgPeopleStore) EndJudged(ctx context.Context, email string, judged auth.PersonMembership) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("end a sign-in: %w", err)
	}
	defer tx.Rollback(ctx)
	if stands, err := s.judgedStands(ctx, tx, email, judged); err != nil || !stands {
		return false, err
	}
	if err := store.RevokeBrowserSessionsIn(ctx, tx, email); err != nil {
		return false, fmt.Errorf("end the sessions of a sign-in: %w", err)
	}
	if _, err := tx.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
		return false, fmt.Errorf("end a person's membership: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("end a sign-in: %w", err)
	}
	return true, nil
}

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

// Record notes that email has signed in, keeping any membership it already holds. Its error does
// not name email: a header identity (identity.HeaderIdentity) passes the request's own header
// value here, and the error reaches the operator's log through writeHandlerError, which writes no
// value a request's header carries (CodeQL go/clear-text-logging).
func (s *PgPeopleStore) Record(ctx context.Context, email string) error {
	if _, err := s.pool.Exec(ctx, `insert into people (email) values ($1) on conflict (email) do nothing`, email); err != nil {
		return fmt.Errorf("record the person a request names: %w", err)
	}
	return nil
}

// retirePlainBeforeSignIn retires email's refresh token when the row holds it in plain text, so a
// sign-in that replaces it (SignIn or SignInSubject) never forgets one the pool still accepts.
// When the pool does not revoke it, this logs that at ERROR, naming the person to sign out at the
// pool since no later boot will see the token, and proceeds.
func (s *PgPeopleStore) retirePlainBeforeSignIn(ctx context.Context, email string) error {
	var stored *string
	err := s.pool.QueryRow(ctx, `select refresh_token from people where email = $1`, email).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the refresh token a sign-in replaces: %w", err)
	}
	if stored != nil && !strings.HasPrefix(*stored, sealedRefreshTokenPrefix) {
		switch err := s.retire(ctx, email, *stored); {
		case errors.Is(err, errNotRevoked):
			slog.Error("dispatch: a sign-in replaced a refresh token the pool did not revoke; sign this person out at the pool", "email", email, "error", err)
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
	_, _, err := s.signIn(ctx, email, nil, refreshToken, name, "", nil, nil)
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
// cookie from before a switch to domain mode) it ends every session of email (revokeSessionsSQL)
// before it records subject with the refresh token. A revoke that fails rolls the sign-in back,
// leaving the old subject for the next sign-in to revoke again; one that commits is logged at WARN
// with the address. It stores name, the verified name claim, keeps the stored name where the
// subject is unchanged and name is empty, and otherwise clears it, and records hostedDomain.
// Where the row records another Google account, or holds the hold such a sign-in recorded, it asks
// outlives first and may record a hold (signIn). Like SignIn it binds no browser principal and
// moves the sign-in epoch.
func (s *PgPeopleStore) SignInSubject(ctx context.Context, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk) (bool, error) {
	_, held, err := s.signIn(ctx, email, &subject, refreshToken, name, hostedDomain, outlives, nil)
	return held, err
}

// signIn records a sign-in of email in one transaction, the write SignIn, SignInSubject and the
// principal sign-ins (SignInPrincipal, SignInSubjectPrincipal) share: subject is the Workspace
// account a domain sign-in records (SignInSubject's), nil for a sign-in that neither reads nor
// writes people.sub; name is the verified name claim, written as SignIn or SignInSubject writes
// it (safePersonName); hostedDomain is the ID token's `hd`, recorded as it is, null for "";
// principal, where it is not nil, is the verified account the sign-in binds to email's browsers
// (bindPrincipal), and the first answer is that binding's run, "" for none. It retires a refresh
// token the row holds in plain text first (retirePlainBeforeSignIn). Then it creates email's row
// when there is none and takes it `for update`, reading its subject, its sign-in epoch and the
// earlier account of a hold, so two sign-ins to one address take turns; ends every session of the
// address under a domain sign-in whose subject another account held (SignInSubject); binds the
// principal; and writes the sign-in, whose write of signed_in_at moves the epoch (migration
// 20261208222018), all in that one transaction, the locks in that order: people, user_sessions,
// browser_principals.
//
// The sign-in ends a recorded hold and a sign-out, except where a domain sign-in finds a row that
// already existed and either records another Google account or holds held_earlier_sub. That
// sign-in asks outlives whether the address has access that outlives the browser, while it holds
// the row, so a mint, which takes the row `for share` (LockForShare), falls before the question or
// after the write. A yes, or a question that fails, records the hold in the same write: held_since
// later than the new signed_in_at, and held_earlier_sub the account already recorded there, else
// the row's earlier subject; the second answer is then true. A row that records no Google account
// asks nothing: no account is known to have had the address.
func (s *PgPeopleStore) signIn(ctx context.Context, email string, subject *string, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk, principal *auth.Principal) (string, bool, error) {
	if err := s.retirePlainBeforeSignIn(ctx, email); err != nil {
		return "", false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", false, fmt.Errorf("record a sign-in: %w", err)
	}
	defer tx.Rollback(ctx)
	inserted, err := tx.Exec(ctx, `insert into people (email) values ($1) on conflict (email) do nothing`, email)
	if err != nil {
		return "", false, fmt.Errorf("record a sign-in: %w", err)
	}
	var stored string
	var epoch int64
	var heldEarlier *string
	if err := tx.QueryRow(ctx, `select coalesce(sub, ''), signin_epoch, held_earlier_sub from people where email = $1 for update`, email).Scan(&stored, &epoch, &heldEarlier); err != nil {
		return "", false, fmt.Errorf("read the subject a sign-in replaces: %w", err)
	}
	existed := inserted.RowsAffected() == 0
	revoked := subject != nil && existed && stored != *subject
	held := false
	var askErr error
	if subject != nil && existed && outlives != nil && ((stored != "" && stored != *subject) || heldEarlier != nil) {
		held, askErr = outlives(ctx, tx, email)
		held = held || askErr != nil
	}
	if revoked {
		if _, err := tx.Exec(ctx, revokeSessionsSQL, email); err != nil {
			return "", false, fmt.Errorf("end the sessions of an address another Google account signs in to now: %w", err)
		}
	}
	var run string
	if principal != nil {
		if run, err = bindPrincipalRun(ctx, tx, email, epoch, *principal); err != nil {
			return "", false, err
		}
	}
	sealed := s.seal.seal(email, refreshToken)
	var signedIn pgx.Row
	if subject == nil {
		signedIn = tx.QueryRow(ctx, `
			update people
			set signed_in_at = now(), refresh_token = $2, confirmed_at = now(), name = coalesce(nullif($3, ''), name),
			    hosted_domain = nullif($4, ''), held_since = null, held_earlier_sub = null, signed_out_at = null
			where email = $1
			returning signin_epoch
		`, email, sealed, safePersonName(name), hostedDomain)
	} else {
		signedIn = tx.QueryRow(ctx, `
			update people
			set signed_in_at = now(), refresh_token = $2, confirmed_at = now(), sub = $3,
			    name = case when $5 then coalesce(nullif($4, ''), name) else nullif($4, '') end,
			    hosted_domain = nullif($6, ''), signed_out_at = null,
			    held_since = case when $7 then clock_timestamp() end,
			    held_earlier_sub = case when $7 then coalesce(held_earlier_sub, nullif($8, '')) end
			where email = $1
			returning signin_epoch
		`, email, sealed, *subject, safePersonName(name), stored == *subject, hostedDomain, held, stored)
	}
	if err := signedIn.Scan(&epoch); err != nil {
		return "", false, fmt.Errorf("record a sign-in: %w", err)
	}
	if principal != nil {
		if err := writePrincipal(ctx, tx, email, run, epoch, *principal); err != nil {
			return "", false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("record a sign-in: %w", err)
	}
	if revoked {
		slog.Warn("dispatch: a sign-in under another Google account ended every session of the address", "email", email)
	}
	if held {
		fields := []any{"email", email}
		if askErr != nil {
			fields = append(fields, "error", askErr)
		}
		slog.Warn("dispatch: a sign-in holds the address while the earlier Google account's personal tokens, machine logins or broker access may still work; an operator ends them, then the new account signs in again", fields...)
	}
	return run, held, nil
}

// membershipColumns is the one read of a people row that Membership and LockForShare answer from:
// the token as stored, the confirmation's age and the read's time on the database's clock, the
// subject, the recorded hold and sign-out, the sign-in, the hosted domain, and whether a row was
// found.
const membershipColumns = `refresh_token, now() - confirmed_at, coalesce(sub, ''),
	coalesce(held_since > signed_in_at, false), coalesce(held_earlier_sub, ''),
	coalesce(signed_out_at > signed_in_at, false), signed_in_at, coalesce(hosted_domain, ''), now(),
	people.email is not null`

// Membership reads email's membership; found is false for a person who never signed in. The
// statement answers one row whether or not people holds email, so even a person with no row is
// answered the database's time of the read (ReadAt), which a hold's answer carries. The
// confirmation's age is the database's: now() minus confirmed_at, both on its clock, so no server
// process's clock takes part and every process judges a confirmation alike. A refresh token that
// does not open (sealed under no key of the signing key set, for another person, or stored in plain
// text) is no refresh token, so the person signs in again, but the read tells it from none
// (Unopenable, with TokenRead and the confirmation's age) and logs it without the value. The read
// writes nothing: the next boot retires a token stored in plain text (RetirePlainRefreshTokens),
// and the person's next sign-in replaces whatever the row holds. The subject is read whatever the
// refresh token holds.
func (s *PgPeopleStore) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	return s.scanMembership(s.pool.QueryRow(ctx, `select `+membershipColumns+` from (select) as asked left join people on people.email = $1`, email), email)
}

// LockForShare reads email's membership as Membership does, inside tx, and takes the row `for
// share` until tx ends: a mint or a scope change calls it before it reads the hold, so a sign-in,
// which takes the row `for update` before it asks its question (signIn), commits its hold either
// before the read or after tx. No row answers no membership, with no read time: a lock cannot be
// taken on the missing side of Membership's outer join.
func (s *PgPeopleStore) LockForShare(ctx context.Context, tx pgx.Tx, email string) (auth.PersonMembership, error) {
	membership, _, err := s.scanMembership(tx.QueryRow(ctx, `select `+membershipColumns+` from people where email = $1 for share`, email), email)
	return membership, err
}

func (s *PgPeopleStore) scanMembership(row pgx.Row, email string) (auth.PersonMembership, bool, error) {
	var sealed *string
	var age *time.Duration
	var signedInAt *time.Time
	var found bool
	var membership auth.PersonMembership
	err := row.Scan(&sealed, &age, &membership.Subject, &membership.Held, &membership.HeldEarlierSub,
		&membership.SignedOut, &signedInAt, &membership.HostedDomain, &membership.ReadAt, &found)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.PersonMembership{}, false, nil
	}
	if err != nil {
		return auth.PersonMembership{}, false, fmt.Errorf("read a person's membership: %w", err)
	}
	if !found {
		return membership, false, nil
	}
	membership.SignedInAt = *signedInAt
	// people's check pairs the two: a row holds both or neither.
	if sealed == nil {
		return membership, true, nil
	}
	membership.TokenRead, membership.ConfirmedAge = *sealed, *age
	refreshToken, err := s.seal.open(email, *sealed)
	if err != nil {
		slog.Warn("dispatch: a stored refresh token did not open; the person signs in again", "email", email, "reason", err.Error())
		membership.Unopenable = true
		return membership, true, nil
	}
	membership.RefreshToken, membership.Confirmed = refreshToken, true
	return membership, true, nil
}

// Confirm records a refresh that confirmed email's Cognito-pool membership at the database's
// now(), with the refresh token to use next (auth.PeopleStore.Confirm).
func (s *PgPeopleStore) Confirm(ctx context.Context, email, refreshToken string) error {
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1`, email, s.seal.seal(email, refreshToken)); err != nil {
		return fmt.Errorf("confirm a person's membership: %w", err)
	}
	return nil
}

// ConfirmSubject records a refresh that confirmed email's domain-mode membership at the database's
// now(), with the refreshed token's hostedDomain (auth.PeopleStore.ConfirmSubject). It writes only
// while the row still records subject and tokenRead, the Google account and the stored token the
// refresh read; a row signed in to since, by another account or by the same one, is left as it is,
// and the confirmation still returns no error. That is safe: the one request whose refresh it was
// passed its generation check before the refresh, another account's sign-in advanced the
// generation, so that browser's next request fails the check, and the same account's sign-in has
// just confirmed the person itself.
func (s *PgPeopleStore) ConfirmSubject(ctx context.Context, email, subject, tokenRead, refreshToken, hostedDomain string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		update people set refresh_token = $2, confirmed_at = now(), hosted_domain = nullif($5, '')
		where email = $1 and sub is not distinct from $3 and refresh_token is not distinct from nullif($4, '')
	`, email, s.seal.seal(email, refreshToken), subject, tokenRead, hostedDomain)
	if err != nil {
		return false, fmt.Errorf("confirm a person's membership: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// End forgets email's refresh token and confirmation, keeping the person.
func (s *PgPeopleStore) End(ctx context.Context, email string) error {
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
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
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1 and refresh_token = $2`, email, plain); err != nil {
		return fmt.Errorf("forget a revoked refresh token: %w", err)
	}
	return nil
}

var _ auth.PeopleStore = (*PgPeopleStore)(nil)

// endWrites is what each end mode writes to email's row ($1) after the sessions end. Keep dates
// the confirmation and the sign-out with one reading of the clock, and dates no confirmation on a
// row with no token, since people's check pairs the two.
var endWrites = map[auth.EndMode]string{
	auth.EndForget: `update people set refresh_token = null, confirmed_at = null where email = $1`,
	auth.EndHold:   `update people set refresh_token = null, confirmed_at = null, held_since = clock_timestamp() where email = $1`,
	auth.EndKeep: `
		update people set confirmed_at = case when refresh_token is not null then clock.stamp end, signed_out_at = clock.stamp
		from (select clock_timestamp() as stamp) clock
		where email = $1`,
}

// EndSubject ends email's domain-mode sign-in only while its row records subject, empty meaning
// none, and tokenRead, the stored token the refresh read, empty meaning none
// (auth.PeopleStore.EndSubject). It locks the row, compares both, and only then advances the
// session generation (revokeSessionsSQL) and writes what mode says (endWrites), all in one
// transaction, so a sign-in, by another account or by the same one, cannot land between the check
// and the writes, and a refusal of a token a later sign-in replaced ends and holds nothing.
func (s *PgPeopleStore) EndSubject(ctx context.Context, email, subject, tokenRead string, mode auth.EndMode) (bool, error) {
	write, ok := endWrites[mode]
	if !ok {
		return false, fmt.Errorf("end a sign-in: no end mode %d", mode)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("end a sign-in: %w", err)
	}
	defer tx.Rollback(ctx)
	var stored string
	var token *string
	err = tx.QueryRow(ctx, `select coalesce(sub, ''), refresh_token from people where email = $1 for update`, email).Scan(&stored, &token)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the subject the end of a sign-in expects: %w", err)
	}
	if stored != subject || (token == nil) != (tokenRead == "") || (token != nil && *token != tokenRead) {
		return false, nil
	}
	if _, err := tx.Exec(ctx, revokeSessionsSQL, email); err != nil {
		return false, fmt.Errorf("end the sessions of a sign-in: %w", err)
	}
	if _, err := tx.Exec(ctx, write, email); err != nil {
		return false, fmt.Errorf("end a person's membership: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("end a sign-in: %w", err)
	}
	return true, nil
}

// KeepAfterSignOut marks email signed out at the database's clock_timestamp(), keeping the
// refresh token and the confirmation for membership checks, while the row's signed_in_at is still
// signedInAt (auth.PeopleStore.KeepAfterSignOut).
func (s *PgPeopleStore) KeepAfterSignOut(ctx context.Context, email string, signedInAt time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `update people set signed_out_at = clock_timestamp() where email = $1 and signed_in_at = $2`, email, signedInAt)
	if err != nil {
		return false, fmt.Errorf("keep a signed-out person's refresh token: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ForgetAfterSignOut forgets email's refresh token and confirmation while the row's signed_in_at
// is still signedInAt (auth.PeopleStore.ForgetAfterSignOut).
func (s *PgPeopleStore) ForgetAfterSignOut(ctx context.Context, email string, signedInAt time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1 and signed_in_at = $2`, email, signedInAt)
	if err != nil {
		return false, fmt.Errorf("forget a signed-out person's refresh token: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ClaimOverdueConfirmation claims the row with a stored refresh token that is due longest, due
// meaning the later of its confirmation and its last attempt (confirm_tried_at) is older than age,
// and dates its attempt at the database's now(). It skips a row another transaction holds,
// so two claimers never take one row. The claim carries both stamps for a guarded release.
func (s *PgPeopleStore) ClaimOverdueConfirmation(ctx context.Context, age time.Duration) (auth.ConfirmationClaim, bool, error) {
	var claim auth.ConfirmationClaim
	known, err := s.claimRow(ctx, `
		with due as (
			select email, confirm_tried_at from people
			where refresh_token is not null
			  and greatest(confirmed_at, confirm_tried_at) < now() - $1::bigint * interval '1 microsecond'
			order by greatest(confirmed_at, confirm_tried_at), email
			limit 1
			for update skip locked
		)
		update people set confirm_tried_at = now()
		from due where people.email = due.email
		returning people.email, people.confirm_tried_at, due.confirm_tried_at
	`, age.Microseconds(), &claim.Email, &claim.TriedAt, &claim.PriorTriedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.ConfirmationClaim{}, false, nil
	}
	if err != nil {
		if !known {
			claim = auth.ConfirmationClaim{}
		}
		return claim, false, fmt.Errorf("claim a membership due for confirmation: %w", err)
	}
	return claim, true, nil
}

// ReleaseOverdueConfirmation restores the previous attempt only if this claim
// still owns the stamp, even if the claim is still committing. Match by email
// to wait for its row lock before comparing the stamp.
func (s *PgPeopleStore) ReleaseOverdueConfirmation(ctx context.Context, claim auth.ConfirmationClaim) error {
	_, err := s.pool.Exec(ctx, `
		update people set confirm_tried_at = case when confirm_tried_at = $2 then $3 else confirm_tried_at end
		where email = $1
	`, claim.Email, claim.TriedAt, claim.PriorTriedAt)
	if err != nil {
		return fmt.Errorf("release an unused confirmation claim: %w", err)
	}
	return nil
}

// ClaimSignedOutHolder claims a signed-out row with a stored refresh token whose last check of
// access that outlives the browser (outliving_checked_at) is missing or older than age, the
// missing first, then the oldest. It dates its check at the database's now() and returns both
// check stamps and the sign-out and sign-in ForgetSignedOut compares. It skips locked rows.
func (s *PgPeopleStore) ClaimSignedOutHolder(ctx context.Context, age time.Duration) (auth.SignedOutClaim, bool, error) {
	var claim auth.SignedOutClaim
	known, err := s.claimRow(ctx, `
		with due as (
			select email, outliving_checked_at from people
			where refresh_token is not null and signed_out_at > signed_in_at
			  and (outliving_checked_at is null or outliving_checked_at < now() - $1::bigint * interval '1 microsecond')
			order by outliving_checked_at nulls first, email
			limit 1
			for update skip locked
		)
		update people set outliving_checked_at = now()
		from due where people.email = due.email
		returning people.email, people.signed_out_at, people.signed_in_at, people.outliving_checked_at, due.outliving_checked_at
	`, age.Microseconds(), &claim.Email, &claim.SignedOutAt, &claim.SignedInAt, &claim.CheckedAt, &claim.PriorCheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.SignedOutClaim{}, false, nil
	}
	if err != nil {
		if !known {
			claim = auth.SignedOutClaim{}
		}
		return claim, false, fmt.Errorf("claim a signed-out person to check: %w", err)
	}
	return claim, true, nil
}

// claimRow reads the stamp before sending COMMIT. If cancellation interrupts
// the update, closing its connection rolls back the transaction, even if
// Postgres finishes the statement. If COMMIT's reply is lost, the caller has
// the stamp and can conditionally release it.
func (s *PgPeopleStore) claimRow(ctx context.Context, query string, ageMicros int64, dest ...any) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		if left <= 0 {
			return false, context.DeadlineExceeded
		}
		millis := (left + time.Millisecond - 1) / time.Millisecond
		if _, err := tx.Exec(ctx, fmt.Sprintf("set local statement_timeout = '%dms'", millis)); err != nil {
			return false, err
		}
	}
	if err := tx.QueryRow(ctx, query, ageMicros).Scan(dest...); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// ReleaseSignedOutHolder restores the previous check date only while this
// unused claim owns the current stamp.
func (s *PgPeopleStore) ReleaseSignedOutHolder(ctx context.Context, claim auth.SignedOutClaim) error {
	_, err := s.pool.Exec(ctx, `
		update people set outliving_checked_at = case when outliving_checked_at = $2 then $3 else outliving_checked_at end
		where email = $1
	`, claim.Email, claim.CheckedAt, claim.PriorCheckedAt)
	if err != nil {
		return fmt.Errorf("release an unused signed-out claim: %w", err)
	}
	return nil
}

// ForgetSignedOut forgets email's refresh token and confirmation while the row still holds the
// sign-out and the sign-in a claim read (ClaimSignedOutHolder), so a sign-in or another sign-out
// since keeps its token.
func (s *PgPeopleStore) ForgetSignedOut(ctx context.Context, email string, signedOutAt, signedInAt time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `
		update people set refresh_token = null, confirmed_at = null
		where email = $1 and signed_out_at = $2 and signed_in_at = $3
	`, email, signedOutAt, signedInAt)
	if err != nil {
		return false, fmt.Errorf("forget a signed-out person's refresh token: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ForgetHostedDomains clears every recorded hosted domain, for an intended change of the
// Workspace's domain, and answers how many rows recorded one. It takes the pool, not a
// PgPeopleStore, because it opens no refresh token: `envoy-dispatch forget-hosted-domains` runs it
// with no signing key, which a PgPeopleStore cannot be built without.
func ForgetHostedDomains(ctx context.Context, pool *store.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, `update people set hosted_domain = null where hosted_domain is not null`)
	if err != nil {
		return 0, fmt.Errorf("forget the recorded hosted domains: %w", err)
	}
	return tag.RowsAffected(), nil
}

// BootPeople is the boot's one read of people. Checkable counts the rows with a stored refresh
// token, whether or not it opens, and a recorded Google account; Held the rows with a recorded
// hold; Uncheckable every row in neither. A row that another account's sign-in holds keeps that
// account's token, so it counts in both of the first two. FullMemberDomains lists, sorted and
// once each, the hosted domains of full members' rows that hold a refresh token.
type BootPeople struct {
	Checkable, Held, Uncheckable int
	FullMemberDomains            []string
}

// BootPeople reads every people row once, in one statement (BootPeople's counts and domains).
func (s *PgPeopleStore) BootPeople(ctx context.Context) (BootPeople, error) {
	var boot BootPeople
	if err := s.pool.QueryRow(ctx, `
		select
			count(*) filter (where checkable),
			count(*) filter (where held),
			count(*) filter (where not checkable and not held),
			coalesce(array_agg(distinct hosted_domain order by hosted_domain) filter (
				where member_kind = 'full' and refresh_token is not null and hosted_domain is not null), '{}')
		from (
			select refresh_token is not null and coalesce(sub, '') <> '' as checkable,
			       coalesce(held_since > signed_in_at, false) as held,
			       member_kind, refresh_token, hosted_domain
			from people) person
	`).Scan(&boot.Checkable, &boot.Held, &boot.Uncheckable, &boot.FullMemberDomains); err != nil {
		return BootPeople{}, fmt.Errorf("read the people the boot counts: %w", err)
	}
	return boot, nil
}

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// RefreshTokenRevoker revokes a refresh token at the sign-in pool that issued it; *oidc.CodeFlow
// is the one Dispatch uses. Its error never carries the token.
type RefreshTokenRevoker interface {
	Revoke(ctx context.Context, refreshToken string) error
}

// PgPeopleStore records the people who have signed in to Dispatch and each sign-in's membership
// (migration 0068), its refresh token sealed (refreshTokenSeal), with the Google account that last
// signed in to the address for a Workspace domain (migration 0112) and whether an invitation
// admitted that sign-in (migration 20261205153954).
type PgPeopleStore struct {
	pool    *Pool
	seal    refreshTokenSeal
	revoker RefreshTokenRevoker
}

// NewPgPeopleStore returns a PeopleStore backed by pool that seals each refresh token under a key
// derived from the current key of keys, the keys session cookies are signed with
// (DISPATCH_SIGNING_KEY), opens one sealed under any of them, and retires one stored in plain text
// by revoking it through revoker, the sign-in pool's code flow. A nil revoker (no sign-in pool)
// revokes nothing: the boot keeps the token, while a sign-in replaces it and logs the failure.
// keys must not be empty.
func NewPgPeopleStore(pool *Pool, keys auth.SigningKeys, revoker RefreshTokenRevoker) *PgPeopleStore {
	return &PgPeopleStore{pool: pool, seal: newRefreshTokenSeal(keys), revoker: revoker}
}

// Record inserts a new signed-in person or stamps a pre-registered person's first sign-in
// without changing their membership. A person who has already signed in takes no row lock.
// Its errors omit email because a header identity can pass a request header value here and
// writeHandlerError logs the error (CodeQL go/clear-text-logging).
func (s *PgPeopleStore) Record(ctx context.Context, email string) error {
	inserted, err := s.pool.Exec(ctx, `
		insert into people (email) values ($1) on conflict (email) do nothing
	`, email)
	if err != nil {
		return fmt.Errorf("record the person a request names: %w", err)
	}
	if inserted.RowsAffected() == 0 {
		if _, err := s.pool.Exec(ctx, `
			update people set signed_in_at = now() where email = $1 and not (`+PersonSignedInFilterSQL+`)
		`, email); err != nil {
			return fmt.Errorf("stamp the person's first sign-in: %w", err)
		}
	}
	return nil
}

// retirePlainBeforeSignIn retires email's refresh token when the row holds it in plain text,
// before a Cognito sign-in (SignIn) replaces it. It runs before any transaction opens, since a
// revoke asks the sign-in pool. When the pool does not revoke it, this logs that at ERROR, naming
// the person to sign out at the pool since no later boot will see the token, and proceeds. A
// Workspace or invited sign-in does not call it: SignInSubjectIn captures the plain token under the
// row lock and SignInCommitted revokes it after commit.
func (s *PgPeopleStore) retirePlainBeforeSignIn(ctx context.Context, email string) error {
	var stored *string
	err := s.pool.QueryRow(ctx, `select refresh_token from people where email = $1`, email).Scan(&stored)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the refresh token the sign-in of %q replaces: %w", email, err)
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

// SignIn records a sign-in through a Cognito sign-in pool, replacing any membership email held
// before (auth.PeopleStore.SignIn), confirmed at the database's now(), as one no invitation
// admitted (invited_sign_in false); the stored subject is neither read nor written. A refresh token
// the row holds in plain text is retired first (retirePlainBeforeSignIn), so the replacement never
// forgets one the pool still accepts.
func (s *PgPeopleStore) SignIn(ctx context.Context, email, refreshToken string) error {
	if err := s.retirePlainBeforeSignIn(ctx, email); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `
		insert into people (email, refresh_token, confirmed_at) values ($1, $2, now())
		on conflict (email) do update
		set signed_in_at = now(), refresh_token = excluded.refresh_token, confirmed_at = excluded.confirmed_at, invited_sign_in = false
	`, email, s.seal.seal(email, refreshToken)); err != nil {
		return fmt.Errorf("record sign-in of %q: %w", email, err)
	}
	return nil
}

// SignInSubject records a sign-in for a Workspace domain (auth.PeopleStore.SignInSubject) in a
// transaction of its own, through SignInSubjectIn, as one the Workspace's hd admitted
// (invited_sign_in false). It retires nothing before the transaction, unlike SignIn: as an invited
// sign-in does, it revokes a refresh token the row held in plain text, which SignInSubjectIn
// captured under the row lock, and logs a warning about ended sessions, both only after commit
// (SignInCommitted).
func (s *PgPeopleStore) SignInSubject(ctx context.Context, email, subject, refreshToken string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("record sign-in of %q: %w", email, err)
	}
	defer tx.Rollback(ctx)
	effects, err := s.SignInSubjectIn(ctx, tx, email, subject, refreshToken, false)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("record sign-in of %q: %w", email, err)
	}
	s.SignInCommitted(ctx, email, effects)
	return nil
}

// SignInEffects holds the plaintext token and session-revocation warning a sign-in defers until
// its transaction commits. Its caller passes it to SignInCommitted only after a successful commit;
// a refused or rolled-back sign-in discards it. The value needs no separate allocation.
type SignInEffects struct {
	plainRefreshToken string
	revokedSessions   bool
}

// SignInSubjectIn records a sign-in under the Google account subject in tx, the caller's
// transaction, replacing any membership email held before, confirmed at the database's now() (the
// start of tx), with invited the rule that admitted it: true for an invitation
// (app.Invitations.SignIn), false for the Workspace's hd (SignInSubject). It returns the effects
// its caller must apply through SignInCommitted only after a successful commit. It creates email's
// row when there is none and then locks it, so two sign-ins to one address take turns, two first
// sign-ins included: the second waits on the first's insert, then reads the subject it committed.
// A new or pre-registered person has no session to end. For a person who has signed in,
// a subject change ends every session of email (revokeSessionsSQL) before it records subject with
// the refresh token. This covers an address Google reassigned and a row that recorded no Google
// account. A revoke that fails fails the call, so the caller's rollback leaves the old subject for
// the next sign-in to revoke again. It captures a replaced plaintext token under the same row lock;
// no issuer request or successful session-revocation warning runs inside the transaction.
func (s *PgPeopleStore) SignInSubjectIn(ctx context.Context, tx pgx.Tx, email, subject, refreshToken string, invited bool) (effects SignInEffects, err error) {
	if _, err := tx.Exec(ctx, `insert into people (email, signed_in_at) values ($1, null) on conflict (email) do nothing`, email); err != nil {
		return effects, fmt.Errorf("record sign-in of %q: %w", email, err)
	}
	var stored, plain string
	var signedIn bool
	if err := tx.QueryRow(ctx, `select coalesce(sub, ''), `+PersonSignedInFilterSQL+`,
		coalesce(case when refresh_token not like '`+sealedRefreshTokenPrefix+`%' then refresh_token end, '')
		from people where email = $1 for update`, email).Scan(&stored, &signedIn, &plain); err != nil {
		return effects, fmt.Errorf("read the sign-in of %q being replaced: %w", email, err)
	}
	effects.plainRefreshToken = plain
	revoked := signedIn && stored != subject
	if revoked {
		if _, err := tx.Exec(ctx, revokeSessionsSQL, email); err != nil {
			return effects, fmt.Errorf("end the sessions of %q, which another Google account signs in to now: %w", email, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		update people
		set signed_in_at = now(), refresh_token = $2, confirmed_at = now(), sub = $3, invited_sign_in = $4
		where email = $1
	`, email, s.seal.seal(email, refreshToken), subject, invited); err != nil {
		return effects, fmt.Errorf("record sign-in of %q: %w", email, err)
	}
	effects.revokedSessions = revoked
	return effects, nil
}

// SignInPasskeyIn stamps the first sign-in of the invited member whose row the settlement
// already locked (access.PrepareInvitedMember). Google's account, refresh token, confirmation
// and invitation flag, and the member kind the settlement chose, are left unchanged.
func (s *PgPeopleStore) SignInPasskeyIn(ctx context.Context, tx pgx.Tx, email string) error {
	if _, err := tx.Exec(ctx, `update people set signed_in_at = now() where email = $1 and signed_in_at is null`, email); err != nil {
		return fmt.Errorf("stamp the person's first passkey sign-in: %w", err)
	}
	return nil
}

// SignInCommitted applies the effects of a committed SignInSubjectIn, after the transaction has
// released its locks: log the sessions it ended and revoke any plaintext token it replaced.
// Retirement changes no row, so it cannot clear the new token. A retirement failure is logged at
// ERROR, naming the person to sign out at the pool, and does not fail a sign-in that already
// committed. A rollback or failed commit must never call this method.
func (s *PgPeopleStore) SignInCommitted(ctx context.Context, email string, effects SignInEffects) {
	if effects.revokedSessions {
		slog.Warn("dispatch: a sign-in under another Google account ended every session of the address", "email", email)
	}
	if effects.plainRefreshToken != "" {
		if err := s.revokePlain(ctx, effects.plainRefreshToken); err != nil {
			slog.Error("dispatch: a sign-in replaced a refresh token the pool did not revoke; sign this person out at the pool", "email", email, "error", err)
		}
	}
}

// Membership reads email's membership; found is false for a person who never signed in. The
// confirmation's age is the database's: now() minus confirmed_at, both on its clock, so no server
// process's clock takes part and every process judges a confirmation alike. A refresh token that
// does not open (sealed under no key of the signing key set, for another person, or stored in plain
// text) is no refresh token: the read answers none, so the person signs in again, and logs that
// without the value. The read writes nothing: the next boot retires a token stored in plain text
// (RetirePlainRefreshTokens), and the person's next sign-in replaces whatever the row holds. The
// subject, whether an invitation admitted the sign-in and when it was recorded are read whatever
// the refresh token holds.
func (s *PgPeopleStore) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	var sealed *string
	var age, passkeyAge *time.Duration
	membership := auth.PersonMembership{}
	err := s.pool.QueryRow(ctx, `select refresh_token, now() - confirmed_at, coalesce(sub, ''), invited_sign_in, signed_in_at,
		(select now() - a.confirmed_at from passkey_accounts a where a.email = people.email)
		from people where email = $1 and `+PersonSignedInFilterSQL, email).
		Scan(&sealed, &age, &membership.Subject, &membership.InvitedSignIn, &membership.SignedInAt, &passkeyAge)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.PersonMembership{}, false, nil
	}
	if err != nil {
		return auth.PersonMembership{}, false, fmt.Errorf("read membership of %q: %w", email, err)
	}
	if passkeyAge != nil {
		membership.PasskeyConfirmed, membership.PasskeyConfirmedAge = true, *passkeyAge
	}
	// people's check pairs the two: a row holds both or neither.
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

// Confirm records a refresh that confirmed email's Cognito-pool membership at the database's
// now(), with the refresh token to use next (auth.PeopleStore.Confirm).
func (s *PgPeopleStore) Confirm(ctx context.Context, email, refreshToken string) error {
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1`, email, s.seal.seal(email, refreshToken)); err != nil {
		return fmt.Errorf("confirm membership of %q: %w", email, err)
	}
	return nil
}

// ConfirmSubject records a refresh that confirmed email's domain-mode membership at the database's
// now() (auth.PeopleStore.ConfirmSubject), through ConfirmSubjectIn's one statement on the pool.
func (s *PgPeopleStore) ConfirmSubject(ctx context.Context, email string, checked auth.PersonMembership, refreshToken string) (bool, error) {
	return s.confirmSubject(ctx, s.pool, email, checked, refreshToken)
}

// ConfirmSubjectIn records, in tx, a refresh that confirmed email's sign-in, at the database's now()
// (the start of tx), with refreshToken sealed, and reports that it wrote: it writes only while the
// row still records the sign-in checked names (checkedSignInSQL), the membership the check read, so
// a row the address signed in to again since, by another Google account or by the same one, is
// left as it is and the confirmation reports false.
func (s *PgPeopleStore) ConfirmSubjectIn(ctx context.Context, tx pgx.Tx, email string, checked auth.PersonMembership, refreshToken string) (bool, error) {
	return s.confirmSubject(ctx, tx, email, checked, refreshToken)
}

// execer runs one statement: the pool, or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (s *PgPeopleStore) confirmSubject(ctx context.Context, q execer, email string, checked auth.PersonMembership, refreshToken string) (bool, error) {
	confirmed, err := q.Exec(ctx, `update people set refresh_token = $5, confirmed_at = now() where email = $1 and `+checkedSignInSQL,
		append(checkedSignInArgs(email, checked), s.seal.seal(email, refreshToken))...)
	if err != nil {
		return false, fmt.Errorf("confirm membership of %q: %w", email, err)
	}
	return confirmed.RowsAffected() == 1, nil
}

// End forgets email's refresh token and confirmation, keeping the person.
func (s *PgPeopleStore) End(ctx context.Context, email string) error {
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
		return fmt.Errorf("end membership of %q: %w", email, err)
	}
	return nil
}

// RetirePlainRefreshTokens retires every refresh token people holds in plain text (retire): one
// stored before Dispatch sealed them, or by a task of that earlier release since, during a roll or
// after a rollback. Dispatch runs it at every boot. It returns how many the pool revoked and how
// many it did not, each of those logged at ERROR naming the person and left in its row for the next
// boot; once ctx is done, each token not yet revoked fails at once. The error is the database's,
// and stops the sweep.
func (s *PgPeopleStore) RetirePlainRefreshTokens(ctx context.Context) (retired, failed int, err error) {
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
			return retired, failed, err
		default:
			retired++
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
	if err := s.revokePlain(ctx, plain); err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1 and refresh_token = $2`, email, plain); err != nil {
		return fmt.Errorf("forget the revoked refresh token of %q: %w", email, err)
	}
	return nil
}

// revokePlain asks the sign-in pool to revoke a plaintext refresh token. It writes no row and is
// called only outside transactions, either before a row is cleared or after a replacement commits.
func (s *PgPeopleStore) revokePlain(ctx context.Context, plain string) error {
	if s.revoker == nil {
		return fmt.Errorf("%w: %w", errNotRevoked, errNoSignInPool)
	}
	if err := s.revoker.Revoke(ctx, plain); err != nil {
		return fmt.Errorf("%w: %w", errNotRevoked, err)
	}
	return nil
}

var _ auth.PeopleStore = (*PgPeopleStore)(nil)

// checkedSignInSQL is true of email's row ($1) while it records the sign-in a check read: the
// subject $2 (empty for none), the time the sign-in was recorded $3 (null for none) and whether an
// invitation admitted it $4. A sign-in recorded since, by any account under any rule, stamps a new
// signed_in_at, so the row then records another sign-in.
const checkedSignInSQL = `coalesce(sub, '') = $2 and signed_in_at is not distinct from $3 and invited_sign_in = $4`

// checkedSignInArgs is checkedSignInSQL's arguments for checked, the membership a check read of
// email's row.
func checkedSignInArgs(email string, checked auth.PersonMembership) []any {
	var signedInAt *time.Time
	if !checked.SignedInAt.IsZero() {
		signedInAt = &checked.SignedInAt
	}
	return []any{email, checked.Subject, signedInAt, checked.InvitedSignIn}
}

// LockCheckedSignIn locks email's row for the rest of tx and reports whether it still records the
// sign-in checked names (checkedSignInSQL), the membership a check read; false for no row. A write
// of the check that decides on more than the row, as app.Invitations.Confirm does on the
// invitation, takes it first, so a sign-in recorded since cannot land between its read and its
// write.
func (s *PgPeopleStore) LockCheckedSignIn(ctx context.Context, tx pgx.Tx, email string, checked auth.PersonMembership) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select `+checkedSignInSQL+` from people where email = $1 for update`, checkedSignInArgs(email, checked)...).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the sign-in the check of %q read: %w", email, err)
	}
	return held, nil
}

// EndSubject ends email's domain-mode sign-in (auth.PeopleStore.EndSubject) in a transaction of its
// own, through EndSubjectIn.
func (s *PgPeopleStore) EndSubject(ctx context.Context, email string, checked auth.PersonMembership) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("end the sign-in of %q: %w", email, err)
	}
	defer tx.Rollback(ctx)
	ended, err := s.EndSubjectIn(ctx, tx, email, checked)
	if err != nil || !ended {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("end the sign-in of %q: %w", email, err)
	}
	return true, nil
}

// EndSubjectIn ends email's sign-in in tx only while its row still records the sign-in checked
// names, the membership the check read: it locks the row and compares (LockCheckedSignIn), and only
// then advances the session generation (revokeSessionsSQL) and forgets the refresh token and
// confirmation, keeping the subject, so a sign-in recorded since cannot land between the check and
// the writes. ended reports that it did.
func (s *PgPeopleStore) EndSubjectIn(ctx context.Context, tx pgx.Tx, email string, checked auth.PersonMembership) (bool, error) {
	held, err := s.LockCheckedSignIn(ctx, tx, email, checked)
	if err != nil || !held {
		return false, err
	}
	if _, err := tx.Exec(ctx, revokeSessionsSQL, email); err != nil {
		return false, fmt.Errorf("end the sessions of %q: %w", email, err)
	}
	if _, err := tx.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
		return false, fmt.Errorf("end membership of %q: %w", email, err)
	}
	return true, nil
}

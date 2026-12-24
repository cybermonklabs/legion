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

type RefreshTokenRevoker interface {
	Revoke(ctx context.Context, refreshToken string) error
}

type PgPeopleStore struct {
	pool    *store.Pool
	seal    refreshTokenSeal
	revoker RefreshTokenRevoker
}

func NewPgPeopleStore(pool *store.Pool, keys auth.SigningKeys, revoker RefreshTokenRevoker) *PgPeopleStore {
	return &PgPeopleStore{pool: pool, seal: newRefreshTokenSeal(keys), revoker: revoker}
}

const lastRequestIsStale = `(last_request_at is null or last_request_at < now() - interval '1 hour')`

func (s *PgPeopleStore) Record(ctx context.Context, email string) error {
	if _, err := s.pool.Exec(ctx, `
		with stale as (
			update people set last_request_at = now() where email = $1 and `+lastRequestIsStale+`
			returning 1
		)
		insert into people (email, last_request_at)
		select $1, now() where not exists (select 1 from stale)
		on conflict (email) do nothing
	`, email); err != nil {
		return fmt.Errorf("record the person a request names: %w", err)
	}
	return nil
}

// RecordRequest only updates the existing person: sign-in records the person before issuing a cookie.
func (s *PgPeopleStore) RecordRequest(ctx context.Context, email string) error {
	if _, err := s.pool.Exec(ctx, `
		update people set last_request_at = now() where email = $1 and `+lastRequestIsStale, email); err != nil {
		return fmt.Errorf("record the last authenticated request: %w", err)
	}
	return nil
}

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

const MaxPersonNameRunes = 256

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

func (s *PgPeopleStore) SignIn(ctx context.Context, email, refreshToken, name string) error {
	_, err := s.signIn(ctx, email, nil, refreshToken, name, nil)
	return err
}

func (s *PgPeopleStore) SignInSubject(ctx context.Context, email, subject, refreshToken, name string) error {
	_, err := s.signIn(ctx, email, &subject, refreshToken, name, nil)
	return err
}

func (s *PgPeopleStore) signIn(ctx context.Context, email string, subject *string, refreshToken, name string, principal *auth.Principal) (string, error) {
	if err := s.retirePlainBeforeSignIn(ctx, email); err != nil {
		return "", err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("record a sign-in: %w", err)
	}
	defer tx.Rollback(ctx)
	inserted, err := tx.Exec(ctx, `insert into people (email) values ($1) on conflict (email) do nothing`, email)
	if err != nil {
		return "", fmt.Errorf("record a sign-in: %w", err)
	}
	var stored string
	var epoch int64
	if err := tx.QueryRow(ctx, `select coalesce(sub, ''), signin_epoch from people where email = $1 for update`, email).Scan(&stored, &epoch); err != nil {
		return "", fmt.Errorf("read the subject a sign-in replaces: %w", err)
	}
	revoked := subject != nil && inserted.RowsAffected() == 0 && stored != *subject
	if revoked {
		if _, err := tx.Exec(ctx, revokeSessionsSQL, email); err != nil {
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
			set signed_in_at = now(), refresh_token = $2, confirmed_at = now(), name = coalesce(nullif($3, ''), name)
			where email = $1
			returning signin_epoch
		`, email, sealed, safePersonName(name))
	} else {
		signedIn = tx.QueryRow(ctx, `
			update people
			set signed_in_at = now(), refresh_token = $2, confirmed_at = now(), sub = $3,
			    name = case when $5 then coalesce(nullif($4, ''), name) else nullif($4, '') end
			where email = $1
			returning signin_epoch
		`, email, sealed, *subject, safePersonName(name), stored == *subject)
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

func (s *PgPeopleStore) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	var sealed *string
	var age *time.Duration
	membership := auth.PersonMembership{}
	err := s.pool.QueryRow(ctx, `select refresh_token, now() - confirmed_at, coalesce(sub, '') from people where email = $1`, email).Scan(&sealed, &age, &membership.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.PersonMembership{}, false, nil
	}
	if err != nil {
		return auth.PersonMembership{}, false, fmt.Errorf("read a person's membership: %w", err)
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

func (s *PgPeopleStore) Confirm(ctx context.Context, email, refreshToken string) error {
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1`, email, s.seal.seal(email, refreshToken)); err != nil {
		return fmt.Errorf("confirm a person's membership: %w", err)
	}
	return nil
}

func (s *PgPeopleStore) ConfirmSubject(ctx context.Context, email, subject, refreshToken string) error {
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = $2, confirmed_at = now() where email = $1 and sub is not distinct from $3`, email, s.seal.seal(email, refreshToken), subject); err != nil {
		return fmt.Errorf("confirm a person's membership: %w", err)
	}
	return nil
}

func (s *PgPeopleStore) End(ctx context.Context, email string) error {
	if _, err := s.pool.Exec(ctx, `update people set refresh_token = null, confirmed_at = null where email = $1`, email); err != nil {
		return fmt.Errorf("end a person's membership: %w", err)
	}
	return nil
}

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

func (s *PgPeopleStore) EndSubject(ctx context.Context, email, subject string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("end a sign-in: %w", err)
	}
	defer tx.Rollback(ctx)
	var stored string
	err = tx.QueryRow(ctx, `select coalesce(sub, '') from people where email = $1 for update`, email).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the subject the end of a sign-in expects: %w", err)
	}
	if stored != subject {
		return false, nil
	}
	if _, err := tx.Exec(ctx, revokeSessionsSQL, email); err != nil {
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

package peoplestore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// SignInPrincipal records a verified sign-in through a Cognito sign-in pool as SignIn does, with
// the ID token's hostedDomain, and in the same transaction binds principal, the account the pool's
// verified ID token names, to email's browsers (auth.PrincipalStore.SignInPrincipal). It answers
// the binding's run, which the browser's principal cookie carries (auth.IssuePrincipalSession).
func (s *PgPeopleStore) SignInPrincipal(ctx context.Context, email, refreshToken, name, hostedDomain string, principal auth.Principal) (string, error) {
	if !principal.Valid() {
		return "", fmt.Errorf("record a verified sign-in: %w", errNoPrincipal)
	}
	run, _, err := s.signIn(ctx, email, nil, refreshToken, name, hostedDomain, nil, &principal)
	return run, err
}

// SignInSubjectPrincipal records a verified sign-in for a Workspace domain as SignInSubject does,
// ending the address's sessions where another Google account held it and asking outlives where
// SignInSubject asks it, and in the same transaction binds principal to email's browsers
// (auth.PrincipalStore.SignInSubjectPrincipal), answering the binding's run and whether the
// sign-in recorded a hold.
func (s *PgPeopleStore) SignInSubjectPrincipal(ctx context.Context, email, subject, refreshToken, name, hostedDomain string, outlives auth.SignInOutlivingAsk, principal auth.Principal) (string, bool, error) {
	if !principal.Valid() {
		return "", false, fmt.Errorf("record a verified sign-in: %w", errNoPrincipal)
	}
	return s.signIn(ctx, email, &subject, refreshToken, name, hostedDomain, outlives, &principal)
}

var errNoPrincipal = errors.New("the verified sign-in names no issuer and subject")

func bindPrincipalRun(ctx context.Context, tx pgx.Tx, email string, epoch int64, principal auth.Principal) (string, error) {
	var bound auth.Principal
	var run string
	var boundEpoch int64
	err := tx.QueryRow(ctx, `select issuer, subject, run::text, signin_epoch from browser_principals where email = $1 for update`, email).
		Scan(&bound.Issuer, &bound.Subject, &run, &boundEpoch)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return "", fmt.Errorf("read the browser principal a sign-in replaces: %w", err)
	case boundEpoch == epoch && bound == principal:
		return run, nil
	}
	return uuid.NewString(), nil
}

func writePrincipal(ctx context.Context, tx pgx.Tx, email, run string, epoch int64, principal auth.Principal) error {
	if _, err := tx.Exec(ctx, `
		insert into browser_principals (email, issuer, subject, run, signin_epoch) values ($1, $2, $3, $4::text::uuid, $5)
		on conflict (email) do update
		set issuer = excluded.issuer, subject = excluded.subject, run = excluded.run,
			signin_epoch = excluded.signin_epoch, bound_at = now()
	`, email, principal.Issuer, principal.Subject, run, epoch); err != nil {
		return fmt.Errorf("bind a person's browser principal: %w", err)
	}
	return nil
}

func (s *PgPeopleStore) BoundPrincipal(ctx context.Context, email, run string) (auth.Principal, bool, error) {
	parsed, err := uuid.Parse(run)
	if err != nil {
		return auth.Principal{}, false, nil
	}
	var principal auth.Principal
	err = s.pool.QueryRow(ctx, `
		select b.issuer, b.subject
		from browser_principals b
		join people p on p.email = b.email
		where b.email = $1 and b.run = $2::text::uuid and b.signin_epoch = p.signin_epoch
	`, email, parsed.String()).Scan(&principal.Issuer, &principal.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.Principal{}, false, nil
	}
	if err != nil {
		return auth.Principal{}, false, fmt.Errorf("read a person's browser principal: %w", err)
	}
	return principal, true, nil
}

var _ auth.PrincipalStore = (*PgPeopleStore)(nil)

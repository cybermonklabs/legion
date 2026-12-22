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

// errNoPrincipal refuses a principal sign-in whose principal names no account: an empty issuer or
// subject, which no verified sign-in has.
var errNoPrincipal = errors.New("the verified sign-in names no issuer and subject")

// bindPrincipalRun takes email's browser_principals row `for update`, in the sign-in's transaction
// tx and after people's row (signIn), and answers the run the sign-in binds: the row's own when
// the row's signin_epoch is epoch, the epoch people held before this sign-in, and it names
// principal, so the same account signing in on another browser keeps every browser it already
// holds; and a new one otherwise. So a row no verified sign-in has bound since a sign-in of the
// release before moved people's epoch, one of another account (an address given to another
// subject, or another issuer naming the same subject), and no row at all, each draw a new run, and
// a principal cookie of an earlier run never binds again.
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

// writePrincipal writes email's browser_principals row in the sign-in's transaction tx: principal
// bound at run, at epoch, the sign-in epoch the sign-in's own write of people left.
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

// BoundPrincipal is the principal email's browsers hold at run while that binding stands
// (auth.PrincipalStore.BoundPrincipal): the row's run is run, and its signin_epoch is people's own,
// so no sign-in has written people since a verified one bound it, a sign-in of the release before
// included. found is false for any other row, for no row, and for a run that is no binding's.
// It reads one row of each table and writes nothing.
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

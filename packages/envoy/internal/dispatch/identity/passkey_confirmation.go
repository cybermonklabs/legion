package identity

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/fold"
)

// PasskeyConfirmer confirms a passkey sign-in's invitation without contacting Google's issuer.
// A failed invitation read answers ErrInvitationsUnreadable and changes nothing.
type PasskeyConfirmer interface {
	Confirm(ctx context.Context, email string) error
}

var _ PasskeyConfirmer = (*Passkeys)(nil)

// Confirm rechecks an account under its lock, in the same transaction as the invitation read
// and its renewal or end. It never revives a confirmation a deletion or an earlier end cleared.
func (p *Passkeys) Confirm(ctx context.Context, email string) error {
	login := fold.Login(email)
	var confirmed bool
	err := pgx.BeginFunc(ctx, p.store, func(tx pgx.Tx) error {
		account, found, err := p.store.LockAccountTx(ctx, tx, login)
		if err != nil || !found || !account.Confirmed {
			return err
		}
		confirmed, err = p.recheckLockedTx(ctx, tx, login)
		return err
	})
	if err != nil {
		return err
	}
	if !confirmed {
		p.Cache.ForgetLogin(login)
		return ErrNoIdentity
	}
	return nil
}

// admitted reads the invitation in the locked account's transaction. The Workspace check has no
// external dependency; a Workspace address needs no invitation read to refuse its passkey.
func (p *Passkeys) admitted(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	if p.WorkspaceAddress(email) {
		return false, nil
	}
	return p.readListing(ctx, tx, email)
}

func (p *Passkeys) readListing(ctx context.Context, q store.Queryer, email string) (bool, error) {
	invited, err := p.invited(ctx, q, email)
	if err != nil {
		return false, fmt.Errorf("%w: %w", ErrInvitationsUnreadable, err)
	}
	return invited, nil
}

// recheckLockedTx ends the locked account's passkey sign-in when its email is no longer admitted,
// and otherwise renews its confirmation, answering whether it renewed one.
func (p *Passkeys) recheckLockedTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	admitted, err := p.admitted(ctx, tx, email)
	if err != nil {
		return false, err
	}
	if !admitted {
		_, err = store.EndPasskeySignInTx(ctx, tx, email)
		return false, err
	}
	return p.store.ConfirmLockedTx(ctx, tx, email)
}

func (p *Passkeys) end(ctx context.Context, email string) error {
	err := pgx.BeginFunc(ctx, p.store, func(tx pgx.Tx) error {
		_, err := store.EndPasskeySignInTx(ctx, tx, email)
		return err
	})
	if err == nil {
		p.Cache.ForgetLogin(email)
	}
	return err
}

// SweepUninvited checks only due accounts that still hold a passkey, including people with no
// session. Each account is locked before its invitation is read. A failed account changes
// nothing, is logged, and does not stop the next account. An ended account is never selected
// again; an invited one gets a fresh confirmation even if its previous confirmation was null.
func (p *Passkeys) SweepUninvited(ctx context.Context) error {
	emails, err := p.store.AccountsDueForSweep(ctx, MembershipMaxAge)
	if err != nil {
		return err
	}
	for _, email := range emails {
		var ended bool
		err := pgx.BeginFunc(ctx, p.store, func(tx pgx.Tx) error {
			due, err := p.store.LockAccountDueForSweepTx(ctx, tx, email, MembershipMaxAge)
			if err != nil || !due {
				return err
			}
			confirmed, err := p.recheckLockedTx(ctx, tx, email)
			ended = err == nil && !confirmed
			return err
		})
		if err != nil {
			slog.Warn("dispatch: the passkey account could not be checked; its sign-in is kept", "email", email, "error", err)
		}
		if ended && err == nil {
			p.Cache.ForgetLogin(email)
		}
	}
	return nil
}

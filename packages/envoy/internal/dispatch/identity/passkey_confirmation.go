package identity

import (
	"context"
	"fmt"
	"log/slog"
	"time"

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

// endUnadmittedTx ends the passkey sign-in of an account its caller locked (LockAccountTx) unless
// its listing admits it, and answers whether it does. It reads the listing under the email's link
// lock (store.LockPasskeyLinks), which a link's mint takes before its own listing read
// (store.MakeLinkTx): a relisting and a link minted after this read wait for the end, and a link
// minted before it was minted for a listing this read sees.
func (p *Passkeys) endUnadmittedTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	if err := store.LockPasskeyLinks(ctx, tx, fold.Login(email)); err != nil {
		return false, err
	}
	admitted, err := p.admitted(ctx, tx, email)
	if err != nil || admitted {
		return admitted, err
	}
	_, err = store.EndPasskeySignInTx(ctx, tx, email)
	return false, err
}

func (p *Passkeys) recheckLockedTx(ctx context.Context, tx pgx.Tx, email string) (bool, error) {
	admitted, err := p.endUnadmittedTx(ctx, tx, email)
	if err != nil || !admitted {
		return false, err
	}
	return p.store.ConfirmLockedTx(ctx, tx, email)
}

// end ends the passkey sign-in of a refused sign-in in a transaction of its own, after the
// refusal's transaction rolled back. It locks the account and reads the listing again
// (endUnadmittedTx), so a relisting, a new link or an enrollment that committed since the refusal
// keeps what it made.
func (p *Passkeys) end(ctx context.Context, email string) error {
	err := pgx.BeginFunc(ctx, p.store, func(tx pgx.Tx) error {
		if _, _, err := p.store.LockAccountTx(ctx, tx, email); err != nil {
			return err
		}
		_, err := p.endUnadmittedTx(ctx, tx, email)
		return err
	})
	if err == nil {
		p.Cache.ForgetLogin(email)
	}
	return err
}

// SweepDueAge is how old a passkey confirmation is when a sweep that passes every interval checks
// it again. It leaves three intervals before MembershipMaxAge, so a pass that runs late still
// renews an invited account before requests find its confirmation lapsed and wait on a recheck
// (Membership.confirm), and ends an uninvited one that has no request to end it. The hour itself
// does not rest on the sweep: every confirmation of the address refuses once the passkey's has
// lapsed, until a recheck renews it. An interval too long to keep that margin checks accounts half
// an hour old.
func SweepDueAge(interval time.Duration) time.Duration {
	return MembershipMaxAge - min(3*interval, MembershipMaxAge/2)
}

// SweepUninvited checks only due accounts (SweepDueAge) that still hold a passkey, including people
// with no session. Each account is locked before its invitation is read. A failed account changes
// nothing, is logged, and does not stop the next account. An ended account is never selected
// again; an invited one gets a fresh confirmation even if its previous confirmation was null.
func (p *Passkeys) SweepUninvited(ctx context.Context, interval time.Duration) error {
	dueAge := SweepDueAge(interval)
	emails, err := p.store.AccountsDueForSweep(ctx, dueAge)
	if err != nil {
		return err
	}
	for _, email := range emails {
		var ended bool
		err := pgx.BeginFunc(ctx, p.store, func(tx pgx.Tx) error {
			due, err := p.store.LockAccountDueForSweepTx(ctx, tx, email, dueAge)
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

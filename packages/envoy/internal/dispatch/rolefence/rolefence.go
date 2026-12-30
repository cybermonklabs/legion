// Package rolefence keeps what a former holder of a role does from counting as the role's. Each new
// holder of a role gets a higher epoch from Envoy's role service, and each effect that Dispatch records
// in a role's name goes through Raise in its own transaction.
package rolefence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// ErrSuperseded says that an effect of the role was already recorded under a higher epoch.
var ErrSuperseded = errors.New("a later holder of the role has already acted")

// Raise stores epoch as the role's, or answers ErrSuperseded where the stored one is higher. In either
// case tx holds the lock of the role's row until it ends, which puts two effects of one role in order.
// So a transaction that raises several roles raises them in the order of their claim keys
// (contracts.RoleClaimOf). ErrSuperseded leaves tx usable: the caller chooses whether to end it.
func Raise(ctx context.Context, tx pgx.Tx, role string, epoch uint64) error {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return fmt.Errorf("raise the epoch of role %q: %w", role, err)
	}
	var stored uint64
	err = tx.QueryRow(ctx, `
		insert into role_epochs (role, holder_epoch) values ($1, $2)
		on conflict (md5(role)) do update set holder_epoch = excluded.holder_epoch, raised_at = excluded.raised_at
		where excluded.holder_epoch >= role_epochs.holder_epoch
		returning holder_epoch
	`, claim.Key, epoch).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("role %s at epoch %d: %w", claim.Key, epoch, ErrSuperseded)
	}
	if err != nil {
		return fmt.Errorf("raise the epoch of role %s to %d: %w", claim.Key, epoch, err)
	}
	return nil
}

// Querier is what Check reads with: a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Check answers what Raise would, and neither stores the epoch nor locks the role's row. So another
// effect of the role can still come between it and an effect that relies on it.
func Check(ctx context.Context, q Querier, role string, epoch uint64) error {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return fmt.Errorf("check the epoch of role %q: %w", role, err)
	}
	var superseded bool
	if err := q.QueryRow(ctx, `
		select exists (select from role_epochs where md5(role) = md5($1) and holder_epoch > $2)
	`, claim.Key, epoch).Scan(&superseded); err != nil {
		return fmt.Errorf("check the epoch of role %s against %d: %w", claim.Key, epoch, err)
	}
	if superseded {
		return fmt.Errorf("role %s at epoch %d: %w", claim.Key, epoch, ErrSuperseded)
	}
	return nil
}

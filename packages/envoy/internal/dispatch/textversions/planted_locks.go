package textversions

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func plantedTesterSessionLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_lock($1)", int64(7287))
	return err
}

func plantedTesterSessionLockShared(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_lock_shared($1)", int64(7287))
	return err
}

func plantedTesterSessionLockTwoKeys(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_lock($1, $2)", int32(72), int32(87))
	return err
}

func plantedTesterXactLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", int64(7287))
	return err
}

func plantedTesterXactLockShared(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock_shared($1)", int64(7287))
	return err
}

func plantedTesterXactLockTwoKeys(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1, $2)", int32(72), int32(87))
	return err
}

func plantedTesterRowLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select 1 from issues where key = $1 for no key update", "INFRA-7287")
	return err
}

func plantedTesterOwnerLockExclusive(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select public.owner_lock('exclusive', $1, $2::text[], 0, 0)", "INFRA", []string{"INFRA-7287"})
	return err
}

func plantedTesterOwnerLockShared(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select public.owner_lock('shared', $1, $2::text[], 0, 0)", "INFRA", []string{"INFRA-7287"})
	return err
}

func plantedTesterTableLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "lock table issue_facts_cursor in share row exclusive mode")
	return err
}

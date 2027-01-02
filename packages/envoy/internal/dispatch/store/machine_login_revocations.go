package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const machineLoginApprovalsLockSQL = `select %s(hashtextextended('machine_login_approvals:' || lower(btrim($1)), 0))`

func LockMachineLoginApprovals(ctx context.Context, tx pgx.Tx, email string) error {
	if err := LockAdvisory(ctx, tx, AdvisoryLock{Key: `hashtextextended('machine_login_approvals:' || lower(btrim($1)), 0)`, Arg: email}); err != nil {
		return fmt.Errorf("wait for a person's machine-login approvals in flight: %w", err)
	}
	return nil
}

func RecordMachineLoginRevocation(ctx context.Context, tx pgx.Tx, email string) error {
	if err := tryMachineLoginApprovals(ctx, tx, email); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into machine_login_revocations (email) values (lower(btrim($1)))
		on conflict (email) do update
		set generation = machine_login_revocations.generation + 1, recorded_at = clock_timestamp(), done_at = null
	`, email); err != nil {
		return fmt.Errorf("record the revocation of a person's machine logins: %w", err)
	}
	return nil
}

var ErrMachineLoginApprovalInFlight = errors.New("store: another holder has the person's machine-login approval lock")

func tryMachineLoginApprovals(ctx context.Context, tx pgx.Tx, email string) error {
	var held bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(machineLoginApprovalsLockSQL, "pg_try_advisory_xact_lock"), email).Scan(&held); err != nil {
		return fmt.Errorf("take a person's machine-login approval lock: %w", err)
	}
	if !held {
		return ErrMachineLoginApprovalInFlight
	}
	return nil
}

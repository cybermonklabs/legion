package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type MachineLoginRevocations struct {
	pool    *Pool
	judgeAt *time.Time
}

func NewMachineLoginRevocations(pool *Pool) *MachineLoginRevocations {
	return &MachineLoginRevocations{pool: pool}
}

type OwedMachineLoginRevocation struct {
	Email      string
	Generation int64
	RecordedAt time.Time
	ClaimedAt  time.Time
}

const machineLoginApprovalsSQL = `from (
		select distinct hashtextextended('machine_login_approvals:' || lower(btrim(person.email)), 0) as key
		from unnest($1::text[]) as person (email)
		order by key offset 0) as approvals`

// LockMachineLoginApprovals waits, for the rest of tx, for the machine-login approval lock of each
// of emails. It takes them in the order of the locks' keys, whatever the order of emails, so two
// transactions that each name several of the same people wait on each other in no cycle.
func LockMachineLoginApprovals(ctx context.Context, tx pgx.Tx, emails ...string) error {
	if len(emails) == 0 {
		return nil
	}
	if err := ExecLockWait(ctx, tx, `select count(pg_advisory_xact_lock(approvals.key)) `+machineLoginApprovalsSQL, emails); err != nil {
		return fmt.Errorf("wait for a person's machine-login approvals in flight: %w", err)
	}
	return nil
}

// RecordMachineLoginRevocation records that the revocation of the machine logins of each of emails
// is owed. It takes each approval lock without waiting, and records nothing where another
// transaction holds one: ErrMachineLoginApprovalInFlight.
func RecordMachineLoginRevocation(ctx context.Context, tx pgx.Tx, emails ...string) error {
	if len(emails) == 0 {
		return nil
	}
	if err := tryMachineLoginApprovals(ctx, tx, emails...); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into machine_login_revocations (email)
		select distinct lower(btrim(person.email)) from unnest($1::text[]) as person (email)
		on conflict (email) do update
		set generation = machine_login_revocations.generation + 1, recorded_at = clock_timestamp(), done_at = null
	`, emails); err != nil {
		return fmt.Errorf("record the revocation of a person's machine logins: %w", err)
	}
	return nil
}

var ErrMachineLoginApprovalInFlight = errors.New("store: another holder has the person's machine-login approval lock")

func tryMachineLoginApprovals(ctx context.Context, tx pgx.Tx, emails ...string) error {
	var held bool
	if err := tx.QueryRow(ctx, `select bool_and(pg_try_advisory_xact_lock(approvals.key)) `+machineLoginApprovalsSQL, emails).Scan(&held); err != nil {
		return fmt.Errorf("take a person's machine-login approval lock: %w", err)
	}
	if !held {
		return ErrMachineLoginApprovalInFlight
	}
	return nil
}

func HoldMachineLoginApprovals(ctx context.Context, tx pgx.Tx, email string) (owed bool, err error) {
	if err := tryMachineLoginApprovals(ctx, tx, email); err != nil {
		return false, err
	}
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from machine_login_revocations where email = lower(btrim($1)) and done_at is null)
	`, email).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether the revocation of a person's machine logins is owed: %w", err)
	}
	return owed, nil
}

func (m *MachineLoginRevocations) Claim(ctx context.Context, retry time.Duration, limit int) ([]OwedMachineLoginRevocation, error) {
	rows, err := m.pool.Query(ctx, `
		with picked as (
			select r.email from machine_login_revocations r
			where r.done_at is null and (r.tried_at is null or r.tried_at <= coalesce($3::timestamptz, now()) - make_interval(secs => $1))
			order by r.tried_at is not null, r.tried_at, r.recorded_at
			limit $2
			for update of r skip locked
		)
		update machine_login_revocations r set tried_at = coalesce($3::timestamptz, now())
		from picked
		where r.email = picked.email
		returning r.email, r.generation, r.recorded_at, r.tried_at
	`, retry.Seconds(), limit, m.judgeAt)
	if err != nil {
		return nil, fmt.Errorf("claim the owed machine-login revocations: %w", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[OwedMachineLoginRevocation])
	if err != nil {
		return nil, fmt.Errorf("claim the owed machine-login revocations: %w", err)
	}
	return owed, nil
}

func (m *MachineLoginRevocations) Settle(ctx context.Context, owed OwedMachineLoginRevocation, after time.Duration) (bool, error) {
	tag, err := m.pool.Exec(ctx, `
		update machine_login_revocations set done_at = now()
		where email = $1 and generation = $2 and done_at is null
			and recorded_at <= $3::timestamptz - make_interval(secs => $4)
	`, owed.Email, owed.Generation, owed.ClaimedAt, after.Seconds())
	if err != nil {
		return false, fmt.Errorf("settle the revocation of %s's machine logins: %w", owed.Email, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (m *MachineLoginRevocations) Sendable(ctx context.Context, owed OwedMachineLoginRevocation, within time.Duration) (bool, error) {
	var sendable bool
	err := m.pool.QueryRow(ctx, `
		select exists (select 1 from machine_login_revocations
			where email = $1 and generation = $2 and done_at is null
				and tried_at > coalesce($4::timestamptz, clock_timestamp()) - make_interval(secs => $3))
	`, owed.Email, owed.Generation, within.Seconds(), m.judgeAt).Scan(&sendable)
	if err != nil {
		return false, fmt.Errorf("read whether the revocation of %s's machine logins may still be sent: %w", owed.Email, err)
	}
	return sendable, nil
}

func (m *MachineLoginRevocations) NextDue(ctx context.Context, retry time.Duration) (wait time.Duration, due bool, err error) {
	var micros *int64
	if err := m.pool.QueryRow(ctx, `
		select ceil(extract(epoch from min(coalesce(tried_at + make_interval(secs => $1), now())) - now()) * 1000000)::bigint
		from machine_login_revocations where done_at is null
	`, retry.Seconds()).Scan(&micros); err != nil {
		return 0, false, fmt.Errorf("read when the next machine-login revocation is due: %w", err)
	}
	if micros == nil {
		return 0, false, nil
	}
	return time.Duration(*micros) * time.Microsecond, true, nil
}

func (m *MachineLoginRevocations) Owed(ctx context.Context) (count int64, oldest time.Duration, err error) {
	var micros int64
	if err := m.pool.QueryRow(ctx, `
		select count(*), coalesce(ceil(extract(epoch from now() - min(recorded_at)) * 1000000), 0)::bigint
		from machine_login_revocations where done_at is null
	`).Scan(&count, &micros); err != nil {
		return 0, 0, fmt.Errorf("read the owed machine-login revocations: %w", err)
	}
	return count, time.Duration(micros) * time.Microsecond, nil
}

func (m *MachineLoginRevocations) Owing(ctx context.Context, email string) (owed bool, generation int64, err error) {
	err = m.pool.QueryRow(ctx, `
		select done_at is null, generation from machine_login_revocations where email = lower(btrim($1))
	`, email).Scan(&owed, &generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("read the revocation of %s's machine logins: %w", email, err)
	}
	return owed, generation, nil
}

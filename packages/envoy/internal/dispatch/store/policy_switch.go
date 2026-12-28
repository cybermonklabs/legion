package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrRowSecurityNotReady refuses a write that would hide rows from somebody while a request can still run without the
// row policies. The text around it names database logins, so an answer to a caller needs words of its own.
var ErrRowSecurityNotReady = errors.New("nothing can be hidden yet")

type rowSecurityCondition func(context.Context, Queryer) ([]string, error)

// rowSecurityConditions are what has to hold before row security is turned on. Each answers what is missing, in words
// for the operator, and nothing where it holds.
var rowSecurityConditions = []rowSecurityCondition{keyFillsLeft, partitionsLeftOpen, keyChecksMissing}

// keyChecksMissing names each table with a key column that can be null and no validated check that it is not. The
// policies let a full member read a row whose key is null, so without the check such a row would show what is hidden.
func keyChecksMissing(ctx context.Context, q Queryer) ([]string, error) {
	var tables, columns []string
	for name, table := range RowSecurityClasses {
		if !table.installed() || table.TargetOnly {
			continue
		}
		for _, column := range RowSecurityClasses.KeyColumns(name) {
			tables, columns = append(tables, name), append(columns, column)
		}
	}
	var unchecked []string
	if err := q.QueryRow(ctx, `select array(select distinct key.table_name from unnest($1::text[], $2::text[]) key(table_name, column_name)
		join pg_attribute a on a.attrelid = to_regclass('public.' || key.table_name) and a.attname = key.column_name and not a.attnotnull
		where not exists (select from pg_constraint c where c.conrelid = a.attrelid and c.contype = 'c' and c.convalidated
			and c.conname = key.table_name || $3) order by 1)`, tables, columns, rowSecurityKeyCheckSuffix).Scan(&unchecked); err != nil {
		return nil, fmt.Errorf("read which stored keys have a validated check: %w", err)
	}
	if len(unchecked) == 0 {
		return nil, nil
	}
	return []string{"the database has no validated checks of the stored keys of " + strings.Join(unchecked, ", ")}, nil
}

// LockRestriction takes the lock that a write which hides rows from somebody holds until it commits. It has to be the
// first lock of its transaction: access.SetMemberKind takes the locks of projects after it, so a write that takes them in
// the other order can deadlock with that one.
func LockRestriction(ctx context.Context, tx pgx.Tx) error {
	if err := ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-privacy-answer'), 0)`); err != nil {
		return fmt.Errorf("take the lock of a write that hides rows: %w", err)
	}
	return nil
}

// RequireRowSecurity takes LockRestriction for tx and answers ErrRowSecurityNotReady while a request can still run
// without the row policies: row security is off, turning it on is not finished, or a transaction is open that began
// before it was seen to be on. tx itself counts as such a transaction.
//
// tx then shares the row of the switch until it ends. Turning row security off writes that row before it asks what is
// hidden, so it waits for each write that shares it, whether or not that one holds LockRestriction too, and sees what it
// hid. The row needs no place in the order of the locks: such writes share it, and turning row security on or off takes
// no other lock.
func RequireRowSecurity(ctx context.Context, tx pgx.Tx) error {
	var isolation string
	if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation')`).Scan(&isolation); err != nil {
		return fmt.Errorf("read the isolation of a write that hides rows: %w", err)
	}
	if isolation != "read committed" {
		return fmt.Errorf("%w: a %s transaction reads the switch as it was before the lock", ErrRowSecurityNotReady, isolation)
	}
	if err := LockRestriction(ctx, tx); err != nil {
		return err
	}
	return AsOwner(ctx, tx, OwnerReadsAccess, func(tx pgx.Tx) error {
		if err := ExecLockWait(ctx, tx, `select from public.row_security_switch for share`); err != nil {
			return fmt.Errorf("share the row of the row security switch: %w", err)
		}
		_, gaps, err := switchGaps(ctx, tx)
		if err != nil {
			return err
		}
		if len(gaps) > 0 {
			return fmt.Errorf("%w: %s", ErrRowSecurityNotReady, gaps[0])
		}
		return nil
	})
}

// RowSecurityGaps answers since when row security is on, null while it is off, and all that Dispatch finds in the way of
// the first private project or limited person, in words for the operator. RequireRowSecurity asks for less: it holds back
// what would show a hidden row, and the rest is for the operator to wait for.
func (s *Store) RowSecurityGaps(ctx context.Context) (since *time.Time, gaps []string, err error) {
	return s.rowSecurityGaps(ctx, rowSecurityConditions)
}

const gapsBesideConditionsSQL = `select
	array(select 'row security has been on for less than 24 hours'::text from public.row_security_switch where seen_at > now() - interval '24 hours')
	|| array(select 'the record of who used each session has no start, which the first limited person needs'::text
		where not exists (select from public.session_history_complete))`

func (s *Store) rowSecurityGaps(ctx context.Context, conditions []rowSecurityCondition) (since *time.Time, gaps []string, err error) {
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		if since, gaps, err = switchGaps(ctx, tx); err != nil {
			return err
		}
		missing, err := missingConditions(ctx, tx, conditions)
		if err != nil {
			return err
		}
		var beside []string
		if err := tx.QueryRow(ctx, gapsBesideConditionsSQL).Scan(&beside); err != nil {
			return fmt.Errorf("read what the first hidden row waits for: %w", err)
		}
		gaps = slices.Concat(gaps, missing, beside)
		return nil
	})
	return since, gaps, err
}

func switchGaps(ctx context.Context, tx pgx.Tx) (since *time.Time, gaps []string, err error) {
	var seen *time.Time
	if err := tx.QueryRow(ctx, `select turned_on_at, seen_at from public.row_security_switch`).Scan(&since, &seen); err != nil {
		return nil, nil, fmt.Errorf("read the switch of row security: %w", err)
	}
	if since == nil {
		return nil, []string{"row security is off"}, nil
	}
	if seen == nil {
		return since, []string{"turning row security on is not finished: run `envoy-dispatch row-security on` again"}, nil
	}
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return nil, nil, fmt.Errorf("read the open transactions afresh: %w", err)
	}
	if err := tx.QueryRow(ctx, transactionsFromBeforeSQL, *seen).Scan(&gaps); err != nil {
		return nil, nil, fmt.Errorf("read the open transactions: %w", err)
	}
	return since, gaps, nil
}

// transactionsFromBeforeSQL names the open transactions that began at $1 or before it, of each login that may take a role
// of the requests or works as the tables' owner. A request from before the switch works as OpenRole, whose logins need
// not be members of RequestRole. PostgreSQL shows a start only to a role with the rights of that login, and one that is
// null counts as before: a comparison alone would pass over it.
const transactionsFromBeforeSQL = `with in_transaction as materialized (
	select pid from pg_locks where locktype = 'virtualxid'
)
select array(
	select format('process %s of the login %s is in a transaction %s', a.pid, a.usename, coalesce(
		'from ' || to_char(a.xact_start at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), 'whose start cannot be read'))
	from pg_stat_activity a
	where a.datname = current_database()
		and (pg_has_role(a.usesysid, '` + RequestRole + `', 'member')
			or pg_has_role(a.usesysid, '` + OpenRole + `', 'member')
			or pg_has_role(a.usesysid, (select relowner from pg_class where oid = 'public.projects'::regclass), 'member'))
		and (a.xact_start <= $1
			or a.xact_start is null and a.state is distinct from 'idle' and a.pid in (select pid from in_transaction))
	order by a.xact_start nulls first, a.pid
)`

func missingConditions(ctx context.Context, q Queryer, conditions []rowSecurityCondition) ([]string, error) {
	var missing []string
	for _, condition := range conditions {
		named, err := condition(ctx, q)
		if err != nil {
			return nil, err
		}
		missing = append(missing, named...)
	}
	return missing, nil
}

// TurnRowSecurityOn puts the requests of each later transaction under the row policies, and answers since when they
// are. Where a condition does not hold it changes nothing and answers what is missing.
//
// It writes the switch, and once that has committed a second transaction writes seen_at: a transaction that begins
// between a time taken earlier and the commit does not see the switch. A call that finds the first write without the
// second makes the second.
func (s *Store) TurnRowSecurityOn(ctx context.Context) (since time.Time, missing []string, err error) {
	return s.turnRowSecurityOn(ctx, rowSecurityConditions)
}

func (s *Store) turnRowSecurityOn(ctx context.Context, conditions []rowSecurityCondition) (since time.Time, missing []string, err error) {
	var seen bool
	missing, err = s.changeRowSecurity(ctx, func(tx pgx.Tx) ([]string, error) {
		// A row that is on already keeps its times, so this has to read it under the lock before it writes it.
		if err := ExecLockWait(ctx, tx, `select from public.row_security_switch for update`); err != nil {
			return nil, fmt.Errorf("lock the row of the row security switch: %w", err)
		}
		var on *time.Time
		if err := tx.QueryRow(ctx, `select turned_on_at, seen_at is not null from public.row_security_switch`).Scan(&on, &seen); err != nil {
			return nil, fmt.Errorf("read the switch of row security: %w", err)
		}
		if on != nil {
			since = *on
			return nil, nil
		}
		if err := tx.QueryRow(ctx, `update public.row_security_switch set turned_on_at = clock_timestamp(), seen_at = null
			returning turned_on_at`).Scan(&since); err != nil {
			return nil, fmt.Errorf("turn row security on: %w", err)
		}
		return missingConditions(ctx, tx, conditions)
	})
	if err != nil || len(missing) > 0 {
		return time.Time{}, missing, err
	}
	if seen {
		return since, nil, nil
	}
	return since, nil, s.noteRowSecuritySeen(ctx, since)
}

func (s *Store) noteRowSecuritySeen(ctx context.Context, since time.Time) error {
	_, err := s.changeRowSecurity(ctx, func(tx pgx.Tx) ([]string, error) {
		noted, err := ExecLockWaitTag(ctx, tx, `update public.row_security_switch set seen_at = coalesce(seen_at, clock_timestamp())
			where turned_on_at = $1`, since)
		if err != nil {
			return nil, fmt.Errorf("note that row security is on: %w", err)
		}
		if noted.RowsAffected() == 0 {
			return nil, errors.New("row security was turned off before turning it on was finished")
		}
		return nil, nil
	})
	return err
}

// TurnRowSecurityOff lets the requests of each later transaction run without the row policies. Where a project is
// private or being made so, or a person is limited, it changes nothing and answers which.
func (s *Store) TurnRowSecurityOff(ctx context.Context) (hidden []string, err error) {
	return s.changeRowSecurity(ctx, func(tx pgx.Tx) (hidden []string, err error) {
		written, err := ExecLockWaitTag(ctx, tx, `update public.row_security_switch set turned_on_at = null, seen_at = null`)
		if err != nil {
			return nil, fmt.Errorf("turn row security off: %w", err)
		}
		if written.RowsAffected() == 0 {
			return nil, errors.New("public.row_security_switch holds no row, so row security stays on")
		}
		if err := tx.QueryRow(ctx, `select
			array(select 'the project ' || key || ' is private' from public.projects where visibility is distinct from 'public' order by key collate "C")
			|| array(select 'the project ' || newest.project_key || ' is being made private' from (
					select distinct on (project_key) project_key, state from public.project_privacy_preparations
					order by project_key, revision desc) newest
				where newest.state is distinct from 'cancelled'
					and not exists (select from public.projects p where p.key = newest.project_key and p.visibility is distinct from 'public')
				order by newest.project_key collate "C")
			|| array(select 'the person ' || email || ' is limited' from public.people where member_kind is distinct from 'full' order by email collate "C")`,
		).Scan(&hidden); err != nil {
			return nil, fmt.Errorf("read what is hidden from somebody: %w", err)
		}
		return hidden, nil
	})
}

var errSwitchStays = errors.New("the row security switch stays as it was")

// changeRowSecurity commits what change wrote, unless change answers what stands against it.
//
// change has to write the row before it asks whether it may, and to ask in a later statement. The write waits for each
// write that hides rows (RequireRowSecurity), and only a statement that begins after the wait sees what that one hid.
func (s *Store) changeRowSecurity(ctx context.Context, change func(pgx.Tx) (against []string, err error)) (against []string, err error) {
	err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		if against, err = change(tx); err == nil && len(against) > 0 {
			return errSwitchStays
		}
		return err
	})
	if errors.Is(err, errSwitchStays) {
		return against, nil
	}
	return nil, err
}

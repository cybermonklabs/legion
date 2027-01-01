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

// ErrRowSecurityNotReady refuses a write that would limit a person while a request can still run without the row
// policies. The text around it names database logins, so an answer to a caller needs words of its own.
var ErrRowSecurityNotReady = errors.New("nobody can be limited yet")

type rowSecurityCondition func(context.Context, Queryer) ([]string, error)

var rowSecurityConditions = []rowSecurityCondition{keyFillsLeft, sessionReadersLeft, partitionsLeftOpen, tablesLeftOpen(RowSecurityClasses), keyChecksMissing}

const sessionReadersStep = "agent_sessions_keys"

func sessionReadersLeft(ctx context.Context, q Queryer) ([]string, error) {
	var open, stopped, paused, unwatched bool
	if err := q.QueryRow(ctx, `select exists (select from public.key_fills where table_name = $1 and started_at is not null and done_at is null),
		coalesce((select stopped_because is not null from public.key_fill_control), false),
		coalesce((select paused from public.key_fill_control), true),
		coalesce((select `+keyFillUnwatched+` from public.key_fill_control), false)`, sessionReadersStep).Scan(&open, &stopped, &paused, &unwatched); err != nil {
		return nil, fmt.Errorf("read whether the readers of agent sessions are worked out: %w", err)
	}
	if !open {
		return nil, nil
	}
	next := "a server does it within a few minutes"
	if stopped {
		next = "the fill has stopped itself, so repair what key_fill_control.stopped_because names and run `envoy-dispatch key-fill clear-stop`"
	} else if paused || unwatched {
		var set []string
		if paused {
			set = append(set, "paused = false")
		}
		if unwatched {
			set = append(set, "watched_until = now() + interval '1 hour'")
		}
		next = "start it with `update key_fill_control set " + strings.Join(set, ", ") + "`"
	}
	return []string{"the readers that agent sessions store are still to be worked out, by the step " + sessionReadersStep + " of the key fill: " + next}, nil
}

// SessionReadersLeft says that the readers which agent sessions store are still to be worked out after row security was
// turned off, and what starts that, in words for the operator. It answers nothing once that has ended.
func (s *Store) SessionReadersLeft(ctx context.Context) ([]string, error) {
	return sessionReadersLeft(ctx, s.Pool)
}

func keyChecksMissing(context.Context, Queryer) ([]string, error) {
	return []string{"the database has no validated checks of the stored keys"}, nil
}

// RequireRowSecurity answers ErrRowSecurityNotReady while a request can still run without the row policies: row security
// is off, turning it on is not finished, or a transaction is open that began before it was seen to be on. tx itself
// counts as such a transaction, and so does one whose start PostgreSQL does not show this login or does not keep
// (track_activities). A connection that opened later holds none from before. It answers the same while a session can still
// store a reader from before row security was last off (sessionReadersLeft).
//
// tx then shares the row of the switch until it ends. Turning row security off writes that row before it asks who is
// limited, so it waits for each write that shares it, and sees whom that one limited. The row needs no place in the order
// of the locks: such writes share it, and turning row security on or off takes no other lock that they wait for.
func RequireRowSecurity(ctx context.Context, tx pgx.Tx) error {
	var isolation string
	if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation')`).Scan(&isolation); err != nil {
		return fmt.Errorf("read the isolation of a write that limits a person: %w", err)
	}
	if isolation != "read committed" {
		return fmt.Errorf("%w: a %s transaction reads the switch as it was before the lock", ErrRowSecurityNotReady, isolation)
	}
	return AsOwner(ctx, tx, OwnerReadsAccess, func(tx pgx.Tx) error {
		if err := ExecLockWait(ctx, tx, `select from public.row_security_switch for share`); err != nil {
			return fmt.Errorf("share the row of the row security switch: %w", err)
		}
		_, gaps, err := switchGaps(ctx, tx)
		if err == nil && len(gaps) == 0 {
			gaps, err = sessionReadersLeft(ctx, tx)
		}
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
// the first limited person, in words for the operator. RequireRowSecurity asks for less: it holds back what would show a
// hidden row, and the rest is for the operator to wait for. A private project waits for none of it.
func (s *Store) RowSecurityGaps(ctx context.Context) (since *time.Time, gaps []string, err error) {
	return s.rowSecurityGaps(ctx, rowSecurityConditions)
}

const gapsBesideConditionsSQL = `select
	array(select 'row security has been on for less than 24 hours'::text from public.row_security_switch where seen_at > now() - interval '24 hours')
	|| array(select coalesce(
			'the record of who used each session is complete only from ' || to_char(min(complete_from) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') || ' on, a time still to come',
			'the record of who used each session has no start, which the first limited person needs')
		from public.session_history_complete having count(*) filter (where complete_from <= now()) = 0)`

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
			return fmt.Errorf("read what the first limited person waits for: %w", err)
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
	if gaps, err = transactionsFromBefore(ctx, tx, *seen); err != nil {
		return nil, nil, err
	}
	return since, gaps, nil
}

// transactionsFromBefore names each open transaction that began by seen, and each whose start PostgreSQL does not show.
// A session has no start between two transactions either. So one without a start counts only if the same transaction of it
// stands in pg_locks before and after the read of the activity.
func transactionsFromBefore(ctx context.Context, tx pgx.Tx, seen time.Time) (named []string, err error) {
	if _, err := tx.Exec(ctx, `select pg_stat_clear_snapshot()`); err != nil {
		return nil, fmt.Errorf("read the open transactions afresh: %w", err)
	}
	var held []string
	if err := tx.QueryRow(ctx, `select array(select virtualtransaction from pg_locks where locktype = 'virtualxid')`).Scan(&held); err != nil {
		return nil, fmt.Errorf("read the locks of the open transactions: %w", err)
	}
	if err := tx.QueryRow(ctx, transactionsFromBeforeSQL, seen, held).Scan(&named); err != nil {
		return nil, fmt.Errorf("read the open transactions: %w", err)
	}
	return named, nil
}

const transactionsFromBeforeSQL = `with in_transaction as materialized (
	select pid from pg_locks where locktype = 'virtualxid' and virtualtransaction = any($2)
)
select array(
	select format('process %s of the login %s is in a transaction %s', a.pid, a.usename, coalesce(
		'from ' || to_char(a.begun at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), 'whose start cannot be read'))
	from (select *, case pid when pg_backend_pid() then now() else xact_start end as begun from pg_stat_activity) a
	where a.datname = current_database()
		and (pg_has_role(a.usesysid, '` + RequestRole + `', 'member')
			or pg_has_role(a.usesysid, '` + OpenRole + `', 'member')
			or pg_has_role(a.usesysid, (select relowner from pg_class where oid = 'public.projects'::regclass), 'member'))
		and (a.begun <= $1
			or a.begun is null and coalesce(a.backend_start <= $1, true) and a.pid in (select pid from in_transaction))
	order by a.begun nulls first, a.pid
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

// TurnRowSecurityOff lets the requests of each later transaction run without the row policies. Where a person is limited,
// it changes nothing and answers who. A private project does not hold it back: the server's own checks hide that one.
//
// It also takes away the time from which every use of a session is known (session_history_complete). While row security is
// off a use can go unrecorded, and with the old time a session would later name one person where two have used it. The
// readers that sessions store from that time are worked out again by a step of the key fill, which begins again here
// (SessionReadersLeft). The lock on agent_sessions waits for each write that still stores such a reader, so that the step
// sees it. A transaction that writes a session waits for nothing that this one holds.
func (s *Store) TurnRowSecurityOff(ctx context.Context) (limited []string, err error) {
	return s.changeRowSecurity(ctx, func(tx pgx.Tx) (limited []string, err error) {
		written, err := ExecLockWaitTag(ctx, tx, `update public.row_security_switch set turned_on_at = null, seen_at = null`)
		if err != nil {
			return nil, fmt.Errorf("turn row security off: %w", err)
		}
		if written.RowsAffected() == 0 {
			return nil, errors.New("public.row_security_switch holds no row, so row security stays on")
		}
		if err := tx.QueryRow(ctx, `select array(
			select 'the person ' || email || ' is limited' from public.people where member_kind is distinct from 'full' order by email collate "C")`,
		).Scan(&limited); err != nil {
			return nil, fmt.Errorf("read who is limited: %w", err)
		}
		if len(limited) > 0 {
			return limited, nil
		}
		for _, change := range []struct{ does, statement string }{
			{"wait for the open writes of agent sessions", `lock table public.agent_sessions in share mode`},
			{"end the record of who used each session", `delete from public.session_history_complete`},
			{"begin the step " + sessionReadersStep + " of the key fill again",
				`update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name = '` + sessionReadersStep + `'`},
		} {
			if err := ExecLockWait(ctx, tx, change.statement); err != nil {
				return nil, fmt.Errorf("%s: %w", change.does, err)
			}
		}
		return nil, nil
	})
}

var errSwitchStays = errors.New("the row security switch stays as it was")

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

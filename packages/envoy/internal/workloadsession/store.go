package workloadsession

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// RuntimeActor is an assignment to a workload of a listed issuer, which signs in with its own
	// token.
	RuntimeActor = "actor"
	// RuntimePod is an assignment to a person's pod, which signs in with the secrets broker's
	// token that attests the pod's Sandbox.
	RuntimePod = "pod"
)

// Assignment is a session's row in a service's store: where the session runs, as its owner last
// registered it.
type Assignment struct {
	Session     string `json:"session"`
	Principal   string `json:"principal"`
	Runtime     string `json:"runtime"`
	Issuer      string `json:"issuer"`
	Account     string `json:"account"`
	WorkloadUID string `json:"workload_uid"`
	Thumbprint  string `json:"thumbprint"`
	Generation  int64  `json:"generation"`
	// Released says the owner released the session: it runs nowhere, and nothing signs in as it.
	Released bool `json:"released"`
	// InForceAt is when the assignment is admitted from, by the database's clock: the commit of
	// the move that set it plus the service's hold (Store.Hold).
	InForceAt time.Time `json:"in_force_at"`

	// Version counts the session's moves: each move adds one, and the labels of the connections
	// and the answers admitted under the assignment name it (Record).
	Version int64 `json:"-"`
	// Owner is the identity that wrote the row last.
	Owner string `json:"-"`
	// InForce and Wait are a read's: whether the assignment is admitted now, and otherwise how long
	// until it is, where the service's hold alone holds it.
	InForce bool          `json:"-"`
	Wait    time.Duration `json:"-"`
}

// Record names the assignment: the session and the count of its moves, session/version. The
// record of a session no assignment names is session/0.
func (a Assignment) Record() string { return RecordOf(a.Session, a.Version) }

// RecordOf is the record of the assignment of session at version.
func RecordOf(session string, version int64) string {
	return session + "/" + strconv.FormatInt(version, 10)
}

// parseRecord is the session and the version a record names.
func parseRecord(record string) (string, int64, bool) {
	at := strings.LastIndexByte(record, '/')
	if at <= 0 {
		return "", 0, false
	}
	version, err := strconv.ParseInt(record[at+1:], 10, 64)
	return record[:at], version, err == nil && version >= 0
}

// movesFrom reports whether registering next over a is a move: another runtime, workload, key or
// principal, or any registration over a released row.
func (a Assignment) movesFrom(next Assignment) bool {
	return a.Released || a.Runtime != next.Runtime || a.WorkloadUID != next.WorkloadUID ||
		a.Thumbprint != next.Thumbprint || a.Principal != next.Principal
}

// Queryer reads a row: a pool, a connection or a transaction.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DB is the database a Store writes: a pool.
type DB interface {
	Queryer
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// Store is a service's record of its sessions' assignments, in one table of the columns the
// service's migration makes (session_assignments).
//
// A move is a registration that changes the runtime, the workload, the key or the principal, a
// registration over a released row, the first registration of a session, and a release. The
// transaction that records a move adds one to the row's version, so every check of an answer
// admitted under the old version refuses it from the commit on (Holds), and it calls OnMove, which
// ends what the old assignment holds open beside the row. The new assignment is in force only from
// the commit plus Hold, and only while InForce holds, so it is admitted only once the old
// assignment's refusal is in force.
type Store struct {
	DB DB
	// Table is the table's name as SQL names it: quoted, and qualified where it stands in a schema
	// of its own.
	Table string
	// Hold is how long after a move's commit its assignment comes into force: longer than any
	// check of the old assignment's caller waits.
	Hold time.Duration
	// OnMove, where set, runs in the move's transaction with the row as it stood before the move:
	// version 0 for a session's first registration.
	OnMove func(ctx context.Context, tx pgx.Tx, old Assignment) error
	// InForce, where set, is one more SQL condition on the row, alias a, for the assignment to be
	// in force.
	InForce func(alias string) string
}

// Refusals of a registration that the store decides.
var (
	// ErrHeldByAnotherAccount refuses a registration of a session that is registered under
	// another issuer or account.
	ErrHeldByAnotherAccount = errors.New("workloadsession: the session is registered under another account")
	// ErrGenerationReused refuses a registration of the stored generation with other members.
	ErrGenerationReused = errors.New("workloadsession: the generation is the stored one, with other members")
	// ErrUnavailable is a store that could not be read or written.
	ErrUnavailable = errors.New("workloadsession: the store of the sessions' assignments could not be read or written")
)

const columns = `a.session, a.principal, a.runtime, a.issuer, a.account, a.workload_uid, a.thumbprint, a.generation,
        a.version, a.owner, a.released, a.in_force_at`

func scanAssignment(row pgx.Row, extra ...any) (Assignment, error) {
	var a Assignment
	dest := append([]any{&a.Session, &a.Principal, &a.Runtime, &a.Issuer, &a.Account, &a.WorkloadUID, &a.Thumbprint,
		&a.Generation, &a.Version, &a.Owner, &a.Released, &a.InForceAt}, extra...)
	err := row.Scan(dest...)
	a.InForceAt = a.InForceAt.UTC()
	return a, err
}

func (s *Store) inForce() string {
	condition := "clock_timestamp() >= a.in_force_at"
	if s.InForce != nil {
		condition += " and " + s.InForce("a")
	}
	return condition
}

// Read is session's row as it stands on q, with whether it is in force now and otherwise how long
// the hold keeps it out, and false where the session has none. share takes the row's share lock,
// so that a move waits for the transaction of q: a write that checks its caller on its own
// transaction then commits before any move of its session does.
func (s *Store) Read(ctx context.Context, q Queryer, session string, share bool) (Assignment, bool, error) {
	lock := ""
	if share {
		lock = " for share"
	}
	var wait float64
	var inForce bool
	a, err := scanAssignment(q.QueryRow(ctx, `select `+columns+`, `+s.inForce()+`,
        greatest(extract(epoch from a.in_force_at - clock_timestamp()), 0)::float8
        from `+s.Table+` a where a.session = $1`+lock, session), &inForce, &wait)
	if errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, false, nil
	}
	if err != nil {
		return Assignment{}, false, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	a.InForce, a.Wait = inForce, time.Duration(wait*float64(time.Second))
	return a, true, nil
}

// Register writes next, a registration by owner, under the session's row lock: one write of a
// session at a time. It answers the row as it stands after the write and whether the write
// changed it.
//
//   - A session registered under another issuer or account refuses it (ErrHeldByAnotherAccount).
//   - A generation below the stored one changes nothing, so a late write is harmless.
//   - Over a released row, a generation above the released one is applied, and any other changes
//     nothing: a write sent before the release does not bring the session back.
//   - The stored generation changes nothing where the members are the stored ones, and is refused
//     with other members (ErrGenerationReused).
//   - A higher generation is applied, as a move where it is one (Store).
func (s *Store) Register(ctx context.Context, owner string, next Assignment) (Assignment, bool, error) {
	var stored Assignment
	var applied bool
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		for attempt := 0; ; attempt++ {
			current, found, err := s.lock(ctx, tx, next.Session)
			if err != nil {
				return err
			}
			if !found {
				inserted, done, err := s.insert(ctx, tx, owner, next)
				if err != nil || !done {
					if err == nil && attempt > 0 {
						err = fmt.Errorf("%w: the session's row was neither found nor written", ErrUnavailable)
					}
					if err != nil {
						return err
					}
					continue
				}
				stored, applied = inserted, true
				return nil
			}
			stored, applied, err = s.apply(ctx, tx, owner, current, next)
			return err
		}
	})
	if err != nil {
		return Assignment{}, false, err
	}
	return stored, applied, nil
}

func (s *Store) apply(ctx context.Context, tx pgx.Tx, owner string, current, next Assignment) (Assignment, bool, error) {
	switch {
	case current.Issuer != next.Issuer || current.Account != next.Account:
		return Assignment{}, false, ErrHeldByAnotherAccount
	case next.Generation < current.Generation:
		return current, false, nil
	case current.Released && next.Generation == current.Generation:
		return current, false, nil
	case next.Generation == current.Generation && current.movesFrom(next):
		return Assignment{}, false, ErrGenerationReused
	case next.Generation == current.Generation:
		return current, false, nil
	case !current.movesFrom(next):
		updated, err := scanAssignment(tx.QueryRow(ctx, `update `+s.Table+` a set generation = $2, owner = $3
            where a.session = $1 returning `+columns, next.Session, next.Generation, owner))
		if err != nil {
			return Assignment{}, false, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		return updated, true, nil
	}
	moved, err := scanAssignment(tx.QueryRow(ctx, `update `+s.Table+` a set principal = $2, runtime = $3, issuer = $4,
            account = $5, workload_uid = $6, thumbprint = $7, generation = $8, owner = $9, released = false,
            version = a.version + 1, set_at = n.t, in_force_at = n.t + $10::float8 * interval '1 second'
        from (select clock_timestamp() as t) n
        where a.session = $1 returning `+columns,
		next.Session, next.Principal, next.Runtime, next.Issuer, next.Account, next.WorkloadUID, next.Thumbprint,
		next.Generation, owner, s.Hold.Seconds()))
	if err != nil {
		return Assignment{}, false, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if err := s.moved(ctx, tx, current); err != nil {
		return Assignment{}, false, err
	}
	return moved, true, nil
}

func (s *Store) lock(ctx context.Context, tx pgx.Tx, session string) (Assignment, bool, error) {
	a, err := scanAssignment(tx.QueryRow(ctx, `select `+columns+` from `+s.Table+` a where a.session = $1 for update`, session))
	if errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, false, nil
	}
	if err != nil {
		return Assignment{}, false, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return a, true, nil
}

// insert writes a session's first row, and false where another transaction wrote it meanwhile.
func (s *Store) insert(ctx context.Context, tx pgx.Tx, owner string, next Assignment) (Assignment, bool, error) {
	inserted, err := scanAssignment(tx.QueryRow(ctx, `insert into `+s.Table+` as a (session, principal, runtime, issuer, account,
            workload_uid, thumbprint, generation, version, owner, released, set_at, in_force_at)
        select $1, $2, $3, $4, $5, $6, $7, $8, 1, $9, false, n.t, n.t + $10::float8 * interval '1 second'
        from (select clock_timestamp() as t) n
        on conflict (session) do nothing returning `+columns,
		next.Session, next.Principal, next.Runtime, next.Issuer, next.Account, next.WorkloadUID, next.Thumbprint,
		next.Generation, owner, s.Hold.Seconds()))
	if errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, false, nil
	}
	if err != nil {
		return Assignment{}, false, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if err := s.moved(ctx, tx, Assignment{Session: next.Session}); err != nil {
		return Assignment{}, false, err
	}
	return inserted, true, nil
}

func (s *Store) moved(ctx context.Context, tx pgx.Tx, old Assignment) error {
	if s.OnMove == nil {
		return nil
	}
	if err := s.OnMove(ctx, tx, old); err != nil {
		return fmt.Errorf("%w: end the old assignment %s: %w", ErrUnavailable, old.Record(), err)
	}
	return nil
}

// Release releases each of sessions whose row owns takes and is not released yet, as a move to
// nowhere, and answers how many it released. A session with no row, or one released already,
// releases nothing, so a repeat answers the same rows released and a count of 0.
func (s *Store) Release(ctx context.Context, owner string, owns func(Assignment) bool, sessions []string) (int, error) {
	released := 0
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+columns+` from `+s.Table+` a
            where a.session = any($1) and not a.released order by a.session for update`, sessions)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		var held []Assignment
		for rows.Next() {
			a, err := scanAssignment(rows)
			if err != nil {
				rows.Close()
				return fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
			if owns(a) {
				held = append(held, a)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		for _, a := range held {
			if _, err := tx.Exec(ctx, `update `+s.Table+` a set released = true, owner = $2, version = a.version + 1,
                    set_at = n.t, in_force_at = n.t + $3::float8 * interval '1 second'
                from (select clock_timestamp() as t) n where a.session = $1`, a.Session, owner, s.Hold.Seconds()); err != nil {
				return fmt.Errorf("%w: %w", ErrUnavailable, err)
			}
			if err := s.moved(ctx, tx, a); err != nil {
				return err
			}
		}
		released = len(held)
		return nil
	})
	return released, err
}

func (s *Store) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit: %w", ErrUnavailable, err)
	}
	return nil
}

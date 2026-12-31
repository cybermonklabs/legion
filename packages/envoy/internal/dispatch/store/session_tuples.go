package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

// SessionTuplesState is how far the tuples of a session have their new keys.
// Done is zero without a mark; Updated counts this call's updated tuples.
type SessionTuplesState struct {
	Marked  bool
	Done    int64
	Updated int
}

type sessionStepRowsKey struct{}
type sessionStepObserverKey struct{}

// WithSessionStepRowsForTest sets the positive number of tuples in one step.
func WithSessionStepRowsForTest(ctx context.Context, rows int) context.Context {
	if rows < 1 {
		panic("a session tuple step needs a positive row count")
	}
	return context.WithValue(ctx, sessionStepRowsKey{}, rows)
}

// WithSessionStepObserverForTest calls observer after each committed step, returning its error.
func WithSessionStepObserverForTest(ctx context.Context, observer func(SessionTuplesState) error) context.Context {
	return context.WithValue(ctx, sessionStepObserverKey{}, observer)
}

// SessionTuplesMarkedSQL is a boolean expression that looks up sessionExpr in the mark's primary key.
// Only the owner may read it; sessionExpr must be trusted SQL, not a session identifier's value.
func SessionTuplesMarkedSQL(sessionExpr string) string {
	return "exists (select from public.session_tuple_marks session_tuple_mark where session_tuple_mark.session_id = (" + sessionExpr + ")::text)"
}

type sessionTuplePlace struct {
	list string
	kind *string
	at   *time.Time
	seq  *int64
	done int64
}

type sessionTuplePosition struct {
	seq  int64
	kind string
	at   time.Time
}

const sessionTupleStepRows = 100

func sessionTupleBatchSQL(list string, after bool) string {
	end := "to"
	if list == "from" {
		end = "from"
	}
	where := end + "_kind = 'session' and " + end + "_id = $1"
	if end == "from" {
		where += " and to_kind <> 'value'"
	}
	ordered := " order by kind, at desc, seq desc limit $2"
	selectRows := "select seq, kind, at from public.graph_tuples where " + where
	if !after {
		return selectRows + ordered
	}
	return "(" + selectRows + " and kind = $3 and (at, seq) < ($4::timestamptz, $5::bigint)" + ordered + ") union all (" +
		selectRows + " and kind > $3" + ordered + ")" + ordered
}

// StepSessionTuples gives the next tuples of a marked session their present keys in one owner transaction, within the
// key fill's bounds. Another step or a session change that holds what it needs for longer ends it with that lock's error.
// It locks the mark and advances a committed cursor over graph_tuples_as_of_in, then graph_tuples_as_of_out excluding
// values. Both lists order by kind, at desc, seq desc after their fixed session address. The step updates by seq, waits
// for concurrent tuple versions, and sets the fill's lock and transaction timeouts so it gives way before a deadlock
// check. A step whose tuples take longer than that tries half as many after one second, in a new transaction that may
// take another connection of the pool, down to one tuple, which it tries eight times.
func (s *Store) StepSessionTuples(ctx context.Context, session string) (SessionTuplesState, error) {
	return s.stepSessionTuples(ctx, session, "")
}

func (s *Store) stepSessionTuples(ctx context.Context, session, turn string) (SessionTuplesState, error) {
	ctx = poolguard.WithTransactionTracking(WithSystemWork(ctx))
	limit := sessionTupleStepRows
	if rows, ok := ctx.Value(sessionStepRowsKey{}).(int); ok {
		limit = rows
	}
	var tries rowTries
	for {
		state, err := s.tryStepSessionTuples(ctx, session, turn, limit)
		switch {
		case err == nil:
			if observer, _ := ctx.Value(sessionStepObserverKey{}).(func(SessionTuplesState) error); observer != nil {
				return state, observer(state)
			}
			return state, nil
		case !ranOutOfTime(ctx, err):
			return SessionTuplesState{}, err
		case limit > 1:
			limit /= 2
		case !tries.again(err):
			return SessionTuplesState{}, err
		}
		if err := s.clk().Sleep(ctx, keyFillPause); err != nil {
			return SessionTuplesState{}, err
		}
	}
}

func (s *Store) tryStepSessionTuples(ctx context.Context, session, turn string, limit int) (SessionTuplesState, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return SessionTuplesState{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, keyFillSettings); err != nil {
		return SessionTuplesState{}, err
	}
	if _, err := tx.Exec(ctx, `set local transaction_timeout = 0`); err != nil {
		return SessionTuplesState{}, err
	}
	if _, err := tx.Exec(ctx, keyFillLockSetting); err != nil {
		return SessionTuplesState{}, err
	}
	if _, err := tx.Exec(ctx, keyFillTransactionSetting); err != nil {
		return SessionTuplesState{}, err
	}
	if err := boundStatement(ctx, tx); err != nil {
		return SessionTuplesState{}, err
	}
	if turn != "" {
		if err := takeBatchTurn(ctx, tx, turn); err != nil {
			return SessionTuplesState{}, err
		}
	}
	var place sessionTuplePlace
	err = tx.QueryRow(ctx, `select place, after_kind, after_at, after_seq, done
		from public.session_tuple_marks where session_id = $1 for update`, session).
		Scan(&place.list, &place.kind, &place.at, &place.seq, &place.done)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return SessionTuplesState{}, fmt.Errorf("lock the tuple mark of session %s: %w", session, err)
	}
	state := SessionTuplesState{}
	if err == nil {
		state, err = stepSessionTuplesIn(ctx, tx, session, place, limit)
		if err != nil {
			return SessionTuplesState{}, err
		}
	}
	if turn != "" {
		if err := endBatchTurn(ctx, tx, turn); err != nil {
			return SessionTuplesState{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return SessionTuplesState{}, err
	}
	return state, nil
}

func stepSessionTuplesIn(ctx context.Context, tx pgx.Tx, session string, place sessionTuplePlace, limit int) (SessionTuplesState, error) {
	var selected []sessionTuplePosition
	for {
		args := []any{session, limit}
		if place.kind != nil {
			args = append(args, *place.kind, *place.at, *place.seq)
		}
		rows, err := tx.Query(ctx, sessionTupleBatchSQL(place.list, place.kind != nil), args...)
		if err != nil {
			return SessionTuplesState{}, err
		}
		selected, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (sessionTuplePosition, error) {
			var position sessionTuplePosition
			err := row.Scan(&position.seq, &position.kind, &position.at)
			return position, err
		})
		if err != nil {
			return SessionTuplesState{}, err
		}
		if len(selected) != 0 {
			break
		}
		if place.list == "from" {
			if _, err := tx.Exec(ctx, `delete from public.session_tuple_marks where session_id = $1`, session); err != nil {
				return SessionTuplesState{}, err
			}
			return SessionTuplesState{}, nil
		}
		place.list, place.kind, place.at, place.seq = "from", nil, nil, nil
	}
	seqs := make([]int64, len(selected))
	for index, row := range selected {
		seqs[index] = row.seq
	}
	const giveKeys = `update public.graph_tuples set project_key = project_key where seq = any($1::bigint[])`
	if err := prepareBounded(ctx, tx, giveKeys); err != nil {
		return SessionTuplesState{}, err
	}
	changed, err := tx.Exec(ctx, giveKeys, seqs)
	if err != nil {
		return SessionTuplesState{}, err
	}
	last := selected[len(selected)-1]
	place.done += changed.RowsAffected()
	if _, err := tx.Exec(ctx, `update public.session_tuple_marks set place=$2, after_kind=$3, after_at=$4, after_seq=$5,
		done=$6 where session_id=$1`, session, place.list, last.kind, last.at, last.seq, place.done); err != nil {
		return SessionTuplesState{}, err
	}
	return SessionTuplesState{Marked: true, Done: place.done, Updated: int(changed.RowsAffected())}, nil
}

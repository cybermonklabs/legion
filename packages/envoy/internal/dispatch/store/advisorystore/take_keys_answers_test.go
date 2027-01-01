package advisorystore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/sqlstate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgconn/ctxwatch"
	"github.com/jackc/pgx/v5/pgxpool"
)

type modePool struct {
	name string
	pool *pgxpool.Pool
}

func execModes(t *testing.T) []modePool {
	t.Helper()
	pool := testPool(t, false)
	return []modePool{{"pgx's default mode", pool}, {"QueryExecModeExec", poolIn(t, pool, pgx.QueryExecModeExec)}}
}

func poolIn(t *testing.T, pool *pgxpool.Pool, mode pgx.QueryExecMode) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	config.ConnConfig.DefaultQueryExecMode = mode
	in, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(in.Close)
	return in
}

func (r timerTest) cancelledNone() {
	r.t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(string(r.met.Text(cancelledMetric))), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			r.t.Errorf("%s reads %q, want no series", cancelledMetric, line)
		}
	}
}

// A statement over keys queued behind a callback that fails on the client is still read: pgx runs
// no callback after one that answers an error, so Send wraps the callbacks queued before the
// statement, which Postgres ran, and the registry answers, times, holds and records it. In pgx's
// default mode and in QueryExecModeExec, behind a read whose callback answers pgx.ErrNoRows after
// reading its empty result, a wait and a try each answer their key granted and no error, their row
// observes one wait and, at the rollback, one hold, the recorder writes the row, the batch answers
// the callback's error, and the callback queued after the statement does not run.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindAFailedCallbackIsReadAndTimed(t *testing.T) {
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name  string
			s     func() KeyStatement
			row   *Row
			tried bool
		}{
			{"a wait", func() KeyStatement { return WaitKeys(LockSpecTerms("BEHIND").Keys(), []Mode{Exclusive}) }, &SpecTerms, false},
			{"a try", func() KeyStatement { return TryKeys(Exclusive, TryProjectCopies("BEHIND").Keys()...) }, &ProjectCopies, true},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				batch.Queue(`select 1 where false`).QueryRow(func(row pgx.Row) error {
					var one int
					return row.Scan(&one)
				})
				answer := locks.QueueKeys(batch, c.s())
				ran := false
				batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error {
					ran = true
					return nil
				})
				if err := locks.Send(r.ctx, tx, batch).Close(); !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("the batch answered %v, want its failed callback's %v", err, pgx.ErrNoRows)
				}
				if ran {
					t.Error("the callback queued after the statement over keys ran")
				}
				if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
					t.Errorf("%s was granted %v and answered %v, want [0] and no error", c.name, got, err)
				}
				r.counts(c.row, 1, 0)
				must(t, tx.Rollback(r.ctx))
				r.counts(c.row, 1, 1)
				if got, want := r.records(dir), []recordLine{{c.row.Name, "", c.tried}}; !slices.Equal(got, want) {
					t.Errorf("records %+v, want %+v", got, want)
				}
			})
		}
	}
}

// A statement over keys behind an earlier failure of the server's in its part holds nothing:
// Postgres skips every statement of a pgx batch after a failure, and pgx hands the earlier error
// on to the reads after it, which the probe before the statement reads. In pgx's default mode and
// in QueryExecModeExec, a wait for an owner key queued behind a spec-terms wait that its bound of
// 300 ms cuts (SQLSTATE 57014), behind a statement with no callback whose text argument holds a
// NUL byte (22021), or behind a tracked take with such an argument whose callback answers nothing
// on its failure, answers ErrNotRun. Behind a read whose callback answers its division by zero
// (22012), one that reads that failure through Query and answers nothing, or one that opens the
// rows of a division by zero at its first row and leaves them open, a callback of the caller's met
// the failure, which the registry cannot tell from one the callback made on the client, and the
// wait answers ErrNotRead. Either way errors.As finds no *pgconn.PgError in the answer, which lists
// and was granted nothing; another session finds in pg_locks no advisory lock of the transaction,
// whose failure leaves it unable to read pg_locks itself; the owner row observes no wait and no
// hold, nothing counts as cancelled, the recorder writes nothing, and the batch answers the earlier
// failure. The cut wait answers its own 57014 and observes its own wait.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindAServerFailureHoldsNothing(t *testing.T) {
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name   string
			before func(r timerTest, batch *pgx.Batch, locks *Batch) *KeyAnswer
			code   string
			want   error
		}{
			{"behind a wait its bound cuts", func(r timerTest, batch *pgx.Batch, locks *Batch) *KeyAnswer {
				keys := LockSpecTerms("CUT-BEFORE").Keys()
				r.sql(r.tx(), "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
				batch.Queue(SaveStatementTimeout)
				batch.Queue(`select pg_catalog.set_config('statement_timeout', '300', true)`)
				return locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
			}, pgerrcode.QueryCanceled, ErrNotRun},
			{"behind a callback that answers the failure it read", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select 1/0`).QueryRow(func(row pgx.Row) error {
					var one int
					return row.Scan(&one)
				})
				return nil
			}, pgerrcode.DivisionByZero, ErrNotRead},
			{"behind a callback that drops the failure it read", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select 1/0`).Fn = func(results pgx.BatchResults) error {
					rows, _ := results.Query()
					rows.Close()
					return nil
				}
				return nil
			}, pgerrcode.DivisionByZero, ErrNotRead},
			{"behind a callback that leaves the rows of its failure open", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select 1/(random()*0)::int`).Fn = func(results pgx.BatchResults) error {
					_, _ = results.Query()
					return nil
				}
				return nil
			}, pgerrcode.DivisionByZero, ErrNotRead},
			{"behind a statement with no callback whose argument fails", func(_ timerTest, batch *pgx.Batch, _ *Batch) *KeyAnswer {
				batch.Queue(`select $1::text`, "nul\x00byte")
				return nil
			}, pgerrcode.CharacterNotInRepertoire, ErrNotRun},
			{"behind a tracked take whose callback drops its failure", func(_ timerTest, batch *pgx.Batch, locks *Batch) *KeyAnswer {
				take := LockSpecTerms("nul\x00byte")
				sql, args := take.SQL()
				q := batch.Queue(sql, args...)
				q.Fn = func(results pgx.BatchResults) error {
					_, _ = results.Exec()
					return nil
				}
				locks.Track(q, take)
				return nil
			}, pgerrcode.CharacterNotInRepertoire, ErrNotRun},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				cut := c.before(r, batch, &locks)
				answer := locks.QueueKeys(batch, WaitKeys(OwnerLocks(Exclusive, []string{"issue:NOT-RUN"}).Keys(), []Mode{Exclusive}))
				if cut != nil {
					batch.Queue(RestoreStatementTimeout)
				}
				if err := locks.Send(r.ctx, tx, batch).Close(); !sqlstate.Read(err).Is(c.code) {
					t.Fatalf("the batch answered %v, want the earlier failure's SQLSTATE %s", err, c.code)
				}
				var server *pgconn.PgError
				if err := answer.Err(); !errors.Is(err, c.want) {
					t.Errorf("the wait behind the failure answered %v, want %v", err, c.want)
				}
				if errors.As(answer.Err(), &server) {
					t.Errorf("the wait behind the failure answered %v, in which errors.As finds the server's error %v", answer.Err(), server)
				}
				if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
					t.Errorf("the wait behind the failure listed %v and was granted %v, want nothing", listed, granted)
				}
				if cut != nil {
					if !sqlstate.Read(cut.Err()).Is(pgerrcode.QueryCanceled) || !errors.As(cut.Err(), &server) {
						t.Errorf("the cut wait answered %v, want its own SQLSTATE %s", cut.Err(), pgerrcode.QueryCanceled)
					}
				}
				if held := advisoryLocksOf(t, r.tx(), tx.Conn().PgConn().PID()); len(held) != 0 {
					t.Errorf("the transaction holds %+v, want no advisory lock", held)
				}
				must(t, tx.Rollback(r.ctx))
				r.counts(&OwnerIssue, 0, 0)
				if cut != nil {
					r.counts(&SpecTerms, 1, 0)
				}
				r.cancelledNone()
				if got := r.records(dir); len(got) != 0 {
					t.Errorf("records %+v, want none", got)
				}
			})
		}
	}
}

// A statement over keys behind a callback whose read failed on the client ran, but in pgx's
// default mode pgx hands that failure on to every later read of the batch, so its answer cannot be
// read. Behind a read whose callback scans text into an int, right behind it or behind the save and
// the set of a statement_timeout as store's QueueStatementTimeout queues them, as the turn queue
// does, which take that failure before the probe can, a wait in that mode answers ErrNotRead, which
// is not ErrNotRun and in which errors.As finds no *pgconn.PgError, lists and was granted nothing,
// observes no wait and no hold and is not recorded, while the transaction holds the key that
// Postgres took. In QueryExecModeExec pgx reads on past that failure, and the wait is granted its
// key, which its row observes one wait for and, at the rollback, one hold, and the recorder writes.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindAFailedClientReadIsRunAndUnread(t *testing.T) {
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name    string
			timeout bool
		}{
			{"right behind the callback", false},
			{"behind a statement_timeout's save and set", true},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				handsOn := mode.pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				batch.Queue(`select 'not a number'::text`).QueryRow(func(row pgx.Row) error {
					var number int
					return row.Scan(&number)
				})
				if c.timeout {
					batch.Queue(SaveStatementTimeout)
					batch.Queue(`select pg_catalog.set_config('statement_timeout', '30000', true)`)
				}
				answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("UNREAD").Keys(), []Mode{Exclusive}))
				if c.timeout {
					batch.Queue(RestoreStatementTimeout)
				}
				if err := locks.Send(r.ctx, tx, batch).Close(); err == nil {
					t.Fatal("the batch answered no error, want its callback's failure to scan text into an int")
				}
				rows, err := tx.Query(r.ctx, heldAdvisoryLocks)
				must(t, err)
				held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lockSnapshot])
				must(t, err)
				if len(held) != 1 {
					t.Errorf("the transaction holds %+v, want the one lock of the wait, which Postgres ran", held)
				}
				var server *pgconn.PgError
				switch {
				case !handsOn:
					if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
						t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
					}
				case !errors.Is(answer.Err(), ErrNotRead) || errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server):
					t.Errorf("the wait answered %v, want %v alone", answer.Err(), ErrNotRead)
				case len(answer.Listed()) != 0 || len(answer.Granted()) != 0:
					t.Errorf("the unread wait listed %v and was granted %v, want nothing", answer.Listed(), answer.Granted())
				}
				must(t, tx.Rollback(r.ctx))
				want := []recordLine{{SpecTerms.Name, "", false}}
				if handsOn {
					r.counts(&SpecTerms, 0, 0)
					want = nil
				} else {
					r.counts(&SpecTerms, 1, 1)
				}
				if got := r.records(dir); !slices.Equal(got, want) {
					t.Errorf("records %+v, want %+v", got, want)
				}
			})
		}
	}
}

// A statement over keys in a batch that pgx never sends holds nothing and answers ErrNotRun, in
// pgx's default mode, in QueryExecModeExec and in QueryExecModeSimpleProtocol. Where pgx fails to
// encode an argument, which it does before it writes the batch, as an ErrPreprocessingBatch in its
// default mode and as the encoding's own failure in the other two, neither a *pgconn.PgError, pgx
// runs no callback: nothing counts as cancelled, and the batch answers that failure. Where the
// part's context ended before the send, pgx's default mode runs no callback, and the other two run
// each on a failure that pgx says it met before it sent anything, also that of a select of 1 before
// the wait whose callback reads that failure through Query and returns it, or drops it; each such
// case checks whether that callback ran. The wait counts one cancellation, and the batch answers
// the ended context. In each, the wait lists and was granted nothing, errors.As finds no
// *pgconn.PgError in its answer, the transaction holds no lock, its row observes no wait and no
// hold, and nothing is recorded.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysInABatchPgxNeverSentHoldsNothing(t *testing.T) {
	modes := execModes(t)
	for _, mode := range []struct {
		modePool
		runsUnsent bool
	}{
		{modes[0], false},
		{modes[1], true},
		{modePool{"QueryExecModeSimpleProtocol", poolIn(t, modes[0].pool, pgx.QueryExecModeSimpleProtocol)}, true},
	} {
		for _, c := range []struct {
			name           string
			ended          bool
			reads, returns bool
		}{
			{"an argument pgx cannot encode", false, false, false},
			{"its context ended before the send", true, false, false},
			{"its context ended before the send, behind a callback that returns the failure it read through Query", true, true, true},
			{"its context ended before the send, behind a callback that drops the failure it read through Query", true, true, false},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				ctx, cancel := context.WithCancel(r.ctx)
				defer cancel()
				var locks Batch
				batch := &pgx.Batch{}
				failure := errUnencodable
				if c.ended {
					cancel()
					failure = context.Canceled
				} else {
					batch.Queue(`select $1::text`, unencodable{})
				}
				ran := false
				if c.reads {
					batch.Queue(`select 1`).Fn = func(results pgx.BatchResults) error {
						ran = true
						_, err := results.Query()
						if c.returns {
							return err
						}
						return nil
					}
				}
				answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("UNSENT").Keys(), []Mode{Exclusive}))
				var server *pgconn.PgError
				if err := locks.Send(ctx, tx, batch).Close(); !errors.Is(err, failure) || errors.As(err, &server) {
					t.Fatalf("the batch answered %v, want %v", err, failure)
				}
				if !errors.Is(answer.Err(), ErrNotRun) || errors.Is(answer.Err(), ErrNotRead) || errors.As(answer.Err(), &server) {
					t.Errorf("the wait in the unsent batch answered %v, want %v alone", answer.Err(), ErrNotRun)
				}
				if c.reads && ran != mode.runsUnsent {
					t.Errorf("the select of 1's callback ran: %t, want %t", ran, mode.runsUnsent)
				}
				if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
					t.Errorf("the wait in the unsent batch listed %v and was granted %v, want nothing", listed, granted)
				}
				if held := r.held(tx); len(held) != 0 {
					t.Errorf("the transaction holds %+v, want no lock from a batch pgx never sent", held)
				}
				must(t, tx.Rollback(r.ctx))
				r.counts(&SpecTerms, 0, 0)
				if c.ended {
					r.cancelledOnce(&SpecTerms)
				} else {
					r.cancelledNone()
				}
				if got := r.records(dir); len(got) != 0 {
					t.Errorf("records %+v, want none", got)
				}
			})
		}
	}
}

// The results of a part that holds a statement over keys are read by Close alone: their Exec, Query
// and QueryRow, and the readers of a QueuedTake given them, read nothing and answer
// errKeysReadByClose, and Close then reads the whole part. In pgx's default mode and in
// QueryExecModeExec, in a part with no take, a hand read that scans the text of the part's first
// statement into an int is refused, Close answers no error, and the wait behind it is granted its
// key and answers no error. In QueryExecModeExec, in a part with a try of project-copies and an
// argument pgx cannot encode after the wait, a hand read of the try through its QueuedTake is
// refused, Close answers pgx's failure to encode, and the wait answers ErrNotRun, lists and was
// granted nothing, and the transaction holds no lock; in pgx's default mode pgx closes the
// connection where it fails to encode an argument behind statements it has queued, so that layout
// leaves nothing to hold. In each, no wait answers ErrNotRun while its transaction holds its key.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAPartThatHoldsAStatementOverKeysIsReadByCloseAlone(t *testing.T) {
	modes := execModes(t)
	for _, mode := range modes {
		t.Run(mode.name+"/a hand read of a part with no take", func(t *testing.T) {
			r := instrumented(t, mode.pool)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			batch.Queue(`select 'not a number'::text`)
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BY-HAND").Keys(), []Mode{Exclusive}))
			results := locks.Send(r.ctx, tx, batch)
			var number int
			if err := results.QueryRow().Scan(&number); !errors.Is(err, errKeysReadByClose) {
				t.Errorf("the hand read answered %v, want %v", err, errKeysReadByClose)
			}
			if err := results.Close(); err != nil {
				t.Errorf("the batch answered %v, want no error", err)
			}
			held := r.held(tx)
			if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
				t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
			}
			if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
				t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
			}
			must(t, tx.Rollback(r.ctx))
		})
	}
	exec := modes[1]
	t.Run(exec.name+"/a hand read through a take of its part", func(t *testing.T) {
		r := instrumented(t, exec.pool)
		dir := recordInto(t)
		tx := r.tx()
		var locks Batch
		batch := &pgx.Batch{}
		item := locks.Queue(batch, TryProjectCopies("BY-HAND"))
		answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BY-HAND").Keys(), []Mode{Exclusive}))
		batch.Queue(`select $1::text`, unencodable{})
		results := locks.Send(r.ctx, tx, batch)
		if _, err := item.Exec(results); !errors.Is(err, errKeysReadByClose) {
			t.Errorf("the hand read of the try answered %v, want %v", err, errKeysReadByClose)
		}
		var server *pgconn.PgError
		if err := results.Close(); !errors.Is(err, errUnencodable) || errors.As(err, &server) {
			t.Errorf("the batch answered %v, want pgx's failure to encode the argument: %v", err, errUnencodable)
		}
		held := r.held(tx)
		if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
			t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
		}
		if !errors.Is(answer.Err(), ErrNotRun) || errors.Is(answer.Err(), ErrNotRead) || errors.As(answer.Err(), &server) {
			t.Errorf("the wait in the unsent batch answered %v, want %v alone", answer.Err(), ErrNotRun)
		}
		if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
			t.Errorf("the wait in the unsent batch listed %v and was granted %v, want nothing", listed, granted)
		}
		if len(held) != 0 {
			t.Errorf("the transaction holds %+v, want no lock from a batch pgx never sent", held)
		}
		must(t, tx.Rollback(r.ctx))
		r.counts(&ProjectCopies, 0, 0)
		r.counts(&SpecTerms, 0, 0)
		r.cancelledNone()
		if got := r.records(dir); len(got) != 0 {
			t.Errorf("records %+v, want none", got)
		}
	})
}

type cutSender struct {
	q       BatchSender
	cut     func([]*pgx.QueuedQuery) int
	between func()
}

func (s cutSender) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	cut := s.cut(batch.QueuedQueries)
	rest := &pgx.Batch{QueuedQueries: batch.QueuedQueries[cut:]}
	return &splitResults{
		BatchResults: s.q.SendBatch(ctx, &pgx.Batch{QueuedQueries: batch.QueuedQueries[:cut:cut]}),
		next: func() pgx.BatchResults {
			if s.between != nil {
				s.between()
			}
			return s.q.SendBatch(ctx, rest)
		},
	}
}

func keysAt(locks *Batch) func([]*pgx.QueuedQuery) int {
	return func(queued []*pgx.QueuedQuery) int {
		return slices.IndexFunc(queued, func(q *pgx.QueuedQuery) bool { return locks.keys[q] != nil })
	}
}

// A statement over keys of a part that a sender sends as two pgx batches, sending the second only
// where the first answers no failure, answers by its own pgx batch: its probe counts only where it
// answers in that pgx batch, and where the probe went out in an earlier one, the statement is the
// first of its own pgx batch and its own result is its answer. In pgx's default mode and in
// QueryExecModeExec, a wait whose probe ends a first pgx batch that ran, and in QueryExecModeExec a
// wait behind a first pgx batch whose callback failed on the client, which pgx does not answer as
// that pgx batch's failure, are each granted their key, answer no error, observe one wait and, at
// the rollback, one hold, and the recorder writes their row. A wait behind a first pgx batch that
// pgx never sent; in pgx's default mode, a wait behind a first pgx batch whose callback failed on
// the client, which pgx hands on to the probe as that pgx batch's failure; and a wait whose own pgx
// batch pgx never sent, behind a first pgx batch that ran a callback: each answers ErrNotRun, lists
// and was granted nothing, and leaves the transaction no lock, its row observes no wait and no
// hold, and nothing is recorded or counted as cancelled. No wait answers ErrNotRun while its
// transaction holds its key.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysAnswersByItsOwnPgxBatch(t *testing.T) {
	notANumber := errors.New("the callback read no number")
	readsANumber := func(batch *pgx.Batch) {
		batch.Queue(`select 'not a number'::text`).Fn = func(results pgx.BatchResults) error {
			var number int
			if results.QueryRow().Scan(&number) != nil {
				return notANumber
			}
			return nil
		}
	}
	for _, mode := range execModes(t) {
		for _, c := range []struct {
			name         string
			queue        func(*pgx.Batch)
			before       int
			failure      error
			runs         bool
			handsOnStops bool
		}{
			{"its probe ending a first pgx batch that ran", func(*pgx.Batch) {}, 0, nil, true, false},
			{"behind a first pgx batch that pgx never sent", func(batch *pgx.Batch) {
				batch.Queue(`select $1::text`, unencodable{})
			}, 0, errUnencodable, false, false},
			{"behind a first pgx batch whose callback failed on the client", readsANumber, 0, notANumber, true, true},
			{"its own pgx batch never sent, behind a first pgx batch that ran a callback", func(batch *pgx.Batch) {
				batch.Queue(`select 1`).Fn = func(results pgx.BatchResults) error {
					_, err := results.Exec()
					return err
				}
				batch.Queue(`select $1::text`, unencodable{})
			}, 2, errUnencodable, false, false},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				handsOn := mode.pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec
				r := instrumented(t, mode.pool)
				dir := recordInto(t)
				tx := r.tx()
				var locks Batch
				batch := &pgx.Batch{}
				c.queue(batch)
				answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("APART").Keys(), []Mode{Exclusive}))
				keys := keysAt(&locks)
				sender := cutSender{q: tx, cut: func(queued []*pgx.QueuedQuery) int { return keys(queued) - c.before }}
				if err := locks.Send(r.ctx, sender, batch).Close(); !errors.Is(err, c.failure) || (c.failure == nil) != (err == nil) {
					t.Errorf("the batch answered %v, want %v", err, c.failure)
				}
				held := r.held(tx)
				if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
					t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
				}
				if c.runs && !(c.handsOnStops && handsOn) {
					if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
						t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
					}
					if len(held) != 1 {
						t.Errorf("the transaction holds %+v, want the wait's one lock", held)
					}
					r.counts(&SpecTerms, 1, 0)
					must(t, tx.Rollback(r.ctx))
					r.counts(&SpecTerms, 1, 1)
					if got, want := r.records(dir), []recordLine{{SpecTerms.Name, "", false}}; !slices.Equal(got, want) {
						t.Errorf("records %+v, want %+v", got, want)
					}
					return
				}
				var server *pgconn.PgError
				if !errors.Is(answer.Err(), ErrNotRun) || errors.Is(answer.Err(), ErrNotRead) || errors.As(answer.Err(), &server) {
					t.Errorf("the unsent wait answered %v, want %v alone", answer.Err(), ErrNotRun)
				}
				if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
					t.Errorf("the unsent wait listed %v and was granted %v, want nothing", listed, granted)
				}
				if len(held) != 0 {
					t.Errorf("the transaction holds %+v, want no lock from a pgx batch pgx never sent", held)
				}
				must(t, tx.Rollback(r.ctx))
				r.counts(&SpecTerms, 0, 0)
				r.cancelledNone()
				if got := r.records(dir); len(got) != 0 {
					t.Errorf("records %+v, want none", got)
				}
			})
		}
	}
}

type pgxBatchEnd uint8

const (
	contextEnds pgxBatchEnd = iota
	connectionCloses
	backendEnds
)

var pgxBatchEnds = []pgxBatchEnd{contextEnds, connectionCloses, backendEnds}

func (e pgxBatchEnd) String() string {
	switch e {
	case contextEnds:
		return "its context ended before the send"
	case connectionCloses:
		return "its connection closed before the send"
	}
	return "its backend ended before the send"
}

func (r timerTest) between(e pgxBatchEnd, tx pgx.Tx, cancel context.CancelFunc) func() {
	switch e {
	case contextEnds:
		return cancel
	case connectionCloses:
		return func() { must(r.t, tx.Conn().Close(r.ctx)) }
	}
	pid := tx.Conn().PgConn().PID()
	return func() { r.terminate(pid) }
}

func (r timerTest) terminate(pid uint32) {
	r.t.Helper()
	var ended bool
	must(r.t, r.pool.QueryRow(r.ctx, `select pg_terminate_backend($1, 10000)`, pid).Scan(&ended))
	if !ended {
		r.t.Fatalf("backend %d did not end within 10 s", pid)
	}
}

func keptOpen(t *testing.T, mode modePool) modePool {
	t.Helper()
	config := mode.pool.Config()
	config.ConnConfig.OnPgError = func(*pgconn.PgConn, *pgconn.PgError) bool { return true }
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	return modePool{mode.name + ", a fatal failure kept open", pool}
}

func (r timerTest) prepare(tx pgx.Tx, sql string) {
	r.t.Helper()
	_, err := tx.Conn().Prepare(r.ctx, sql, sql)
	must(r.t, err)
}

type endedBatch struct {
	mode modePool
	end  pgxBatchEnd
}

func endedBatches(t *testing.T) []endedBatch {
	t.Helper()
	modes := execModes(t)
	var cases []endedBatch
	for _, mode := range modes {
		for _, end := range pgxBatchEnds {
			cases = append(cases, endedBatch{mode: mode, end: end})
		}
	}
	return append(cases, endedBatch{mode: keptOpen(t, modes[0]), end: backendEnds})
}

func (c endedBatch) name() string { return c.mode.name + "/" + c.end.String() }

func (c endedBatch) answered(t *testing.T, err error) {
	t.Helper()
	switch {
	case c.end == backendEnds && !sqlstate.Read(err).Is(pgerrcode.AdminShutdown):
		t.Errorf("the batch answered %v, want the ended backend's SQLSTATE %s", err, pgerrcode.AdminShutdown)
	case err == nil:
		t.Error("the batch answered no error, want the failure of the statement's pgx batch")
	}
}

// A statement over keys that is the first statement of its own pgx batch, behind a first pgx batch
// that ran its probe, holds nothing where that pgx batch never answers it: pgx does not send the pgx
// batch, or the connection ends before the statement answers, though pgx reads it there, in
// QueryExecModeExec always and in pgx's default mode where the connection ends after the send, and
// answers it that failure. In pgx's default mode and in QueryExecModeExec, with the statement
// prepared on its connection so that its pgx batch needs no round trip of its own: where the part's
// context ended before the second pgx batch, a wait answers ErrNotRun, in which errors.As finds no
// *pgconn.PgError, lists and was granted nothing, and leaves the transaction no lock, its row
// observes no wait and no hold, it counts one cancellation, and nothing is recorded; where the
// connection closed before the second pgx batch, a wait behind a try of project-copies, which the
// first pgx batch ran against the part's T0, answers ErrNotRun alone and lists and was granted
// nothing, its row observes no wait and no hold, nothing counts as cancelled, and the recorder
// writes the try alone; where another session ended the backend between the two pgx batches, a wait
// answers ErrNotRun alone and lists and was granted nothing, its row observes no wait and no hold,
// nothing counts as cancelled, nothing is recorded, and the batch answers the backend's fatal
// failure (SQLSTATE 57P01). In pgx's default mode the backend's end is also run with pgx keeping the
// connection open on a fatal failure, as pgx does where a server translates "FATAL": the same
// holds. In QueryExecModeExec pgx hands the statement's read no fatal failure on an open
// connection: one that arrives before any result stops MultiResultReader.NextResult, whose Close,
// which Query calls, reads on to the connection's end and closes it, and one that ends the wait
// arrives after the rows the wait lists, so Query answers no error and the failure is the
// statement's own.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysFirstInAPgxBatchThatNeverAnsweredItHoldsNothing(t *testing.T) {
	for _, c := range endedBatches(t) {
		t.Run(c.name(), func(t *testing.T) {
			r := instrumented(t, c.mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			ctx, cancel := context.WithCancel(r.ctx)
			defer cancel()
			var locks Batch
			batch := &pgx.Batch{}
			if c.end == connectionCloses {
				locks.Queue(batch, TryProjectCopies("UNSENT"))
			}
			s := WaitKeys(LockSpecTerms("UNSENT").Keys(), []Mode{Exclusive})
			r.prepare(tx, s.sql)
			answer := locks.QueueKeys(batch, s)
			c.answered(t, locks.Send(ctx, cutSender{q: tx, cut: keysAt(&locks), between: r.between(c.end, tx, cancel)}, batch).Close())
			var server *pgconn.PgError
			if !errors.Is(answer.Err(), ErrNotRun) || errors.Is(answer.Err(), ErrNotRead) || errors.As(answer.Err(), &server) {
				t.Errorf("the wait its pgx batch never answered gave %v, want %v alone", answer.Err(), ErrNotRun)
			}
			if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
				t.Errorf("the wait its pgx batch never answered listed %v and was granted %v, want nothing", listed, granted)
			}
			var want []recordLine
			switch c.end {
			case contextEnds:
				if held := r.held(tx); len(held) != 0 {
					t.Errorf("the transaction holds %+v, want no lock from a pgx batch pgx never sent", held)
				}
				must(t, tx.Rollback(r.ctx))
				r.cancelledOnce(&SpecTerms)
			case connectionCloses:
				r.cancelledNone()
				want = []recordLine{{ProjectCopies.Name, "", true}}
			default:
				r.cancelledNone()
			}
			r.counts(&SpecTerms, 0, 0)
			if got := r.records(dir); !slices.Equal(got, want) {
				t.Errorf("records %+v, want %+v", got, want)
			}
		})
	}
}

// A statement over keys that a caller sends without Batch.Send, which the registry then does not
// answer exactly, is read without a panic where pgx does not send its pgx batch. In
// QueryExecModeExec, which still reads it there, a wait on a connection closed before the send
// answers an error, and so does the batch.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysSentWithoutSendIsRead(t *testing.T) {
	r := instrumented(t, execModes(t)[1].pool)
	tx := r.tx()
	var locks Batch
	batch := &pgx.Batch{}
	answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("BARE").Keys(), []Mode{Exclusive}))
	must(t, tx.Conn().Close(r.ctx))
	if err := tx.SendBatch(r.ctx, batch).Close(); err == nil {
		t.Error("the batch answered no error, want pgx's failure to send it on a closed connection")
	}
	if answer.Err() == nil {
		t.Error("the wait answered no error, want one for a pgx batch pgx never sent")
	}
}

type ownRewritersOnly struct {
	t *testing.T
	q BatchSender
}

func (s ownRewritersOnly) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, q := range batch.QueuedQueries {
		for _, arg := range q.Arguments {
			if _, rewrites := arg.(pgx.QueryRewriter); rewrites && !OwnRewriter(arg) {
				s.t.Errorf("%q carries the rewriter %T, which OwnRewriter does not name", q.SQL, arg)
			}
		}
	}
	return copyingSender{s.q}.SendBatch(ctx, batch)
}

// Store's transactions send a batch as copies of its items, each callback handed results whose rows
// refuse Conn, and refuse an item whose argument rewrites its query unless the registry names that
// argument its own (OwnRewriter). Every such argument that Send puts on a part's statements is one
// OwnRewriter names, and, sent as copies: in a part with a wait for an issue-rank key and a wait
// over a spec-terms key, the wait over keys is granted its key and answers no error, and its row
// observes one wait and, at the rollback, one hold; a wait over keys queued behind another
// transaction's hold of its key, whose batch's context then ends, observes no wait and no hold and
// counts one cancellation.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysThatItsSenderCopiesIsAnswered(t *testing.T) {
	pool := testPool(t, true)
	keys := LockSpecTerms("COPIED").Keys()
	t.Run("granted", func(t *testing.T) {
		r := instrumented(t, pool)
		tx := r.tx()
		var locks Batch
		batch := &pgx.Batch{}
		locks.Queue(batch, LockIssueRank("COPIED"))
		answer := locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
		must(t, locks.Send(r.ctx, ownRewritersOnly{t, tx}, batch).Close())
		if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
			t.Errorf("the copied wait was granted %v and answered %v, want [0] and no error", got, err)
		}
		r.counts(&SpecTerms, 1, 0)
		must(t, tx.Rollback(r.ctx))
		r.counts(&SpecTerms, 1, 1)
	})
	t.Run("cancelled", func(t *testing.T) {
		r := instrumented(t, pool)
		holder, waiter := r.tx(), r.tx()
		r.sql(holder, "select pg_advisory_xact_lock("+keys[0].SQL+")", keys[0].Args...)
		answered, cancel := r.aside(func(ctx context.Context) error {
			var locks Batch
			batch := &pgx.Batch{}
			locks.QueueKeys(batch, WaitKeys(keys, []Mode{Exclusive}))
			return locks.Send(ctx, ownRewritersOnly{t, waiter}, batch).Close()
		})
		awaitQueuedBehind(t, holder, waiter.Conn().PgConn().PID(), answered)
		cancel()
		if err := testwait.Receive(t, "the cancelled batch to answer", answered); !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled batch answered %v, want its context's cancellation", err)
		}
		must(t, holder.Commit(r.ctx))
		r.counts(&SpecTerms, 0, 0)
		r.cancelledOnce(&SpecTerms)
	})
}

// A statement over keys that is the first statement of its own pgx batch, behind a first pgx batch
// that ran its probe, keeps a failure of the server's that arrives before its first row and leaves
// the connection open. In pgx's default mode and in QueryExecModeExec, a wait for the spec-terms key
// of an input that holds a NUL byte, which Postgres refuses as it binds the statement's arguments
// with SQLSTATE 22021, answers that failure as its own, in which errors.As finds the
// *pgconn.PgError, and not ErrNotRun, lists and was granted nothing, and the batch answers it; its
// row observes one wait and no hold, nothing counts as cancelled, and nothing is recorded.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysFirstInAPgxBatchKeepsAFailureOfTheServers(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("nul\x00byte").Keys(), []Mode{Exclusive}))
			if err := locks.Send(r.ctx, cutSender{q: tx, cut: keysAt(&locks)}, batch).Close(); !sqlstate.Read(err).Is(pgerrcode.CharacterNotInRepertoire) {
				t.Errorf("the batch answered %v, want the wait's SQLSTATE %s", err, pgerrcode.CharacterNotInRepertoire)
			}
			var server *pgconn.PgError
			if err := answer.Err(); errors.Is(err, ErrNotRun) || !errors.As(err, &server) || server.Code != pgerrcode.CharacterNotInRepertoire {
				t.Errorf("the wait answered %v, want its own SQLSTATE %s", err, pgerrcode.CharacterNotInRepertoire)
			}
			if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
				t.Errorf("the failed wait listed %v and was granted %v, want nothing", listed, granted)
			}
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 1, 0)
			r.cancelledNone()
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

// A failure of the server's makes a statement first in its pgx batch hold nothing on a connection
// pgx keeps open where its unlocalized severity is FATAL or PANIC or, from a server that sends no
// unlocalized severity (older than Postgres 9.6), its severity is: a FATAL whose severity the
// server translated, a translated PANIC, and an untranslated FATAL with no unlocalized severity
// each hold nothing.
func TestAFatalFailureOfTheServersHoldsNothing(t *testing.T) {
	t.Parallel()
	conn, err := testPool(t, false).Acquire(t.Context())
	must(t, err)
	defer conn.Release()
	for _, c := range []struct {
		name string
		err  *pgconn.PgError
	}{
		{"a translated FATAL", &pgconn.PgError{Severity: "ВАЖНО", SeverityUnlocalized: "FATAL", Code: pgerrcode.AdminShutdown}},
		{"a translated PANIC", &pgconn.PgError{Severity: "ПАНИКА", SeverityUnlocalized: "PANIC", Code: pgerrcode.InternalError}},
		{"a FATAL with no unlocalized severity", &pgconn.PgError{Severity: "FATAL", Code: pgerrcode.AdminShutdown}},
	} {
		if !(&sentPart{ctx: t.Context()}).heldNothing(conn.Conn(), c.err) {
			t.Errorf("%s on an open connection holds something, want nothing", c.name)
		}
	}
}

// A statement over keys counts a take's callback in its own pgx batch as a sign that pgx sent that
// pgx batch. In a part with a try of project-copies that a sender sends as two pgx batches, cut
// right before the try, with the try's own callback scanning its answer into a time, a select of 1
// without a callback, and a wait behind it: in pgx's default mode the callback's failure on the
// client stops the reading before the probe, while Postgres ran the whole pgx batch, and the wait
// answers ErrNotRead; in QueryExecModeExec pgx reads on, and the wait is granted its key and answers
// no error. No wait answers ErrNotRun while its transaction holds its key. In both modes the try,
// the first statement of a pgx batch that pgx sent, whose read failed on the client after its
// result arrived, observes its one wait.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysCountsATakesCallbackOfItsPgxBatch(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			handsOn := mode.pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec
			r := instrumented(t, mode.pool)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			take := TryProjectCopies("TRACKED")
			q := batch.Queue(take.statement.sql, take.args...)
			q.Fn = func(results pgx.BatchResults) error {
				var at time.Time
				return results.QueryRow().Scan(&at)
			}
			locks.Track(q, take)
			batch.Queue(`select 1`)
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("TRACKED").Keys(), []Mode{Exclusive}))
			sender := cutSender{q: tx, cut: func(queued []*pgx.QueuedQuery) int { return slices.Index(queued, q) }}
			if err := locks.Send(r.ctx, sender, batch).Close(); err == nil {
				t.Error("the batch answered no error, want the callback's failure to scan a boolean into a time")
			}
			if count, _ := r.samples(&ProjectCopies, waitMetric); count != 1 {
				t.Errorf("%s{lock=%q}: %d samples; want the try's one wait", waitMetric, ProjectCopies.Name, count)
			}
			held := r.held(tx)
			if errors.Is(answer.Err(), ErrNotRun) && len(held) != 0 {
				t.Errorf("the wait answered %v while its transaction holds %+v", answer.Err(), held)
			}
			var server *pgconn.PgError
			switch {
			case !handsOn:
				if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
					t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
				}
			case !errors.Is(answer.Err(), ErrNotRead) || errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server):
				t.Errorf("the wait answered %v, want %v alone", answer.Err(), ErrNotRead)
			}
			must(t, tx.Rollback(r.ctx))
		})
	}
}

// A statement over keys behind a callback that opens its rows through Query and returns without
// reading or closing them is read, timed and held as any other: Send closes those rows, so in
// QueryExecModeExec, which reads the next result without closing an open one, the probe and the
// statement read their own results. Behind a callback that leaves open the empty rows of
// select 1 where false, a wait in pgx's default mode and in QueryExecModeExec is granted its key and
// answers no error, the batch answers none, its row observes one wait and, at the rollback, one hold,
// and the recorder writes the row.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindRowsACallbackLeftOpenIsRead(t *testing.T) {
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			batch.Queue(`select 1 where false`).Fn = func(results pgx.BatchResults) error {
				_, err := results.Query()
				return err
			}
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("OPEN").Keys(), []Mode{Exclusive}))
			if err := locks.Send(r.ctx, tx, batch).Close(); err != nil {
				t.Errorf("the batch answered %v, want no error", err)
			}
			if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
				t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
			}
			r.counts(&SpecTerms, 1, 0)
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 1, 1)
			if got, want := r.records(dir), []recordLine{{SpecTerms.Name, "", false}}; !slices.Equal(got, want) {
				t.Errorf("records %+v, want %+v", got, want)
			}
		})
	}
}

type failingScanner struct{ err error }

func (s failingScanner) ScanRow(pgx.Rows) error { return s.err }

type sentNothing struct{}

func (sentNothing) Error() string     { return "another connection's failure before it sent anything" }
func (sentNothing) SafeToRetry() bool { return true }

type readsOn struct{}

func (readsOn) HandleCancel(context.Context) {}
func (readsOn) HandleUnwatchAfterCancel()    {}

func readsOnPastItsContext(t *testing.T, mode modePool) *pgxpool.Pool {
	t.Helper()
	config := mode.pool.Config()
	config.ConnConfig.BuildContextWatcherHandler = func(*pgconn.PgConn) ctxwatch.Handler { return readsOn{} }
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	must(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// A statement over keys behind a failure that a callback of the caller's met on the client never
// answers ErrNotRun: it may have run, whatever the failure's type, as the registry cannot tell that
// failure from the server's, or from one that pgx met before it sent anything (pgconn.SafeToRetry).
// Behind a select of 1 whose callback scans its row with a row scanner that answers another
// connection's *pgconn.PgError, read through Query and answered or dropped, or read through
// QueryRow and dropped; behind one whose row scanner answers a failure that pgconn.SafeToRetry
// calls safe to retry, dropped; behind a tracked try of project-copies whose callback meets the
// *pgconn.PgError through Query or QueryRow and drops it; and behind a select of 1 whose callback
// ends its part's context and whose row scanner answers that ended context, which the callback
// answers, on a pool whose connections read on past their context, as pgx does where the results
// are already buffered: in pgx's default mode, which hands such a failure on to the probe, a wait
// that Postgres granted answers ErrNotRead alone, lists and was granted nothing, and its row
// observes no wait and no hold, while the transaction holds the key it took, and the try's, until
// the rollback. In QueryExecModeExec, which reads each statement's own result, the wait is granted
// its key and answers no error, the transaction holds that key, and its row observes one wait and,
// at the rollback, one hold.
//
//nolint:paralleltest // each case installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindAFailureACallbackMetNeverAnswersNotRun(t *testing.T) {
	another := &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: pgerrcode.SerializationFailure, Message: "another connection's failure"}
	theirs := func(context.Context, context.CancelFunc) error { return another }
	for _, mode := range execModes(t) {
		pastContext := readsOnPastItsContext(t, mode)
		for _, c := range []struct {
			name    string
			pool    *pgxpool.Pool
			failure func(ctx context.Context, cancel context.CancelFunc) error
			answers bool
			row     bool
			tracked bool
		}{
			{"a row scanner's failure of another connection's through Query, answered", mode.pool, theirs, true, false, false},
			{"a row scanner's failure of another connection's through Query, dropped", mode.pool, theirs, false, false, false},
			{"a row scanner's failure of another connection's through QueryRow, dropped", mode.pool, theirs, false, true, false},
			{"a row scanner's failure that pgx calls safe to retry, dropped", mode.pool, func(context.Context, context.CancelFunc) error { return sentNothing{} }, false, false, false},
			{"a tracked take's row scanner's failure of another connection's through Query, dropped", mode.pool, theirs, false, false, true},
			{"a tracked take's row scanner's failure of another connection's through QueryRow, dropped", mode.pool, theirs, false, true, true},
			{"its part's ended context, answered", pastContext, func(ctx context.Context, cancel context.CancelFunc) error {
				cancel()
				return ctx.Err()
			}, true, false, false},
		} {
			t.Run(mode.name+"/"+c.name, func(t *testing.T) {
				handsOn := mode.pool.Config().ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec
				r := instrumented(t, c.pool)
				tx := r.tx()
				ctx, cancel := context.WithCancel(r.ctx)
				defer cancel()
				read := func(results pgx.BatchResults) error {
					scanner := failingScanner{c.failure(ctx, cancel)}
					var err error
					if c.row {
						err = results.QueryRow().Scan(scanner)
					} else {
						rows, _ := results.Query()
						rows.Next()
						err = rows.Scan(scanner)
					}
					if !c.answers {
						return nil
					}
					return err
				}
				var locks Batch
				batch := &pgx.Batch{}
				held := 1
				if c.tracked {
					take := TryProjectCopies("UNREAD")
					q := batch.Queue(take.statement.sql, take.args...)
					q.Fn = read
					locks.Track(q, take)
					held = 2
				} else {
					batch.Queue(`select 1`).Fn = read
				}
				answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("UNREAD").Keys(), []Mode{Exclusive}))
				_ = locks.Send(ctx, tx, batch).Close()
				if got := r.held(tx); len(got) != held {
					t.Errorf("the transaction holds %+v, want the %d locks that Postgres took", got, held)
				}
				var server *pgconn.PgError
				switch {
				case !handsOn:
					if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
						t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
					}
				case !errors.Is(answer.Err(), ErrNotRead) || errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server):
					t.Errorf("the wait answered %v, want %v alone", answer.Err(), ErrNotRead)
				case len(answer.Listed()) != 0 || len(answer.Granted()) != 0:
					t.Errorf("the unread wait listed %v and was granted %v, want nothing", answer.Listed(), answer.Granted())
				}
				must(t, tx.Rollback(r.ctx))
				if handsOn {
					r.counts(&SpecTerms, 0, 0)
				} else {
					r.counts(&SpecTerms, 1, 1)
				}
			})
		}
	}
}

// A statement over keys behind a tracked take whose callback reads one row of the take's result
// through Query and returns, leaving the rows open, is read as any other: Track closes those rows
// once the callback returns, so in QueryExecModeExec, which reads the next result without closing
// an open one, the probe and the statement read their own results. Behind a try of project-copies
// whose callback reads its one row so, a wait is granted its key and answers no error, the batch
// answers none, and the transaction holds the try's key and the wait's.
//
//nolint:paralleltest // it installs the process's lock timers (Instrument), which every registry take of the test binary reaches.
func TestAStatementOverKeysBehindATakesRowsLeftOpenIsRead(t *testing.T) {
	r := instrumented(t, execModes(t)[1].pool)
	tx := r.tx()
	var locks Batch
	batch := &pgx.Batch{}
	take := TryProjectCopies("LEFT-OPEN")
	q := batch.Queue(take.statement.sql, take.args...)
	q.Fn = func(results pgx.BatchResults) error {
		rows, err := results.Query()
		if err == nil {
			rows.Next()
		}
		return err
	}
	locks.Track(q, take)
	answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("LEFT-OPEN").Keys(), []Mode{Exclusive}))
	if err := locks.Send(r.ctx, tx, batch).Close(); err != nil {
		t.Errorf("the batch answered %v, want no error", err)
	}
	if got, err := answer.Granted(), answer.Err(); !slices.Equal(got, []int{0}) || err != nil {
		t.Errorf("the wait was granted %v and answered %v, want [0] and no error", got, err)
	}
	if held := r.held(tx); len(held) != 2 {
		t.Errorf("the transaction holds %+v, want the try's lock and the wait's", held)
	}
	must(t, tx.Rollback(r.ctx))
}

// A statement_timeout that ends during the probe before a statement over keys leaves the statement
// unrun, and its SQLSTATE 57014 to the batch's results: in pgx's default mode and in
// QueryExecModeExec, with the probe made to sleep a second under the bound of 1 ms that store's
// QueueStatementTimeout sets at the least, a wait answers ErrNotRun, in which errors.As finds no
// *pgconn.PgError, and lists and was granted nothing; its row observes no wait and no hold, nothing
// counts as cancelled or is recorded, and the batch answers the probe's 57014 as a *pgconn.PgError.
//
//nolint:paralleltest // it replaces the process's probe statement (keyProbeSQL), and each case installs the process's lock timers (Instrument) and lock-order recorder (recordInto), which every registry take of the test binary reaches.
func TestAStatementOverKeysWhoseProbeItsBoundEndsDidNotRun(t *testing.T) {
	probe := keyProbeSQL
	keyProbeSQL = `select pg_sleep(1)`
	t.Cleanup(func() { keyProbeSQL = probe })
	for _, mode := range execModes(t) {
		t.Run(mode.name, func(t *testing.T) {
			r := instrumented(t, mode.pool)
			dir := recordInto(t)
			tx := r.tx()
			var locks Batch
			batch := &pgx.Batch{}
			batch.Queue(SaveStatementTimeout)
			batch.Queue(`select pg_catalog.set_config('statement_timeout', '1', true)`)
			answer := locks.QueueKeys(batch, WaitKeys(LockSpecTerms("PROBE").Keys(), []Mode{Exclusive}))
			batch.Queue(RestoreStatementTimeout)
			err := locks.Send(r.ctx, tx, batch).Close()
			var server *pgconn.PgError
			if !errors.As(err, &server) || server.Code != pgerrcode.QueryCanceled {
				t.Fatalf("the batch answered %v, want the probe's SQLSTATE %s as a *pgconn.PgError", err, pgerrcode.QueryCanceled)
			}
			if !errors.Is(answer.Err(), ErrNotRun) || errors.As(answer.Err(), &server) {
				t.Errorf("the wait behind the cut probe answered %v, want %v alone", answer.Err(), ErrNotRun)
			}
			if listed, granted := answer.Listed(), answer.Granted(); len(listed) != 0 || len(granted) != 0 {
				t.Errorf("the wait behind the cut probe listed %v and was granted %v, want nothing", listed, granted)
			}
			must(t, tx.Rollback(r.ctx))
			r.counts(&SpecTerms, 0, 0)
			r.cancelledNone()
			if got := r.records(dir); len(got) != 0 {
				t.Errorf("records %+v, want none", got)
			}
		})
	}
}

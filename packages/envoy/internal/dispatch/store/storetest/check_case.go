package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// CheckCase is one row of a check table: a write whose lock wait runs before its transaction
// begins, and a change of the state the write checks, made while the write waits there. The write
// must answer what the changed state calls for, so the check it made under the lock before the
// wait moved is still made after the wait. RunCheckCase drives it and logs its result line,
//
//	CHECKCASE <Row> <Form> <pass|fail> <answer>
//
// which a control run reads: under the control of Form, whose transaction reads the state as it
// was before the wait, every case of Form must log fail.
type CheckCase struct {
	// Row is the census row the case covers, <slice>/<id>: store/S5, api-a/12.
	Row string
	// Form is the hold form the write waits in, as the control that covers it names it
	// (BeginHolding, RunHolding, WaitForRefusedTry, ...).
	Form string
	// Lock is what the write waits for: Take runs in the holder's transaction, on a connection of
	// its own, before the write starts. Statement, where it is set, is the statement the write must
	// wait in.
	Lock HeldWaitLock
	// Write makes the write and answers it as one line: its error (CheckErr) and what it wrote or
	// left, read once it answered.
	Write func(context.Context) string
	// Change changes the checked state in the holder's transaction, which holds Lock, once the write
	// waits outside its transaction; the holder's commit then lets the lock go.
	Change func(context.Context, pgx.Tx) error
	// Contend, set in place of Change, is a writer of the checked state that takes Lock itself, for
	// a check made under a lock the write holds from its wait to its last write: it starts once the
	// write waits, and the holder lets Lock go, changing nothing, once Contend waits behind the
	// write. It must answer nil once the write has let the lock go.
	Contend func(context.Context) error
	// Want is the answer the changed state calls for.
	Want string
	// Span, where set, is how long RunCheckCase samples the write's wait before Change or Contend,
	// for a write whose own lock budget ends its wait before outsideSpan. The samples must then name
	// Lock.Statement, which must be set, as the one statement the write waited in: a session-level
	// hold's statement, which runs only outside a transaction.
	Span time.Duration
}

// outsideSpan is how long RunCheckCase samples the write's wait before it changes anything: one
// whole store.SessionLockTry and some more, so a wait inside a transaction is seen past
// HeldWaitTransactionBound.
const outsideSpan = store.SessionLockTry + 500*time.Millisecond

// youngTry is how recently the write's current wait must have begun when RunCheckCase starts
// Contend, so the try it waits in cannot end before Contend queues behind it and the holder lets go.
const youngTry = 700 * time.Millisecond

// RunCheckCase drives c on database and answers what its write answered. It takes c.Lock in a
// transaction of its own, starts c.Write, waits for the write's backend, the one backend queued
// behind the holder, and samples it for a whole lock try (or c.Span), requiring it to wait outside
// any transaction (waitedOutside). It then makes c.Change in the holder's
// transaction and commits it, or starts c.Contend and rolls the holder back once Contend waits
// behind the write, and receives the write's answer. It logs the result line, pass where the answer
// is c.Want, and fails t where it is not. A case that ends before the write answered, or whose
// write never waited outside, logs fail with an answer that starts "aborted:", which proves nothing
// of the check and which the control's checker refuses.
func RunCheckCase(t testing.TB, database *store.Store, c CheckCase) string {
	t.Helper()
	logged := false
	result := func(verdict, answer string) {
		t.Helper()
		logged = true
		t.Logf("CHECKCASE %s %s %s %s", c.Row, c.Form, verdict, strings.Join(strings.Fields(answer), " "))
	}
	abort := func(format string, args ...any) {
		t.Helper()
		reason := fmt.Sprintf(format, args...)
		result("fail", "aborted: "+reason)
		t.Fatal(reason)
	}
	defer func() {
		if !logged {
			result("fail", "aborted: the case ended before the write answered")
		}
	}()
	if (c.Change == nil) == (c.Contend == nil) {
		abort("case %s must set exactly one of Change and Contend", c.Row)
	}
	ctx := context.Background()
	holder, err := heldWaitConnection(t, database).Begin(ctx)
	if err != nil {
		abort("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := c.Lock.Take(ctx, holder); err != nil {
		abort("take the write's lock in the holder: %v", err)
	}
	answered := make(chan string, 1)
	go func() { answered <- c.Write(ctx) }()
	pid := soleQueued(t, holder, answered)
	stop := SampleHeldWait(t, database, pid)
	span := outsideSpan
	if c.Span > 0 {
		span = c.Span
	}
	testwait.Quiet(t, c.Row+"'s write", answered, span,
		"a wait outside the transaction shows only in samples across the span; no state marks it")
	if err := waitedOutside(stop(), c); err != nil {
		abort("the write did not wait outside its transaction: %v", err)
	}
	var answer string
	if c.Change != nil {
		if err := c.Change(ctx, holder); err != nil {
			abort("change the checked state in the holder: %v", err)
		}
		if err := holder.Commit(ctx); err != nil {
			abort("commit the change and let the lock go: %v", err)
		}
		answer = testwait.Receive(t, c.Row+"'s write once the lock was let go", answered)
	} else {
		contended := contendBehind(t, database, holder, pid, answered, c.Contend, abort)
		if err := holder.Rollback(ctx); err != nil {
			abort("let the lock go: %v", err)
		}
		answer = testwait.Receive(t, c.Row+"'s write once the lock was let go", answered)
		if err := testwait.Receive(t, c.Row+"'s contender once the write let the lock go", contended); err != nil {
			t.Errorf("%s: the contender answered %v once the write let the lock go, want nil", c.Row, err)
		}
	}
	if answer != c.Want {
		result("fail", answer)
		t.Errorf("%s (%s): the write answered %q once the checked state changed during its wait, want %q", c.Row, c.Form, answer, c.Want)
		return answer
	}
	result("pass", answer)
	return answer
}

// waitedOutside checks the samples of c's write's wait: HeldWaitSamples.Check of c.Lock.Statement
// across a whole lock try, or, for a case whose Span is shorter, that every sample waited in
// c.Lock.Statement, a session-level hold, in a transaction younger than HeldWaitTransactionBound.
func waitedOutside(s HeldWaitSamples, c CheckCase) error {
	if c.Span == 0 {
		return s.Check(c.Lock.Statement)
	}
	switch {
	case c.Lock.Statement == "":
		return fmt.Errorf("case %s sets a Span and no Lock.Statement to require of its wait", c.Row)
	case s.err != nil:
		return s.err
	case s.Longest >= HeldWaitTransactionBound:
		return fmt.Errorf("waiter's transaction was open %v while it waited for a lock, want under %v", s.Longest, HeldWaitTransactionBound)
	case s.Waiting < 2:
		return fmt.Errorf("saw %d waiting samples (%d total) across %v, want at least two", s.Waiting, s.Samples, s.Span)
	case len(s.statements) == 0:
		return fmt.Errorf("no sample of %d waiting named the statement the waiter waited in, want hold statement %q", s.Waiting, c.Lock.Statement)
	}
	for query := range s.statements {
		if query != c.Lock.Statement {
			return fmt.Errorf("waiter ran %q while queued, want hold statement %q", query, c.Lock.Statement)
		}
	}
	return nil
}

// contendBehind starts contend once the write's backend pid waits in a try that began within
// youngTry, and answers the channel contend answers on once a backend of contend's waits behind
// pid's request, which a backend asking for a lock the write asked for first does. A write or a
// contender that answers first aborts the case.
func contendBehind(t testing.TB, database *store.Store, holder pgx.Tx, pid uint32, answered <-chan string, contend func(context.Context) error, abort func(string, ...any)) <-chan error {
	t.Helper()
	ctx := context.Background()
	reader := heldWaitConnection(t, database)
	testwait.Until(t, fmt.Sprintf("backend %d to wait in a try younger than %v", pid, youngTry), func() (string, bool) {
		select {
		case answer := <-answered:
			abort("the write answered %q while the holder held its lock", answer)
		default:
		}
		var young bool
		if err := reader.QueryRow(ctx, `
			select coalesce(bool_or(clock_timestamp() - a.query_start < $2 * interval '1 millisecond'), false)
			from pg_stat_activity a join pg_locks l on l.pid = a.pid and not l.granted
			where a.pid = $1`, pid, youngTry.Milliseconds()).Scan(&young); err != nil {
			t.Fatal(err)
		}
		return "waiting in an older try, or not waiting", young
	})
	contended := make(chan error, 1)
	go func() { contended <- contend(ctx) }()
	testwait.Until(t, fmt.Sprintf("the contender to wait behind backend %d", pid), func() (string, bool) {
		select {
		case answer := <-answered:
			abort("the write answered %q before the contender waited behind it", answer)
		case err := <-contended:
			abort("the contender answered %v before it waited behind the write", err)
		default:
		}
		var behind bool
		if err := holder.QueryRow(ctx, `
			select exists (select from pg_locks where not granted and pid <> $1 and $1 = any(pg_blocking_pids(pid)))`,
			pid).Scan(&behind); err != nil {
			t.Fatal(err)
		}
		return "no backend waits behind the write", behind
	})
	return contended
}

// CheckErr is err as a check case's answer names it: nil, the SQLSTATE of a server error, which
// tells a refusal the state calls for from the serialization failure of a transaction that read
// the state as it was before the wait (40001), or else err's text.
func CheckErr(err error) string {
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		return "nil"
	case errors.As(err, &pgErr):
		return "SQLSTATE " + pgErr.Code
	default:
		return err.Error()
	}
}

package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// RoleStatementTimeout is the default statement_timeout that migration
// 20261224031500_role_statement_timeout gives the role it runs as, the server's role, in the
// database it runs in (alter role … in database … set), so that every session of that role there,
// of every process, starts with it: a statement that runs or waits past it is ended with SQLSTATE
// 57014 and fails its caller, unless its transaction sets a bound of its own
// (StatementTimeoutSetting) or its migration declares one (-- pgmigrate:statement-timeout). The
// migration writes the value in its own text, which cannot read this constant, and
// TestTheServersRoleStartsEverySessionAtAThirtySecondStatementTimeout holds the two equal.
// storetest gives each database it makes the same default, since a copy of a database keeps none
// of its role settings, so each test that takes its store there runs under production's bound.
const RoleStatementTimeout = 30 * time.Second

func StatementTimeout(d time.Duration) time.Duration {
	return time.Duration(max(d.Milliseconds(), 1)) * time.Millisecond
}

func StatementTimeoutSetting(d time.Duration) string {
	return "set local statement_timeout = " + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10)
}

// StatementTimeoutConfig is StatementTimeoutSetting as set_config writes it, transaction-local as
// `set local` is. It is the form a pipeline sends: a pipeline that opens no transaction block runs
// its statements in one implicit transaction, where `set local` takes effect but draws Postgres's
// warning on every run (SET LOCAL can only be used in transaction blocks), and set_config does not.
func StatementTimeoutConfig(d time.Duration) string {
	return "select set_config('statement_timeout', '" + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10) + "', true)"
}

// ReadOnlyConfig is the set_config that makes the transaction it runs in read-only,
// transaction-local as `set transaction read only` is. Postgres takes a move to read-only at any
// point of a transaction, the implicit one of a pipeline included.
const ReadOnlyConfig = `select set_config('transaction_read_only', 'on', true)`

// QueueBoundedRead queues on b, ahead of the read the caller queues next, the statements that make
// the transaction b is sent in read-only (ReadOnlyConfig) and bound its later statements to a
// statement_timeout of d (StatementTimeoutConfig). Sent on a pool's connection, b runs in one
// implicit transaction of its own, which ends with it: a read that ran bare on the pool gets a
// read-only transaction of its own under its bound in the one round trip it cost alone, and the
// pooled connection carries neither setting further.
func QueueBoundedRead(b *pgx.Batch, d time.Duration) {
	b.Queue(ReadOnlyConfig)
	b.Queue(StatementTimeoutConfig(d))
}

const defaultStatementTimeout = "dispatch.default_statement_timeout"

// RecordDefaultStatementTimeoutQuery keeps the statement_timeout in force in
// defaultStatementTimeout, session-level (set_config(…, false)), as current_setting shows it. A
// test that counts what a request sends on the wire (storetest.SentStore) sees it as the first
// statement of each connection a pool opens (storetest.SentStatement.ConnectionFirst), whichever
// request opens it, and leaves that one out of the request's count.
const RecordDefaultStatementTimeoutQuery = `select set_config('` + defaultStatementTimeout + `', current_setting('statement_timeout'), false)`

func recordDefaultStatementTimeout(ctx context.Context, conn *pgconn.PgConn) error {
	if _, err := conn.Exec(ctx, RecordDefaultStatementTimeoutQuery).ReadAll(); err != nil {
		return fmt.Errorf("record the session's default statement_timeout: %w", err)
	}
	return nil
}

// LiftDefaultStatementTimeout is the set_config, transaction-local, that a lock wait sends before
// its lock (queueLiftDefaultStatementTimeout): where the statement_timeout in force is the
// session's default - on every session of the server's role, the role's (RoleStatementTimeout) -
// it lifts it, for a lock whose holder can rightly hold it longer than that default, where a cut
// wait fails what waited; where the transaction set a bound of its own, it sets that bound again,
// so the wait runs under it. It reads which in the same statement: the bound in force is the
// session's default where it equals the default the connection recorded as it opened
// (defaultStatementTimeout), both as current_setting shows them, so a transaction that set its
// bound to the session's default reads as one that set none. Where the connection holds no
// recorded default - a `discard all` or `reset all` cleared it, and it reads empty, or nothing
// recorded it, and it reads NULL - it reads pg_settings for that statement alone, and compares the
// setting with its reset_val, both in the catalog's milliseconds. Postgres plans that read as an
// InitPlan, which runs only when the fallback reads it, so a lock wait on a connection that
// recorded its default reads no pg_settings.
const LiftDefaultStatementTimeout = `select set_config('statement_timeout', ` +
	`case when coalesce(current_setting('` + defaultStatementTimeout + `', true), '') <> '' ` +
	`then case when current_setting('statement_timeout') = current_setting('` + defaultStatementTimeout + `', true) ` +
	`then '0' else current_setting('statement_timeout') end ` +
	`else (select case when setting = reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name = 'statement_timeout') end, true)`

const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout (QueueStatementTimeout).
	SaveStatementTimeout = `select set_config('` + statementTimeoutBefore + `', current_setting('statement_timeout'), true)`
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local.
	RestoreStatementTimeout = `select set_config('statement_timeout', current_setting('` + statementTimeoutBefore + `'), true)`
)

// QueueStatementTimeout queues on b the statements that hold the statement b queues next to a
// statement_timeout of d, and answers restore, which the caller calls once that statement is
// queued: it queues the statement that gives the statements after it the statement_timeout in
// force before. Postgres arms a statement's statement_timeout as the statement starts, from the
// setting then, so the bound is set by a statement of its own before the one it bounds and holds
// for it alone. The statements run in the transaction b is sent in: the caller's, whose other
// statements keep the bound they had, or the implicit transaction of a pipeline sent on a pool's
// connection, which ends at the pipeline's end. Every setting is transaction-local
// (set_config(…, true)), so no pooled connection carries one out of its transaction, and the one
// in force before is kept in a setting of the transaction's own (SaveStatementTimeout) and set
// again from there (RestoreStatementTimeout), since b's statements are sent before any of them
// answers. In a pipeline the three cost no round trip. They do not nest: nothing queued between
// a save and its restore queues another save.
func QueueStatementTimeout(b *pgx.Batch, d time.Duration) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, StatementTimeoutConfig(d))
}

func queueLiftDefaultStatementTimeout(b *pgx.Batch) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, LiftDefaultStatementTimeout)
}

// ExecLockWait runs sql with args in tx, a statement whose only work is to take a lock, with the
// session's default statement_timeout lifted for that statement alone
// (queueLiftDefaultStatementTimeout), in one round trip where sql names no relation, or two where
// it names one (SendBatch). A relation-naming lock's save of the bound (SaveStatementTimeout) and
// lift (LiftDefaultStatementTimeout) run before its prepare. Both forms restore the saved bound
// (RestoreStatementTimeout) after sql runs. The lock's holder may
// rightly hold it past the role's default (RoleStatementTimeout) - a block-index pass over a large
// document holds its owner's lock for tens of seconds - and a wait that default cut would fail a
// write that succeeds once the holder lets go. The holder's own statements keep their bounds. A
// transaction that set a bound of its own keeps it for the wait, which that bound ends with
// SQLSTATE 57014 as it ends any of the transaction's statements. The wait still ends with ctx,
// whose end cancels the statement, and under any lock_timeout in force. The statements after it in
// tx run under the statement_timeout in force before it.
func ExecLockWait(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	_, err := ExecLockWaitTag(ctx, tx, sql, args...)
	return err
}

// ExecLockWaitTag is ExecLockWait answering the lock's command tag, for a caller that reads how
// many rows the lock took (RowsAffected), with the same part rule.
func ExecLockWaitTag(ctx context.Context, tx pgx.Tx, sql string, args ...any) (pgconn.CommandTag, error) {
	batch := &LockBatch{}
	restore := queueLiftDefaultStatementTimeout(&batch.batch)
	var tag pgconn.CommandTag
	batch.Queue(sql, args...).Exec(func(answered pgconn.CommandTag) error {
		tag = answered
		return nil
	})
	restore()
	if err := SendBatch(ctx, tx, batch); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

// LockBatch is a batch that queues lock waits (QueueLockWait) beside other statements. Its only
// send is SendBatch, which splits before a relation-naming lock's prepare where the part began
// without a lift in force. pgx prepares all statements of a part before running any of them.
type LockBatch struct {
	batch pgx.Batch
}

// Queue queues sql with args on b, as pgx.Batch.Queue does.
func (b *LockBatch) Queue(sql string, args ...any) *pgx.QueuedQuery {
	return b.batch.Queue(sql, args...)
}

// QueueExec queues sql with args on b, as QueueExec queues it on a pgx.Batch.
func (b *LockBatch) QueueExec(what, sql string, args ...any) {
	QueueExec(&b.batch, what, sql, args...)
}

// QueueLockWait queues on b, as QueueExec does, sql with args, a statement whose only work is to
// take a lock, with the session's default statement_timeout lifted for that statement alone
// (ExecLockWait): the statements b queues after it run under the bound in force before it. what
// names the statement in its failure, which an empty what leaves as Postgres answered it. It
// answers the lock's queued query, whose callback the caller can replace.
func QueueLockWait(b *LockBatch, what, sql string, args ...any) *pgx.QueuedQuery {
	restore := queueLiftDefaultStatementTimeout(&b.batch)
	lock := b.Queue(sql, args...)
	if what != "" {
		Queued{query: lock, what: what}.Exec(nil)
	}
	restore()
	return lock
}

// SendBatch sends b in tx in parts and closes their results in queue order, so each queued
// callback runs. A part ends after a lift only when it began without a lift in force and the
// immediately following lock names a relation. pgx prepares every statement of a part before
// executing any of them, so a part that begins lifted needs no further lift end, even after a
// restore. Each part carries at most sendBound argument bytes, except for one oversized statement.
// A size end preserves the lift in force for the next part's prepares.
func SendBatch(ctx context.Context, tx pgx.Tx, b *LockBatch) error {
	queued := b.batch.QueuedQueries
	measured, bytes := -1, 0
	size := func(index int) (int, error) {
		if index != measured {
			bytes = argumentsBytes(queued[index].Arguments)
			measured = index
		}
		return bytes, nil
	}
	lifted := false
	for start := 0; start < len(queued); {
		end, nextLifted, _ := partEnd(queued, start, sendBound, size, lifted)
		if err := tx.SendBatch(ctx, &pgx.Batch{QueuedQueries: queued[start:end]}).Close(); err != nil {
			return err
		}
		start, lifted = end, nextLifted
	}
	return nil
}

// ExecSessionLockWait runs sql with args on conn, a statement whose only work is to take a
// session-level lock, with the session's default statement_timeout lifted for it alone. conn holds
// no transaction and sql names no relation; either violation is refused before sending anything,
// without closing the session. pgx sends the lift and sql as one extended-protocol batch with one
// Sync, so their implicit transaction keeps the lift in force while sql runs. pgx prepares a new
// statement before the batch under the role's default, so sql must name no relation whose table
// lock could hold its prepare. Where the batch fails, the server may still have granted the lock,
// as when a cancel races the grant, so ExecSessionLockWait closes conn's session: pgxpool destroys
// the connection as its caller releases it, and the session's end frees the lock.
func ExecSessionLockWait(ctx context.Context, conn *pgxpool.Conn, sql string, args ...any) error {
	if status := conn.Conn().PgConn().TxStatus(); status != 'I' {
		return fmt.Errorf("a session-level lock wait needs a connection that holds no transaction, and this one's status is %q", status)
	}
	if namesARelation(sql) {
		return errors.New("a session-level lock wait needs SQL that names no relation: pgx prepares it before the timeout lift")
	}
	batch := &pgx.Batch{}
	batch.Queue(LiftDefaultStatementTimeout)
	batch.Queue(sql, args...)
	if err := conn.SendBatch(ctx, batch).Close(); err != nil {
		return closeSession(conn, err)
	}
	return nil
}

func namesARelation(sql string) bool {
	var stack [16]relationLevel
	reader := relationReader{levels: stack[:1]}
	reader.levels[0].query = true
	valid := pgmigrate.ScanTokens(sql, true, reader.read)
	return !valid || reader.names || !reader.started || len(reader.levels) != 1 ||
		!reader.levels[0].complete()
}

type relationPlace uint8

const (
	relationBody relationPlace = iota
	relationItem
	relationName
	relationQualifiedName
	relationSubquery
	relationItemEnd
	relationAlias
	relationAliasEnd
	relationColumnsEnd
)

type relationLevel struct {
	place   relationPlace
	from    bool
	query   bool
	content bool
}

func (l relationLevel) complete() bool {
	return (!l.query || l.content) && (l.place == relationBody || l.place == relationItemEnd ||
		l.place == relationAliasEnd || l.place == relationColumnsEnd)
}

type relationReader struct {
	levels  []relationLevel
	started bool
	names   bool
	ended   bool
}

func (r *relationReader) read(token pgmigrate.SQLToken) {
	if r.names || token.Kind == pgmigrate.SQLSpace || token.Kind == pgmigrate.SQLComment {
		return
	}
	word := ""
	if token.Kind == pgmigrate.SQLWord {
		word = strings.ToLower(token.Text)
	}
	if !r.started {
		r.started = true
		r.names = word != "select" && word != "perform"
		return
	}
	if r.ended || word == "with" || word == "table" || word == "into" {
		r.names = true
		return
	}
	switch word {
	case "update", "insert", "merge", "delete", "lock", "explain", "copy":
		r.names = true
		return
	}
	if token.Kind == pgmigrate.SQLString && strings.HasPrefix(token.Text, "'") && strings.Contains(token.Text, `\`) {
		r.names = true
		return
	}
	level := &r.levels[len(r.levels)-1]
	if token.Kind == pgmigrate.SQLOther && token.Text == ";" {
		r.names = len(r.levels) != 1 || !level.complete()
		r.ended = true
		return
	}
	if !level.content && level.place == relationBody && (word == "select" || word == "perform" || word == "values") {
		level.query = true
		return
	}
	if token.Text != ")" {
		level.content = true
	}
	name := token.Kind == pgmigrate.SQLWord || token.Kind == pgmigrate.SQLQuotedIdentifier
	switch level.place {
	case relationItem:
		switch {
		case word == "lateral":
			return
		case word == "only":
			r.names = true
		case name:
			level.place = relationName
		case token.Text == "(":
			level.place = relationItemEnd
			r.levels = append(r.levels, relationLevel{place: relationSubquery})
		default:
			r.names = true
		}
		return
	case relationName:
		switch token.Text {
		case ".":
			level.place = relationQualifiedName
		case "(":
			level.place = relationItemEnd
			r.levels = append(r.levels, relationLevel{})
		default:
			r.names = true
		}
		return
	case relationQualifiedName:
		r.names = !name
		level.place = relationName
		return
	case relationSubquery:
		r.names = word != "select" && word != "values"
		level.place, level.query, level.content = relationBody, true, false
		return
	case relationItemEnd:
		switch {
		case word == "as":
			level.place = relationAlias
			return
		case name && !relationClause(word):
			level.place = relationAliasEnd
			return
		}
	case relationAlias:
		r.names = !name
		level.place = relationAliasEnd
		return
	case relationAliasEnd:
		if token.Text == "(" {
			level.place = relationColumnsEnd
			r.levels = append(r.levels, relationLevel{})
			return
		}
	}
	if level.place != relationBody {
		if token.Text != "," && token.Text != ")" && !relationClause(word) {
			r.names = true
			return
		}
		level.place = relationBody
	}
	switch {
	case word == "from" || word == "join":
		level.place, level.from = relationItem, true
	case relationFromEnd(word):
		level.from = false
	case token.Text == "," && level.from:
		level.place = relationItem
	case token.Text == "(":
		r.levels = append(r.levels, relationLevel{})
	case token.Text == ")":
		if !level.complete() {
			r.names = true
			return
		}
		if len(r.levels) == 1 {
			r.names = true
		} else {
			r.levels = r.levels[:len(r.levels)-1]
		}
	}
}

func relationClause(word string) bool {
	switch word {
	case "join", "inner", "left", "right", "full", "cross", "natural", "on", "using":
		return true
	}
	return relationFromEnd(word)
}

func relationFromEnd(word string) bool {
	switch word {
	case "where", "group", "having", "window", "order", "limit", "offset", "fetch", "for",
		"union", "intersect", "except":
		return true
	}
	return false
}

// TrySessionLock runs sql with args on conn, a select of pg_try_advisory_lock, and answers whether
// it took the lock. Where sql fails it closes conn's session, as ExecSessionLockWait does.
func TrySessionLock(ctx context.Context, conn *pgxpool.Conn, sql string, args ...any) (bool, error) {
	var locked bool
	if err := conn.QueryRow(ctx, sql, args...).Scan(&locked); err != nil {
		return false, closeSession(conn, err)
	}
	return locked, nil
}

func closeSession(conn *pgxpool.Conn, err error) error {
	cleanup, cancel := duty.LeaseCall()
	defer cancel()
	return errors.Join(err, conn.Conn().Close(cleanup))
}

// QueueStatementTimeout is QueueStatementTimeout for a write phase's batch: the statement the
// write phase queues next runs under a statement_timeout of d, and the restore gives the
// statements after it the one in force before.
func (b *WriteBatch) QueueStatementTimeout(d time.Duration) (restore func()) {
	queue := func(sql string) { b.Queue("bound a statement's statement_timeout", sql) }
	return queueAround(queue, StatementTimeoutConfig(d))
}

// QueueLockWait queues on b, as Queue does, sql with args, a statement whose only work is to take
// a lock, with the session's default statement_timeout lifted for that statement alone
// (ExecLockWait): the statements b queues after it run under the bound in force before it. what
// names the statement in its failure, which an empty what leaves as Postgres answered it. Send
// follows SendBatch's part rule. It answers the lock's Queued.
func (b *WriteBatch) QueueLockWait(what, sql string, args ...any) Queued {
	queue := func(sql string) { b.Queue("lift a lock wait's default statement_timeout", sql) }
	restore := queueAround(queue, LiftDefaultStatementTimeout)
	lock := b.Queue(what, sql, args...)
	restore()
	return lock
}

func queueAround(queue func(sql string), set string) (restore func()) {
	queue(SaveStatementTimeout)
	queue(set)
	return func() { queue(RestoreStatementTimeout) }
}

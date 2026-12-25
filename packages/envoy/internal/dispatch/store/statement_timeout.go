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
	return "select pg_catalog.set_config('statement_timeout', '" + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10) + "', true)"
}

// ReadOnlyConfig is the set_config that makes the transaction it runs in read-only,
// transaction-local as `set transaction read only` is. Postgres takes a move to read-only at any
// point of a transaction, the implicit one of a pipeline included.
const ReadOnlyConfig = `select pg_catalog.set_config('transaction_read_only', 'on', true)`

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
const RecordDefaultStatementTimeoutQuery = `select pg_catalog.set_config('` + defaultStatementTimeout + `', pg_catalog.current_setting('statement_timeout'), false)`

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
const LiftDefaultStatementTimeout = `select pg_catalog.set_config('statement_timeout', ` +
	`case when coalesce(pg_catalog.current_setting('` + defaultStatementTimeout + `', true), '') OPERATOR(pg_catalog.<>) '' ` +
	`then case when pg_catalog.current_setting('statement_timeout') OPERATOR(pg_catalog.=) pg_catalog.current_setting('` + defaultStatementTimeout + `', true) ` +
	`then '0' else pg_catalog.current_setting('statement_timeout') end ` +
	`else (select case when setting OPERATOR(pg_catalog.=) reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name OPERATOR(pg_catalog.=) 'statement_timeout') end, true)`

const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout (QueueStatementTimeout).
	SaveStatementTimeout = `select pg_catalog.set_config('` + statementTimeoutBefore + `', pg_catalog.current_setting('statement_timeout'), true)`
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local.
	RestoreStatementTimeout = `select pg_catalog.set_config('statement_timeout', pg_catalog.current_setting('` + statementTimeoutBefore + `'), true)`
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
// (queueLiftDefaultStatementTimeout). Known relation-free SQL needs one round trip; other SQL
// needs two where its part began without a lift (SendBatch). The conservative recognition
// boundary is documented on ExecSessionLockWait. The save (SaveStatementTimeout) and lift
// (LiftDefaultStatementTimeout) then run before its prepare. Both forms restore the saved bound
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
// send is SendBatch, which splits before a lock's prepare where the part began without a lift
// and its SQL is not known to be relation-free. pgx prepares a part before running any of it.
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
// immediately following lock is not known to be relation-free (ExecSessionLockWait). pgx prepares
// every statement of a part before executing any of them, so a part that begins lifted needs no
// further lift end, even after a restore. Each part carries at most sendBound argument bytes,
// except for one oversized statement. A size end preserves the lift for the next part's prepares.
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
// session-level lock, with the session's default statement_timeout lifted for it alone. conn must
// hold no transaction and sql must fit the known relation-free boundary below. Either violation
// is refused before sending anything, without closing the session. pgx sends the lift and sql as
// one extended-protocol batch with one Sync, so their implicit transaction keeps the lift in
// force while sql runs. pgx prepares a new statement before that batch under the role's default.
//
// Recognized SQL is one SELECT or PERFORM of scalar expressions, with optional aliases, DISTINCT,
// ORDER BY column names and OFFSET 0. Expressions contain literals, parameters, column names,
// parentheses, OPERATOR(pg_catalog.||) concatenation and casts to unquoted bigint, integer, int,
// smallint or boolean, or pg_catalog.int8, int4, int2, text or bool, optionally arrays. Calls are
// limited to pg_catalog.pg_advisory_lock[_shared], pg_catalog.pg_advisory_xact_lock[_shared],
// pg_catalog.hashtext, pg_catalog.hashtextextended, pg_catalog.lower, pg_catalog.btrim and
// pg_catalog.count of a recognized expression.
// Quoted names must match exactly. FROM holds only public.owner_lock, pg_catalog.unnest of a
// parameter explicitly cast to a scalar array, ROWS FROM of those unnest calls, parenthesized
// VALUES of those expressions, or a parenthesized recognized SELECT. Recognition stops at
// 256 tokens or 16 nested expressions or queries. Unknown functions, types, operators and shapes
// are not safe, including unqualified catalog names that search_path or an overload could
// resolve elsewhere.
// public.owner_lock is the only non-catalog exception: its reviewed call has a literal mode
// ('exclusive', 'shared' or 'try'), namespace and key-array parameters, a pg_catalog.text[] cast
// on the keys and two zero window arguments. Its result contains only scalar columns.
//
// Where the batch fails, the server may still have granted the lock, as when a cancel races the
// grant, so ExecSessionLockWait closes conn's session: pgxpool destroys the connection as its
// caller releases it, and the session's end frees the lock.
func ExecSessionLockWait(ctx context.Context, conn *pgxpool.Conn, sql string, args ...any) error {
	if status := conn.Conn().PgConn().TxStatus(); status != 'I' {
		return fmt.Errorf("a session-level lock wait needs a connection that holds no transaction, and this one's status is %q", status)
	}
	if mayDependOnRelation(sql) {
		return errors.New("a session-level lock wait needs known relation-free SQL: pgx prepares it before the timeout lift")
	}
	batch := &pgx.Batch{}
	batch.Queue(LiftDefaultStatementTimeout)
	batch.Queue(sql, args...)
	if err := conn.SendBatch(ctx, batch).Close(); err != nil {
		return closeSession(conn, err)
	}
	return nil
}

func mayDependOnRelation(sql string) bool {
	var tokens [256]pgmigrate.SQLToken
	n, overflow := 0, false
	valid := pgmigrate.ScanTokens(sql, true, func(token pgmigrate.SQLToken) {
		if token.Kind == pgmigrate.SQLSpace || token.Kind == pgmigrate.SQLComment {
			return
		}
		if n == len(tokens) {
			overflow = true
			return
		}
		tokens[n] = token
		n++
	})
	if !valid || overflow {
		return true
	}
	reader := lockSQLReader{tokens: tokens[:n]}
	if !reader.selectSQL(0) {
		return true
	}
	reader.take(";")
	return reader.at != n
}

type lockSQLReader struct {
	tokens []pgmigrate.SQLToken
	at     int
}

func (r *lockSQLReader) take(text string) bool {
	if r.at == len(r.tokens) {
		return false
	}
	token := r.tokens[r.at]
	if token.Kind == pgmigrate.SQLWord {
		if !lockSQLWord(token, text) {
			return false
		}
	} else if (token.Kind != pgmigrate.SQLOther && token.Kind != pgmigrate.SQLNumber) || token.Text != text {
		return false
	}
	r.at++
	return true
}

func (r *lockSQLReader) identifier() (pgmigrate.SQLToken, bool) {
	if r.at == len(r.tokens) {
		return pgmigrate.SQLToken{}, false
	}
	token := r.tokens[r.at]
	if token.Kind != pgmigrate.SQLWord && token.Kind != pgmigrate.SQLQuotedIdentifier {
		return pgmigrate.SQLToken{}, false
	}
	r.at++
	return token, true
}

func lockSQLWord(token pgmigrate.SQLToken, word string) bool {
	if token.Kind != pgmigrate.SQLWord || len(token.Text) != len(word) {
		return false
	}
	for i := range len(word) {
		c := token.Text[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != word[i] {
			return false
		}
	}
	return true
}

func lockSQLName(token pgmigrate.SQLToken, name string) bool {
	if token.Kind == pgmigrate.SQLWord {
		return lockSQLWord(token, name)
	}
	return token.Kind == pgmigrate.SQLQuotedIdentifier && len(token.Text) == len(name)+2 &&
		token.Text[0] == '"' && token.Text[len(token.Text)-1] == '"' &&
		token.Text[1:len(token.Text)-1] == name
}

func (r *lockSQLReader) name() (schema, name pgmigrate.SQLToken, ok bool) {
	name, ok = r.identifier()
	if ok && r.take(".") {
		schema = name
		name, ok = r.identifier()
	}
	return schema, name, ok
}

func (r *lockSQLReader) scalarType() (array, ok bool) {
	schema, name, ok := r.name()
	if !ok {
		return false, false
	}
	if schema.Text == "" {
		ok = lockSQLWord(name, "bigint") || lockSQLWord(name, "integer") ||
			lockSQLWord(name, "int") || lockSQLWord(name, "smallint") || lockSQLWord(name, "boolean")
	} else {
		ok = lockSQLName(schema, "pg_catalog") && (lockSQLName(name, "int8") ||
			lockSQLName(name, "int4") || lockSQLName(name, "int2") ||
			lockSQLName(name, "text") || lockSQLName(name, "bool"))
	}
	if !ok {
		return false, false
	}
	if r.take("[") {
		return true, r.take("]")
	}
	return false, true
}

func (r *lockSQLReader) expression(depth int) bool {
	if depth >= 16 || !r.atom(depth+1) {
		return false
	}
	for {
		switch {
		case r.take("::"):
			if _, ok := r.scalarType(); !ok {
				return false
			}
		case r.take("operator"):
			if !r.take("(") || !r.take("pg_catalog") || !r.take(".") || !r.take("||") ||
				!r.take(")") || !r.atom(depth+1) {
				return false
			}
		default:
			return true
		}
	}
}

func (r *lockSQLReader) atom(depth int) bool {
	if r.at == len(r.tokens) {
		return false
	}
	if r.take("(") {
		return r.expression(depth) && r.take(")")
	}
	token := r.tokens[r.at]
	switch token.Kind {
	case pgmigrate.SQLParam, pgmigrate.SQLNumber, pgmigrate.SQLDollarString:
		r.at++
		return true
	case pgmigrate.SQLString, pgmigrate.SQLUnicodeEscape:
		if token.Kind == pgmigrate.SQLUnicodeEscape && (len(token.Text) < 3 || token.Text[2] != '\'') {
			return false
		}
		if strings.HasPrefix(token.Text, "'") && strings.Contains(token.Text, `\`) {
			return false
		}
		r.at++
		return true
	}
	if lockSQLWord(token, "select") || lockSQLWord(token, "perform") || lockSQLWord(token, "values") {
		return false
	}
	schema, name, ok := r.name()
	if !ok {
		return false
	}
	if !r.take("(") {
		return true
	}
	if !lockSQLName(schema, "pg_catalog") {
		return false
	}
	if !lockSQLName(name, "pg_advisory_lock") && !lockSQLName(name, "pg_advisory_lock_shared") &&
		!lockSQLName(name, "pg_advisory_xact_lock") && !lockSQLName(name, "pg_advisory_xact_lock_shared") &&
		!lockSQLName(name, "hashtext") && !lockSQLName(name, "hashtextextended") &&
		!lockSQLName(name, "lower") && !lockSQLName(name, "btrim") && !lockSQLName(name, "count") {
		return false
	}
	return r.expressions(depth) && r.take(")")
}

func (r *lockSQLReader) expressions(depth int) bool {
	if !r.expression(depth) {
		return false
	}
	for r.take(",") {
		if !r.expression(depth) {
			return false
		}
	}
	return true
}

func (r *lockSQLReader) selectSQL(depth int) bool {
	if depth >= 16 || !r.take("select") && !r.take("perform") {
		return false
	}
	r.take("distinct")
	for {
		if !r.expression(depth) {
			return false
		}
		if r.take("as") {
			if _, ok := r.identifier(); !ok {
				return false
			}
		}
		if !r.take(",") {
			break
		}
	}
	if r.take("from") {
		if !r.fromItem(depth + 1) {
			return false
		}
	}
	if r.take("order") {
		if !r.take("by") {
			return false
		}
		for {
			if _, _, ok := r.name(); !ok {
				return false
			}
			if !r.take(",") {
				break
			}
		}
	}
	if r.take("offset") && !r.take("0") {
		return false
	}
	return true
}

func (r *lockSQLReader) fromItem(depth int) bool {
	if r.take("(") {
		if r.take("values") {
			for {
				if !r.take("(") || !r.expressions(depth) || !r.take(")") {
					return false
				}
				if !r.take(",") {
					break
				}
			}
		} else if !r.selectSQL(depth) {
			return false
		}
		if !r.take(")") {
			return false
		}
	} else if r.take("rows") {
		if !r.take("from") || !r.take("(") {
			return false
		}
		for {
			if !r.unnest() {
				return false
			}
			if !r.take(",") {
				break
			}
		}
		if !r.take(")") {
			return false
		}
	} else {
		before := r.at
		schema, name, ok := r.name()
		if ok && lockSQLName(schema, "public") && lockSQLName(name, "owner_lock") {
			if !r.ownerLockArguments() {
				return false
			}
		} else {
			r.at = before
			if !r.unnest() {
				return false
			}
		}
	}
	if r.take("as") {
		if _, ok := r.identifier(); !ok {
			return false
		}
	} else if r.at < len(r.tokens) {
		token := r.tokens[r.at]
		if !lockSQLWord(token, "order") && !lockSQLWord(token, "offset") {
			if _, ok := r.identifier(); !ok {
				return true
			}
		} else {
			return true
		}
	} else {
		return true
	}
	if r.take("(") {
		for {
			if _, ok := r.identifier(); !ok {
				return false
			}
			if !r.take(",") {
				break
			}
		}
		return r.take(")")
	}
	return true
}

func (r *lockSQLReader) ownerLockArguments() bool {
	if !r.take("(") || r.at == len(r.tokens) {
		return false
	}
	mode := r.tokens[r.at]
	if mode.Kind != pgmigrate.SQLString ||
		mode.Text != "'exclusive'" && mode.Text != "'shared'" && mode.Text != "'try'" {
		return false
	}
	r.at++
	if !r.take(",") || r.at == len(r.tokens) || r.tokens[r.at].Kind != pgmigrate.SQLParam {
		return false
	}
	r.at++
	if !r.take(",") || r.at == len(r.tokens) || r.tokens[r.at].Kind != pgmigrate.SQLParam {
		return false
	}
	r.at++
	return r.take("::") && r.take("pg_catalog") && r.take(".") && r.take("text") &&
		r.take("[") && r.take("]") && r.take(",") && r.take("0") &&
		r.take(",") && r.take("0") && r.take(")")
}

func (r *lockSQLReader) unnest() bool {
	schema, name, ok := r.name()
	if !ok || !lockSQLName(schema, "pg_catalog") || !lockSQLName(name, "unnest") ||
		!r.take("(") || r.at == len(r.tokens) || r.tokens[r.at].Kind != pgmigrate.SQLParam {
		return false
	}
	r.at++
	if !r.take("::") {
		return false
	}
	array, ok := r.scalarType()
	return ok && array && r.take(")")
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

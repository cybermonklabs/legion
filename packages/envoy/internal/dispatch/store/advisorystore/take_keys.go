package advisorystore

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TakeKey is one advisory key of a transaction take, for a caller that tries or waits for keys of
// several takes of one row in one statement (TryKeys, WaitKeys). Text names the key, the same for
// every take of it: its row's name and the take's input, as the take spells it. SQL is the key as
// the arguments of an advisory lock function, one bigint or two int4s, with at most one
// placeholder, $1, which Args binds: the take's own argument where the row's key form transforms
// it in Postgres, so Postgres folds it as the row's statements do, and else the input as the take
// spells it. Its key is the one each of its row's statements takes for the same input
// (TestEveryTakeKeyTakesItsRowsKey).
type TakeKey struct {
	Text string
	SQL  string
	Args []any

	row    *Row
	member string
	input  string
}

// Row returns the key's row; its Name is the lock's class in the lock order.
func (k TakeKey) Row() *Row { return k.row }

// Row returns the take's row; its Name is the lock's class in the lock order. A take of several
// owners (OwnerLocks), whose keys can belong to the issue, artifact and project rows, returns the
// issue's row, and each of its keys names its own (TakeKey.Row).
func (t Take) Row() *Row { return t.row }

// Mode returns the mode of the take's statement: Exclusive, Shared, or Tried for an exclusive try.
func (t Take) Mode() Mode { return t.statement.Mode }

// Scope returns the scope of the take's statement.
func (t Take) Scope() Scope { return t.statement.Scope }

// Keys returns the keys of a transaction take, each key once, in the order its constructor names
// them; Postgres may take them in another. A take whose keys only its statement's answer names
// (TryBacklinkCountsMarkedAsks) gives none. It panics for a take held for a session.
func (t Take) Keys() []TakeKey {
	if t.statement.Scope != Transaction {
		panic("advisorystore: a session take of " + t.row.Name + " gives no keys")
	}
	var keys []TakeKey
	seen := map[string]bool{}
	for _, id := range t.members {
		input := id.key
		if id.row == &OwnerIssue || id.row == &OwnerArtifact || id.row == &OwnerProject {
			_, input, _ = strings.Cut(input, ":")
		}
		text := id.row.Name + "/" + input
		if seen[text] {
			continue
		}
		seen[text] = true
		sql, args := keySQL(id.row.Key, input)
		bound := input
		if transformed(id.row.Key) && t.keys == nil && len(t.args) == 1 {
			args = t.args
			bound = t.args[0].(string)
		}
		keys = append(keys, TakeKey{Text: text, SQL: sql, Args: args, row: id.row, member: id.key, input: bound})
	}
	return keys
}

func keySQL(key Key, input string) (string, []any) {
	first, second := keyNumbers(key, "$1")
	sql := first
	if second != "" {
		sql += ", " + second
	}
	switch {
	case key.First.Form == InputNumber || key.Second.Form == InputNumber:
		number, err := strconv.ParseInt(input, 10, 64)
		if err != nil {
			panic("advisorystore: a numbered key's input is no number: " + input)
		}
		return sql, []any{number}
	case inputPart(key.First) || inputPart(key.Second):
		return sql, []any{input}
	}
	return sql, nil
}

func keyNumbers(key Key, input string) (first, second string) {
	if key.Second.Form == 0 {
		return keyPartSQL(key.First, input, "int8"), ""
	}
	if inputPart(key.First) && inputPart(key.Second) {
		panic("advisorystore: a key of two inputs has no one-placeholder form")
	}
	return keyPartSQL(key.First, input, "int4"), keyPartSQL(key.Second, input, "int4")
}

func inputPart(part KeyPart) bool {
	return part.Form == HashInput || part.Form == ExtendedHashInput || part.Form == InputNumber
}

func transformed(key Key) bool {
	return key.First.Transform != 0 || key.Second.Transform != 0
}

func keyPartSQL(part KeyPart, input, width string) string {
	switch part.Form {
	case Literal:
		return "(" + strconv.FormatInt(part.Number, 10) + ")::" + width
	case HashLiteral:
		return "hashtext(" + quoted(part.Text) + ")"
	case ExtendedHashLiteral:
		return "hashtextextended(" + quoted(part.Text) + ", 0)"
	case HashInput:
		return "hashtext(" + hashed(part, input) + ")"
	case ExtendedHashInput:
		return "hashtextextended(" + hashed(part, input) + ", 0)"
	case InputNumber:
		return input + "::int8"
	case BackendPID:
		return "pg_backend_pid()"
	}
	panic("advisorystore: unknown key form")
}

func hashed(part KeyPart, input string) string {
	value := input
	if part.Transform == LowerBTrim {
		value = "lower(btrim(" + input + "))"
	}
	if part.Text == "" {
		return value
	}
	return quoted(part.Text) + " || " + value
}

func quoted(text string) string {
	return "'" + strings.ReplaceAll(text, "'", "''") + "'"
}

// KeyStatement is one statement that tries, or waits for, keys of several takes of one row (TryKeys,
// WaitKeys), which a caller queues on a batch of its own (QueueKeys, store's LockBatch.QueueKeys).
// The registry builds its text from the row's key form, with the elements of an array of the keys'
// inputs in place of the input, so each row has one text for a wait and one for each mode it tries
// in, whatever the number of keys, and the statement cache holds one entry for each. The statement
// sends no statement of the registry's around it: it waits under the statement_timeout in force,
// and its own rows carry the server's clock.
type KeyStatement struct {
	row     *Row
	tries   bool
	sql     string
	inputs  []string
	shared  []bool
	members []string
	modes   []Mode
	site    string
}

// TryKeys is the statement that tries each of keys in mode, Exclusive or Shared, in the order given,
// goes on past a busy key, and answers one row for each key it was granted: the key's index in keys
// and the server's clock at its grant (KeyAnswer.Granted). A row's exclusive try is the try that its
// statements make (Tried), and a shared try one that it lists, as the owner rows do. It panics for
// no keys, for keys of two rows, and for a mode in which the row has no try.
func TryKeys(mode Mode, keys ...TakeKey) KeyStatement {
	row := keysRow(keys)
	var form keyStatementForm
	switch mode {
	case Exclusive:
		form = exclusiveTry
	case Shared:
		form = sharedTry
	default:
		panic("advisorystore: a try of keys is Exclusive or Shared")
	}
	sql, ok := keyStatements[keyForm{row, form}]
	if !ok {
		panic("advisorystore: " + row.Name + " has no try in that mode")
	}
	s := newKeyStatement(row, sql, keys)
	s.tries = true
	for i := range s.modes {
		s.modes[i] = mode
	}
	return s
}

// WaitKeys is the statement that waits for keys[i] in modes[i], Exclusive or Shared. It sorts the
// keys by their numbers, both numbers of a two-number key, Exclusive before Shared on equal numbers,
// and answers each key's index in that order first (KeyAnswer.Listed); then it waits for each key
// in that order and answers its index again, with the server's clock, once granted
// (KeyAnswer.Granted). Two keys that share a number are both waited for and both answered. It
// panics for no keys, for keys of two rows, for modes of another length than keys, and for a mode
// in which the row has no statement that waits.
func WaitKeys(keys []TakeKey, modes []Mode) KeyStatement {
	row := keysRow(keys)
	if len(modes) != len(keys) {
		panic("advisorystore: a wait for " + strconv.Itoa(len(keys)) + " keys in " + strconv.Itoa(len(modes)) + " modes")
	}
	sql, ok := keyStatements[keyForm{row, keyWait}]
	if !ok {
		panic("advisorystore: " + row.Name + " has no wait")
	}
	s := newKeyStatement(row, sql, keys)
	s.shared = make([]bool, len(keys))
	for i, mode := range modes {
		if !row.waitsIn(mode) {
			panic("advisorystore: " + row.Name + " has no wait in a mode of the keys")
		}
		s.modes[i], s.shared[i] = mode, mode == Shared
	}
	return s
}

func keysRow(keys []TakeKey) *Row {
	if len(keys) == 0 {
		panic("advisorystore: a statement over no keys")
	}
	row := keys[0].row
	for _, key := range keys[1:] {
		if key.row != row {
			panic("advisorystore: a statement over keys of " + row.Name + " and " + key.row.Name)
		}
	}
	return row
}

func newKeyStatement(row *Row, sql string, keys []TakeKey) KeyStatement {
	s := KeyStatement{
		row:     row,
		sql:     sql,
		inputs:  make([]string, len(keys)),
		members: make([]string, len(keys)),
		modes:   make([]Mode, len(keys)),
	}
	for i, key := range keys {
		s.inputs[i], s.members[i] = key.input, key.member
	}
	if recording() {
		s.site = callSite()
	}
	return s
}

func (r *Row) waitsIn(mode Mode) bool {
	return (mode == Exclusive || mode == Shared) && slices.ContainsFunc(r.Statements, func(s Statement) bool {
		return s.Mode == mode && s.Scope == Transaction
	})
}

type keyStatementForm uint8

const (
	exclusiveTry keyStatementForm = iota + 1
	sharedTry
	keyWait
)

type keyForm struct {
	row  *Row
	form keyStatementForm
}

var keyStatements = func() map[keyForm]string {
	statements := map[keyForm]string{}
	for _, row := range Rows {
		if len(row.Statements) == 0 || inputPart(row.Key.First) && inputPart(row.Key.Second) {
			continue
		}
		first, second := keyNumbers(row.Key, "k.input")
		for _, statement := range row.Statements {
			if statement.Scope != Transaction {
				continue
			}
			switch statement.Mode {
			case Tried:
				statements[keyForm{row, exclusiveTry}] = tryKeysSQL("pg_try_advisory_xact_lock", first, second)
			case Exclusive, Shared:
				statements[keyForm{row, keyWait}] = waitKeysSQL(first, second)
			}
		}
		if row.triesShared {
			statements[keyForm{row, sharedTry}] = tryKeysSQL("pg_try_advisory_xact_lock_shared", first, second)
		}
	}
	return statements
}()

func tryKeysSQL(function, first, second string) string {
	key := first
	if second != "" {
		key += ", " + second
	}
	return `select k.n - 1, clock_timestamp() from unnest($1::text[]) with ordinality as k(input, n) where ` +
		function + `(` + key + `)`
}

func waitKeysSQL(first, second string) string {
	numbers, key := first+` as a`, `a`
	if second != "" {
		numbers, key = first+` as a, `+second+` as b`, `a, b`
	}
	return `with sorted as materialized (
	select distinct on (` + key + `, shared) k.n - 1 as i, ` + numbers + `, k.shared as shared
	from unnest($1::text[], $2::bool[]) with ordinality as k(input, shared, n)
	order by ` + key + `, shared, i
)
select i, clock_timestamp() from sorted
union all
select i, clock_timestamp() from sorted
where case when shared then pg_advisory_xact_lock_shared(` + key + `) else pg_advisory_xact_lock(` + key + `) end is not null`
}

// KeyAnswer is what a KeyStatement answered, which its own callback fills as its batch's results
// are read (QueueKeys).
type KeyAnswer struct {
	statement KeyStatement
	listed    []int
	granted   []int
	err       error
	attempt   attempt
	rewriter  keyRewriter
	clock     *writeClock
	part      uint64
}

// Listed returns, for a wait, the index in its keys of each key, in the order in which it waits for
// them; a try lists none.
func (a *KeyAnswer) Listed() []int { return a.listed }

// Granted returns the index in its keys of each key the statement was granted, in the order of the
// grants: for a try, each key it took; for a wait, each key it took before it ended.
func (a *KeyAnswer) Granted() []int { return a.granted }

// Err returns the statement's own error as pgx answered it, unchanged, such as SQLSTATE 57014 at the
// statement_timeout in force or 40P01; Listed and Granted then hold the rows Postgres sent before
// it. A key that a try found busy is no error.
func (a *KeyAnswer) Err() error { return a.err }

func (a *KeyAnswer) grants(member string) bool {
	for _, i := range a.granted {
		if a.statement.members[i] == member {
			return true
		}
	}
	return false
}

// QueueKeys queues s on batch and returns its answer. The statement's callback fills the answer and
// returns the statement's error, and pgx runs the callbacks in their order as the batch's results
// close, so a read that the keys guard, queued right behind s, reads the answer in its own callback.
// Send batch on a transaction, or a savepoint of one, and close its results, as store's SendBatch
// does, not through Batch.Send.
//
// The registry times, holds and records the keys as one take of its own sent in a batch (Batch.Send),
// with the server's clocks of the statement's own rows: the first row's clock is the start of its
// wait, which it takes for the client's clock at the start of the write that carries the statement
// (the write clock, TraceConn), so the time the statements queued before it in that write ran is
// missing from the client's clock of each later one, and each grant's clock is the grant. The row
// observes one wait, from that start to its last grant or to the arrival of the statement's
// failure, unless the transaction held each key already; a try that took no key answers no row and
// observes no wait, as a batched owner try that took none. On a connection with the registry's
// tracer the keys granted, and not held already, share one hold from the last grant, which the
// transaction's end, or the rollback of a savepoint begun before it, ends, and the recorder writes
// the row as one take, tried or not, beside what the transaction held. A statement that fails
// starts no hold and records nothing, and one whose batch's context ends before it answers counts
// in envoy_dispatch_advisory_lock_cancelled_total.
func QueueKeys(batch *pgx.Batch, s KeyStatement) *KeyAnswer {
	a := &KeyAnswer{statement: s}
	mode := Exclusive
	if s.tries {
		mode = Tried
	}
	a.attempt = attempt{
		take:    Take{row: s.row, statement: Statement{Mode: mode, Scope: Transaction}, keys: s.members, modes: s.modes},
		metrics: activeMetrics.Load(),
		site:    s.site,
		keys:    a,
	}
	a.rewriter.answer = a
	args := []any{&a.rewriter, s.inputs}
	if !s.tries {
		args = append(args, s.shared)
	}
	batch.Queue(s.sql, args...).Fn = a.read
	return a
}

type keyRewriter struct{ answer *KeyAnswer }

// RewriteQuery leaves the statement unchanged, arms its part's write clock, which a statement queued
// before it in the part may have armed already, and registers the answer with the registry's tracer
// of the connection, whose end of the batch counts a statement that did not answer (TraceBatchEnd).
func (r *keyRewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	a := r.answer
	a.attempt.sent = &sentPart{ctx: ctx}
	if clock := writeClockOf(conn.PgConn().Conn()); clock != nil {
		a.clock, a.part = clock, clock.armShared(conn)
	}
	if state, _ := conn.PgConn().CustomData()[stateKey].(*connection); state != nil {
		a.attempt.traced = true
		state.keys = append(state.keys, a)
	}
	return sql, args, nil
}

func (a *KeyAnswer) read(results pgx.BatchResults) error {
	rows, _ := results.Query()
	var state *connection
	conn := rows.Conn()
	if conn != nil {
		state, _ = conn.PgConn().CustomData()[stateKey].(*connection)
	}
	keys := len(a.statement.members)
	var index int
	var at time.Time
	for rows.Next() {
		if rows.Scan(&index, &at) != nil {
			break
		}
		if a.attempt.serverStart.IsZero() {
			a.start(at)
		}
		if !a.statement.tries && len(a.listed) < keys {
			a.listed = append(a.listed, index)
			continue
		}
		if a.statement.tries && len(a.granted) != 0 && index != a.granted[len(a.granted)-1]+1 {
			break
		}
		a.granted = append(a.granted, index)
		a.attempt.serverGrant = at
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		a.err = fmt.Errorf("advisorystore: a statement over keys of %s: %w", a.statement.row.Name, err)
	}
	a.attempt.finish(a.attempt.sent.ctx, conn, state, time.Now(), a.err, true)
	return a.err
}

func (a *KeyAnswer) start(at time.Time) {
	part := a.attempt.sent
	a.attempt.serverStart, part.t0 = at, at
	if a.clock != nil {
		part.at = a.clock.firstWrite(a.part)
	}
	if part.at.IsZero() {
		noWriteClock([]string{a.statement.row.Name})
	}
}

func (s *connection) endKeys(err error) {
	for _, a := range s.keys {
		if a.attempt.sent.ended(err) {
			a.attempt.cancel(s)
		} else {
			a.attempt.abandon()
		}
	}
	clear(s.keys)
	s.keys = s.keys[:0]
}

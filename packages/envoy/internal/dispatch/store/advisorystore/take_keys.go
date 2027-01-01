package advisorystore

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TakeKey is one advisory key of a transaction take, for a caller that tries or waits for keys of
// several takes in one statement (TryKeys, WaitKeys). Text names the key, the same for every take
// of it: its row's name and the take's input, as the take spells it. SQL is the key as the
// arguments of an advisory lock function, one bigint or two int4s, with at most one placeholder,
// $1, which Args binds: the take's own argument where the row's key form transforms it in
// Postgres, so Postgres folds it as the row's statements do, and else the input as the take spells
// it. Its key is the one each of its row's statements takes for the same input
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
		if keyFamily(id.row) == &OwnerIssue {
			_, input, _ = strings.Cut(input, ":")
		}
		text := id.row.Name + "/" + input
		if seen[text] {
			continue
		}
		seen[text] = true
		sql, args := keySQL(id.row.Key, input)
		element := id.key
		if transformed(id.row.Key) && t.keys == nil && len(t.args) == 1 {
			args = t.args
			element = t.args[0].(string)
		}
		keys = append(keys, TakeKey{Text: text, SQL: sql, Args: args, row: id.row, member: id.key, input: element})
	}
	return keys
}

func keySQL(key Key, input string) (string, []any) {
	first, second := keyNumbers(key, "$1")
	sql := first
	if second != "" {
		sql += ", " + second
	}
	if inputPart(key.First) || inputPart(key.Second) {
		return sql, []any{input}
	}
	return sql, nil
}

func keyNumbers(key Key, input string) (first, second string) {
	if key.Second.Form == 0 {
		return keyPartSQL(key.First, input, "int8"), ""
	}
	return keyPartSQL(key.First, input, "int4"), keyPartSQL(key.Second, input, "int4")
}

func inputPart(part KeyPart) bool {
	return part.Form == HashInput || part.Form == ExtendedHashInput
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
	}
	panic("advisorystore: a key form that no transaction take has")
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

// KeyStatement is one statement that tries, or waits for, keys of several takes of one row, or of
// the three owner rows together (TryKeys, WaitKeys), which a caller queues on a batch of its own
// (Batch.QueueKeys, store's LockBatch.QueueKeys). The registry builds its text from the row's key
// form, with the elements of an array of the keys' inputs in place of the input, so each row has
// one text for a wait and one for each mode it tries in, whatever the number of keys, and the
// statement cache holds one entry for each. The three owner rows share those texts: each row's key
// hashes the owner's kind and key ("issue:ACME-1") under one namespace, so their statements bind
// and hash that whole key. The registry sends one probe statement of its own right before it, and
// no lift and no save or restore around it (Batch.QueueKeys): it waits under the statement_timeout
// in force, and its own rows carry the server's clock.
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
// no keys, for keys of two rows other than the owner rows, and for a mode in which the row has no
// try.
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
// (KeyAnswer.Granted). Owner keys of the three owner rows are sorted together. Two keys that share a
// number are both waited for and both answered. The order of the numbers is the order in which each
// of the row's own statements over several keys takes them; a row whose own statement takes several
// keys in the order of their text (session-owner) has no wait over keys, which could take them in
// another, and a row whose transactions take at most one key exclusive (repository-default-branch)
// has no wait for two of its keys exclusive; two spellings of one key are one key. It panics for no
// keys, for keys of two rows other than the owner rows, for modes of another length than keys, for
// such a row or such a wait, and for a mode in which the row has no statement that waits.
func WaitKeys(keys []TakeKey, modes []Mode) KeyStatement {
	row := keysRow(keys)
	if len(modes) != len(keys) {
		panic("advisorystore: a wait for " + strconv.Itoa(len(keys)) + " keys in " + strconv.Itoa(len(modes)) + " modes")
	}
	if row.takesKeysByText {
		panic("advisorystore: " + row.Name + " takes several keys in the order of their text, which a wait over its keys does not keep")
	}
	sql, ok := keyStatements[keyForm{row, keyWait}]
	if !ok {
		panic("advisorystore: " + row.Name + " has no wait")
	}
	s := newKeyStatement(row, sql, keys)
	s.shared = make([]bool, len(keys))
	var exclusive string
	seen := false
	for i, mode := range modes {
		if !row.waitsIn(mode) {
			panic("advisorystore: " + row.Name + " has no wait in a mode of the keys")
		}
		if mode == Exclusive && row.oneExclusiveKey {
			if seen && keys[i].member != exclusive {
				panic("advisorystore: a transaction takes at most one " + row.Name + " key exclusive, so a wait takes no more")
			}
			exclusive, seen = keys[i].member, true
		}
		s.modes[i], s.shared[i] = mode, mode == Shared
	}
	return s
}

func keysRow(keys []TakeKey) *Row {
	if len(keys) == 0 {
		panic("advisorystore: a statement over no keys")
	}
	row := keyFamily(keys[0].row)
	for _, key := range keys[1:] {
		if keyFamily(key.row) != row {
			panic("advisorystore: a statement over keys of " + keys[0].row.Name + " and " + key.row.Name + ", which share no key form")
		}
	}
	return row
}

func keyFamily(row *Row) *Row {
	if row == &OwnerArtifact || row == &OwnerProject {
		return &OwnerIssue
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

var wholeOwnerKey = pair(literal(int64(OwnerLockNamespace)), hashInput(""))

var keyStatements = func() map[keyForm]string {
	statements := map[keyForm]string{}
	for _, row := range Rows {
		if keyFamily(row) != row || !slices.ContainsFunc(row.Statements, func(s Statement) bool { return s.Scope == Transaction }) {
			continue
		}
		key := row.Key
		if row == &OwnerIssue {
			key = wholeOwnerKey
		}
		first, second := keyNumbers(key, "k.input")
		for _, statement := range row.Statements {
			if statement.Scope != Transaction {
				continue
			}
			switch statement.Mode {
			case Tried:
				statements[keyForm{row, exclusiveTry}] = tryKeysSQL("pg_try_advisory_xact_lock", first, second)
			case Exclusive, Shared:
				if !row.takesKeysByText {
					statements[keyForm{row, keyWait}] = waitKeysSQL(first, second)
				}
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
	return `select k.n - 1, clock_timestamp(), statement_timestamp() from unnest($1::text[]) with ordinality as k(input, n) where ` +
		function + `(` + key + `)`
}

func waitKeysSQL(first, second string) string {
	numbers, key := first+` as a`, `a`
	if second != "" {
		numbers, key = first+` as a, `+second+` as b`, `a, b`
	}
	return `with sorted as materialized (
	select k.n - 1 as i, ` + numbers + `, k.shared as shared
	from unnest($1::text[], $2::bool[]) with ordinality as k(input, shared, n)
	order by ` + key + `, shared, i
)
select i, clock_timestamp(), statement_timestamp() from sorted
union all
select i, clock_timestamp(), statement_timestamp() from sorted
where case when shared then pg_advisory_xact_lock_shared(` + key + `) else pg_advisory_xact_lock(` + key + `) end is not null`
}

// ErrNotRun is the error that KeyAnswer.Err answers, to a sender that keeps Batch.Send's rule, for
// a statement over keys that holds no key and whose wait the registry does not time: Postgres
// skipped it behind a failure of the server's before it in its pgx batch; pgx did not send the pgx
// batch that carries it, as where it cannot encode an argument or its batch was left unsent; or its
// batch's context ended, or its connection broke or ended, before pgx read its probe's answer or,
// where it is the first statement of its pgx batch, its own. It wraps no other error, so a caller
// that reads a SQLSTATE from Err finds none.
var ErrNotRun = errors.New("advisorystore: the statement over keys holds no key: it did not run, or its connection ended before it answered")

// ErrNotRead is the error that KeyAnswer.Err answers for a statement over keys that Postgres may
// have run but whose answer pgx could not read: in pgx's default mode, a callback queued before it
// failed on the client while reading its own result, and pgx hands that failure on to every later
// read of the batch, so it hides whether a failure of the server's came after it. The statement may
// hold its keys, which the registry neither times nor records, so roll the transaction back. It
// wraps no other error.
var ErrNotRead = errors.New("advisorystore: the statement over keys may have run but its answer could not be read, so its keys may be held: roll the transaction back")

var keyProbeSQL = `select 1`

// KeyAnswer is what a KeyStatement answered, which its own callback fills as its batch's results
// are read (Batch.QueueKeys).
type KeyAnswer struct {
	statement KeyStatement
	probed    bool
	runs      bool
	unread    bool
	ran       bool
	calls     int
	listed    []int
	granted   []int
	err       error
	attempt   attempt
	rewriter  keyRewriter
	part      *sentPart
	ctx       context.Context
	conn      *pgx.Conn
	clock     *writeClock
	clockPart uint64
	begun     time.Time
	grant     time.Time
}

// Listed returns, for a wait, the index in its keys of each key, in the order in which it waits for
// them; a try lists none.
func (a *KeyAnswer) Listed() []int { return a.listed }

// Granted returns the index in its keys of each key the statement was granted, in the order of the
// grants: for a try, each key it took; for a wait, each key it took before it ended.
func (a *KeyAnswer) Granted() []int { return a.granted }

// Err returns the statement's own error as pgx answered it, unchanged, such as SQLSTATE 57014 at the
// statement_timeout in force or 40P01; Listed and Granted then hold the rows Postgres sent before
// it. A key that a try found busy is no error. A statement that did not run, or whose connection
// ended before it answered, answers ErrNotRun in the cases ErrNotRun names, and one that may have
// run but could not be read ErrNotRead; either lists and was granted nothing.
func (a *KeyAnswer) Err() error {
	switch {
	case a.ran:
		return a.err
	case a.runs || a.unread:
		return ErrNotRead
	}
	return ErrNotRun
}

func (a *KeyAnswer) grants(member string) bool {
	for _, i := range a.granted {
		if a.statement.members[i] == member {
			return true
		}
	}
	return false
}

// QueueKeys queues s on batch, an advisory item of b, and returns its answer; send batch through
// b.Send, on a transaction or a savepoint of one, and close its results, which reads the statement:
// Close alone reads the results of a part that holds a statement over keys, whose Exec, Query and
// QueryRow answer an error and read nothing. The statement's callback fills the answer, and pgx
// runs the callbacks in their order as the results close, so a read that the keys guard, queued
// right behind s, reads the answer in its own callback. Send wraps the callbacks queued before s, so
// one that fails on the client after it read its result, such as one that answers pgx.ErrNoRows,
// does not keep s from being read: the answer holds what Postgres took, and the results answer the
// first failure. In pgx's default mode one whose read itself failed, such as a Scan that cannot
// decode, does keep s from being read where s is in that callback's pgx batch (ErrNotRead). Where s
// is in a later pgx batch, pgx answers the callback's failure from the Close of the callback's pgx
// batch only where it reads a later statement of that pgx batch: then a sender that keeps Send's
// rule sends no more, and s answers ErrNotRun; where the callback's statement ends its pgx batch,
// that Close answers no error, the sender goes on, and s answers its own result. Send closes the
// rows that such a callback opened through Query and left open; a callback queued before s that
// reads its result through QueryRow scans it, since in QueryExecModeExec a row left unscanned keeps
// its result open and the reads after it, the probe's and s's among them, would read the results
// before their own. The context of each part of b that Send sends carries s, so the part whose
// context ends before s answers counts s as cancelled, in
// envoy_dispatch_advisory_lock_cancelled_total, also where s is in a later part that never goes out.
//
// Send places one probe of the registry's own right before s, which in one pgx batch costs no round
// trip, because only what pgx answers to a statement in front of s in its pgx batch tells whether
// Postgres ran s: pgx hands an earlier failure on to the reads after it, so s's own read cannot
// tell a skipped statement from its own failure. The probe is the part's clock statement in a part
// with takes, and a select of 1 elsewhere, and runs under the statement_timeout in force. Where the
// probe answers a failure of the server's that is not fatal and leaves the connection open, its own
// or an earlier one, Postgres skipped s, and where it answers a fatal failure of the server's, or
// that the connection broke or ended, or that the part's context ended, s holds nothing: the answer
// is ErrNotRun, and a statement_timeout that ends during the probe leaves its SQLSTATE 57014 to the
// results alone. Where it answers another failure, one that pgx hands on after a callback failed
// on the client, Postgres may have run s but pgx cannot read it: the answer is ErrNotRead. Where the
// probe answers with no failure, s ran and its error is its own; if pgx then does not read s, the
// answer is ErrNotRead too. Where pgx's reading of the batch stops before the probe, s answers by
// the failure that stopped it, as the probe would have, except that where no callback of its part
// ran after pgx began the pgx batch that carries s, s answers ErrNotRun: pgx never sent that pgx
// batch, as where it cannot encode an argument, or a failure of the server's came first. A sender
// that sends the part as several pgx batches under Send's rule can put the probe in an earlier one
// than s; the probe then says nothing of s, which is the first statement of its own pgx batch, so
// pgx hands it no earlier failure, and its own result is its answer, except where pgx answers it no
// result but a failure that is not the server's, a fatal one of the server's, or one that closed
// the connection: pgx did not send that pgx batch, or the connection broke or ended, or the part's
// context ended, before s answered, so s holds nothing and answers ErrNotRun. A failure of the
// server's that is not fatal and leaves the connection open is s's own.
// The registry adds no lift and no save or restore of the statement_timeout around s.
//
// The registry times, holds and records the keys as one take of its own sent in a batch: its start
// is its statement's start (statement_timestamp) and each grant's clock is the grant, both the
// server's, which it reads against S, the client's clock at the start of the write that carries the
// statement (the write clock, TraceConn), taking the statement's start for S, so the time the
// statements queued before it in that write ran is missing from the client's clock of each grant.
// In a part that also holds takes, it reads them against the part's own T0 and S instead (Send).
// Each row of the keys, as for the registry's take of several owners (OwnerLocks), observes one
// wait, from that start to its last grant, or from S to the arrival of the statement's own failure,
// also a failure before its first row, unless the transaction held each of its keys already; a try
// that took no key answers no row and observes no wait, as a batched owner try that took none. On a
// connection with the registry's tracer each row's keys granted, and not held already, share one
// hold from the last grant, which the transaction's end, or the rollback of a savepoint begun
// before it, ends, and the recorder writes one line that takes each such row, tried or not, beside
// what the transaction held. A statement that fails starts no hold and records nothing. One that
// did not run, or could not be read, observes no wait either, as a take of the registry's in its
// place, and counts as cancelled only where its part's context ended.
func (b *Batch) QueueKeys(batch *pgx.Batch, s KeyStatement) *KeyAnswer {
	a := &KeyAnswer{statement: s}
	mode := Exclusive
	if s.tries {
		mode = Tried
	}
	a.attempt = attempt{
		take:    Take{row: s.row, statement: Statement{Mode: mode, Scope: Transaction}, keys: s.members, modes: s.modes, owners: s.row == &OwnerIssue},
		metrics: activeMetrics.Load(),
		site:    s.site,
		keys:    a,
	}
	a.rewriter.answer = a
	args := []any{&a.rewriter, s.inputs}
	if !s.tries {
		args = append(args, s.shared)
	}
	q := batch.Queue(s.sql, args...)
	q.Fn = a.read
	if b.keys == nil {
		b.keys = make(map[*pgx.QueuedQuery]*KeyAnswer)
	}
	b.keys[q] = a
	return a
}

type keyRewriter struct{ answer *KeyAnswer }

// RewriteQuery leaves the statement unchanged and, in a part with no takes, arms the write clock of
// the pgx batch that carries it, or shares the arm of a statement queued before it in that batch.
// It notes how many callbacks of its part ran before that pgx batch.
func (r *keyRewriter) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	a := r.answer
	a.ctx, a.conn = ctx, conn
	if a.part != nil {
		a.calls = a.part.calls
	}
	if a.part == nil || !a.part.timed {
		if clock := writeClockOf(conn.PgConn().Conn()); clock != nil {
			a.clock, a.clockPart = clock, clock.armShared(conn)
		}
	}
	return sql, args, nil
}

func (a *KeyAnswer) probe(results pgx.BatchResults) error {
	a.part.called()
	_, err := results.Exec()
	if a.conn == nil {
		return nil
	}
	a.probed = true
	if err == nil {
		a.runs = true
		return nil
	}
	a.unrun(err)
	return nil
}

func (a *KeyAnswer) unrun(err error) {
	var server *pgconn.PgError
	a.unread = err != nil && a.part.calls > a.calls && !a.part.ended(err) && !errors.As(err, &server) && a.conn != nil && !a.conn.IsClosed()
	a.part.unrun(&a.attempt, a.state(), err)
}

func (a *KeyAnswer) state() *connection {
	if a.conn == nil {
		return nil
	}
	state, _ := a.conn.PgConn().CustomData()[stateKey].(*connection)
	return state
}

func (a *KeyAnswer) read(results pgx.BatchResults) error {
	a.part.called()
	rows, err := results.Query()
	if !a.probed && a.part.unsent(&a.attempt, a.conn, a.state(), err) {
		a.probed = true
	}
	if a.probed && !a.runs {
		rows.Close()
		return a.part.read(&a.attempt, rows.Err())
	}
	keys := len(a.statement.members)
	var index int
	var at time.Time
	for rows.Next() {
		if rows.Scan(&index, &at, &a.begun) != nil {
			break
		}
		if !a.statement.tries && len(a.listed) < keys {
			a.listed = append(a.listed, index)
			continue
		}
		a.granted = append(a.granted, index)
		a.grant = at
	}
	rows.Close()
	a.ran, a.err = true, rows.Err()
	a.finish(a.state())
	return a.part.read(&a.attempt, a.err)
}

func (a *KeyAnswer) finish(state *connection) {
	t := &a.attempt
	if ended := a.ctx.Err(); ended != nil && errors.Is(a.err, ended) {
		t.cancel(state)
		return
	}
	if a.err == nil && a.grant.IsZero() {
		t.abandon()
		return
	}
	end := time.Now()
	base, anchor := a.clocks()
	if base.IsZero() {
		if p := a.part; p == nil || !p.timed {
			noWriteClock([]string{a.statement.row.Name})
		}
		t.metrics = nil
	} else {
		t.started = base
		if !a.begun.IsZero() {
			t.started = base.Add(a.begun.Sub(anchor))
		}
		if a.err == nil {
			end = base.Add(a.grant.Sub(anchor))
		}
	}
	t.finish(a.ctx, a.conn, state, end, a.err, true)
}

func (a *KeyAnswer) clocks() (base, anchor time.Time) {
	if p := a.part; p != nil && p.timed {
		return p.at, p.t0
	}
	if a.clock != nil {
		return a.clock.firstWrite(a.clockPart), a.begun
	}
	return time.Time{}, time.Time{}
}

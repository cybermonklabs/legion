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

// Mode returns the mode of the take's statement: Exclusive, Shared, or Tried for a try, exclusive or
// shared.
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
		element := id.key
		if transformed(id.row.Key) && t.keys == nil {
			input = t.args[0].(string)
			element = input
		}
		sql, args := keySQL(id.row.Key, input)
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
	if key.hashesInput() {
		return sql, []any{input}
	}
	return sql, nil
}

func (k Key) hashesInput() bool {
	return k.First.Form == HashInput || k.First.Form == ExtendedHashInput || k.Second.Form == HashInput || k.Second.Form == HashInputSlot
}

func keyNumbers(key Key, input string) (first, second string) {
	if key.Second.Form == 0 {
		return keyPartSQL(key.First, input, "int8"), ""
	}
	return keyPartSQL(key.First, input, "int4"), keyPartSQL(key.Second, input, "int4")
}

func transformed(key Key) bool {
	return key.First.Transform != 0 || key.Second.Transform != 0
}

func keyPartSQL(part KeyPart, input, width string) string {
	switch part.Form {
	case Literal:
		return "(" + strconv.FormatInt(part.Number, 10) + ")::pg_catalog." + width
	case HashLiteral:
		return "pg_catalog.hashtext(" + quoted(part.Text) + ")"
	case ExtendedHashLiteral:
		return "pg_catalog.hashtextextended(" + quoted(part.Text) + ", 0)"
	case HashInput:
		return "pg_catalog.hashtext(" + hashed(part, input) + ")"
	case ExtendedHashInput:
		return "pg_catalog.hashtextextended(" + hashed(part, input) + ", 0)"
	}
	panic("advisorystore: a key form that no transaction take has")
}

func hashed(part KeyPart, input string) string {
	value := input
	if part.Transform == LowerBTrim {
		value = "pg_catalog.lower(pg_catalog.btrim(" + input + "))"
	}
	if part.Text == "" {
		return value
	}
	return quoted(part.Text) + " OPERATOR(pg_catalog.||) " + value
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
	site    takeSite
}

// SQL returns the statement's text, which is the same for every statement of its row and form
// whatever its keys and modes: a wait, an exclusive try and a shared try each have one. A sender
// names by it the statement that a session waits at, and reviews it as lock SQL that reads no
// relation (store's reviewed lock SQL).
func (s KeyStatement) SQL() string { return s.sql }

// InLine returns a statement that answers one array: the index in s's keys of each key, in the
// order in which WaitKeys over the same keys waits for them, by their numbers. A try of several
// keys sends it beside itself, to learn which of the keys it found busy a wait over them would
// stand at first. It panics for a row with no wait over keys.
func (s KeyStatement) InLine() (string, []any) {
	sql, ok := keyStatements[keyForm{s.row, keysInLine}]
	if !ok {
		panic("advisorystore: " + s.row.Name + " has no wait over keys")
	}
	return sql, []any{s.inputs}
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
		form = exclusiveKeysTry
	case Shared:
		form = sharedKeysTry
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
// another. A wait takes at most one key exclusive of a row whose transactions take at most one of
// its keys exclusive (repository-default-branch); one key at most of deploy-program-set, of which
// one issue-state close can hold several keys exclusive, taken in the order of the repositories'
// names; and two or more keys of deploy-program only all shared, as one exclusive among them could
// meet a close and a deploy write in 40P01 (each row's Guards say how). Two spellings of one key
// are one key. It panics for no keys, for keys of two rows other than the owner rows, for modes of
// another length than keys, for a row with no wait over keys, for a wait for two keys exclusive
// that a row allows one of, for a wait for two keys of a row that allows one, for a wait for two
// keys, one of them exclusive, of a row that allows several only shared, and for a mode in which
// the row has no statement that waits.
func WaitKeys(keys []TakeKey, modes []Mode) KeyStatement {
	row := keysRow(keys)
	if len(modes) != len(keys) {
		panic("advisorystore: a wait for " + strconv.Itoa(len(keys)) + " keys in " + strconv.Itoa(len(modes)) + " modes")
	}
	sql, ok := keyStatements[keyForm{row, keyWait}]
	if !ok {
		panic("advisorystore: " + row.Name + " has no wait over keys")
	}
	s := newKeyStatement(row, sql, keys)
	rules := keyRules[row]
	if rules.waitsForOneKey || rules.severalOnlyShared {
		several := slices.ContainsFunc(keys[1:], func(key TakeKey) bool { return key.member != keys[0].member })
		switch {
		case several && rules.waitsForOneKey:
			panic("advisorystore: a wait takes one " + row.Name + " key at most")
		case several && slices.Contains(modes, Exclusive):
			panic("advisorystore: a wait over several " + row.Name + " keys takes them shared")
		}
	}
	s.shared = make([]bool, len(keys))
	var exclusive string
	seen := false
	for i, mode := range modes {
		if !row.waitsIn(mode) {
			panic("advisorystore: " + row.Name + " has no wait in a mode of the keys")
		}
		if mode == Exclusive && rules.oneExclusiveKey {
			if seen && keys[i].member != exclusive {
				panic("advisorystore: a wait takes at most one " + row.Name + " key exclusive")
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
	s.site = siteOfTake()
	return s
}

func (r *Row) waitsIn(mode Mode) bool {
	return (mode == Exclusive || mode == Shared) && slices.ContainsFunc(r.Statements, func(s Statement) bool {
		return s.Mode == mode && s.Scope == Transaction
	})
}

type keyRule struct {
	takesKeysByText   bool
	oneExclusiveKey   bool
	waitsForOneKey    bool
	severalOnlyShared bool
}

var keyRules = map[*Row]keyRule{
	&SessionOwner:            {takesKeysByText: true},
	&DeployProgramSet:        {waitsForOneKey: true},
	&DeployProgram:           {severalOnlyShared: true},
	&RepositoryDefaultBranch: {oneExclusiveKey: true},
}

type keyStatementForm uint8

const (
	exclusiveKeysTry keyStatementForm = iota + 1
	sharedKeysTry
	keyWait
	keysInLine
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
			switch {
			case statement.triesShared():
				statements[keyForm{row, sharedKeysTry}] = tryKeysSQL("pg_try_advisory_xact_lock_shared", first, second)
			case statement.Mode == Tried:
				statements[keyForm{row, exclusiveKeysTry}] = tryKeysSQL("pg_try_advisory_xact_lock", first, second)
			case !keyRules[row].takesKeysByText:
				statements[keyForm{row, keyWait}] = waitKeysSQL(first, second)
				statements[keyForm{row, keysInLine}] = inLineSQL(first, second)
			}
		}
	}
	return statements
}()

func tryKeysSQL(function, first, second string) string {
	key := first
	if second != "" {
		key += ", " + second
	}
	return `select k.n - 1, pg_catalog.clock_timestamp(), pg_catalog.statement_timestamp() from pg_catalog.unnest($1::pg_catalog.text[]) with ordinality as k(input, n) where pg_catalog.` +
		function + `(` + key + `)`
}

func inLineSQL(first, second string) string {
	key := first
	if second != "" {
		key += ", " + second
	}
	return `select pg_catalog.array_agg(k.n - 1 order by ` + key + `, k.n) from pg_catalog.unnest($1::pg_catalog.text[]) with ordinality as k(input, n)`
}

func waitKeysSQL(first, second string) string {
	numbers, key := first+` as a`, `a`
	if second != "" {
		numbers, key = first+` as a, `+second+` as b`, `a, b`
	}
	return `with sorted as materialized (
	select k.n - 1 as i, ` + numbers + `, k.shared as shared
	from rows from (pg_catalog.unnest($1::pg_catalog.text[]), pg_catalog.unnest($2::pg_catalog.bool[])) with ordinality as k(input, shared, n)
	order by ` + key + `, shared, i
)
select i, pg_catalog.clock_timestamp(), pg_catalog.statement_timestamp() from sorted
union all
select i, pg_catalog.clock_timestamp(), pg_catalog.statement_timestamp() from sorted
where case when shared then pg_catalog.pg_advisory_xact_lock_shared(` + key + `) else pg_catalog.pg_advisory_xact_lock(` + key + `) end is not null`
}

// ErrNotRun is the error that KeyAnswer.Err answers, to a sender that keeps Batch.Send's rule, for
// a statement over keys that the registry knows holds no key: Postgres skipped it, pgx did not send
// it, or its session ended before it answered (Batch.QueueKeys says when). The registry does not
// time its wait. It wraps no other error, so a caller that reads a SQLSTATE from Err finds none.
var ErrNotRun = errors.New("advisorystore: the statement over keys holds no key: it did not run, or its connection ended before it answered")

// ErrNotRead is the error that KeyAnswer.Err answers for a statement over keys whose answer the
// registry cannot read and that it cannot tell Postgres did not run (Batch.QueueKeys says when),
// such as one behind a failure left in the rows that a caller's callback read, which pgx in its
// default mode hands on to every later read of the batch. The statement may hold its keys, which
// the registry neither times nor records, so roll the transaction back. It wraps no other error.
var ErrNotRead = errors.New("advisorystore: the statement over keys may have run but its answer could not be read, so its keys may be held: roll the transaction back")

var keyProbeSQL = `select 1`

type keyOutcome uint8

const (
	keyUnanswered keyOutcome = iota
	keyProbed
	keyNotRun
	keyNotRead
	keyRan
)

// KeyAnswer is what a KeyStatement answered, which its own callback fills as its batch's results
// are read (Batch.QueueKeys).
type KeyAnswer struct {
	statement KeyStatement
	outcome   keyOutcome
	calls     int
	listed    []int
	granted   []int
	members   map[string]bool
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

func (a *KeyAnswer) grants(member string) bool {
	if a.members == nil {
		a.members = make(map[string]bool, len(a.granted))
		for _, i := range a.granted {
			a.members[a.statement.members[i]] = true
		}
	}
	return a.members[member]
}

// Listed returns, for a wait, the index in its keys of each key, in the order in which it waits for
// them; a try lists none.
func (a *KeyAnswer) Listed() []int { return a.listed }

// Granted returns the index in its keys of each key the statement was granted, in the order of the
// grants: for a try, each key it took; for a wait, each key it took before it ended.
func (a *KeyAnswer) Granted() []int { return a.granted }

// Err returns the statement's own error as pgx answered it, unchanged, such as SQLSTATE 57014 at the
// statement_timeout in force or 40P01; Listed and Granted then hold the rows Postgres sent before
// it. A key that a try found busy is no error. A statement that the registry knows holds no key
// answers ErrNotRun, and one whose answer it cannot read and that it cannot tell did not run
// ErrNotRead (Batch.QueueKeys); either lists and was granted nothing.
func (a *KeyAnswer) Err() error {
	switch a.outcome {
	case keyRan:
		return a.err
	case keyProbed, keyNotRead:
		return ErrNotRead
	}
	return ErrNotRun
}

// QueueKeys queues s on batch, an advisory item of b, and returns its answer; send batch through
// b.Send, on a transaction or a savepoint of one, and close its results, which reads the statement:
// Close alone reads the results of a part that holds a statement over keys, whose Exec, Query and
// QueryRow, and the readers of a QueuedTake given them, answer an error and read nothing. A copy of
// s's queued query serves as it in a part that Send sends: s and its probe are known by their
// callbacks and by s's rewriter, an argument that OwnRewriter names. The statement's callback fills
// the answer, and pgx runs the callbacks in their order as the results close, so a read that the
// keys guard, queued right behind s, reads the answer in its own callback. Send wraps the callbacks
// queued before s, and Track the callback of a take: one that fails on the client after it read its
// result cleanly, such as one that answers pgx.ErrNoRows, does not keep s from being read, and the
// results answer the first failure. Once such a callback returns, the registry closes the rows it
// opened through Query or QueryRow and left open: in QueryExecModeExec a result left open makes the
// reads after it, the probe's and s's among them, fail where rows are left in it, and read the
// results before their own where only its end is left. The context of each part of b that Send
// sends carries s, so the part whose context ends before s answers counts s as cancelled, in
// envoy_dispatch_advisory_lock_cancelled_total, also where s is in a later part that never goes
// out. The registry adds no lift and no save or restore of the statement_timeout around s.
//
// Send places one probe of the registry's own right before s: the part's clock statement, select
// clock_timestamp(), in a part with takes, and select 1 elsewhere. It goes out in the same pipeline
// as s, so it costs no round trip of its own, save where pgx first prepares the probe on its own.
// It takes no lock and waits for none, and it runs under the statement_timeout in force. pgx hands
// a failure of a batch on to every read after it, so s's own read cannot tell a statement that
// Postgres skipped from one that ran; the answer to a statement in front of s in its pgx batch can.
// To a sender that keeps Send's rule, s answers as follows, and a statement that answers ErrNotRun
// or ErrNotRead lists and was granted nothing:
//   - The probe answers no failure: s ran, and its answer is its own, a failure of the server's
//     included. If pgx then does not read s, s answers ErrNotRead.
//   - The probe answers a failure of the server's (*pgconn.PgError), its own or an earlier
//     statement's that pgx hands on to it, and no callback of the caller's before it in the part
//     answered a failure or left one in the rows it opened through Query or QueryRow: Postgres
//     skipped s behind a failure of the server's, or the failure ended the session, and s answers
//     ErrNotRun. A statement_timeout that ends during the probe then leaves its SQLSTATE 57014 to
//     the results alone.
//   - The probe answers a failure on a connection that pgx has closed: the session ended, and s
//     answers ErrNotRun.
//   - In QueryExecModeExec and QueryExecModeSimpleProtocol, the probe answers a failure that pgx
//     met before it sent anything of the pgx batch (pgconn.SafeToRetry), such as the part's context
//     that ended before the send: pgx never sent that pgx batch, and s answers ErrNotRun. Those
//     modes hand on no failure that a callback met, so the probe's is pgx's own. The modes that
//     send the pgx batch as a pipeline hand on a failure left in the rows a callback read, of
//     whatever type, though not one that the callback answers itself, such as pgx.ErrNoRows, and
//     run no callback of a pgx batch they never sent.
//   - The probe answers any other failure: the registry cannot tell that Postgres did not run s,
//     and s answers ErrNotRead. Such are a failure left in the rows a caller's callback read, which
//     the modes that send the pgx batch as a pipeline hand on to the probe; the part's ended
//     context while pgx still reads results it holds; and, in QueryExecModeExec, pgconn's failure
//     to encode a message of the pgx batch, such as a statement of more than 65535 parameters: pgx
//     meets it before the send, but nothing marks it so.
//   - pgx's reading of the batch stops before the probe: where pgx ran no callback of the pgx batch
//     that carries s, it never sent that pgx batch, as where it cannot encode an argument, or a
//     statement of it with no callback failed first, and s answers ErrNotRun; elsewhere s answers
//     by the failure that stopped the reading, as the probe would have.
//   - A sender that sends the part as several pgx batches can put the probe in an earlier one than
//     s. s is then the first statement of its own pgx batch, which pgx hands no earlier failure, and
//     its own result is its answer, a failure of the server's that is not fatal and leaves the
//     connection open included. Where pgx answers it no result but a failure that is not the
//     server's, a fatal one of the server's, or one on a closed connection, pgx did not send its
//     pgx batch, or the connection broke or ended, or the part's context ended, before s answered,
//     and s answers ErrNotRun.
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
		take:    Take{row: s.row, statement: Statement{Mode: mode, Scope: Transaction}, keys: s.members, owners: ownerKeys{several: s.row == &OwnerIssue}},
		metrics: activeMetrics.Load(),
		site:    s.site,
		keys:    attemptKeys{a},
	}
	a.rewriter.answer = a
	args := []any{&a.rewriter, s.inputs}
	if !s.tries {
		args = append(args, s.shared)
	}
	q := batch.Queue(s.sql, args...)
	q.Fn = a.read
	if b.keys == nil {
		b.keys = make(batchKeys)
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
		a.calls = a.part.keys.calls
	}
	if a.part == nil || !a.part.keys.timed {
		if clock := writeClockOf(conn.PgConn().Conn()); clock != nil {
			a.clock, a.clockPart = clock, clock.armShared(conn)
		}
	}
	return sql, args, nil
}

func (a *KeyAnswer) probe(results pgx.BatchResults) error {
	a.part.called()
	_, err := results.Exec()
	switch {
	case a.conn == nil:
	case err != nil:
		a.unrun(err)
	default:
		a.outcome = keyProbed
	}
	return nil
}

func (a *KeyAnswer) unrun(err error) {
	var server *pgconn.PgError
	a.outcome = keyNotRead
	switch {
	case a.conn == nil, a.conn.IsClosed(), a.part.keys.calls == a.calls,
		errors.As(err, &server) && !a.part.keys.seen,
		pgconn.SafeToRetry(err) && !pipelined(a.conn):
		a.outcome = keyNotRun
	}
	a.part.unrun(&a.attempt, a.state(), err)
}

func (a *KeyAnswer) state() *connection {
	if a.conn == nil {
		return nil
	}
	state, _ := a.conn.PgConn().CustomData()[stateKey].(*connection)
	return state
}

func (c *writeClock) armShared(conn *pgx.Conn) uint64 {
	if part := c.owner.Load(); part != 0 && c.first.Load() < 0 {
		return part
	}
	return c.armFor(conn)
}

func (a *KeyAnswer) read(results pgx.BatchResults) error {
	a.part.called()
	rows, err := results.Query()
	if a.outcome == keyUnanswered && a.part != nil && a.part.heldNothing(a.conn, err) {
		a.outcome = keyNotRun
		a.part.unrun(&a.attempt, a.state(), err)
	}
	if a.outcome == keyNotRun || a.outcome == keyNotRead {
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
	a.outcome, a.err = keyRan, rows.Err()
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
		if p := a.part; p == nil || !p.keys.timed {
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
	if p := a.part; p != nil && p.keys.timed {
		return p.at, p.t0
	}
	if a.clock != nil {
		return a.clock.firstWrite(a.clockPart), a.begun
	}
	return time.Time{}, time.Time{}
}

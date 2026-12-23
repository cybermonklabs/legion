package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// A select on the check's read-only transaction.
// corpus: writes/admitted
func readStepRow(ctx context.Context, q queryer, step ruleStep) error {
	var held bool
	return q.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, step.key).Scan(&held)
}

// A write on the pool in a call the judge defers.
// corpus: writes/defer-write
func (s *server) auditStep(ctx context.Context, pool *pgxpool.Pool, key string) {
	if _, err := pool.Exec(ctx, `insert into step_audits (key) values ($1)`, key); err != nil {
		return
	}
}

// A write on the pool in a call the judge starts with a go statement.
// corpus: writes/go-statement
func (s *server) warmStepCache(ctx context.Context, pool *pgxpool.Pool, key string) {
	if _, err := pool.Exec(ctx, `insert into step_cache (key) values ($1) on conflict do nothing`, key); err != nil {
		return
	}
}

// A write whose SQL a helper takes as its parameter and sends on the pool.
// corpus: writes/sql-param-helper
func (s *server) markStepSeen(ctx context.Context, pool *pgxpool.Pool, key string) error {
	return sendOnPool(ctx, pool, `update issues set seen_at = now() where key = $1`, key)
}

// sendOnPool sends sql on pool with args.
func sendOnPool(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) error {
	_, err := pool.Exec(ctx, sql, args...)
	return err
}

// stepStatements is the read of each kind of row a step targets.
var stepStatements = map[string]string{
	"issue": `select 1 from issues where key = $1`,
}

// A statement whose SQL is looked up at run time, which the summary cannot read.
// corpus: writes/unread-sql
func readByKind(ctx context.Context, q queryer, step ruleStep) error {
	rows, err := q.Query(ctx, stepStatements[step.kind], step.key)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

// A write sent through a queryer, which the judge hands the pool.
// corpus: writes/queryer-interface
func touchThroughQueryer(ctx context.Context, q queryer, key string) error {
	if _, err := q.Exec(ctx, `update issues set touched_at = now() where key = $1`, key); err != nil {
		return err
	}
	return nil
}

// stepHooks are the hooks a deployment registers for a step's route.
var stepHooks = map[string]func(ctx context.Context, key string) error{}

// A call through a func value read from a map, in a function a walk stop names.
// corpus: writes/unfollowed-beneath-stop
func (s *server) runStepHook(ctx context.Context, step ruleStep) error {
	hook, registered := stepHooks[step.route]
	if !registered {
		return nil
	}
	return hook(ctx, step.key)
}

// The resolution list's table and columns, written from a judge at a site of its own.
// corpus: writes/resolution-columns-from-judge
func (s *server) spendStepProof(ctx context.Context, pool *pgxpool.Pool, step ruleStep) error {
	if _, err := pool.Exec(ctx, `insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, now() + interval '5 minutes')`, step.key, step.route); err != nil {
		return err
	}
	return nil
}

// A commit on the check's transaction, then an insert.
// corpus: writes/commit-then-insert
func commitThenMark(ctx context.Context, q queryer, key string) error {
	if _, err := q.Exec(ctx, `commit`); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `insert into step_marks (key) values ($1)`, key); err != nil {
		return err
	}
	return nil
}

// A notify on the check's transaction.
// corpus: writes/notify-statement
func notifySteps(ctx context.Context, q queryer) error {
	if _, err := q.Exec(ctx, `notify step_events`); err != nil {
		return err
	}
	return nil
}

// A lock table on the check's transaction.
// corpus: writes/lock-table
func lockIssues(ctx context.Context, q queryer) error {
	if _, err := q.Exec(ctx, `lock table issues in access share mode`); err != nil {
		return err
	}
	return nil
}

// An advisory lock taken on the check's transaction.
// corpus: writes/advisory-lock
func lockStepKey(ctx context.Context, q queryer, key string) error {
	if _, err := q.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, key); err != nil {
		return err
	}
	return nil
}

// A nextval on the check's transaction.
// corpus: writes/nextval
func nextStepNumber(ctx context.Context, q queryer) error {
	var number int64
	return q.QueryRow(ctx, `select nextval('step_numbers')`).Scan(&number)
}

// A nextval on the check's transaction, by its quoted name qualified by its schema.
// corpus: writes/nextval-quoted-name
func nextStepNumberQuoted(ctx context.Context, q queryer) error {
	var number int64
	return q.QueryRow(ctx, `select "pg_catalog"."nextval"('step_numbers')`).Scan(&number)
}

// A nextval on the check's transaction, with a comment between its name and its parenthesis.
// corpus: writes/nextval-comment-before-paren
func nextStepNumberCommented(ctx context.Context, q queryer) error {
	var number int64
	return q.QueryRow(ctx, `select nextval /* the next */ ('step_numbers')`).Scan(&number)
}

// A nextval on the check's transaction after a line comment, which the collapsed text runs on
// over the call.
// corpus: writes/nextval-after-line-comment
func nextStepNumberAfterNote(ctx context.Context, q queryer) error {
	var first, number int64
	return q.QueryRow(ctx, `select 1 -- the step's number follows
		, "nextval"('step_numbers')`).Scan(&first, &number)
}

// A nextval on the check's transaction in a statement built around a part made at run time, whose
// folded text Postgres's parser does not read, though its tokens show the call.
// corpus: writes/nextval-in-built-statement
func nextStepNumberBuilt(ctx context.Context, q queryer, column string) error {
	var number int64
	return q.QueryRow(ctx, `select "nextval"('step_numbers'), `+column+` from steps`).Scan(&number)
}

// A statement on the check's transaction that Postgres's scanner does not read, so no function it
// calls is known.
// corpus: writes/unscanned-statement
func nextStepNumberUnscanned(ctx context.Context, q queryer) error {
	var number int64
	return q.QueryRow(ctx, `select "pg_catalog"."nextval"('step_numbers'), 'step`).Scan(&number)
}

// A select on the pool that calls a writing SQL function, by its quoted name, after a line
// comment, which the collapsed text runs on over the call.
// corpus: writes/writing-sql-function-after-line-comment
func bumpCommentWatermarkAfterNote(ctx context.Context, pool *pgxpool.Pool, key string) error {
	_, err := pool.Exec(ctx, `select 1 -- the watermark follows
		, "comment_watermark_bump"($1)`, key)
	return err
}

// A read on the check's transaction with a block comment between a function's name and its
// parenthesis, which calls nothing that writes.
// corpus: writes/admitted-read-comment-before-paren
func countStepsCommented(ctx context.Context, q queryer) error {
	var count int64
	return q.QueryRow(ctx, `select count /* all */ (*) from steps`).Scan(&count)
}

// A select on the pool that calls a writing SQL function.
// corpus: writes/writing-sql-function
func bumpCommentWatermark(ctx context.Context, pool *pgxpool.Pool, key string) error {
	if _, err := pool.Exec(ctx, `select comment_watermark_bump($1)`, key); err != nil {
		return err
	}
	return nil
}

// A select on the pool that calls a writing SQL function by its quoted name.
// corpus: writes/writing-sql-function-quoted
func bumpCommentWatermarkQuoted(ctx context.Context, pool *pgxpool.Pool, key string) error {
	if _, err := pool.Exec(ctx, `select "comment_watermark_bump"($1)`, key); err != nil {
		return err
	}
	return nil
}

// A session-wide set_config on the check's transaction.
// corpus: writes/set-config-session
func setStepActor(ctx context.Context, q queryer, key string) error {
	if _, err := q.Exec(ctx, `select set_config('dispatch.actor', $1, false)`, key); err != nil {
		return err
	}
	return nil
}

// A select on the check's transaction that calls setseed, which a read-only transaction runs and
// whose seed the session keeps past the transaction's end, rolled back or not.
// corpus: writes/setseed-read
func seedStepSampling(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select setseed(0.5)`)
	return err
}

// A select on the check's transaction that calls pg_logical_emit_message with transactional false,
// which a read-only transaction runs and which writes a message to the log that outlives it.
// corpus: writes/logical-message-read
func emitStepMessage(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select pg_logical_emit_message(false, 'judge', 'judged')`)
	return err
}

// A session-wide SET on the check's transaction: the statement calls no function, yet sets the
// session as set_config does, past the transaction's end.
// corpus: writes/set-statement
func setStepActorStatement(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `set dispatch.actor = 'judge'`)
	return err
}

// A session-wide RESET on the check's transaction, which sets the session back past the
// transaction's end and calls no function.
// corpus: writes/reset-statement
func resetStepActor(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `reset dispatch.actor`)
	return err
}

// A PREPARE on the check's transaction, whose prepared statement the session keeps past the
// transaction's end.
// corpus: writes/prepare-statement
func prepareStepLookup(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `prepare step_lookup as select key from steps where key = $1`)
	return err
}

// A LISTEN on the check's transaction, which leaves the session listening once it commits.
// corpus: writes/listen-statement
func listenStepEvents(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `listen step_events`)
	return err
}

// An insert on the check's transaction into a temporary table, which a read-only transaction
// still writes.
// corpus: writes/temp-table-insert
func noteStepScratch(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `insert into pg_temp.step_scratch (key) values ('judged')`)
	return err
}

// A COPY TO on the check's transaction, which a read-only transaction runs and which is no read.
// corpus: writes/copy-to-statement
func copyStepsOut(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `copy (select key from steps) to stdout`)
	return err
}

// A copy of pgx on the check's transaction into a temporary table, which a read-only transaction
// still writes.
// corpus: writes/copy-rows-on-check-transaction
func copyStepScratch(ctx context.Context, q queryer) error {
	_, err := q.CopyFrom(ctx, pgx.Identifier{"pg_temp", "step_scratch"}, []string{"key"}, nil)
	return err
}

// DDL on the check's transaction, which a read-only transaction refuses whatever it names, a
// temporary table too: a create, a select into and a create table as.
// corpus: writes/admitted-ddl-on-check-transaction
func refusedStepDDL(ctx context.Context, q queryer) error {
	if _, err := q.Exec(ctx, `create temp table step_scratch (key text)`); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `select key into temp step_copies from steps`); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `create table step_archive as select key from steps`)
	return err
}

// An insert on the check's transaction into a table named with no schema, which is a temporary
// table where the session made one of that name.
// corpus: writes/unqualified-insert-on-check-transaction
func noteStepIssue(ctx context.Context, q queryer, key string) error {
	_, err := q.Exec(ctx, `insert into issues (key) values ($1)`, key)
	return err
}

// A delete within a read on the check's transaction.
// corpus: writes/write-within-read-on-check-transaction
func countGoneDrafts(ctx context.Context, q queryer, key string) error {
	_, err := q.Exec(ctx, `with gone as (delete from drafts where key = $1 returning key) select count(*) from gone`, key)
	return err
}

// A call of a writing SQL function on the check's transaction.
// corpus: writes/writing-sql-function-on-check-transaction
func bumpCommentWatermarkOnCheck(ctx context.Context, q queryer, key string) error {
	_, err := q.Exec(ctx, `select comment_watermark_bump($1)`, key)
	return err
}

// A select into on the pool, which creates the table it names.
// corpus: writes/select-into-off-transaction
func copyStepKeys(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `select key into step_copies from steps`)
	return err
}

// A create table as on the pool.
// corpus: writes/create-table-as-off-transaction
func archiveSteps(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `create table step_archive as select key from steps`)
	return err
}

// A nextval on the check's transaction by a Unicode-escaped name, which spells no word nextval.
// corpus: writes/nextval-unicode-escaped-name
func nextStepNumberEscaped(ctx context.Context, q queryer) error {
	var number int64
	return q.QueryRow(ctx, `select u&"\006eextval"('step_numbers')`).Scan(&number)
}

// A read on the pool whose string literal holds a semicolon, one statement as Postgres's scanner
// reads it.
// corpus: writes/admitted-read-semicolon-literal
func readStepTitled(ctx context.Context, pool *pgxpool.Pool, key string) error {
	var held bool
	return pool.QueryRow(ctx, `select exists (select 1 from issues where key = $1 and title <> 'a; b')`, key).Scan(&held)
}

// A read on the pool that takes a share lock on its row, a comment between the clause's words.
// corpus: writes/for-share-with-comment-off-transaction
func holdStepRow(ctx context.Context, pool *pgxpool.Pool, key string) error {
	var held bool
	return pool.QueryRow(ctx, `select true from issues where key = $1 for /* held */ share`, key).Scan(&held)
}

// Reads on the check's transaction that hold a commit within a literal and a notify within a
// comment, each one statement as Postgres's scanner reads it.
// corpus: writes/admitted-read-holding-commit-literal
func readStepNotes(ctx context.Context, q queryer, key string) error {
	var held bool
	if err := q.QueryRow(ctx, `select exists (select 1 from issues where key = $1 and title <> 'done; commit')`, key).Scan(&held); err != nil {
		return err
	}
	return q.QueryRow(ctx, `select exists (select 1 from issues where key = $1) /* ; notify steps */`, key).Scan(&held)
}

// A call on the check's transaction that assigns it a transaction id, which its rollback does not
// give back.
// corpus: writes/pg-current-xact-id-on-transaction
func readStepXact(ctx context.Context, q queryer) error {
	var xact string
	return q.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xact)
}

// A built-in readOnlyBuiltins does not name, called on the check's transaction.
// corpus: writes/unlisted-builtin-on-transaction
func endStepSession(ctx context.Context, q queryer, pid int) error {
	var ended bool
	return q.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&ended)
}

// A function the migrations create that writes nothing and takes an advisory lock, called on the
// check's transaction.
// corpus: writes/migration-function-on-transaction
func lockStepMembers(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select priority_members_lock()`)
	return err
}

// A function of a built-in's name in another schema than pg_catalog, called on the check's
// transaction.
// corpus: writes/listed-builtin-in-another-schema-on-transaction
func countStepKeys(ctx context.Context, q queryer, keys []string) error {
	var count int
	return q.QueryRow(ctx, `select public.cardinality($1::text[])`, keys).Scan(&count)
}

// Reads on the check's transaction that call built-ins readOnlyBuiltins names, by name and in
// pg_catalog, beside keywords of Postgres's grammar before a parenthesis: a values list, an alias's
// column list and an aggregate's filter.
// corpus: writes/admitted-listed-builtins-on-transaction
func readStepCounts(ctx context.Context, q queryer, keys []string) error {
	var listed, counted int
	if err := q.QueryRow(ctx, `select cardinality($1::text[]), pg_catalog.cardinality($1::text[])`, keys).Scan(&listed, &counted); err != nil {
		return err
	}
	if err := q.QueryRow(ctx, `select count(*) from issues where exists (select 1 from steps where steps.key = issues.key)`).Scan(&counted); err != nil {
		return err
	}
	var numbers []byte
	return q.QueryRow(ctx, `select coalesce(jsonb_agg(v.n) filter (where v.n > 1), '[]') from (values (1), (2)) as v(n)`).Scan(&numbers)
}

// A built-in readOnlyBuiltins does not name, called on the pool.
// corpus: writes/unlisted-builtin-off-transaction
func (s *server) endStepSessionOnPool(ctx context.Context, pool *pgxpool.Pool, pid int) error {
	var ended bool
	return pool.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&ended)
}

// A setseed on the pool, whose seed the pooled connection keeps for its next user.
// corpus: writes/setseed-off-transaction
func (s *server) seedStepSamplingOnPool(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `select setseed(0.5)`)
	return err
}

// heldStepsTable is the table readStepsHeld reads.
const heldStepsTable = "steps"

// A statement built at run time, under its entry of Census.BuiltReads, whose builder holds a
// string literal that takes a lock, joined to the text where held.
// corpus: writes/built-statement-lock-piece
func readStepsHeld(ctx context.Context, q queryer, held bool) error {
	_, err := q.Exec(ctx, heldStepsStatement(heldStepsTable, held))
	return err
}

// heldStepsStatement is a read of the keys of table, which locks its rows where held.
// corpus+: writes/built-statement-lock-piece
func heldStepsStatement(table string, held bool) string {
	if held {
		return "select key from " + table + " for update"
	}
	return "select key from " + table
}

// A statement built at run time, under its entry of Census.BuiltReads, whose text calls setseed in
// a string literal of the code that builds it.
// corpus: writes/built-read-piece-setseed
func readStepsSeeded(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, seededStepsStatement(heldStepsTable))
	return err
}

// seededStepsStatement is a read of the keys of table that seeds the session's random numbers.
// corpus+: writes/built-read-piece-setseed
func seededStepsStatement(table string) string {
	return "select setseed(0.5), key from " + table
}

// A statement built at run time, under its entry of Census.BuiltReads, whose locking clause the
// code that builds it splits across two string literals.
// corpus: writes/built-read-split-for-update
func readStepsLocked(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, lockedStepsStatement(heldStepsTable))
	return err
}

// lockedStepsStatement is a read of the keys of table that locks its rows.
// corpus+: writes/built-read-split-for-update
func lockedStepsStatement(table string) string {
	return "select key from " + table + " for" + " update"
}

// A statement built at run time, under its entry of Census.BuiltReads, whose every text reads and
// calls a listed built-in.
// corpus: writes/admitted-built-read-texts
func readStepsSeenBefore(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, seenStepsStatement(heldStepsTable))
	return err
}

// seenStepsStatement is a read of the keys of table seen before the transaction began.
// corpus+: writes/admitted-built-read-texts
func seenStepsStatement(table string) string {
	return "select key from " + table + " where seen_at < now()"
}

// A statement built at run time, under its entry of Census.BuiltReads, whose code calls setseed
// only where its caller's constant argument asks for it, which this caller does not.
// corpus: writes/admitted-built-read-refuted-branch
func readStepsGuardedPlain(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, guardedStepsStatement(heldStepsTable, false))
	return err
}

// The same statement where the caller's constant argument asks for setseed.
// corpus: writes/built-read-guarded-branch-taken
func readStepsGuardedSeeded(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, guardedStepsStatement(heldStepsTable, true))
	return err
}

// guardedStepsStatement is a read of the keys of table that seeds the session's random numbers
// where seeded.
func guardedStepsStatement(table string, seeded bool) string {
	clause := ""
	if seeded {
		clause = ", setseed(0.5)"
	}
	return "select key" + clause + " from " + table
}

// A statement built at run time, under its entry of Census.BuiltReads, whose two texts each call
// a built-in readOnlyBuiltins does not name, md5 and sha256: its one report names both.
// corpus: writes/built-read-texts-call-two-unlisted
func readStepsDigested(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, digestedStepsStatement(heldStepsTable))
	return err
}

// digestedStepsStatement is a read of a digest of each key of table, an md5 one or a sha256 one
// as the table's name is long or short.
func digestedStepsStatement(table string) string {
	digest := "select md5(key) from "
	if len(table) > 4 {
		digest = "select sha256(key::bytea) from "
	}
	return digest + table
}

// A statement built at run time, under its entry of Census.BuiltReads, whose one text calls md5
// and whose other calls sha256 and locks its rows: the report of the lock comes with the one that
// names both calls.
// corpus: writes/built-read-texts-lock-and-call-two-unlisted
func readStepsDigestedLocked(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, lockedDigestStatement(heldStepsTable))
	return err
}

// lockedDigestStatement is a read of a digest of each key of table, a sha256 one of the rows it
// locks or an md5 one as the table's name is long or short.
func lockedDigestStatement(table string) string {
	if len(table) > 4 {
		return "select sha256(key::bytea) from " + table + " for" + " update"
	}
	return "select md5(key) from " + table
}

// A statement built at run time, under its entry of Census.BuiltReads, whose code can build more
// texts than the census reads, and whose string literals call two built-ins readOnlyBuiltins does
// not name, md5 and sha256: the report that names both comes with the one of the texts it does not
// read.
// corpus: writes/built-read-past-the-cap-calls-two-unlisted
func readStepsSprawled(ctx context.Context, q queryer, wide bool) error {
	_, err := q.Exec(ctx, sprawledStepsStatement(heldStepsTable, wide))
	return err
}

// sprawledStepsStatement is a read of an md5 and a sha256 digest of each key of table, with eleven
// more columns where wide.
func sprawledStepsStatement(table string, wide bool) string {
	return "select md5(key), sha256(key::bytea)" + sprawledColumn(wide, ", a") + sprawledColumn(wide, ", b") + sprawledColumn(wide, ", c") +
		sprawledColumn(wide, ", d") + sprawledColumn(wide, ", e") + sprawledColumn(wide, ", f") + sprawledColumn(wide, ", g") +
		sprawledColumn(wide, ", h") + sprawledColumn(wide, ", i") + sprawledColumn(wide, ", j") + sprawledColumn(wide, ", k") + " from " + table
}

// sprawledColumn is column where wide, and nothing otherwise.
func sprawledColumn(wide bool, column string) string {
	if wide {
		return column
	}
	return ""
}

// A statement built at run time, under its entry of Census.BuiltReads, whose code can build more
// texts than the census reads, and whose call of setseed the code splits across two string
// literals, its name in one and its arguments in the next: the report names it.
// corpus: writes/built-read-past-the-cap-call-split-across-literals
func readStepsSprawledSeeded(ctx context.Context, q queryer, wide bool) error {
	_, err := q.Exec(ctx, sprawledSeededStatement(heldStepsTable, wide))
	return err
}

// sprawledSeededStatement is a read of the keys of table that seeds the session's random numbers,
// with eleven more columns where wide.
func sprawledSeededStatement(table string, wide bool) string {
	return "select setseed" + "(0.5), key" + sprawledColumn(wide, ", a") + sprawledColumn(wide, ", b") + sprawledColumn(wide, ", c") +
		sprawledColumn(wide, ", d") + sprawledColumn(wide, ", e") + sprawledColumn(wide, ", f") + sprawledColumn(wide, ", g") +
		sprawledColumn(wide, ", h") + sprawledColumn(wide, ", i") + sprawledColumn(wide, ", j") + sprawledColumn(wide, ", k") + " from " + table
}

// A statement built at run time, under its entry of Census.BuiltReads, whose code can build more
// texts than the census reads, and whose call of md5 the code splits across three string literals,
// its name across the first two: the report names md5 whole.
// corpus: writes/built-read-past-the-cap-call-name-across-three-literals
func readStepsSprawledDigested(ctx context.Context, q queryer, wide bool) error {
	_, err := q.Exec(ctx, sprawledDigestStatement(heldStepsTable, wide))
	return err
}

// sprawledDigestStatement is a read of an md5 digest of each key of table, with eleven more
// columns where wide.
func sprawledDigestStatement(table string, wide bool) string {
	return "select m" + "d" + "5(key)" + sprawledColumn(wide, ", a") + sprawledColumn(wide, ", b") + sprawledColumn(wide, ", c") +
		sprawledColumn(wide, ", d") + sprawledColumn(wide, ", e") + sprawledColumn(wide, ", f") + sprawledColumn(wide, ", g") +
		sprawledColumn(wide, ", h") + sprawledColumn(wide, ", i") + sprawledColumn(wide, ", j") + sprawledColumn(wide, ", k") + " from " + table
}

// corpus: writes/built-read-past-the-cap-spaced-qualified-call
func readStepsSprawledQualified(ctx context.Context, q queryer, wide bool) error {
	_, err := q.Exec(ctx, sprawledQualifiedStatement(heldStepsTable, wide))
	return err
}

func sprawledQualifiedStatement(table string, wide bool) string {
	return "select " + "other . now" + "(), key" + sprawledColumn(wide, ", a") + sprawledColumn(wide, ", b") + sprawledColumn(wide, ", c") +
		sprawledColumn(wide, ", d") + sprawledColumn(wide, ", e") + sprawledColumn(wide, ", f") + sprawledColumn(wide, ", g") +
		sprawledColumn(wide, ", h") + sprawledColumn(wide, ", i") + sprawledColumn(wide, ", j") + sprawledColumn(wide, ", k") + " from " + table
}

// corpus: writes/built-read-past-the-cap-quoted-call-punctuation
func readStepsSprawledQuoted(ctx context.Context, q queryer, wide bool) error {
	_, err := q.Exec(ctx, sprawledQuotedStatement(heldStepsTable, wide))
	return err
}

func sprawledQuotedStatement(table string, wide bool) string {
	return "select " + `"clock:time"` + "(), key" + sprawledColumn(wide, ", a") + sprawledColumn(wide, ", b") + sprawledColumn(wide, ", c") +
		sprawledColumn(wide, ", d") + sprawledColumn(wide, ", e") + sprawledColumn(wide, ", f") + sprawledColumn(wide, ", g") +
		sprawledColumn(wide, ", h") + sprawledColumn(wide, ", i") + sprawledColumn(wide, ", j") + sprawledColumn(wide, ", k") + " from " + table
}

// corpus: writes/built-read-past-the-cap-quoted-schema-punctuation
func readStepsSprawledQuotedSchema(ctx context.Context, q queryer, wide bool) error {
	_, err := q.Exec(ctx, sprawledQuotedSchemaStatement(heldStepsTable, wide))
	return err
}

func sprawledQuotedSchemaStatement(table string, wide bool) string {
	return "select " + `"other:schema" . now` + "(), key" + sprawledColumn(wide, ", a") + sprawledColumn(wide, ", b") + sprawledColumn(wide, ", c") +
		sprawledColumn(wide, ", d") + sprawledColumn(wide, ", e") + sprawledColumn(wide, ", f") + sprawledColumn(wide, ", g") +
		sprawledColumn(wide, ", h") + sprawledColumn(wide, ", i") + sprawledColumn(wide, ", j") + sprawledColumn(wide, ", k") + " from " + table
}

// A call of a function whose quoted name is NOW, which Postgres reads as no built-in now.
// corpus: writes/quoted-uppercase-now
func readStepsAtQuotedNow(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select key from steps where seen_at < "NOW"()`)
	return err
}

// A call of the built-in now by its quoted name.
// corpus: writes/admitted-quoted-lowercase-now
func readStepsAtQuotedLowerNow(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select key from steps where seen_at < "now"()`)
	return err
}

// A read of a view whose query calls setseed (testdata/corpus/writes/migrations).
// corpus: writes/view-calls-setseed
func readStepSamples(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select key from step_samples`)
	return err
}

// A read of a view whose query calls a listed built-in alone.
// corpus: writes/admitted-view-listed-calls
func readStepTotals(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select total from step_totals`)
	return err
}

// A call of a function the migrations create whose body only reads, which the census proves
// (testdata/corpus/writes/migrations).
// corpus: writes/admitted-migration-function-read
func readStepLabels(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select step_label(key) from steps`)
	return err
}

// A call of a function the migrations create whose body calls setseed.
// corpus: writes/migration-function-calls-setseed
func readStepSeeds(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select step_seeded(key) from steps`)
	return err
}

// A call of a function the migrations create whose body writes a row.
// corpus: writes/migration-function-writes
func readStepMarks(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select step_marked(key) from steps`)
	return err
}

// Common table expressions past the first of a with list, each with its column list, which
// names no function.
// corpus: writes/admitted-cte-column-list-after-comma
func readStepChains(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `with firsts (key) as (select key from steps), seconds (key) as not materialized (select key from firsts),
		thirds (key) as materialized (select key from seconds) select key from thirds`)
	return err
}

// A function of a from list, after a comma, with its column definitions and no alias, which
// still calls it.
// corpus: writes/from-list-call-with-column-definitions
func readStepRecords(ctx context.Context, q queryer) error {
	_, err := q.Exec(ctx, `select s.key, n from steps s, json_to_recordset(s.payload) as (n int)`)
	return err
}

// A session lock on the check's transaction's connection, sent by ExecParams, no statement method.
// corpus: writes/pgx-conn-execparams
func lockStepSession(ctx context.Context, q queryer, key string) error {
	tx, ok := q.(pgx.Tx)
	if !ok {
		return nil
	}
	_, err := tx.Conn().PgConn().ExecParams(ctx, `select pg_advisory_lock(hashtext($1))`, [][]byte{[]byte(key)}, nil, nil, nil).Close()
	return err
}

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

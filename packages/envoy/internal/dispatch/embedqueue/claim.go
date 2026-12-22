package embedqueue

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// callBound is the most one Embed call this queue makes may take, whatever the place:
// embed.Bounded ends the call there through its context. It is Azure's own request timeout
// (azureRequestTimeout, 60 s); Bedrock's SDK sets no bound of its own. Half claimWindow, it leaves
// a call that starts with a fresh claim the other half to end in. The bound runs on the queue's
// clock (Deps.Clock), so a test that wants a call to reach it moves that clock there.
const callBound = 60 * time.Second

// callSlack is how much of its claim a call that runs to callBound must still have when it ends,
// for what runs before the next renewal: the call's unwinding once its context ends, the renewal
// the commit makes before its first statement (commitEmbeddings renews before each statement once
// the claim is due), the next group's token reservation (reserveTokens' UPDATE), and a late timer
// on a loaded host.
const callSlack = 15 * time.Second

// statementBound is the server's bound on each statement that writes a row of embeddings holding a
// vector: the statement_timeout runBounded sets in the statement's own implicit transaction, on the
// server's wall clock whatever Deps.Clock is. It ends the parts of the statement that check for
// interrupts, a lock wait and the coverage triggers' statements (search_coverage_count_embeddings),
// and it makes PostgreSQL, not the client, decide that the statement failed. It cannot shorten the
// row's HNSW inserts: pgvector 0.8.1 checks for no interrupt while it searches and updates its graph,
// and PostgreSQL 18.6 reads each page the search asks for synchronously inside a critical section
// (ReadBuffer_common asks for READ_BUFFERS_SYNCHRONOUSLY, and pgaio_io_perform_synchronously runs the
// read), so a statement past the bound ends only once its row's inserts end, and then rolls back.
// That is why a statement carries one such row (statementInserts). The queue's other statements,
// which write no such row (claimOwed, clearOwed, the coverage reads), hold it as their client
// deadline, and the read of the batch to claim as its server bound (claimBoundRead).
const statementBound = 3500 * time.Millisecond

// statementDeadline is the client's deadline on a statement runBounded sends, past statementBound by
// enough that PostgreSQL's answer comes first and the client learns the statement's outcome. A commit
// renews its claim with this need before each statement.
const statementDeadline = 5 * time.Second

// transactionBound is the transaction_timeout of a claim statement, an owed write, a coverage
// repair's change and a claim renewal (claimSome, writeOwed, coverStatement.apply, extendClaim;
// transactionWriteBound), each a transaction of its own. It ends the whole transaction with a FATAL
// (25P04) where the statement's timer (statementBound) does not reach: the commit, and a timer a
// role's, a database's or a connection's default arms at the begin, which a positive value leaves
// running and only 0 stops (transactionBoundSetting). It is past statementBound, so a statement
// past its own bound ends first, with an error that leaves the session open (SQLSTATE 57014), and
// short of statementDeadline, so PostgreSQL's own timer ends the transaction before the 5 s the
// client waits, at which it gives up and closes the connection, which PostgreSQL notices only when
// it next writes to it. Neither timer ends an HNSW insert in progress (statementBound says why),
// so the inserts of the one row holding a vector an owed write or a coverage change carries
// (statementInserts) are the floor of its time; a claim and a renewal write no row holding a
// vector.
const transactionBound = 4500 * time.Millisecond

// writeBoundSetting is the statement runWithin sends right after the BEGIN of a write's
// transaction, before the write is parsed (runBoundTransaction): statement_timeout, and a
// lock_timeout of 1 ms, local to the transaction, so the connection goes back to its pool with its
// own. The lock_timeout ends every heavyweight lock wait the statement would make, so the write is
// refused rather than waiting: a
// row another transaction holds, where the write takes its rows without FOR UPDATE SKIP LOCKED
// (repairStaleIssues' update); a relation another transaction
// holds, such as a table a migration alters, or the meaning vectors' default partition, which a
// partition attach holds ACCESS EXCLUSIVE and the vector trigger reads only to delete the copy of a
// source whose owner is gone; and pgvector's HNSW update page lock, which each HNSW insert takes in
// share mode and an insert that moves the graph's entry point, or a vacuum of the index, takes
// exclusive. The meaning vector owner key is not among them: the statement tries it
// (store.MeaningVectorOwnerTry), and the vector trigger's request then finds it held.
//
// transactionBoundSetting is writeBoundSetting with transactionBound beside it
// (serverBound.transaction), set to 0 first, since PostgreSQL arms the timer at the begin from the
// session's default and arms one anew only from 0.
//
// owedWriteBoundSetting is transactionBoundSetting with dispatch.meaning_vectors_copy set to
// 'repair' for the transaction (serverBound.copyLater). The vector triggers' sync
// (meaning_vectors_sync, migration 20261217104501) reads it and queues the owner's repair in place
// of the copy it would write into the owner's partition of meaning_vectors, an insert into that
// partition's HNSW graph, which no timer ends; the maintenance pass's owner repair writes the copy
// once the transaction has committed (store.RepairMeaningVectorOwners).
const (
	writeBoundSetting       = `select set_config('statement_timeout', $1, true), set_config('lock_timeout', '1ms', true)`
	transactionBoundSetting = `select set_config('statement_timeout', $1, true), set_config('lock_timeout', '1ms', true),
		set_config('transaction_timeout', '0', true), set_config('transaction_timeout', $2, true)`
	owedWriteBoundSetting = transactionBoundSetting + `, set_config('dispatch.meaning_vectors_copy', 'repair', true)`
)

// serverBound is the bound runWithin puts on a write: the statement_timeout PostgreSQL ends it at,
// as writeBoundSetting takes it (a bare number of milliseconds), the transaction_timeout of its
// whole transaction where it has one (transactionBoundSetting), the client's deadline on it, and
// whether its transaction leaves the meaning vector copies of the rows it writes to the owner
// repair (owedWriteBoundSetting). Each of its lock waits is a try.
type serverBound struct {
	timeout     string
	transaction string
	deadline    time.Duration
	copyLater   bool
}

// writeBound is statementBound and statementDeadline as runBounded puts them on a statement.
var writeBound = serverBound{
	timeout:  strconv.FormatInt(store.StatementTimeout(statementBound).Milliseconds(), 10),
	deadline: statementDeadline,
}

// readBound is the bound readWithin puts on a read: the BEGIN of the read's transaction
// (pgx.TxOptions.BeginQuery), which sets the statement_timeout PostgreSQL ends it at, and the
// client's deadline on it.
type readBound struct {
	begin    string
	deadline time.Duration
}

// readBoundOf is the readBound of a read PostgreSQL ends at server, whose client waits deadline.
// The transaction is not READ ONLY: the read of the batch to claim locks the rows it reads (FOR
// UPDATE SKIP LOCKED) and moves the pending head (pendingHeadBound), which a read-only
// transaction refuses.
func readBoundOf(server, deadline time.Duration) readBound {
	return readBound{begin: "begin isolation level read committed; " + store.StatementTimeoutSetting(server), deadline: deadline}
}

// transactionWriteBound is writeBound with transactionBound on its transaction: the bound of a
// claim statement, a coverage repair's change and a claim renewal.
var transactionWriteBound = func() serverBound {
	bound := writeBound
	bound.transaction = strconv.FormatInt(transactionBound.Milliseconds(), 10)
	return bound
}()

// owedWriteBound is transactionWriteBound with the meaning vector copy left to the owner repair
// (owedWriteBoundSetting): the bound of an owed write (writeOwed), whose statement writes an
// issue's row with its vector. Its own HNSW inserts, embeddings_cosine's and
// embeddings_cosine_issue's, are its floor; the copy's, into the issue's project's graph, would
// be a third.
var owedWriteBound = func() serverBound {
	bound := transactionWriteBound
	bound.copyLater = true
	return bound
}()

// errPassedBound marks the error of a statement PostgreSQL ended at a server bound (runWithin,
// readWithin): its statement_timeout (SQLSTATE 57014) or its transaction's transaction_timeout
// (25P04).
var errPassedBound = errors.New("PostgreSQL ended the statement at its server bound")

// errLockRefused marks the error of a write PostgreSQL ended at its 1 ms lock_timeout
// (writeBoundSetting, SQLSTATE 55P03): it rolled back, and its rows are left for the next pass.
var errLockRefused = errors.New("PostgreSQL refused the statement a lock it would have waited for")

// rolledBackMessage is the message of the warning warnRolledBack writes.
const rolledBackMessage = "dispatch embedqueue: a statement passed its server bound and rolled back"

// batcher is what runWithin begins a write's transaction on: the store's pool, or a transaction or
// connection a test holds (querier), on which Begin is a savepoint.
type batcher interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// runBounded runs sql with args as a statement under the server's bound on a write (runWithin with
// writeBound: statementBound, and the client's statementDeadline).
//
// A statement whose client deadline passed may still commit, since pgx sends its CancelRequest on a
// connection of its own, which need not reach the server. So no caller writes a row again on any
// error of runBounded, nor writes it a retry: the row keeps its claim until it lapses
// (claimWindow), and then the next scan's own predicate decides whether anything is still owed.
func runBounded(ctx context.Context, q batcher, read func(pgx.BatchResults) error, sql string, args ...any) error {
	return runWithin(ctx, q, writeBound, read, sql, args...)
}

// runWithin runs sql with args as a write under bound, whose statement read reads from results, in
// a transaction of its own on q (runBoundTransaction): its setting in a round trip of its own after
// the BEGIN, then the statement, then the commit, so the lock_timeout is in force when the
// statement is parsed. pgx describes a statement its connection has not prepared in a round trip
// before the batch that runs it, and that parse takes the statement's table locks. PostgreSQL
// starts the statement's timer at the statement's own Bind, not at the setting's: it stops the
// timer as each Execute completes and starts it again at the next message. A transaction_timeout
// (serverBound.transaction) runs from the setting's Execute to the transaction's end, its commit
// included. The client waits bound's deadline. A statement PostgreSQL ended at a bound while that
// deadline was live rolled back, and its error carries errPassedBound beside PostgreSQL's own
// (SQLSTATE 57014, or 25P04, whose FATAL also ends the session), and one refused a lock
// errLockRefused.
func runWithin(ctx context.Context, q batcher, bound serverBound, read func(pgx.BatchResults) error, sql string, args ...any) error {
	ctx, cancel := context.WithTimeout(ctx, bound.deadline)
	defer cancel()
	err := runBoundTransaction(ctx, q, bound, read, sql, args...)
	if err != nil && ctx.Err() == nil && store.IsLockNotAvailable(err) {
		return fmt.Errorf("%w: %w", errLockRefused, err)
	}
	return passedBound(ctx, err)
}

// readWithin runs sql with args as a read under bound, whose statement read reads from results, in
// a transaction of its own on pool that bound.begin opens (pgx.TxOptions.BeginQuery): the BEGIN
// and the statement_timeout in one message, then the statement, then the commit, which keeps the
// pending head the read moved. So the bound is in force when PostgreSQL parses the statement,
// which on a connection that has not prepared it pgx sends in a round trip before the one that
// runs it, waiting for the lock of each table the statement names. The client waits bound's
// deadline. A read PostgreSQL ended at its bound while that deadline was live rolled back, and its
// error carries errPassedBound beside PostgreSQL's own.
func readWithin(ctx context.Context, pool *store.Pool, bound readBound, read func(pgx.BatchResults) error, sql string, args ...any) error {
	ctx, cancel := context.WithTimeout(ctx, bound.deadline)
	defer cancel()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: bound.begin})
	if err != nil {
		return passedBound(ctx, err)
	}
	defer func() {
		rollback, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	batch := &pgx.Batch{}
	batch.Queue(sql, args...)
	results := tx.SendBatch(ctx, batch)
	err = read(results)
	if closed := results.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return passedBound(ctx, err)
	}
	return passedBound(ctx, tx.Commit(ctx))
}

// passedBound is err, carrying errPassedBound where PostgreSQL ended the statement at a server
// bound (SQLSTATE 57014 or 25P04) while ctx, the client's deadline, was live.
func passedBound(ctx context.Context, err error) error {
	var pgErr *pgconn.PgError
	if err != nil && ctx.Err() == nil && errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "25P04") {
		return fmt.Errorf("%w: %w", errPassedBound, err)
	}
	return err
}

// runBoundTransaction is runWithin's transaction on q: its first statement after the BEGIN sets
// bound, then sql with args, read by read, then the commit. It rolls back on any error.
func runBoundTransaction(ctx context.Context, q batcher, bound serverBound, read func(pgx.BatchResults) error, sql string, args ...any) error {
	tx, err := q.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancel := duty.LeaseCall()
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	switch {
	case bound.copyLater:
		_, err = tx.Exec(ctx, owedWriteBoundSetting, bound.timeout, bound.transaction)
	case bound.transaction != "":
		_, err = tx.Exec(ctx, transactionBoundSetting, bound.timeout, bound.transaction)
	default:
		_, err = tx.Exec(ctx, writeBoundSetting, bound.timeout)
	}
	if err != nil {
		return err
	}
	batch := &pgx.Batch{}
	batch.Queue(sql, args...)
	results := tx.SendBatch(ctx, batch)
	err = read(results)
	if closed := results.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// leftToClaim reports whether err, a bounded write's error (runWithin) while the caller's ctx is
// live, is the statement's own end at its bound, PostgreSQL's at its server bound or the client's at
// its deadline, or at its lock try (errLockRefused). Such an end says nothing of the database
// or of the batch's other rows, so the caller leaves the statement's rows to their claim and goes
// on; any other error ends the caller.
func leftToClaim(ctx context.Context, err error) bool {
	return ctx.Err() == nil && (errors.Is(err, errPassedBound) || errors.Is(err, errLockRefused) || errors.Is(err, context.DeadlineExceeded))
}

// execResult reads the result of a bounded statement that answers no rows (runBounded).
func execResult(results pgx.BatchResults) error {
	_, err := results.Exec()
	return err
}

// warnRolledBack writes the warning of one row a statement PostgreSQL ended at a server bound
// carried, by the path that sent it (claim, renewal, commit, owed, retry, coverage), the row's kind
// and its id, and the SQLSTATE that ended it (err's code: 57014 or 25P04): a run's log counts the
// rollbacks of each path, and a later commit of the row matches its rollback.
func warnRolledBack(err error, path, kind, id string) {
	var pgErr *pgconn.PgError
	code := ""
	if errors.As(err, &pgErr) {
		code = pgErr.Code
	}
	slog.Warn(rolledBackMessage, "path", path, "kind", kind, "id", id, "code", code)
}

// warnRolledBackRows writes warnRolledBack's warning for each of rows where err carries
// errPassedBound, store.MeaningVectorOwnerBusy's line with path as its site for each where err
// carries errLockRefused, and nothing for any other error.
func warnRolledBackRows(err error, path string, rows []pendingRow) {
	switch {
	case errors.Is(err, errPassedBound):
		for _, row := range rows {
			warnRolledBack(err, path, row.kind, row.id)
		}
	case errors.Is(err, errLockRefused):
		for _, row := range rows {
			slog.Info(store.MeaningVectorOwnerBusy, "site", path, "owner", meaningOwner(row.kind, row.id), "error", err)
		}
	}
}

// renewClaimInterval is the longest a claimRenewal goes without re-extending its claim on every
// row it still protects (claimRenewal.renew) - during a wait longer than this, a reservation's on
// the token budget (reserveTokens) or the pace's before an Embed call (embedDocuments), and during
// a commit, between its statements (commitEmbeddings) - comfortably inside claimWindow so a
// renewal always lands before the claim it is refreshing could lapse. A call that could outlive
// the claim renews it sooner (claimRenewal.renew's need). A claim's age is read on the queue's
// clock (Deps.Clock), so a test that wants a renewal moves that clock past the interval rather
// than waiting it out.
const renewClaimInterval = claimWindow / 2

// claimRenewal re-extends scanPending's claim on every row of the original top-level batch a
// ProcessBatch call is working through - not just whatever subtree bisection is currently in,
// since every row not yet committed or confirmed permanent is still this call's responsibility
// until it returns - each time it falls due (renew), so work slower than claimWindow (a long
// bisection, a single wait on the token budget or the pace, a call that runs to callBound, or a
// commit of many rows; see renewClaimInterval, reserveTokens', embedDocuments' and
// commitEmbeddings' own doc comments) never loses its claim to a concurrent scanner partway
// through. Best-effort: a failed renewal is logged and never aborts anything, since a row a
// concurrent scanner reclaims is merely processed twice, not corrupted - commitEmbeddings' own
// content_hash-matched update already makes a doubly-claimed row safe, just not free. A nil
// *claimRenewal (a caller with no claim to protect, such as a test exercising reserveTokens alone)
// is a safe no-op. rows is the renewal's own copy of the rows it still protects, which resolve
// shortens in place. last is when the claim was last made or renewed, read before the statement
// that did so, so the claim never reads younger than it is; clock is the one it and the claim's
// age are read on, the queue's (Deps.Clock). extend makes each renewal: extendClaim on the store of
// the Deps newClaimRenewal was given, or, in a test on a synctest fake clock, where no Postgres
// statement may run (duty.ExclusiveFunc says why), a record of the renewal.
type claimRenewal struct {
	rows   []pendingRow
	clock  clock.Clock
	last   time.Time
	extend func(ctx context.Context, rows []pendingRow) error
}

// newClaimRenewal renews deps' claim on rows, made at claimed: read before the statement that
// made the claim (ProcessBatch's scanPending), so the claim never reads younger than it is.
// claimed is a moment on deps' clock (Deps.Clock), on which the renewal reads the claim's age.
// The renewal keeps a copy of rows, never rows itself: resolve deletes from its copy in place, and
// rows is the top-level batch, whose backing array bisectSplit's recursion slices (rows[:mid],
// rows[mid:]) and reads for as long as the renewal lives.
func newClaimRenewal(deps Deps, rows []pendingRow, claimed time.Time) *claimRenewal {
	return &claimRenewal{rows: slices.Clone(rows), clock: deps.clock(), last: claimed, extend: func(ctx context.Context, rows []pendingRow) error {
		return extendClaim(ctx, deps, rows)
	}}
}

// renew renews c's claim once it falls due (due). need is the most the step about to start may
// take: an Embed call's callBound plus callSlack (embedDocuments), so however late after the last
// renewal a call starts, it ends with its claim no older than claimWindow less callSlack;
// statementDeadline before a commit's statement (commitEmbeddings); 0 at a slice of a wait
// (waitOutDebt), which ends when the claim next falls due. The renewal's moment is read on c's
// clock.
func (c *claimRenewal) renew(ctx context.Context, need time.Duration) {
	if c == nil || ctx.Err() != nil || c.due(need) > 0 {
		return
	}
	c.last = c.clock.Now()
	if err := c.extend(ctx, c.rows); err != nil && !errors.Is(err, errLockRefused) {
		slog.Error("dispatch embedqueue: claim renewal failed", "error", err)
	}
}

// due is how long until renew(need) renews c's claim, and 0 once it would: until the claim is
// claimWindow less need old, or renewClaimInterval old if that is sooner. The interval bounds a
// call's renewal too, so a call's own renewal, a statement after its reservation, renews whatever
// a renewal before the reservation would, whatever renewClaimInterval is. The claim's age is read
// on c's clock. A nil *claimRenewal, which renews nothing, is never due.
func (c *claimRenewal) due(need time.Duration) time.Duration {
	if c == nil {
		return math.MaxInt64
	}
	return max(min(claimWindow-need, renewClaimInterval)-c.clock.Now().Sub(c.last), 0)
}

// extendClaim pushes claimed_until claimWindow past now on the claim of each of rows
// (extendClaimStatement), keeping scanPending's claim on them, in one statement that is its whole
// implicit transaction under the claim statement's bound (transactionWriteBound). The owed issues
// among rows (pendingRow.owed) are renewed on their owed rows in a statement of their own under the
// same bound (extendOwedClaimStatement). Neither writes a row of embeddings, so a row that holds
// the vector of an earlier text is renewed as any other, and no renewal makes an HNSW insert.
func extendClaim(ctx context.Context, deps Deps, rows []pendingRow) error {
	rows, owed := splitOwed(rows)
	if len(rows) > 0 {
		kinds, ids, hashes, claimers := claimColumns(rows)
		err := runWithin(ctx, deps.Store.Pool, transactionWriteBound, execResult, extendClaimStatement, kinds, ids, hashes, claimers, claimWindow)
		if err != nil {
			warnRolledBackRows(err, "renewal", rows)
			return err
		}
	}
	if len(owed) == 0 {
		return nil
	}
	owedIDs, owedAt := owedKeys(owed)
	err := runWithin(ctx, deps.Store.Pool, transactionWriteBound, execResult, extendOwedClaimStatement, owedIDs, owedAt, claimWindow)
	if err != nil {
		warnRolledBackRows(err, "renewal", owed)
	}
	return err
}

// newClaimer is the token of one claim statement (claimSome), which each claim it writes holds:
// a renewal, a retry and a commit of the batch match the claims they act on by it, so none acts on
// a claim another scan made once this one lapsed.
func newClaimer() string {
	return rand.Text()
}

// claimColumns is each of rows' kind, id, content_hash and claimer, the columns a statement over
// the claims of rows matches them by (extendClaimStatement, retryClaimStatement).
func claimColumns(rows []pendingRow) (kinds, ids, hashes, claimers []string) {
	kinds, ids, hashes, claimers = make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	for i, row := range rows {
		kinds[i], ids[i], hashes[i], claimers[i] = row.kind, row.id, row.contentHash, row.claimer
	}
	return kinds, ids, hashes, claimers
}

// extendClaimStatement pushes claimed_until claimWindow ($5) past now on the claim of each row of
// unnest($1 kinds, $2 ids, $3 content_hashes, $4 claimers) that still holds it: the claim of the
// same text by the same claimer. A claim another scan made since this one lapsed is that scan's,
// and a claim of another text holds nothing, so neither is touched. It takes the claims FOR UPDATE
// SKIP LOCKED, so it waits for no other transaction's.
const extendClaimStatement = `
	update embeddings_claims c set claimed_until = now() + $5
	where (c.kind, c.id) in (
		select l.kind, l.id
		from embeddings_claims l
		join unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, claimer)
		  on l.kind = v.kind and l.id = v.id and l.content_hash = v.content_hash and l.claimer = v.claimer
		for update of l skip locked)`

// extendOwedClaimStatement pushes next_attempt_at of the owed rows of the issues $1 claimWindow
// ($3) past now, matched by the owed_at their claim read ($2), as the pending rows' renewal is
// matched by content_hash: a version written since moved owed_at and made the row due at once,
// and the renewal leaves it so. It skips a row an open version insert holds, which will move it
// too. An owed row holds no vector.
const extendOwedClaimStatement = `
	update embeddings_issue_owed o set next_attempt_at = now() + $3` + owedRowsAsClaimed

// resolve removes committed rows from the set a claimRenewal still protects, matched by (kind,
// id) and whether the row is owed (pendingRow.owed), since an issue's pending row and its owed row
// can both be in one batch: once a row commits (embedded_hash = content_hash), scanPending's own
// predicate no longer selects it and the commit has deleted its claim, so renewing it further
// touches nothing. commitEmbeddings resolves each statement's row as the statement commits, so the
// search over committed stays short.
func (c *claimRenewal) resolve(committed []pendingRow) {
	if c == nil || len(committed) == 0 {
		return
	}
	c.rows = slices.DeleteFunc(c.rows, func(row pendingRow) bool {
		return slices.ContainsFunc(committed, func(done pendingRow) bool {
			return done.kind == row.kind && done.id == row.id && done.owed == row.owed
		})
	})
}

// reserveBackgroundTokens estimates texts' tokens (embed.EstimateTokens) and reserves them
// against the embedder's BackgroundTokensPerMinute in the shared, database-backed budget
// (reserveTokens), waiting out whatever debt that reservation leaves - renewing renewal's claim
// during a wait longer than renewClaimInterval, not only before or after it. embedRows' own
// per-group reservations call reserveTokens directly with chunkForBudget's already-computed token
// total instead of this helper, so the one-off embedCanary probes (confirmSoloFailure's, and the
// coverage pass's proveEmbedder) are its only callers. Best-effort: a reservation that fails to
// read or write (a transient database error) is logged and never blocks or fails the call -
// embed.RateLimitedEmbedder's own in-process, reactive AIMD backoff is the backstop if this
// proactive ceiling is ever skipped or under-estimates a call.
func reserveBackgroundTokens(ctx context.Context, deps Deps, texts []string, renewal *claimRenewal) {
	reserveTokens(ctx, deps, embed.EstimateTokens(texts), deps.Embedder.Limits().BackgroundTokensPerMinute, renewal)
}

// reserveTokens draws tokens from embeddings_rate_limit's one shared row (migration 0078),
// refilling it continuously at ceilingPerMinute/60 tokens per second and capping it at
// ceilingPerMinute (one statement does both: a plain token bucket), then waits out whatever
// negative balance - debt - that reservation leaves before returning, so the caller's real
// model-service call never races ahead of the budget it just drew down. The row is in the
// database, not in-process memory, because a place's quota belongs to the whole account or
// deployment, not to one caller: every envoy-dispatch process's background work draws from the
// same bucket, and embed.RateLimitedEmbedder's in-process, reactive pacing alone cannot keep a
// live search request in one process safe from throttling another process's background work
// causes. ceilingPerMinute is the configured place's BackgroundTokensPerMinute (two thirds of its
// quota, the rest left to live queries) in estimated tokens (embed.EstimateTokens counts 4
// characters a token), not what the model service counts. The cap and the refill together can
// release about twice the ceiling in one minute, so a minute can pass the quota even when the
// estimate is exact: through LEGION-549's Bedrock backfill (2026-10-11, 72 minutes, 15,117 rows)
// Bedrock counted about 7% more input tokens than the estimate, about 220,600 a minute against
// a 300,000 quota with 8 minutes above it (peak 431,590), and throttled none of it. Dense text
// (hex, CJK) costs about 3.5x the estimate and more on Azure (EstimateTokens' comment), so
// background work on it can pass the deployment's quota; the 429s that follow are throttles,
// which the queue retries without counting them against any row. That is accepted.
//
// Two processes may reserve with different ceilings: two builds whose places set different
// limits, during the release that changes them. Each statement refills at most its own ceiling's
// rate and caps at its own ceiling, so the row never refills faster than the larger ceiling, and
// each process waits out its debt at its own rate, never faster than the larger one: together they
// take no more than one process with the larger ceiling would, the larger ceiling a minute once
// the row is in debt. Only a process whose embedder's identity is active reserves at all
// (ProcessBatch, Cover).
//
// chunkForBudget already keeps one reservation's own tokens at or under ceilingPerMinute, but the
// wait can still run past renewClaimInterval when other debt was already on the row (another
// process's, or this one's own earlier groups) - waitOutDebt renews the claim each time it falls
// due during the wait, not only before or after it, so a claim never lapses mid-wait;
// renewal.renew is a safe no-op on nil (a caller with no claim to protect, such as a test
// exercising the budget alone). ceilingPerMinute is a parameter rather than read from deps here so
// a test can reserve against a ceiling of its own. The wait runs on the queue's clock
// (Deps.Clock), where a test reads it as the deadline it arms rather than waiting it out.
func reserveTokens(ctx context.Context, deps Deps, tokens, ceilingPerMinute int, renewal *claimRenewal) {
	var available float64
	if err := deps.Store.Pool.QueryRow(ctx, `
		update embeddings_rate_limit
		set tokens_available = least($2::double precision, tokens_available + extract(epoch from now() - last_refill_at) * ($2::double precision / 60.0)) - $1::double precision,
		    last_refill_at = now()
		returning tokens_available
	`, float64(tokens), float64(ceilingPerMinute)).Scan(&available); err != nil {
		slog.Error("dispatch embedqueue: background token-budget reservation failed", "error", err)
		return
	}
	if available >= 0 {
		return
	}
	wait := time.Duration(-available / (float64(ceilingPerMinute) / 60.0) * float64(time.Second))
	waitOutDebt(ctx, deps.clock(), wait, renewal)
}

// waitOutDebt is the wait loop of reserveTokens and of the pace's wait before an Embed call
// (embedDocuments). Each slice of the wait ends when renewal's claim next falls due (due, with no
// need of its own: renewClaimInterval after its last renewal however long before the wait that
// one was), and the renewal is made there (renew). So through a wait each renewal comes
// renewClaimInterval, half claimWindow, after the one before it, late only by the timer's own
// lateness, and the claim never runs out mid-wait; the call that follows renews it as it goes out
// (embedDocuments). The renewals' own time counts toward the wait, so the wait ends no sooner than
// wait after it began, and later only by a renewal still running then: a renewal that itself took
// renewClaimInterval leaves the claim due at once, and the next is made at once, as the rule asks.
// A nil renewal (a call that holds no claim) sleeps the wait out whole. The wait, its end and its
// slices run on c: the queue's clock (Deps.Clock) in reserveTokens and embedDocuments, the clock
// renewal's age is read on too.
func waitOutDebt(ctx context.Context, c clock.Clock, wait time.Duration, renewal *claimRenewal) {
	end := c.Now().Add(wait)
	for end.Sub(c.Now()) > 0 && ctx.Err() == nil {
		renewal.renew(ctx, 0)
		if c.Sleep(ctx, min(end.Sub(c.Now()), renewal.due(0))) != nil {
			return
		}
	}
}

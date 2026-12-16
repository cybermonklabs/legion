package embedqueue

import (
	"context"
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
// which write no such row (claimBound, claimOwed, clearOwed, the coverage reads), hold it as their
// client deadline.
const statementBound = 3500 * time.Millisecond

// statementDeadline is the client's deadline on a statement runBounded sends, past statementBound by
// enough that PostgreSQL's answer comes first and the client learns the statement's outcome. A commit
// renews its claim with this need before each statement.
const statementDeadline = 5 * time.Second

// The bounds of a claim statement and of an owed write (claimSome, writeOwed; transactionWriteBound),
// each a transaction of its own that keeps within the 2.5 s a transaction of Dispatch keeps after a
// failover. writeStatementBound is its statement_timeout, which ends the statement's work that
// checks for interrupts with an error that leaves the session open (SQLSTATE 57014).
// writeTransactionBound is its transaction_timeout, which ends the whole transaction with a FATAL
// (25P04) where the statement's timer does not reach: the commit, and a timer a role's, a
// database's or a connection's default arms at the begin, which a positive value leaves running and
// only 0 stops (transactionBoundSetting). writeDeadline is the client's deadline, writeClientMargin
// past it, so PostgreSQL's own timer ends the transaction before the client gives up and closes the
// connection, which PostgreSQL notices only when it next writes to it. Neither timer ends an HNSW
// insert in progress (statementBound says why), so the inserts of the one row holding a vector a
// statement carries (statementInserts) are the floor of its time.
const (
	writeStatementBound   = 2 * time.Second
	writeTransactionBound = 2250 * time.Millisecond
	writeClientMargin     = 250 * time.Millisecond
	writeDeadline         = writeTransactionBound + writeClientMargin
)

// boundSetting is the statement runWithin sends before the one it bounds: statement_timeout local
// to the batch's implicit transaction, so the connection goes back to its pool with its own.
// writeBoundSetting is boundSetting with a lock_timeout of 1 ms beside it, for a write
// (serverBound.lockTry). It ends every heavyweight lock wait the statement would make, so the
// write is refused rather than waiting: a row another transaction holds, where the write takes its
// rows without FOR UPDATE SKIP LOCKED (repairStaleIssues' update); a relation another transaction
// holds, such as a table a migration alters, or the meaning vectors' default partition, which a
// partition attach holds ACCESS EXCLUSIVE and the vector trigger reads only to delete the copy of a
// source whose owner is gone; and pgvector's HNSW update page lock, which each HNSW insert takes in
// share mode and an insert that moves the graph's entry point, or a vacuum of the index, takes
// exclusive. The meaning vector owner key is not among them: the statement tries it
// (store.MeaningVectorOwnerTry), and the vector trigger's request then finds it held.
//
// transactionBoundSetting is writeBoundSetting with writeTransactionBound beside it
// (serverBound.transaction), set to 0 first, since PostgreSQL arms the timer at the begin from the
// session's default and arms one anew only from 0.
const (
	boundSetting            = `select set_config('statement_timeout', $1, true)`
	writeBoundSetting       = `select set_config('statement_timeout', $1, true), set_config('lock_timeout', '1ms', true)`
	transactionBoundSetting = `select set_config('statement_timeout', $1, true), set_config('lock_timeout', '1ms', true),
		set_config('transaction_timeout', '0', true), set_config('transaction_timeout', $2, true)`
)

// serverBound is the bound runWithin puts on a statement: the statement_timeout PostgreSQL ends it
// at, as boundSetting takes it (a bare number of milliseconds), the transaction_timeout of its
// whole transaction where it has one (transactionBoundSetting), the client's deadline on it, and
// whether each of its lock waits is a try (writeBoundSetting).
type serverBound struct {
	timeout     string
	transaction string
	deadline    time.Duration
	lockTry     bool
}

// boundOf is the serverBound of a statement PostgreSQL ends at server, whose client waits deadline.
func boundOf(server, deadline time.Duration) serverBound {
	return serverBound{timeout: strconv.FormatInt(store.StatementTimeout(server).Milliseconds(), 10), deadline: deadline}
}

// writeBound is statementBound and statementDeadline as runBounded puts them on a statement, whose
// lock waits are tries.
var writeBound = func() serverBound {
	bound := boundOf(statementBound, statementDeadline)
	bound.lockTry = true
	return bound
}()

// transactionWriteBound is the bound of a claim statement and of an owed write: writeStatementBound
// on the statement, writeTransactionBound on its transaction, the client's writeDeadline, and each
// lock wait a try.
var transactionWriteBound = func() serverBound {
	bound := boundOf(writeStatementBound, writeDeadline)
	bound.transaction = strconv.FormatInt(writeTransactionBound.Milliseconds(), 10)
	bound.lockTry = true
	return bound
}()

// errPassedBound marks the error of a statement PostgreSQL ended at a server bound (runWithin): its
// statement_timeout (SQLSTATE 57014) or its transaction's transaction_timeout (25P04).
var errPassedBound = errors.New("PostgreSQL ended the statement at its server bound")

// errLockRefused marks the error of a write PostgreSQL ended at its 1 ms lock_timeout
// (writeBoundSetting, SQLSTATE 55P03): it rolled back, and its rows are left for the next pass.
var errLockRefused = errors.New("PostgreSQL refused the statement a lock it would have waited for")

// rolledBackMessage is the message of the warning warnRolledBack writes.
const rolledBackMessage = "dispatch embedqueue: a statement passed its server bound and rolled back"

// batcher is what runWithin sends its batch on: the store's pool, or a transaction or connection a
// test holds (querier).
type batcher interface {
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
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

// runWithin runs sql with args as a statement under bound: one batch of boundSetting and the
// statement, so one Sync and one implicit transaction, whose statement read reads from results
// once the setting's has been read. PostgreSQL starts the statement's timer at the statement's own
// Bind, not at the setting's: it stops the timer as each Execute completes and starts it again at
// the next message. A transaction_timeout (serverBound.transaction) runs from the setting's
// Execute to the transaction's end, its commit included. The client waits bound's deadline. A
// statement PostgreSQL ended at a bound while that deadline was live rolled back, and its error
// carries errPassedBound beside PostgreSQL's own (SQLSTATE 57014, or 25P04, whose FATAL also ends
// the session).
func runWithin(ctx context.Context, q batcher, bound serverBound, read func(pgx.BatchResults) error, sql string, args ...any) error {
	ctx, cancel := context.WithTimeout(ctx, bound.deadline)
	defer cancel()
	batch := &pgx.Batch{}
	switch {
	case bound.transaction != "":
		batch.Queue(transactionBoundSetting, bound.timeout, bound.transaction)
	case bound.lockTry:
		batch.Queue(writeBoundSetting, bound.timeout)
	default:
		batch.Queue(boundSetting, bound.timeout)
	}
	batch.Queue(sql, args...)
	results := q.SendBatch(ctx, batch)
	_, err := results.Exec()
	if err == nil {
		err = read(results)
	}
	if closed := results.Close(); err == nil {
		err = closed
	}
	var pgErr *pgconn.PgError
	switch {
	case err == nil || ctx.Err() != nil:
	case errors.As(err, &pgErr) && (pgErr.Code == "57014" || pgErr.Code == "25P04"):
		return fmt.Errorf("%w: %w", errPassedBound, err)
	case bound.lockTry && store.IsLockNotAvailable(err):
		return fmt.Errorf("%w: %w", errLockRefused, err)
	}
	return err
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
// through, but for a row that holds a vector, which keeps the claim its claim statement made
// (extendClaim says why). Best-effort: a failed renewal is logged and never aborts anything, since
// a row a concurrent scanner reclaims is merely processed twice, not corrupted - commitEmbeddings'
// own content_hash-matched update already makes a doubly-claimed row safe, just not free. A nil
// *claimRenewal (a caller with no claim to protect, such as a test exercising reserveTokens alone)
// is a safe no-op. rows is the renewal's own copy of the rows it still protects, which resolve
// shortens in place. claimed is when the claim statement made the claim, the claim a row holding a
// vector keeps; last is when the claim was last made or renewed. Both are read before the statement
// that made them, so the claim never reads younger than it is; clock is the one they and the
// claim's age are read on, the queue's (Deps.Clock). extend makes each renewal: extendClaim on the
// store of the Deps newClaimRenewal was given, or, in a test on a synctest fake clock, where no
// Postgres statement may run (duty.ExclusiveFunc says why), a record of the renewal.
type claimRenewal struct {
	rows    []pendingRow
	clock   clock.Clock
	claimed time.Time
	last    time.Time
	extend  func(ctx context.Context, rows []pendingRow) error
}

// newClaimRenewal renews deps' claim on rows, made at claimed: read before the statement that
// made the claim (ProcessBatch's scanPending), so the claim never reads younger than it is.
// claimed is a moment on deps' clock (Deps.Clock), on which the renewal reads the claim's age.
// The renewal keeps a copy of rows, never rows itself: resolve deletes from its copy in place, and
// rows is the top-level batch, whose backing array bisectSplit's recursion slices (rows[:mid],
// rows[mid:]) and reads for as long as the renewal lives.
func newClaimRenewal(deps Deps, rows []pendingRow, claimed time.Time) *claimRenewal {
	return &claimRenewal{rows: slices.Clone(rows), clock: deps.clock(), claimed: claimed, last: claimed, extend: func(ctx context.Context, rows []pendingRow) error {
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

// lapsed reports whether the claim c's claim statement made, the claim a row holding a vector
// keeps (extendClaim), is claimWindow old or older on c's clock. A nil *claimRenewal holds no
// claim, and none of its has lapsed.
func (c *claimRenewal) lapsed() bool {
	return c != nil && c.clock.Now().Sub(c.claimed) >= claimWindow
}

// extendClaim pushes next_attempt_at claimWindow past now on each of rows that holds no vector,
// keeping scanPending's claim on them, in one statement that is its whole implicit transaction
// under the claim statement's bound (transactionWriteBound, extendClaimStatement). The owed issues
// among rows (pendingRow.owed) are renewed on their owed rows, which hold no vector, in a
// statement of their own under the same bound (extendOwedClaimStatement).
//
// A row that holds a vector, the vector of an earlier text that embeddings_enqueue leaves in place,
// is not renewed. next_attempt_at is a key of embeddings_pending, so the update is never HOT, and
// PostgreSQL would insert the row's unchanged vector into embeddings_cosine and its kind's own graph
// again: a graph search that no timer ends (statementBound says why), made again for each such row
// every renewClaimInterval. Through a cold window such renewals, one row a transaction, read 1,522
// pages each on average (pg_stat_statements), 1.0 s at the 0.687 ms Cloud SQL took in production for
// each page read, and two ran 3.8 s and 4.6 s; on the recipe's fixture with the shared buffers
// emptied, a renewal of 111 rows, 15 of them holding a vector, is one statement of 251 to 327 pages
// (0.2 s). Such a row keeps the claim its claim statement made, claimWindow from then
// (claimRenewal.claimed). Another process's scan can claim it once a batch outlives that claim, and
// embed it again, which costs a model call. The later of the two commits writes the same text's
// vector over the first, matched by content_hash, so the row is processed twice and never
// corrupted; commitEmbeddings logs each such commit (lapsedClaimMessage, embeddedAgainMessage). One
// process alone claims no row again during its own batch. Renewing such a row again brings back
// its insert.
func extendClaim(ctx context.Context, deps Deps, rows []pendingRow) error {
	rows, owed := splitOwed(rows)
	if len(rows) > 0 {
		kinds := make([]string, len(rows))
		ids := make([]string, len(rows))
		hashes := make([]string, len(rows))
		for i, row := range rows {
			kinds[i], ids[i], hashes[i] = row.kind, row.id, row.contentHash
		}
		var heldKinds, heldIDs []string
		err := runWithin(ctx, deps.Store.Pool, transactionWriteBound, func(results pgx.BatchResults) error {
			return results.QueryRow().Scan(&heldKinds, &heldIDs)
		}, extendClaimStatement, kinds, ids, hashes, claimWindow)
		logHeldRows("renew", heldKinds, heldIDs)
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

// extendClaimStatement pushes next_attempt_at claimWindow ($4) past now on each row of
// unnest($1 kinds, $2 ids, $3 content_hashes) that still holds its content_hash and holds no
// vector (extendClaim says why), as commitEmbeddings and retryRows match a row: a row a concurrent
// write already changed is no longer this claim's to protect, and touching it would delay that
// write's own, fresher embeddings_enqueue up to claimWindow, where its new content_hash makes it
// eligible at once. It takes its rows FOR UPDATE SKIP LOCKED and answers, as heldRows does, the
// rows holding no vector that another transaction held, which it wrote nothing to.
const extendClaimStatement = `
	with v as (
		select * from unnest($1::text[], $2::text[], $3::text[]) as v(kind, id, content_hash)
	),
	locked as materialized (
		select e.kind, e.id from v join embeddings e on e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
		where e.embedding is null
		for update of e skip locked
	),
	changed as (
		update embeddings e set next_attempt_at = now() + $4
		from locked l where e.kind = l.kind and e.id = l.id
	)
	select coalesce(array_agg(v.kind order by v.kind, v.id), '{}'), coalesce(array_agg(v.id order by v.kind, v.id), '{}') from v
	where (v.kind, v.id) not in (select kind, id from locked)
	  and exists (select from embeddings e where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash and e.embedding is null)`

// extendOwedClaimStatement pushes next_attempt_at of the owed rows of the issues $1 claimWindow
// ($3) past now, matched by the owed_at their claim read ($2), as the pending rows' renewal is
// matched by content_hash: a version written since moved owed_at and made the row due at once,
// and the renewal leaves it so. It skips a row an open version insert holds, which will move it
// too.
const extendOwedClaimStatement = `
	update embeddings_issue_owed o set next_attempt_at = now() + $3` + owedRowsAsClaimed

// resolve removes committed rows from the set a claimRenewal still protects, matched by (kind,
// id) and whether the row is owed (pendingRow.owed), since an issue's pending row and its owed row
// can both be in one batch: once a row commits (embedded_hash = content_hash), scanPending's own
// predicate no longer selects it, so renewing its claim further touches nothing a concurrent
// scanner could ever reclaim, and would insert the row's new vector into its HNSW indexes again.
// commitEmbeddings resolves each statement's row as the statement commits, so the search over
// committed stays short.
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

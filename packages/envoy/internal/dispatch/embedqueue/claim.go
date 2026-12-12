package embedqueue

import (
	"context"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// callBound is the most one Embed call this queue makes may take, whatever the place:
// embed.Bounded ends the call there through its context. It is Azure's own request timeout
// (azureRequestTimeout, 60 s); Bedrock's SDK sets no bound of its own. Half claimWindow, it leaves
// a call that starts with a fresh claim the other half to end in. The bound runs on the queue's
// clock (Deps.Clock), so a test that wants a call to reach it moves that clock there.
const callBound = 60 * time.Second

// callSlack is how much of its claim a call that runs to callBound must still have when it ends,
// for what runs before the next renewal: the call's unwinding once its context ends, the commit,
// the next group's token reservation (reserveTokens' UPDATE), and a late timer on a loaded host.
const callSlack = 15 * time.Second

// renewClaimInterval is the longest a claimRenewal goes without re-extending its claim on every
// row it still protects (claimRenewal.renew) - during a wait longer than this, a reservation's on
// the token budget (reserveTokens) or the pace's before an Embed call (embedDocuments) -
// comfortably inside claimWindow so a renewal always lands before the claim it is refreshing could
// lapse. A call that could outlive the claim renews it sooner (claimRenewal.renew's need). A
// claim's age is read on the queue's clock (Deps.Clock), so a test that wants a renewal moves that
// clock past the interval rather than waiting it out.
const renewClaimInterval = claimWindow / 2

// claimRenewal re-extends scanPending's claim on every row of the original top-level batch a
// ProcessBatch call is working through - not just whatever subtree bisection is currently in,
// since every row not yet committed or confirmed permanent is still this call's responsibility
// until it returns - each time it falls due (renew), so work slower than claimWindow (a long
// bisection, a single wait on the token budget or the pace, or a call that runs to callBound; see
// renewClaimInterval, reserveTokens' and embedDocuments' own doc comments) never loses its claim
// to a concurrent scanner partway through. Best-effort: a failed renewal is logged and never
// aborts anything, since a row a concurrent scanner reclaims is merely processed twice, not
// corrupted - commitEmbeddings' own content_hash-matched update already makes a doubly-claimed
// row safe, just not free. A nil *claimRenewal (a caller with no claim to protect, such as a test
// exercising reserveTokens alone) is a safe no-op. last is when the claim was last made or
// renewed, read before the statement that made it, so the claim never reads younger than it is;
// clock is the one last and the claim's age are read on, the queue's (Deps.Clock). extend makes
// each renewal: extendClaim on the store of the Deps newClaimRenewal was given, or, in a test on a
// synctest fake clock, where no Postgres statement may run (duty.ExclusiveFunc says why), a record
// of the renewal.
type claimRenewal struct {
	rows   []pendingRow
	clock  clock.Clock
	last   time.Time
	extend func(ctx context.Context, rows []pendingRow) error
}

// newClaimRenewal renews deps' claim on rows, made at claimed: read before the statement that
// made the claim (ProcessBatch's scanPending), so the claim never reads younger than it is.
// claimed is a moment on deps' clock (Deps.Clock), on which the renewal reads the claim's age.
func newClaimRenewal(deps Deps, rows []pendingRow, claimed time.Time) *claimRenewal {
	return &claimRenewal{rows: rows, clock: deps.clock(), last: claimed, extend: func(ctx context.Context, rows []pendingRow) error {
		return extendClaim(ctx, deps, rows)
	}}
}

// renew renews c's claim once it falls due (due). need is the most the step about to start may
// take: an Embed call's callBound plus callSlack (embedDocuments), so however late after the last
// renewal a call starts, it ends with its claim no older than claimWindow less callSlack; 0 at a
// slice of a wait (waitOutDebt), which ends when the claim next falls due. The renewal's moment
// is read on c's clock.
func (c *claimRenewal) renew(ctx context.Context, need time.Duration) {
	if c == nil || ctx.Err() != nil || c.due(need) > 0 {
		return
	}
	c.last = c.clock.Now()
	if err := c.extend(ctx, c.rows); err != nil {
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

// extendClaim pushes next_attempt_at of each of rows claimWindow past now, keeping scanPending's
// claim on them, in the rows of deps.Set (extendClaimStatement).
func extendClaim(ctx context.Context, deps Deps, rows []pendingRow) error {
	kinds := make([]string, len(rows))
	ids := make([]string, len(rows))
	hashes := make([]string, len(rows))
	for i, row := range rows {
		kinds[i], ids[i], hashes[i] = row.kind, row.id, row.contentHash
	}
	// content_hash-matched, exactly as commitEmbeddings and retryRows both are: a row a
	// concurrent write already changed is no longer this claim's to protect, and touching it
	// anyway would delay that write's own, fresher embeddings_enqueue up to claimWindow for no
	// reason - the row's new content_hash makes it eligible again immediately otherwise.
	_, err := deps.Store.Pool.Exec(ctx, extendClaimStatement(deps.Set), kinds, ids, hashes, claimWindow)
	return err
}

// extendClaimStatement is extendClaim's statement over set's rows, which takes the rows' kinds, ids
// and hashes as $1 to $3 and claimWindow as $4: main's for the embeddings store's set, and for a
// set of the new store the same extend of its rows of embedding_set_rows.
func extendClaimStatement(set vectorsets.Set) string {
	if set.Store != vectorsets.EmbeddingsStore {
		return `
		update embedding_set_rows e set next_attempt_at = now() + $4
		from unnest($1::text[], $2::text[], $3::text[]) as v(kind, id, content_hash)
		where e.set_id = ` + setID(set) + ` and e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash`
	}
	return `
		update embeddings e set next_attempt_at = now() + $4
		from unnest($1::text[], $2::text[], $3::text[]) as v(kind, id, content_hash)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
	`
}

// resolve removes committed rows from the set a claimRenewal still protects: once a row commits
// (embedded_hash = content_hash), scanPending's own predicate no longer selects it, so renewing
// its claim further touches nothing a concurrent scanner could ever reclaim.
func (c *claimRenewal) resolve(committed []pendingRow) {
	if c == nil || len(committed) == 0 {
		return
	}
	c.rows = excludingRows(c.rows, committed)
}

// excludingRows returns rows with every row also present in exclude removed, matched by (kind,
// id) - embedRows' own way of turning commitEmbeddings' rows/permanent pair into the set that
// actually committed, for claimRenewal.resolve. A fresh slice, never c.rows[:0] or rows itself
// filtered in place: c.rows is the original top-level batch, which bisectSplit's own recursion is
// still actively slicing into (rows[:mid], rows[mid:]) elsewhere in the same call tree -
// overwriting its backing array in place would corrupt whatever sibling subtree is reading from
// it concurrently with this call.
func excludingRows(rows, exclude []pendingRow) []pendingRow {
	if len(exclude) == 0 {
		return rows
	}
	skip := make(map[string]struct{}, len(exclude))
	for _, row := range exclude {
		skip[row.kind+"\x00"+row.id] = struct{}{}
	}
	kept := make([]pendingRow, 0, len(rows))
	for _, row := range rows {
		if _, ok := skip[row.kind+"\x00"+row.id]; !ok {
			kept = append(kept, row)
		}
	}
	return kept
}

// reserveBackgroundTokens estimates texts' tokens (embed.EstimateTokens) and reserves them
// against the embedder's BackgroundTokensPerMinute in the shared, database-backed budget of its
// identity (reserveTokens), waiting out whatever debt that reservation leaves - renewing renewal's
// claim during a wait longer than renewClaimInterval, not only before or after it. embedRows' own
// per-group reservations call reserveTokens directly with chunkForBudget's already-computed token
// total instead of this helper, so the one-off embedCanary probes (confirmSoloFailure's, and the
// coverage pass's proveEmbedder) are its only callers. Best-effort: a reservation that fails to
// read or write (a transient database error) is logged and never blocks or fails the call -
// embed.RateLimitedEmbedder's own in-process, reactive AIMD backoff is the backstop if this
// proactive ceiling is ever skipped or under-estimates a call.
func reserveBackgroundTokens(ctx context.Context, deps Deps, texts []string, renewal *claimRenewal) {
	reserveTokens(ctx, deps, deps.Embedder.Identity(), embed.EstimateTokens(texts), deps.Embedder.Limits().BackgroundTokensPerMinute, renewal)
}

// sharedTokensStatement draws $1 tokens from embeddings_rate_limit's one row (migration 0078),
// refilled at $2 a minute and capped at $2, and answers what it leaves: main's statement, word for
// word. The row has no key and the statement no where, as the build before this one updates it.
const sharedTokensStatement = `
		update embeddings_rate_limit
		set tokens_available = least($2::double precision, tokens_available + extract(epoch from now() - last_refill_at) * ($2::double precision / 60.0)) - $1::double precision,
		    last_refill_at = now()
		returning tokens_available
	`

// identityTokensStatement is sharedTokensStatement over the row of embedding_rate_limits for the
// identity $3, made full, at $2 tokens less the $1 drawn, the first time the identity reserves.
const identityTokensStatement = `
		insert into embedding_rate_limits as r (identity, tokens_available)
		values ($3, $2::double precision - $1::double precision)
		on conflict (identity) do update
		set tokens_available = least($2::double precision, r.tokens_available + extract(epoch from now() - r.last_refill_at) * ($2::double precision / 60.0)) - $1::double precision,
		    last_refill_at = now()
		returning tokens_available`

// embeddingsStoreIdentity answers whether the identity $1 is the embeddings store's,
// embedder_active's (migration 20261101030538).
const embeddingsStoreIdentity = `select exists (select 1 from embedder_active where identity = $1)`

// reserveTokens draws tokens from identity's token bucket, refilling it continuously at
// ceilingPerMinute/60 tokens per second and capping it at ceilingPerMinute (one statement does
// both: a plain token bucket), then waits out whatever negative balance - debt - that reservation
// leaves before returning, so the caller's real model-service call never races ahead of the budget
// it just drew down. The bucket is in the database, not in-process memory, because a place's quota
// belongs to the whole account or deployment, not to one caller: every envoy-dispatch process's
// background work under one identity draws from the same bucket, and
// embed.RateLimitedEmbedder's in-process, reactive pacing alone cannot keep a live search request
// in one process safe from throttling another process's background work causes.
// ceilingPerMinute is the configured place's BackgroundTokensPerMinute (two thirds of its quota,
// the rest left to live queries) in estimated tokens (embed.EstimateTokens counts 4 characters a
// token), not what the model service counts. The cap and the refill together can release about
// twice the ceiling in one minute, so a minute can pass the quota even when the estimate is exact:
// through LEGION-549's Bedrock backfill (2026-10-11, 72 minutes, 15,117 rows) Bedrock counted about
// 7% more input tokens than the estimate, about 220,600 a minute against a 300,000 quota with 8
// minutes above it (peak 431,590), and throttled none of it. Dense text (hex, CJK) costs about
// 3.5x the estimate and more on Azure (EstimateTokens' comment), so background work on it can pass
// the deployment's quota; the 429s that follow are throttles, which the queue retries without
// counting them against any row. That is accepted.
//
// An identity names one deployment (embed.Embedder.Identity), so a bucket per identity is a bucket
// per deployment (RC6 of dispatch://INFRA-5538): the passes of two sets on one deployment, the
// current set's and a next set's at another text version or size, share one bucket and together
// keep inside the background share, and two deployments keep a bucket each. The embeddings store's
// identity, embedder_active's, draws from embeddings_rate_limit's one row as on main
// (sharedTokensStatement), so it shares that row with the build before this one; every other
// identity draws from its own row of embedding_rate_limits (identityTokensStatement). A queue of
// the embeddings store's set reserves only while its identity is the active one (embedderActive),
// so it draws from that row with no read; a queue of a set of the new store reads embedder_active
// first (embeddingsStoreIdentity), so a next set on the deployment of the embeddings store's set
// draws from the row that set's queue draws from.
//
// Two processes may reserve with different ceilings: two builds whose places set different
// limits, during the release that changes them. Each statement refills at most its own ceiling's
// rate and caps at its own ceiling, so the bucket never refills faster than the larger ceiling, and
// each process waits out its debt at its own rate, never faster than the larger one: together they
// take no more than one process with the larger ceiling would, the larger ceiling a minute once
// the bucket is in debt. Only a process whose embedder's identity is active reserves from the
// embeddings store's set's queue at all (ProcessBatch, Cover); a set of the new store's queue
// reserves in every process configured with the set.
//
// chunkForBudget already keeps one reservation's own tokens at or under ceilingPerMinute, but the
// wait can still run past renewClaimInterval when other debt was already on the bucket (another
// process's, or this one's own earlier groups) - waitOutDebt renews the claim each time it falls
// due during the wait, not only before or after it, so a claim never lapses mid-wait;
// renewal.renew is a safe no-op on nil (a caller with no claim to protect, such as a test
// exercising the budget alone). ceilingPerMinute is a parameter rather than read from deps here so
// a test can reserve against a ceiling of its own. The wait runs on the queue's clock
// (Deps.Clock), where a test reads it as the deadline it arms rather than waiting it out.
func reserveTokens(ctx context.Context, deps Deps, identity string, tokens, ceilingPerMinute int, renewal *claimRenewal) {
	shared := deps.Set.Store == vectorsets.EmbeddingsStore
	if !shared {
		if err := deps.Store.Pool.QueryRow(ctx, embeddingsStoreIdentity, identity).Scan(&shared); err != nil {
			slog.Error("dispatch embedqueue: background token-budget reservation failed: read the embeddings store's identity", "error", err)
			return
		}
	}
	statement, args := sharedTokensStatement, []any{float64(tokens), float64(ceilingPerMinute)}
	if !shared {
		statement, args = identityTokensStatement, append(args, identity)
	}
	var available float64
	if err := deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&available); err != nil {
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

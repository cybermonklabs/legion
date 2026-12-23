package embedqueue

import (
	"context"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

const callBound = 60 * time.Second

const callSlack = 15 * time.Second

const renewClaimInterval = claimWindow / 2

type claimRenewal struct {
	rows   []pendingRow
	clock  clock.Clock
	last   time.Time
	extend func(ctx context.Context, rows []pendingRow) error
}

func newClaimRenewal(deps Deps, rows []pendingRow, claimed time.Time) *claimRenewal {
	return &claimRenewal{rows: rows, clock: deps.clock(), last: claimed, extend: func(ctx context.Context, rows []pendingRow) error {
		return extendClaim(ctx, deps, rows)
	}}
}

func (c *claimRenewal) renew(ctx context.Context, need time.Duration) {
	if c == nil || ctx.Err() != nil || c.due(need) > 0 {
		return
	}
	c.last = c.clock.Now()
	if err := c.extend(ctx, c.rows); err != nil {
		slog.Error("dispatch embedqueue: claim renewal failed", "error", err)
	}
}

func (c *claimRenewal) due(need time.Duration) time.Duration {
	if c == nil {
		return math.MaxInt64
	}
	return max(min(claimWindow-need, renewClaimInterval)-c.clock.Now().Sub(c.last), 0)
}

func extendClaim(ctx context.Context, deps Deps, rows []pendingRow) error {
	kinds := make([]string, len(rows))
	ids := make([]string, len(rows))
	hashes := make([]string, len(rows))
	for i, row := range rows {
		kinds[i], ids[i], hashes[i] = row.kind, row.id, row.contentHash
	}
	_, err := deps.Store.Pool.Exec(ctx, `
		update embeddings e set next_attempt_at = now() + $4
		from unnest($1::text[], $2::text[], $3::text[]) as v(kind, id, content_hash)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
	`, kinds, ids, hashes, claimWindow)
	return err
}

func (c *claimRenewal) resolve(committed []pendingRow) {
	if c == nil || len(committed) == 0 {
		return
	}
	c.rows = excludingRows(c.rows, committed)
}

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

func reserveBackgroundTokens(ctx context.Context, deps Deps, texts []string, renewal *claimRenewal) {
	reserveTokens(ctx, deps, embed.EstimateTokens(texts), deps.Embedder.Limits().BackgroundTokensPerMinute, renewal)
}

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

func waitOutDebt(ctx context.Context, c clock.Clock, wait time.Duration, renewal *claimRenewal) {
	end := c.Now().Add(wait)
	for end.Sub(c.Now()) > 0 && ctx.Err() == nil {
		renewal.renew(ctx, 0)
		if c.Sleep(ctx, min(end.Sub(c.Now()), renewal.due(0))) != nil {
			return
		}
	}
}

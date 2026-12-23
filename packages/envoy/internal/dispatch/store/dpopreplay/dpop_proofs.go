// Package dpopreplay holds DPoPProofs, Dispatch's record of the DPoP proofs a request has spent.
package dpopreplay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const jtiRetentionMargin = time.Minute

const proofSpendTimeout = 2 * time.Second

// DPoPProofs is Dispatch's rfc9449.DPoPReplayStorage: the record of every RFC 9449 proof a
// request has already spent, so a captured proof replayed inside its acceptance window is refused
// (migration 0150). internal/ciphertoken hands it to the library's resource check, and nothing
// else writes the table.
type DPoPProofs struct {
	pool    *store.Pool
	judgeAt *time.Time
}

// NewDPoPProofs is the replay store on pool.
func NewDPoPProofs(pool *store.Pool) *DPoPProofs { return &DPoPProofs{pool: pool} }

// CheckAndSetDPoPProofUsed records a proof as used until exp plus jtiRetentionMargin, keyed on its
// jti and normalized target URI (htu), and reports whether it already was. The insert, or the
// takeover of an expired record of the same key, is one statement, so two requests presenting one
// proof at the same moment cannot both see it unused. jkt, nonce and htm are left out of the key:
// widening it only ever admits presentations that are no replay, and this store serves one
// resource server whose proofs all carry an 'ath' the library has already checked, so the narrow
// key the interface requires is the key. Sweep deletes expired records.
//
// The statement runs under proofSpendTimeout on the primary pool, so a store that does not answer
// is an error within that bound, never a request held open behind it.
func (d *DPoPProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, exp time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, proofSpendTimeout)
	defer cancel()
	var recorded bool
	err := d.pool.QueryRow(ctx, `insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
		on conflict (jti, htu) do update set expires_at = excluded.expires_at
		where dpop_proofs.expires_at <= coalesce($4::timestamptz, now())
		returning true`, jti, htu, exp.Add(jtiRetentionMargin), d.judgeAt).Scan(&recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("record DPoP proof: %w", err)
	}
	return false, nil
}

// Sweep deletes every record whose proof can no longer be presented, on the expiry index, and
// answers how many it deleted. A record lives for the proof's acceptance window and a minute, so
// what one pass finds is the proofs of the last few minutes rather than a day's worth; the
// maintenance pass runs it beside the idempotency-key sweep (api.RunMaintenanceSweep).
func (d *DPoPProofs) Sweep(ctx context.Context) (int64, error) {
	tag, err := d.pool.Exec(ctx, `delete from dpop_proofs where expires_at <= coalesce($1::timestamptz, now())`, d.judgeAt)
	if err != nil {
		return 0, fmt.Errorf("sweep DPoP proofs: %w", err)
	}
	return tag.RowsAffected(), nil
}

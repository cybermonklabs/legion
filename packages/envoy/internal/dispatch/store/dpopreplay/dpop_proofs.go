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

// jtiRetentionMargin is how long past a DPoP proof's acceptance window its record is kept. The
// window's end is dated on the clock of whoever checked the proof, and a deployment compares it
// with this database's clock (a test of this package may name the instant each statement judges
// at instead, judgeAt), so the margin covers the skew between the two; it is the broker's own
// margin for the same record (internal/cipher/oauthstore).
const jtiRetentionMargin = time.Minute

// proofSpendTimeout bounds the spend's one statement (CheckAndSetDPoPProofUsed). A primary that
// does not answer, or a row lock the statement queues on, then refuses the request within it
// rather than holding it for as long as the request's own context lives, and the caller is told
// 503 PROOF_STORE_UNAVAILABLE (the api package's brokerTokenActor), which asks it to come back.
// A spend is one single-row insert on the primary, so two seconds is far above its round trip.
// The dispatch command's CI result call reserves this bound beside the broker's wait
// (DISPATCH_PROOF_SPEND_WAIT_MS in packages/envoy-client's job-result.ts), and a test there holds
// its copy to this line.
const proofSpendTimeout = 2 * time.Second

// DPoPProofs is Dispatch's rfc9449.DPoPReplayStorage: the record of every RFC 9449 proof a
// request has already spent, so a captured proof replayed inside its acceptance window is refused
// (migration 0150). internal/ciphertoken hands it to the library's resource check, and nothing
// else writes the table.
type DPoPProofs struct {
	pool *store.Pool
	// judgeAt is the instant CheckAndSetDPoPProofUsed and Sweep judge a record's end at. Nil, as
	// NewDPoPProofs leaves it and every deployment runs, is the database's clock (now()); a test
	// of this package names one to judge a record 1 s before and 1 s after its end, on no clock
	// that moves while the test runs.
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

// Sweep deletes every record whose proof can no longer be presented, on the expiry index, in
// batches of at most 1,000, each committed on its own, and answers how many it deleted. It stops
// on a short batch or when stop reports that the maintenance pass can start no more work. A record
// lives for the proof's acceptance window and a minute, so what one pass finds is the proofs of
// the last few minutes rather than a day's worth; the maintenance pass runs it beside the
// idempotency-key sweep (api.RunMaintenanceSweep).
func (d *DPoPProofs) Sweep(ctx context.Context, stop func() bool) (int64, error) {
	const batch = 1000
	var deleted int64
	for !stop() {
		tag, err := d.pool.Exec(ctx, `delete from dpop_proofs where ctid in (
			select ctid from dpop_proofs where expires_at <= coalesce($2::timestamptz, now()) limit $1
		)`, batch, d.judgeAt)
		if err != nil {
			return deleted, fmt.Errorf("sweep DPoP proofs: %w", err)
		}
		rows := tag.RowsAffected()
		deleted += rows
		if rows < batch {
			break
		}
	}
	return deleted, nil
}

package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// jtiRetentionMargin is how long past a DPoP proof's acceptance window its record is kept. The
// window's end is dated on the clock of whoever checked the proof and compared with this
// database's, so the margin covers the skew between the two; it is the broker's own margin for
// the same record (internal/cipher/oauthstore).
const jtiRetentionMargin = time.Minute

// DPoPProofs is Dispatch's rfc9449.DPoPReplayStorage: the record of every RFC 9449 proof a
// request has already spent, so a captured proof replayed inside its acceptance window is refused
// (migration 0150). internal/ciphertoken hands it to the library's resource check, and nothing
// else writes the table.
type DPoPProofs struct {
	pool *Pool
}

// NewDPoPProofs is the replay store on pool.
func NewDPoPProofs(pool *Pool) *DPoPProofs { return &DPoPProofs{pool: pool} }

// CheckAndSetDPoPProofUsed records a proof as used until exp plus jtiRetentionMargin, keyed on its
// jti and normalized target URI (htu), and reports whether it already was. The insert, or the
// takeover of an expired record of the same key, is one statement, so two requests presenting one
// proof at the same moment cannot both see it unused. jkt, nonce and htm are left out of the key:
// widening it only ever admits presentations that are no replay, and this store serves one
// resource server whose proofs all carry an 'ath' the library has already checked, so the narrow
// key the interface requires is the key. Sweep deletes expired records.
func (d *DPoPProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, exp time.Time) (bool, error) {
	var recorded bool
	err := d.pool.QueryRow(ctx, `insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
		on conflict (jti, htu) do update set expires_at = excluded.expires_at
		where dpop_proofs.expires_at <= now()
		returning true`, jti, htu, exp.Add(jtiRetentionMargin)).Scan(&recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("record DPoP proof: %w", err)
	}
	return false, nil
}

// Sweep deletes expired proof records in batches of at most 1,000, each committed on its own.
// It returns the number deleted, stopping on a short batch or when stop reports that the
// maintenance pass can start no more work.
func (d *DPoPProofs) Sweep(ctx context.Context, stop func() bool) (int64, error) {
	const batch = 1000
	var deleted int64
	for !stop() {
		tag, err := d.pool.Exec(ctx, `delete from dpop_proofs where ctid in (
			select ctid from dpop_proofs where expires_at <= now() limit $1
		)`, batch)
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

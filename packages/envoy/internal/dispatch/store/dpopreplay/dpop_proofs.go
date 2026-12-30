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

type DPoPProofs struct {
	pool    *store.Pool
	arm     waitArm
	judgeAt *time.Time
}

type waitArm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)

func NewDPoPProofs(pool *store.Pool) *DPoPProofs {
	return &DPoPProofs{pool: pool, arm: context.WithTimeout}
}

// WithWaitArm ends each spend where arm says, in place of its own bound. A test that is not about the
// bound gives it testwait.BoundArm, since a slow machine takes longer than that over a spend.
func (d *DPoPProofs) WithWaitArm(arm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)) *DPoPProofs {
	d.arm = arm
	return d
}

func (d *DPoPProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, exp time.Time) (bool, error) {
	ctx, cancel := d.arm(ctx, proofSpendTimeout)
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

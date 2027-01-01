package dpopreplay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const jtiRetentionMargin = time.Minute

const proofSpendTimeout = 2 * time.Second

type WaitArm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)

type DPoPProofs struct {
	pool         *store.Pool
	spendTimeout time.Duration
	judgeAt      *time.Time
	arm          WaitArm
}

func NewDPoPProofs(pool *store.Pool) *DPoPProofs {
	return &DPoPProofs{pool: pool, spendTimeout: proofSpendTimeout}
}

// NewArmedDPoPProofs ends each spend at its arm in place of proofSpendTimeout. The arm is for a
// test that spends proofs on its own database and does not measure that bound (testwait.BoundArm,
// or the moment DISPATCH_TEST_BROKER_TOKEN_GIVE_UP names to a Dispatch process a test starts), so a
// slow machine is not answered PROOF_STORE_UNAVAILABLE as a store that does not answer would be. A
// nil arm keeps the bound, as NewDPoPProofs does.
func NewArmedDPoPProofs(pool *store.Pool, arm WaitArm) *DPoPProofs {
	return &DPoPProofs{pool: pool, spendTimeout: proofSpendTimeout, arm: arm}
}

// SpendStatement is the statement each spend runs, as pg_stat_activity shows it, so a test that
// holds the proof table can find the session that waits for it (storetest.WaitForStatementBehind).
const SpendStatement = `insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
		on conflict (jti, htu) do update set expires_at = excluded.expires_at
		where dpop_proofs.expires_at <= coalesce($4::timestamptz, now())
		returning true`

func (d *DPoPProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, _, _, _, htu string, exp time.Time) (bool, error) {
	var cancel context.CancelFunc
	if d.arm != nil {
		ctx, cancel = d.arm(ctx, d.spendTimeout)
	} else {
		ctx, cancel = context.WithTimeout(ctx, d.spendTimeout)
	}
	defer cancel()
	var recorded bool
	err := d.pool.QueryRow(store.AsideFromRequest(ctx), SpendStatement, jti, htu, exp.Add(jtiRetentionMargin), d.judgeAt).Scan(&recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if errors.Is(err, context.DeadlineExceeded) && !pgconn.Timeout(err) {
		err = &connwait.RefusedError{}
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

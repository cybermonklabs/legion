package dpopreplay

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

type DPoPProofs struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *DPoPProofs { return &DPoPProofs{pool: pool} }

func (d *DPoPProofs) CheckAndSetDPoPProofUsed(ctx context.Context, jti, htu string, expires, judgeAt any) (bool, error) {
	var recorded bool
	err := d.pool.QueryRow(ctx, `insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
		on conflict (jti, htu) do update set expires_at = excluded.expires_at
		where dpop_proofs.expires_at <= coalesce($4::timestamptz, now())
		returning true`, jti, htu, expires, judgeAt).Scan(&recorded)
	return recorded, err
}

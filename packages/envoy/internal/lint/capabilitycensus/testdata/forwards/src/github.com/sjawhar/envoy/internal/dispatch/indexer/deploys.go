package indexer

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const deployColumns = `id, generation`

// Deploy is a row of deployColumns.
type Deploy struct {
	ID         int64
	Generation *int64
}

func scanDeploy(row pgx.Row, extra ...any) (Deploy, error) {
	var deploy Deploy
	if err := row.Scan(append([]any{&deploy.ID, &deploy.Generation}, extra...)...); err != nil {
		return Deploy{}, err
	}
	return deploy, nil
}

// RecordDeploy answers the deploy of generation where one is stored, and otherwise inserts it: the
// first read's not-found is answered by a case of a switch with no tag, inside an if, as the
// server's delivery.RecordDeploy answers it.
func RecordDeploy(ctx context.Context, pool *pgxpool.Pool, deploy Deploy) (Deploy, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return Deploy{}, err
	}
	defer tx.Rollback(ctx)
	if deploy.Generation != nil {
		recorded, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys
			where generation = $1`, *deploy.Generation))
		switch {
		case err == nil:
			return recorded, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return Deploy{}, err
		}
	}
	deploy, err = scanDeploy(tx.QueryRow(ctx, `insert into deploys (generation) values ($1) returning `+deployColumns, deploy.Generation))
	if err != nil {
		return Deploy{}, err
	}
	return deploy, tx.Commit(ctx)
}

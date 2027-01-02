package verification

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Published is the one rule of whether the writer's Dispatch verification run is posted at a head
// of repo (the SQL function verification_published). It answers the conclusion and the decision
// revision of the confirmed run there, and posted true only where the run is of the GitHub App that
// the writer's recorded scope names, repo is in that scope, and no issue that owns a pull request
// open at that head holds an owed mark, due or in its backoff: no writer keeps a run outside its
// scope, and a mark says that the issue's inputs moved, so the run's basis may have moved too.
// Where no confirmed run stands at the head it answers "", 0 and false.
func Published(ctx context.Context, q store.Queryer, repo, head string) (conclusion string, revision int64, posted bool, err error) {
	err = q.QueryRow(ctx, `select conclusion, revision, posted from verification_published($1, $2)`, repo, head).
		Scan(&conclusion, &revision, &posted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, fmt.Errorf("read the Dispatch verification run at %s %s: %w", repo, head, err)
	}
	return conclusion, revision, posted, nil
}

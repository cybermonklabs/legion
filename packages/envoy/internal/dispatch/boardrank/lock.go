package boardrank

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func Lock(ctx context.Context, tx pgx.Tx, projects ...string) error {
	if err := store.LockAdvisoriesOnlyTried(ctx, tx, `hashtext('issue-rank:' || $1)`, projects); err != nil {
		return fmt.Errorf("lock the board ranks of projects %s: %w", strings.Join(projects, ", "), err)
	}
	return nil
}

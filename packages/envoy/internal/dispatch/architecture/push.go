package architecture

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const pushHandedOverMessage = "dispatch architecture: a push delivery reached the importer again; the importer took it before, so it marks and imports nothing for it"

const markDueTimeout = 5 * time.Second

// Pushed marks each enabled source on repo at branch as owed a read, then wakes this process's
// reads. It answers only once the marks are written. claim, when not nil, runs first in the
// transaction that writes the marks: a claim that answers false (the push's delivery was handed
// over before) leaves the marks unwritten, so a delivery the intake receives again reads GitHub
// only once.
func (i *Importer) Pushed(ctx context.Context, repo, branch string, claim func(context.Context, pgx.Tx) (bool, error)) error {
	if !i.HasApp() {
		return nil
	}
	marked, claimed, err := i.markDue(ctx, repo, branch, claim)
	if err != nil {
		return err
	}
	if !claimed {
		slog.Info(pushHandedOverMessage, "repo", githubapp.ShownBody(repo), "branch", githubapp.ShownBody(branch))
		return nil
	}
	if marked > 0 {
		i.Wake()
	}
	return nil
}

func (i *Importer) markDue(ctx context.Context, repo, branch string, claim func(context.Context, pgx.Tx) (bool, error)) (int64, bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), markDueTimeout)
	defer cancel()
	var marked int64
	claimed := true
	err := i.inTransaction(ctx, func(tx pgx.Tx) error {
		if claim != nil {
			var err error
			if claimed, err = claim(ctx, tx); err != nil || !claimed {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `
			update architecture_sources set read_owed_at = coalesce(read_owed_at, now()), read_marks = read_marks + 1
			where enabled and lower(repo) = lower($1) and branch = $2
		`, repo, branch)
		marked = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, false, fmt.Errorf("mark the architecture sources on %s at branch %s for the next import: %w",
			githubapp.ShownBody(repo), githubapp.ShownBody(branch), err)
	}
	return marked, claimed, nil
}

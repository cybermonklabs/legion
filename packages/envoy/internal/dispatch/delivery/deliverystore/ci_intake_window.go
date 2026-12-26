package deliverystore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var openPullRequestsAtHead = store.NewStatement("delivery.openPullRequestsAtHead", `
	select number from pull_request_heads where lower(repo) = lower($1) and head_sha = $2 and state = 'open' order by number`, store.Read)
var heldWindowRuns = store.NewStatement("delivery.heldWindowRuns", `
	select coalesce(settlement->'check_runs', '[]'::jsonb) from pull_request_event_window_checks
	where repo = $1 and number = $2 and head_sha = $3`, store.Read)

// OpenPullRequestsAtHead lists the open pull requests at a head in number order.
func OpenPullRequestsAtHead(ctx context.Context, db any, repo, sha string) ([]int, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, openPullRequestsAtHead, repo, sha)
	if err != nil {
		return nil, fmt.Errorf("read the open pull requests of %s at %s: %w", repo, sha, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// HeldWindowRun reads the stored window check with the requested name.
func HeldWindowRun(ctx context.Context, db any, repo string, number int, sha, name string) (cievents.RunRef, bool, error) {
	var raw []byte
	err := store.RunOn(db).QueryRowStatement(ctx, heldWindowRuns, repo, number, sha).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return cievents.RunRef{}, false, nil
	}
	if err != nil {
		return cievents.RunRef{}, false, err
	}
	var runs []cievents.RunRef
	if err := json.Unmarshal(raw, &runs); err != nil {
		return cievents.RunRef{}, false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, sha, err)
	}
	i := slices.IndexFunc(runs, func(run cievents.RunRef) bool { return run.Name == name })
	if i < 0 {
		return cievents.RunRef{}, false, nil
	}
	return runs[i], true, nil
}

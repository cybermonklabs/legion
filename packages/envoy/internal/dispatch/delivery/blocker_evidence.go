package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A closed pull request can rule out a past window, and a link can do so before Dispatch has its head.
const blockerEvidencePulls = `
	select distinct on (lower(repo), number) repo, number
	from (
		select h.repo, h.number, false as via_link
		from pull_request_heads h
		where h.issue_key = $1 and ` + HeadWinsItsSpellings + `
		union all
		select link.repo, link.number, true
		from (` + pullRequestLinksQuery + `) link
	) pulls
	order by lower(repo), number, via_link`

// BlockerEvidencePulls returns every attributed or explicitly linked pull request once.
func (a *Attributor) BlockerEvidencePulls(ctx context.Context, q store.Queryer, issueKey string) ([]PullRequestKey, error) {
	rows, err := q.Query(ctx, blockerEvidencePulls, issueKey)
	if err != nil {
		return nil, fmt.Errorf("read the blocker pull requests of %s: %w", issueKey, err)
	}
	pulls, err := pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey])
	if err != nil {
		return nil, fmt.Errorf("read the blocker pull requests of %s: %w", issueKey, err)
	}
	return pulls, nil
}

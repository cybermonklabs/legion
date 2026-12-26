package deliverystore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const storedIssueLinkURLs = `select url from issue_external_links where issue_key = $1`
const pullRequestLinksBegin = `
	select parsed.url, lower(parsed.part[1] || '/' || parsed.part[2]) as repo, parsed.part[3]::int as number
	from (
		select l.url, regexp_match(l.url, '` + refs.PullRequestURLPattern + `') as part
		from (`
const pullRequestLinksEnd = `) l
	) parsed
	where parsed.part is not null and parsed.part[2] not in ('.', '..')`
const pullRequestLinksQuery = pullRequestLinksBegin + storedIssueLinkURLs + pullRequestLinksEnd
const linkedHeadJoin = `join pull_request_heads h on lower(h.repo) = lower(l.repo) and h.number = l.number`
const linkedPullRequestTerms = `subjects as (select $1::text as key), ` + refs.IssueRepoTerms + `,
	linked_pulls as materialized (
		select link.repo as repo, link.number, link.url
		from (` + pullRequestLinksQuery + `) link
		join issues i on i.key = $1 ` + refs.IssueRepoJoin + `
		where not coalesce(not ` + refs.IssueRepoTooDeep + ` and lower(` + refs.IssueRepoResolved + `) = lower(link.repo), false)
	)`
const proposedLinkedPullsTerm = `linked_pulls as materialized (
	select link.repo as repo, link.number, link.url
	from (` + pullRequestLinksBegin + `
		` + storedIssueLinkURLs + ` and not $3::boolean
		union all
		select unnest($4::text[]) where $3::boolean` + pullRequestLinksEnd + `) link
	where link.repo is distinct from lower($2::text)
)`

var linkedPullRequestsStatement = store.NewStatement("delivery.linkedPullRequests", `with recursive `+linkedPullRequestTerms+`
	select repo, number from linked_pulls order by url`, store.Read)
var sharedPullRequestHeadRepoStatement = store.NewStatement("delivery.sharedPullRequestHeadRepo", `
	with attributed as (with recursive `+linkedPullRequestTerms+",\n\t"+storedHeadsRelation+"\n"+HeadsAttributedQuery+`)
	select repo from attributed h
	where (h.head_sha = $2 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $2
	)) and (h.head_sha = $3 or exists (
		select from pull_request_former_heads f
		where lower(f.repo) = lower(coalesce(nullif(h.pull_repo, ''), h.repo))
		  and f.number = h.number and f.head_sha = $3
	))
	order by repo, number
	limit 1`, store.Read)
var headAttributedStatement = store.NewStatement("delivery.headAttributed", `with recursive `+linkedPullRequestTerms+`
	select exists (
		select 1 from pull_request_heads
		where issue_key = $1 and head_sha = $2 and state in ('open', 'merged')
	) or exists (
		select 1 from linked_pulls l
		`+linkedHeadJoin+`
		where h.head_sha = $2 and h.state in ('open', 'merged')
	)`, store.Read)
var blockerEvidencePullsStatement = store.NewStatement("delivery.blockerEvidencePulls", `
	select distinct on (lower(repo), number) repo, number
	from (
		select h.repo, h.number, false as via_link
		from pull_request_heads h
		where h.issue_key = $1 and `+HeadWinsItsSpellings+`
		union all
		select link.repo, link.number, true
		from (`+pullRequestLinksQuery+`) link
	) pulls
	order by lower(repo), number, via_link`, store.Read)

// LinkedPullRequests reads explicitly linked pull requests outside the issue's repository.
func LinkedPullRequests(ctx context.Context, db any, issue string) ([]deliverydata.PullRequestKey, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.PullRequestKey, error) {
		rows, err := linkedPullRequestsStatement.Query(ctx, tx, issue)
		if err != nil {
			return nil, fmt.Errorf("read the pull requests %s links: %w", issue, err)
		}
		pulls, err := pgx.CollectRows(rows, scanPullRequestKey)
		if err != nil {
			return nil, fmt.Errorf("read the pull requests %s links: %w", issue, err)
		}
		return pulls, nil
	})
}

// SharedPullRequestHeadRepo finds an attributed pull request that has held both commits.
func SharedPullRequestHeadRepo(ctx context.Context, db any, issue, from, to string) (string, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (string, error) {
		var repo string
		err := sharedPullRequestHeadRepoStatement.QueryRow(ctx, tx, issue, from, to).Scan(&repo)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return repo, err
	})
}

// HeadAttributedTo tests the attributed and explicitly linked head sets together.
func HeadAttributedTo(ctx context.Context, db any, issue, sha string) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var found bool
		if err := headAttributedStatement.QueryRow(ctx, tx, issue, sha).Scan(&found); err != nil {
			return false, fmt.Errorf("read the pull request heads of %s at %s: %w", issue, sha, err)
		}
		return found, nil
	})
}

// BlockerEvidencePulls returns each attributed or explicitly linked pull request once.
func BlockerEvidencePulls(ctx context.Context, db any, issue string) ([]deliverydata.PullRequestKey, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.PullRequestKey, error) {
		rows, err := blockerEvidencePullsStatement.Query(ctx, tx, issue)
		if err != nil {
			return nil, fmt.Errorf("read the blocker pull requests of %s: %w", issue, err)
		}
		pulls, err := pgx.CollectRows(rows, scanPullRequestKey)
		if err != nil {
			return nil, fmt.Errorf("read the blocker pull requests of %s: %w", issue, err)
		}
		return pulls, nil
	})
}

func scanPullRequestKey(row pgx.CollectableRow) (deliverydata.PullRequestKey, error) {
	var pull deliverydata.PullRequestKey
	err := row.Scan(&pull.Repo, &pull.Number)
	return pull, err
}

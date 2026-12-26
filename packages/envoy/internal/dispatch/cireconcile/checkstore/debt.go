// Package checkstore owns the checks module's persistence operations.
package checkstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var owePullRequest = store.NewStatement("checks.owePullRequest", `select check_states_owe_pull_request($1, $2)`, store.Write)
var oweRecordedPullRequest = store.NewStatement("checks.oweRecordedPullRequest", `
	select check_states_owe_pull_request(owed.repo, owed.number) from (
		select $1::text as repo, $2::integer as number
		union all
		select h.repo, h.number from pull_request_heads h
		where lower(h.read_via) = any(check_states_repo_spellings($1)) and h.number = $2
	) owed`, store.Write)
var oweOpenHeads = store.NewStatement("checks.oweOpenHeads", `
	select check_states_owe(owed.issue_key)
	from (
	  select h.issue_key from pull_request_heads h
	  where h.state = 'open' and h.issue_key is not null
	  union
	  select l.issue_key
	  from (
	    select issue_key, regexp_match(url, '`+refs.PullRequestURLPattern+`') as part
	    from issue_external_links
	  ) l
	  join pull_request_heads h
	    on lower(h.repo) = any(check_states_repo_spellings(lower(l.part[1] || '/' || l.part[2])))
	   and h.number = l.part[3]::integer and h.state = 'open'
	  where l.part is not null and l.part[2] not in ('.', '..')
	) owed
	order by owed.issue_key`, store.Write)

// Debt writes check-state debt, each operation one statement on db as store.RunOn places it.
type Debt struct{}

// PullRequest marks the issues holding the winning open row of the repository's spellings.
func (Debt) PullRequest(ctx context.Context, db any, repo string, number int) error {
	_, err := store.RunOn(db).ExecStatement(ctx, owePullRequest, repo, number)
	return err
}

// RecordedPullRequest marks the recorded pull request and each parent row read through it.
func (Debt) RecordedPullRequest(ctx context.Context, db any, repo string, number int) error {
	_, err := store.RunOn(db).ExecStatement(ctx, oweRecordedPullRequest, repo, number)
	return err
}

// OpenHeads marks each issue holding an open pull request once, in issue-key order.
func (Debt) OpenHeads(ctx context.Context, db any) error {
	_, err := store.RunOn(db).ExecStatement(ctx, oweOpenHeads)
	return err
}

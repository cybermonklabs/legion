package store

import (
	"context"
	"fmt"
)

// CloseInputs names a write that changed an input of the close check, and the issues whose close
// check reads that input:
//   - Projects: each issue of these projects;
//   - Issues: these issues;
//   - Subtrees: these issues and each issue under them, which can take its repository from them;
//   - Artifacts: the issue that holds each of these artifacts;
//   - Repos and Commits, where Repos[i] holds Commits[i]: each issue with a pull request head, a
//     merge commit or a check result at one of the commits;
//   - RepoWide: each issue in one of these repositories, or with a pull request in one;
//   - PullRepos and PullNumbers, where PullRepos[i] holds PullNumbers[i]: each issue that a pull
//     request is attributed to, and each issue whose external links name it;
//   - ResultIssues: each issue whose check holds a result recorded for one of these issues: its close
//     judges a result that no CI proves by that issue's plan, runs and role holders;
//   - Everywhere: each issue, for a write that every close reads, as the CI lane's state.
type CloseInputs struct {
	Input        string
	Projects     []string
	Issues       []string
	Subtrees     []string
	Artifacts    []string
	Repos        []string
	Commits      []string
	RepoWide     []string
	PullRepos    []string
	PullNumbers  []int
	ResultIssues []string
	Everywhere   bool
}

func (c CloseInputs) empty() bool {
	return !c.Everywhere && len(c.Projects) == 0 && len(c.Issues) == 0 && len(c.Subtrees) == 0 && len(c.Artifacts) == 0 &&
		len(c.Commits) == 0 && len(c.RepoWide) == 0 && len(c.PullNumbers) == 0 && len(c.ResultIssues) == 0
}

type closingIssuesKey struct{}

// WithClosingIssues marks the issues whose own close runs under ctx. A write under ctx owes no
// close-inputs mark to them: their close reads what the write stores, and a wake would move the
// revision that the close judges.
func WithClosingIssues(ctx context.Context, keys ...string) context.Context {
	held, _ := ctx.Value(closingIssuesKey{}).([]string)
	return context.WithValue(ctx, closingIssuesKey{}, append(append([]string{}, held...), keys...))
}

func closingIssues(ctx context.Context) []string {
	held, _ := ctx.Value(closingIssuesKey{}).([]string)
	return append([]string{}, held...)
}

// CloseRefusedCodes are the refusals that a change of a close check input can lift.
var CloseRefusedCodes = []string{"CLOSE_CHECK_PENDING", "CLOSE_CHECK_FAILED", "CLOSE_DELIVERY_MISSING"}

// OweCloseInputs returns the write that records a mark of changed.Input in check_states_owed for
// each open issue that changed reaches whose close stands refused (CloseRefusedCodes at the issue's
// current revision), except the issues whose own close runs under ctx (WithClosingIssues). A write
// that changes an input of the close check runs it in its own transaction, beside its other writes:
// RunWrite(ctx, tx, OweCloseInputs(ctx, changed)), or in the queue that holds them, so a transaction
// whose writes wait for its commit does its reads first as before. It takes no lock on the issues.
// The check-states settler takes each mark in a transaction of its own under the issue's owner lock
// and, while the close still stands refused, appends issue.close_inputs_changed there. The event
// moves the issue's revision, so the daemon's project stream wakes a pass that sends the close
// again under a new request id.
func OweCloseInputs(ctx context.Context, changed CloseInputs) func(*WriteBatch) error {
	closing := closingIssues(ctx)
	return func(b *WriteBatch) error {
		if changed.Input == "" {
			return fmt.Errorf("owe a close-inputs mark: the write names no input")
		}
		if len(changed.Repos) != len(changed.Commits) || len(changed.PullRepos) != len(changed.PullNumbers) {
			return fmt.Errorf("owe a close-inputs mark of %s: %d repositories for %d commits and %d for %d pull requests",
				changed.Input, len(changed.Repos), len(changed.Commits), len(changed.PullRepos), len(changed.PullNumbers))
		}
		if changed.empty() {
			return nil
		}
		b.Queue("owe a close-inputs mark of "+changed.Input+" to the refused closes it reaches", oweCloseInputsStatement,
			changed.Input, closing, changed.Projects, changed.Issues, changed.Subtrees, changed.Artifacts, changed.Repos,
			changed.Commits, changed.RepoWide, changed.PullRepos, changed.PullNumbers, CloseRefusedCodes, changed.Everywhere,
			changed.ResultIssues)
		return nil
	}
}

// oweCloseInputsStatement marks each open issue whose close stands refused at its revision and that
// the write reaches (CloseInputs). It reads the refused closes first, through
// issue_close_requests_refused, and then asks of each one whether the write reaches it, through the
// indexes on each issue's own rows, so it reads no table whole.
const oweCloseInputsStatement = `
	with recursive refused as materialized (
		select distinct i.key, i.project_key, lower(coalesce(i.repo, p.default_repo)) as repo
		from issue_close_requests r
		join issues i on i.key = r.issue_key and i.last_seq = r.revision
		join projects p on p.key = i.project_key
		where r.outcome = 'refused' and r.code = any($12::text[]) and i.status <> 'done' and i.key <> all($2::text[])
	),
	subtree (key) as (
		select key from issues where key = any($5::text[])
		union
		select child.key from issues child join subtree on child.parent_key = subtree.key
	),
	shas (repo, sha) as (select lower(repo), sha from unnest($7::text[], $8::text[]) as given (repo, sha)),
	pulls (repo, number) as (select lower(repo), number from unnest($10::text[], $11::int[]) as given (repo, number)),
	marked as (
		insert into check_states_owed (issue_key, close_input)
		select refused.key, $1
		from refused
		where $13::boolean
			or refused.project_key = any($3::text[])
			or refused.key = any($4::text[])
			or (cardinality($5::text[]) > 0 and refused.key in (select key from subtree))
			or (cardinality($6::text[]) > 0 and exists (select 1 from artifacts a
				where a.issue_key = refused.key and a.id::text = any($6::text[])))
			or (cardinality($8::text[]) > 0 and (
				exists (select 1 from pull_request_heads h join shas on shas.repo = lower(h.repo) and shas.sha in (h.head_sha, h.merge_commit_sha)
					where h.issue_key = refused.key)
				or exists (select 1 from check_results c join shas on shas.sha = c.commit_sha
					where c.issue_key = refused.key and (c.commit_repo is null or lower(c.commit_repo) = shas.repo))
				or exists (select 1 from artifacts a join check_results c on c.check_artifact_id = a.id join shas on shas.sha = c.commit_sha
					where a.issue_key = refused.key and (c.commit_repo is null or lower(c.commit_repo) = shas.repo))))
			or (cardinality($9::text[]) > 0 and (refused.repo = any($9::text[])
				or exists (select 1 from pull_request_heads h where h.issue_key = refused.key and lower(h.repo) = any($9::text[]))))
			or (cardinality($11::int[]) > 0 and (
				exists (select 1 from pull_request_heads h join pulls on pulls.repo = lower(h.repo) and pulls.number = h.number
					where h.issue_key = refused.key)
				or exists (select 1 from issue_external_links l join pulls
					on lower(l.url) = 'https://github.com/' || pulls.repo || '/pull/' || pulls.number
					where l.issue_key = refused.key)))
			or (cardinality($14::text[]) > 0 and exists (select 1 from artifacts a join check_results c on c.check_artifact_id = a.id
				where a.issue_key = refused.key and c.issue_key = any($14::text[])))
		returning 1
	)
	select pg_notify('dispatch_check_states_owed', '') from (select 1 from marked limit 1) one`

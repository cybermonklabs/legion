package cievents

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// WindowEvidenceChannel is the channel MarkOwed notifies, in the transaction that records the CI
// evidence, where the evidence of a head of a repository the merge window holds
// (merge_window_repositories) changed. The merge window's readiness repair listens on it: it
// compares the readiness read of each open pull request at such a head with the record, and reads
// again where the read is behind.
const WindowEvidenceChannel = "dispatch_merge_window_ci_evidence"

// MarkOwed marks owed, in tx, the check states of every issue that holds an open pull request at a
// head of applied whose served facts changed (check_states_owe_commit), each head once and all in
// one statement, so the settler reads the record again once tx commits, and reads it committed. A
// head whose facts did not change marks nothing. Where applied changed the CI lane itself (Lane),
// which decides whether any head reads whole, it marks every issue that holds an open pull request
// (MarkOpenHeadsOwed) as well. Where the evidence of a head changed, it raises the head's generation
// (ci_head_evidence) and, where the head's repository is one the merge window holds, notifies
// WindowEvidenceChannel, both in tx, so the generation and the wake commit with the record: an
// intake batch and a replay alike, whatever the process does after the commit.
func MarkOwed(ctx context.Context, tx pgx.Tx, applied []Applied) error {
	type head struct{ repo, sha string }
	seen := make(map[head]bool, len(applied))
	var repos, shas []string
	lane := false
	var evidenceRepos, evidenceSHAs []string
	for _, a := range applied {
		lane = lane || a.Changed && a.Lane
		key := head{strings.ToLower(a.Repo), a.SHA}
		if a.EvidenceChanged() && key.repo != "" && key.sha != "" {
			evidenceRepos, evidenceSHAs = append(evidenceRepos, key.repo), append(evidenceSHAs, key.sha)
		}
		if !a.Changed || key.repo == "" || key.sha == "" || seen[key] {
			continue
		}
		seen[key] = true
		repos, shas = append(repos, key.repo), append(shas, key.sha)
	}
	if len(evidenceRepos) > 0 {
		if _, err := tx.Exec(ctx, `with heads as materialized (
				select distinct repo, sha from unnest($1::text[], $2::text[]) as h(repo, sha)
			), keys as (
				select repo, sha from heads
				union
				select 'id:' || ci_evidence_repository_id(repo), sha from heads
			), raised as (
				insert into ci_head_evidence (repo, head_sha, generation)
				select repo, sha, 1 from keys where repo is not null order by repo, sha
				on conflict (repo, head_sha) do update set generation = ci_head_evidence.generation + 1
			)
			select pg_notify($3, '') where exists (
				select from merge_window_repositories w where lower(w.repo) in (select repo from heads))`,
			evidenceRepos, evidenceSHAs, WindowEvidenceChannel); err != nil {
			return fmt.Errorf("cievents: advance canonical evidence generations: %w", err)
		}
	}
	if len(repos) > 0 {
		if _, err := tx.Exec(ctx, `select check_states_owe_commit(h.repo, h.sha) from unnest($1::text[], $2::text[]) as h (repo, sha)`,
			repos, shas); err != nil {
			return fmt.Errorf("cievents: mark the check states owed at the heads the batch changed: %w", err)
		}
	}
	if lane {
		return MarkOpenHeadsOwed(ctx, tx)
	}
	return nil
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// MarkOpenHeadsOwed marks owed the check states of every issue that holds an open pull request,
// attributed (its head row's issue) or linked (a link of the issue names it, in any case of its
// repository's name, matched by refs.PullRequestURLPattern), once each, in one statement. The
// pattern costs far more than the comparison of a link with a head's own URL, so it judges only the
// links that comparison leaves: in a plain condition Postgres may judge every link. It runs where
// the record's answer at every head may change with no fact of a head. A bind is such a place: the
// holder before may have acknowledged a settlement with no mark, as a build before these marks
// does. Its cost is one settle of each such issue; a settle that finds a state unchanged publishes
// nothing.
func MarkOpenHeadsOwed(ctx context.Context, q execer) error {
	if _, err := q.Exec(ctx, `
		with named as materialized (
		  select l.issue_key, l.url
		  from pull_request_heads h
		  cross join lateral unnest(check_states_repo_spellings(h.repo)) spelling(repo)
		  join issue_external_links l on lower(l.url) = 'https://github.com/' || spelling.repo || '/pull/' || h.number
		  where h.state = 'open' and split_part(spelling.repo, '/', 2) not in ('.', '..')
		)
		select check_states_owe(owed.issue_key)
		from (
		  select h.issue_key from pull_request_heads h
		  where h.state = 'open' and h.issue_key is not null
		  union
		  select n.issue_key from named n where n.url ~ '`+refs.PullRequestURLPattern+`'
		) owed
		order by owed.issue_key`); err != nil {
		return fmt.Errorf("mark the check states of every issue holding an open pull request owed: %w", err)
	}
	return nil
}

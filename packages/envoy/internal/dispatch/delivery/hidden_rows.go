package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ClosedRepositories says which of repositories are closed to reader (RepositoryClosed). q is the snapshot that established the
// reader's projects.
func ClosedRepositories(ctx context.Context, q store.Queryer, repositories []string, reader RowReader) (map[string]bool, error) {
	closed := map[string]bool{}
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsCommitRecords, func(q store.Queryer) (err error) {
		for _, repository := range repositories {
			if closed[repository], err = RepositoryClosed(ctx, q, repository, reader); err != nil {
				return err
			}
		}
		return nil
	})
	return closed, err
}

// HiddenPullRequests says of each of pulls, in their order, whether it is hidden from reader. q is the snapshot that established
// the reader's projects.
func HiddenPullRequests(ctx context.Context, q store.Queryer, pulls []PullRequestKey, reader RowReader) ([]bool, error) {
	hidden := make([]bool, len(pulls))
	if len(pulls) == 0 || reader.SeesEveryRow() {
		return hidden, nil
	}
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsCommitRecords, func(q store.Queryer) error {
		uses, err := ReadPullRequestItemUses(ctx, q, pulls, nonNil(reader.Projects), reader.EveryProject, reader.Open)
		for index, use := range uses {
			hidden[index] = use.Hidden || use.UnobservedKind
		}
		return err
	})
	return hidden, err
}

const headingPullRequestsQuery = `
	with ` + itemRepositoryNames + `, asked as materialized (
		select distinct lower(listed.sha) as sha from unnest($2::text[]) listed (sha)
	), read_via as materialized (
		select lower(h.repo) as repo, h.number, h.head_sha from pull_request_heads h
		where h.read_via is not null and lower(h.read_via) = any(array(select name from names))
	), heading (sha, repo, number) as (
		select a.sha, regexp_replace(lower(h.repo), '\.git$', ''), h.number from asked a
		join pull_request_heads h on lower(h.repo) = any(array(select name from names)) and h.head_sha = a.sha
		union
		select a.sha, regexp_replace(v.repo, '\.git$', ''), v.number from asked a
		join read_via v on v.head_sha = a.sha
		union
		select a.sha, regexp_replace(lower(f.repo), '\.git$', ''), f.number from asked a
		join pull_request_former_heads f on lower(f.repo) = any(array(select name from names)) and f.head_sha = a.sha
		union
		select a.sha, regexp_replace(v.repo, '\.git$', ''), v.number from asked a
		cross join read_via v
		join pull_request_former_heads f on lower(f.repo) = v.repo and f.number = v.number and f.head_sha = a.sha
		union
		select a.sha, ih.repo, ih.number from asked a
		join ` + itemHeadRecords + ` ih on ih.repo = any(array(select name from names)) and ih.head_sha = a.sha
		union
		select a.sha, ih.repo, ih.number from asked a
		join ` + itemHeadRecords + ` ih on ih.read_via <> '' and ih.read_via = any(array(select name from names)) and ih.head_sha = a.sha
	)
	select h.sha, h.repo, h.number, c.own_claimed and not c.words_unread
	from heading h cross join lateral public.pull_request_item_current_claims(h.repo, h.number) c`

// HiddenCommits says which of commits of repository are hidden from reader, by their names in lower case. A commit that is or was
// the head of pull requests is hidden with any of them. Any other commit, and one of a pull request whose own words name no
// issue, is hidden where the repository is closed to the reader. q is the snapshot that established the reader's projects.
func HiddenCommits(ctx context.Context, q store.Queryer, repository string, commits []string, reader RowReader) (map[string]bool, error) {
	hidden := make(map[string]bool, len(commits))
	if len(commits) == 0 || reader.SeesEveryRow() {
		return hidden, nil
	}
	repository = refs.RepoKey(repository)
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsCommitRecords, func(q store.Queryer) error {
		closed, err := RepositoryClosed(ctx, q, repository, reader)
		if err != nil {
			return err
		}
		rows, err := q.Query(ctx, headingPullRequestsQuery, repository, commits)
		if err != nil {
			return fmt.Errorf("read the pull requests that %d commits of %s head: %w", len(commits), repository, err)
		}
		type heading struct {
			Commit   string
			Pull     PullRequestKey
			OwnWords bool
		}
		var headings []heading
		var pulls []PullRequestKey
		var h heading
		if _, err := pgx.ForEachRow(rows, []any{&h.Commit, &h.Pull.Repo, &h.Pull.Number, &h.OwnWords}, func() error {
			headings = append(headings, h)
			if !slices.Contains(pulls, h.Pull) {
				pulls = append(pulls, h.Pull)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("read the pull requests that %d commits of %s head: %w", len(commits), repository, err)
		}
		uses, err := readItemUses(ctx, q, pulls, nonNil(reader.Projects), reader.EveryProject, reader.Open, nil)
		if err != nil {
			return err
		}
		for _, commit := range commits {
			hidden[strings.ToLower(commit)] = closed
		}
		heads := map[string]bool{}
		for _, h := range headings {
			if !heads[h.Commit] {
				heads[h.Commit], hidden[h.Commit] = true, false
			}
			use := uses[slices.Index(pulls, h.Pull)]
			hidden[h.Commit] = hidden[h.Commit] || use.Hidden || use.UnobservedKind || closed && !h.OwnWords
		}
		return nil
	})
	return hidden, err
}

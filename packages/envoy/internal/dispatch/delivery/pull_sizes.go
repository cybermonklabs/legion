package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// PullSizeHistory is the number of usable merged pull requests in a repository's size model.
const PullSizeHistory = 200

const pullSizeBatch = 50

func pullSizeOfWebhook(envelope *contracts.Envelope, fields map[string]string) []int {
	if envelope.GithubEvent != "pull_request" || envelope.GithubBody == "" {
		return nil
	}
	body, err := githubbody.Of(*envelope)
	if err != nil {
		return nil
	}
	event, err := githubbody.PullRequestOf(body)
	if err != nil {
		return nil
	}
	pr := event.PullRequest
	at := envelopeTime(fields["updated_at"])
	if pr.State != "open" || pr.Merged || pr.Number != event.Number || strconv.FormatInt(event.Number, 10) != fields["number"] ||
		!strings.EqualFold(event.Repository.FullName, fields["repo"]) || !strings.EqualFold(pr.Base.Repo.FullName, fields["repo"]) ||
		pr.Head.SHA != fields["head_sha"] || pr.Base.Ref != fields["base_ref"] ||
		pr.UpdatedAt == nil || at == nil || !pr.UpdatedAt.Equal(*at) {
		return nil
	}
	if pr.Additions == nil || pr.Deletions == nil || pr.ChangedFiles == nil {
		return nil
	}
	return []int{*pr.Additions, *pr.Deletions, *pr.ChangedFiles}
}

const owedPullFileCounts = "dispatch_open_pull_file_counts"

func owedPullSizePayload(envelope *contracts.Envelope) string {
	if envelope.GithubEvent != "pull_request" || envelope.GithubBody == "" {
		return envelope.Payload
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		return envelope.Payload
	}
	counts := pullSizeOfWebhook(envelope, flatPayload(fields))
	if counts == nil {
		return envelope.Payload
	}
	fields[owedPullFileCounts] = json.RawMessage(fmt.Sprintf("[%d,%d,%d]", counts[0], counts[1], counts[2]))
	payload, err := json.Marshal(fields)
	if err != nil {
		return envelope.Payload
	}
	return string(payload)
}

const pullSizeEligible = `p.merged_at is not null and p.created_at is not null and not p.partial
	and p.additions::bigint + p.deletions > 0`

// PullSizeWindowSQL selects the latest distinct merged pulls for a lower-case repository.
// It considers at most twice the requested limit in eligible rows before removing duplicate spellings.
// The inner limit is a scalar subquery so a custom plan cannot fold it to a constant and cost a sort of the entire history.
// The caller supplies SQL expressions for the repository and window limit.
func PullSizeWindowSQL(repoSQL, limitSQL string, includeUnread bool) string {
	fileCounts := `p.changed_files > 0`
	if includeUnread {
		fileCounts = `(p.changed_files is null or p.changed_files > 0)`
	}
	return `
		select * from (
			select distinct on (number) * from (
				select p.repo, p.number, p.merged_at, p.created_at, p.additions, p.deletions, p.changed_files, p.size_read_tried_at
				from delivery_pull_requests p
				where lower(p.repo) = ` + repoSQL + ` and ` + pullSizeEligible + ` and ` + fileCounts + `
				order by p.merged_at desc, p.number desc, (p.changed_files is not null) desc, p.repo collate "C" desc
				limit (select 2 * (` + limitSQL + `)::bigint)
			) latest
			order by number, merged_at desc, (changed_files is not null) desc, repo collate "C" desc
		) distinct_pulls
		order by merged_at desc, number desc limit ` + limitSQL
}

var unreadPullSizes = `
	with recursive unread as not materialized (
		select lower(p.repo) as repo from delivery_pull_requests p
		where p.changed_files is null and ` + pullSizeEligible + `
	), unread_repos(repo) as (
		(select repo from unread order by repo limit 1)
		union all
		select next_repo.repo from unread_repos r cross join lateral (
			select repo from unread where repo > r.repo order by repo limit 1
		) next_repo
	)
	select r.repo, array_agg(p.number order by p.merged_at desc, p.number desc)
	from unread_repos r cross join lateral (` + PullSizeWindowSQL("r.repo", "$2", true) + `) p
	where p.changed_files is null
		and (p.size_read_tried_at is null or p.size_read_tried_at <= now() - interval '24 hours')
	group by r.repo order by r.repo <= $1, r.repo limit 1`

func (r *Reconcile) reconcilePullSizes(ctx context.Context) error {
	rows, err := r.pool.Query(ctx, unreadPullSizes, r.pullSizeRepoAfter, PullSizeHistory)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		return rows.Err()
	}
	var repo string
	var numbers []int
	if err := rows.Scan(&repo, &numbers); err != nil {
		return err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	r.pullSizeRepoAfter = repo
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	token, err := r.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		if pullSizesUnavailable(err) {
			return errors.Join(err, r.deferPullSizes(ctx, repo, numbers))
		}
		return err
	}
	var failures []error
	for batch := range slices.Chunk(numbers, pullSizeBatch) {
		if err := r.readPullSizeBatch(ctx, token, owner, name, repo, batch); err != nil {
			failures = append(failures, err)
			if pullSizesUnavailable(err) {
				failures = append(failures, r.deferPullSizes(ctx, repo, numbers))
				break
			}
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				break
			}
		}
	}
	return errors.Join(failures...)
}

func pullSizesUnavailable(err error) bool {
	known, ok := errors.AsType[githubreads.Kinder](err)
	return ok && (known.FailureKind() == githubreads.NotFound || known.FailureKind() == githubreads.Refused)
}

func (r *Reconcile) deferPullSizes(ctx context.Context, repo string, numbers []int) error {
	_, err := duty.ExecFenced(ctx, r.pool, `update delivery_pull_requests set size_read_tried_at = now()
		where lower(repo) = $1 and number = any($2::integer[]) and merged_at is not null and changed_files is null`, repo, numbers)
	return err
}

func (r *Reconcile) readPullSizeBatch(ctx context.Context, token, owner, name, repo string, batch []int) error {
	var query strings.Builder
	query.WriteString(`query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {`)
	for _, number := range batch {
		fmt.Fprintf(&query, ` p%d:pullRequest(number:%d){number state changedFiles}`, number, number)
	}
	query.WriteString(` } }`)
	vars := map[string]string{"owner": owner, "name": name}
	body, status, headers, readErr := askGitHubGraphQLPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
		return r.github.GraphQLTimed(asked, token, query.String(), vars, githubapp.GraphQLBulk)
	})
	_, limited := githubapp.AsRateLimit(readErr)
	if readErr != nil && (!limited || status != http.StatusOK || len(body) == 0) {
		return readErr
	}
	if err := githubapp.CheckResponse(status, headers, body); err != nil {
		return errors.Join(readErr, err)
	}
	var answer struct {
		Data struct {
			Repository map[string]struct {
				Number       int
				State        string
				ChangedFiles *int
			}
		}
		Errors []struct {
			Type string
			Path []string
		}
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return errors.Join(readErr, fmt.Errorf("decode size history for %s: %w", repo, err))
	}
	retryAll := false
	retry := make(map[string]bool)
	for _, fault := range answer.Errors {
		if fault.Type == "NOT_FOUND" || fault.Type == "FORBIDDEN" {
			if !limited && answer.Data.Repository == nil && len(fault.Path) <= 1 {
				return githubreads.OfKind(githubreads.Refused, fmt.Errorf("GitHub cannot read pull sizes for %s", repo))
			}
			continue
		}
		if len(fault.Path) >= 2 && fault.Path[0] == "repository" {
			retry[fault.Path[1]] = true
		} else {
			retryAll = true
		}
	}
	var numbers, files, unavailable []int
	for _, number := range batch {
		alias := "p" + strconv.Itoa(number)
		pull := answer.Data.Repository[alias]
		if pull.Number == number && pull.State == "MERGED" && pull.ChangedFiles != nil && *pull.ChangedFiles >= 0 {
			numbers, files = append(numbers, number), append(files, *pull.ChangedFiles)
		} else if !limited && !retryAll && !retry[alias] {
			unavailable = append(unavailable, number)
		}
	}
	if len(numbers) > 0 {
		if _, err := duty.ExecFenced(ctx, r.pool, `update delivery_pull_requests p set changed_files = sizes.files
			from unnest($2::integer[], $3::bigint[]) sizes(number, files)
			where lower(p.repo) = $1 and p.number = sizes.number and p.merged_at is not null and p.changed_files is null`, repo, numbers, files); err != nil {
			return errors.Join(readErr, err)
		}
	}
	if len(numbers) < len(batch) {
		err := fmt.Errorf("GitHub returned %d of %d merged pull sizes for %s (%d GraphQL errors)",
			len(numbers), len(batch), repo, len(answer.Errors))
		if len(unavailable) != 0 {
			err = errors.Join(err, r.deferPullSizes(ctx, repo, unavailable))
		}
		return errors.Join(readErr, err)
	}
	return readErr
}

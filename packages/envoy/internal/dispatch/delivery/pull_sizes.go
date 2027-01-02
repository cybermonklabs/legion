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
	"time"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// PullSizeHistory is the number of usable merged pull requests in a repository's size model.
const PullSizeHistory = 200

// PullSizeHistoryAge is the oldest merge admitted to the size model and its backfill.
const PullSizeHistoryAge = 90 * 24 * time.Hour

const pullSizeBatch = 50

type pullSizeObservation struct {
	Counts    []int      `json:"counts"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

func pullFileCounts(additions, deletions, files *int) []int {
	if additions == nil || deletions == nil || files == nil || *additions < 0 || *deletions < 0 || *files < 0 {
		return nil
	}
	return []int{*additions, *deletions, *files}
}

func pullSizeOfWebhook(envelope *contracts.Envelope, fields map[string]string) pullSizeObservation {
	if envelope.GithubEvent != "pull_request" || envelope.GithubBody == "" {
		return pullSizeObservation{}
	}
	body, err := githubbody.Of(*envelope)
	if err != nil {
		return pullSizeObservation{}
	}
	event, err := githubbody.PullRequestOf(body)
	if err != nil {
		return pullSizeObservation{}
	}
	pr := event.PullRequest
	at := envelopeTime(fields["updated_at"])
	state, _ := envelopeHeadState(fields)
	if (pr.State != "open" && pr.State != "closed") || (state != "open" && state != "merged") ||
		state != PullRequestHeadState(pr.State, pr.Merged) ||
		pr.Number != event.Number || strconv.FormatInt(event.Number, 10) != fields["number"] ||
		!strings.EqualFold(event.Repository.FullName, fields["repo"]) || !strings.EqualFold(pr.Base.Repo.FullName, fields["repo"]) ||
		pr.Head.SHA != fields["head_sha"] || pr.Base.Ref != fields["base_ref"] ||
		pr.UpdatedAt == nil || at == nil || !pr.UpdatedAt.Equal(*at) {
		return pullSizeObservation{}
	}
	if state == "merged" {
		mergedAt := envelopeTime(fields["merged_at"])
		if pr.MergedAt == nil || mergedAt == nil || !pr.MergedAt.Equal(*mergedAt) ||
			pr.MergeCommitSHA == nil || *pr.MergeCommitSHA == "" || *pr.MergeCommitSHA != fields["merge_commit_sha"] {
			return pullSizeObservation{}
		}
	}
	var created *time.Time
	if !pr.CreatedAt.IsZero() {
		created = &pr.CreatedAt
	}
	return pullSizeObservation{Counts: pullFileCounts(pr.Additions, pr.Deletions, pr.ChangedFiles), CreatedAt: created}
}

const owedPullSize = "dispatch_pull_size"

func owedPullSizePayload(envelope *contracts.Envelope) string {
	if envelope.GithubEvent != "pull_request" || envelope.GithubBody == "" {
		return envelope.Payload
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		return envelope.Payload
	}
	size := pullSizeOfWebhook(envelope, flatPayload(fields))
	if size.Counts == nil && size.CreatedAt == nil {
		return envelope.Payload
	}
	encoded, err := json.Marshal(size)
	if err != nil {
		return envelope.Payload
	}
	fields[owedPullSize] = encoded
	payload, err := json.Marshal(fields)
	if err != nil {
		return envelope.Payload
	}
	return string(payload)
}

const pullSizeMerged = `p.state = 'merged' and p.merged_at is not null`
const pullSizeCurrent = `p.file_counts is not null and p.file_counts_head_sha = p.head_sha
	and p.file_counts_base_ref = p.base_ref`
const pullSizeKnown = pullSizeCurrent + ` and p.pull_created_at is not null`
const pullSizeUnread = `(` + pullSizeKnown + `) is not true`
const pullSizeEligible = pullSizeKnown + ` and p.file_counts[1] + p.file_counts[2] > 0 and p.file_counts[3] > 0`

// PullSizeWindowSQL selects eligible merged heads within the supplied restriction.
// An empty repository ID selects heads for the fill. An empty limit leaves the
// caller to apply the limit after joining the visibility set.
func PullSizeWindowSQL(repoSQL, repositoryIDSQL, limitSQL, restriction string) string {
	columns := `p.repo, p.number, p.issue_key, p.title, p.head_ref, p.merged_at, p.pull_created_at,
		p.file_counts[1] as additions, p.file_counts[2] as deletions, p.file_counts[3] as changed_files`
	eligible := `coalesce(p.pull_repository_id, 0) = ` + repositoryIDSQL + ` and ` + pullSizeEligible
	if repositoryIDSQL == "" {
		eligible = `(` + pullSizeEligible + ` or ` + pullSizeUnread + `)`
		columns += `, p.size_read_tried_at, ` + pullSizeUnread + ` as unread, p.pull_repository_id, p.pull_request_id`
	}
	if restriction != "" {
		eligible += ` and (` + restriction + `)`
	}
	query := `
		select ` + columns + `
		from pull_request_heads p
		where lower(p.repo) = ` + repoSQL + ` and ` + pullSizeMerged + ` and ` + eligible
	if limitSQL != "" {
		query += ` order by p.merged_at desc, p.number desc limit (select (` + limitSQL + `)::bigint)`
	}
	return query
}

// The repository scan seeks to the next unread repository key. Each repository's fill
// uses the merged_at index range before applying the size history limit.
var unreadPullSizes = `
	with recursive unread as not materialized (
		select lower(p.repo) as repo from pull_request_heads p
		where ` + pullSizeMerged + ` and ` + pullSizeUnread + `
			and p.pull_repository_id > 0 and p.pull_request_id > 0
	), unread_repos(repo) as (
		(select repo from unread order by repo limit 1)
		union all
		select next_repo.repo from unread_repos r cross join lateral (
			select repo from unread where repo > r.repo order by repo limit 1
		) next_repo
	)
	select r.repo, array_agg(p.number order by p.merged_at desc, p.number desc)
	from unread_repos r cross join lateral (` + PullSizeWindowSQL("r.repo", "", "$2", "p.merged_at between $3::timestamptz and $4::timestamptz") + `) p
	where p.unread and p.pull_repository_id > 0 and p.pull_request_id > 0
		and (p.size_read_tried_at is null or p.size_read_tried_at <= now() - interval '24 hours')
	group by r.repo order by r.repo <= $1, r.repo limit 1`

func (r *Reconcile) reconcilePullSizes(ctx context.Context) error {
	asOf := r.clock.Now()
	rows, err := r.pool.Query(ctx, unreadPullSizes, r.pullSizeRepoAfter, PullSizeHistory, asOf.Add(-PullSizeHistoryAge), asOf)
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
	if r.github.SawMissingInstallation(ctx, repo) {
		return r.deferPullSizes(ctx, repo, numbers)
	}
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
	_, err := duty.ExecFenced(ctx, r.pool, `update pull_request_heads p set size_read_tried_at = now()
		where lower(p.repo) = $1 and p.number = any($2::integer[]) and `+pullSizeMerged+` and `+pullSizeUnread, repo, numbers)
	return err
}

type mergedPullSize struct {
	Number       int         `json:"number"`
	PullID       json.Number `json:"fullDatabaseId"`
	State        string      `json:"state"`
	Head         string      `json:"headRefOid"`
	Base         string      `json:"baseRefName"`
	MergedAt     time.Time   `json:"mergedAt"`
	CreatedAt    time.Time   `json:"createdAt"`
	Additions    *int        `json:"additions"`
	Deletions    *int        `json:"deletions"`
	ChangedFiles *int        `json:"changedFiles"`
}

func (r *Reconcile) readPullSizeBatch(ctx context.Context, token, owner, name, repo string, batch []int) error {
	var query strings.Builder
	query.WriteString(`query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { fullDatabaseId`)
	for _, number := range batch {
		fmt.Fprintf(&query, ` p%d:pullRequest(number:%d){number fullDatabaseId state headRefOid baseRefName mergedAt createdAt additions deletions changedFiles}`, number, number)
	}
	query.WriteString(` } }`)
	vars := map[string]string{"owner": owner, "name": name}
	readAt := r.clock.Now()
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
			Repository map[string]json.RawMessage
		}
		Errors []struct {
			Type string
			Path []string
		}
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return errors.Join(readErr, fmt.Errorf("decode size history for %s: %w", repo, err))
	}
	var repoID json.Number
	if raw := answer.Data.Repository["fullDatabaseId"]; raw != nil {
		if err := json.Unmarshal(raw, &repoID); err != nil {
			return errors.Join(readErr, fmt.Errorf("decode the repository id for %s: %w", repo, err))
		}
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
	repositoryID, _ := repoID.Int64()
	var observations []mergedPullSize
	var unavailable []int
	for _, number := range batch {
		alias := "p" + strconv.Itoa(number)
		var pull mergedPullSize
		if raw := answer.Data.Repository[alias]; raw != nil {
			if err := json.Unmarshal(raw, &pull); err != nil {
				return errors.Join(readErr, fmt.Errorf("decode size history for %s#%d: %w", repo, number, err))
			}
		}
		pullID, _ := pull.PullID.Int64()
		counts := pullFileCounts(pull.Additions, pull.Deletions, pull.ChangedFiles)
		if pull.Number == number && pull.State == "MERGED" && repositoryID > 0 && pullID > 0 &&
			pull.Head != "" && pull.Base != "" && !pull.MergedAt.IsZero() && !pull.CreatedAt.IsZero() && counts != nil {
			observations = append(observations, pull)
		}
		if !limited && !retryAll && !retry[alias] {
			unavailable = append(unavailable, number)
		}
	}
	var written int64
	if len(observations) != 0 {
		result, err := duty.ExecFenced(ctx, r.pool, `update pull_request_heads p set
			file_counts = case when `+pullSizeCurrent+` and p.file_counts_read_at > $4 then p.file_counts
				else array[s.additions, s.deletions, s."changedFiles"] end,
			file_counts_read_at = case when `+pullSizeCurrent+` then greatest(p.file_counts_read_at, $4) else $4 end,
			file_counts_head_sha = p.head_sha, file_counts_base_ref = p.base_ref,
			pull_created_at = s."createdAt"
			from jsonb_to_recordset($2::jsonb) as s(number integer, "fullDatabaseId" bigint,
				"headRefOid" text, "baseRefName" text, "mergedAt" timestamptz, "createdAt" timestamptz,
				additions bigint, deletions bigint, "changedFiles" bigint)
			where lower(p.repo) = $1 and p.number = s.number and `+pullSizeMerged+` and `+pullSizeUnread+`
				and p.pull_repository_id = $3 and p.pull_request_id = s."fullDatabaseId"
				and (p.head_sha, p.base_ref, p.merged_at) = (s."headRefOid", s."baseRefName", s."mergedAt")`,
			repo, observations, repositoryID, readAt)
		if err != nil {
			return errors.Join(readErr, err)
		}
		written = result.RowsAffected()
	}
	if written < int64(len(batch)) {
		err := fmt.Errorf("matched %d of %d merged pull sizes for %s (%d GraphQL errors)",
			written, len(batch), repo, len(answer.Errors))
		if len(unavailable) != 0 {
			err = errors.Join(err, r.deferPullSizes(ctx, repo, unavailable))
		}
		return errors.Join(readErr, err)
	}
	return readErr
}

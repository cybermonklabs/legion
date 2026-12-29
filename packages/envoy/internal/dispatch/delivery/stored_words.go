package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	storedWordsPulls   = 20
	storedWordsReads   = 4
	storedWordsItems   = 200
	storedWordsCommits = 100
	storedWordsHourly  = 2000
)

const headsWithoutItem = `
	select regexp_replace(lower(h.repo), '\.git$', '') as repo, h.number, min(h.event_at) as unread_since
	from pull_request_heads h
	where not exists (select from pull_request_items i where i.repo = regexp_replace(lower(h.repo), '\.git$', '') and i.number = h.number)
	group by 1, 2`

const storedUnreadPullRequest = `(i.item_claims_unread or i.own_words_owed_head is not null or i.item_words_unread)
	and i.item_claims_retry_after is null and i.item_claims_gone_since is null
	and not exists (select from pull_request_heads h
		where h.read_via is not null and h.number = i.number and regexp_replace(lower(h.repo), '\.git$', '') = i.repo)`

type storedPull struct {
	Repo   string
	Number int
	Before string
}

func (u *unreadWords) readStored(ctx context.Context, now time.Time, budget *callBudget) bool {
	made, err := u.makeItems(ctx)
	if err != nil {
		if ctx.Err() == nil {
			u.logger().Error("dispatch delivery: make the items of stored pull requests", "error", err)
		}
		return false
	}
	var batches [][]storedPull
	for range storedWordsReads {
		batch, err := u.claimStored(ctx, now)
		if err != nil {
			if ctx.Err() == nil {
				u.logger().Error("dispatch delivery: claim stored pull requests whose words are unread", "error", err)
			}
			break
		}
		if len(batch) == 0 {
			break
		}
		batches = append(batches, batch)
	}
	if err := boundedFanOut(ctx, storedWordsReads, batches, func(ctx context.Context, batch []storedPull) error {
		return u.readBatch(ctx, batch, now, budget)
	}); err != nil {
		return false
	}
	return made == storedWordsItems || len(batches) > 0
}

func (u *unreadWords) makeItems(ctx context.Context) (int, error) {
	rows, err := u.pool.Query(ctx, `select repo, number from (`+headsWithoutItem+`) h limit $1`, storedWordsItems)
	if err != nil {
		return 0, err
	}
	pulls, err := pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey])
	if err != nil {
		return 0, err
	}
	return len(pulls), boundedFanOut(ctx, reconcilePartialConcurrency, pulls, func(ctx context.Context, pull PullRequestKey) error {
		_, err := duty.ExecFenced(ctx, u.pool, `select fill_pull_request_item_claims($1, $2)`, pull.Repo, pull.Number)
		return err
	})
}

func (u *unreadWords) claimStored(ctx context.Context, now time.Time) ([]storedPull, error) {
	for {
		var repo string
		err := u.pool.QueryRow(ctx, `select i.repo from pull_request_items i where `+storedUnreadPullRequest+`
			and split_part(i.repo, '/', 1) <> all($1::text[]) limit 1`, u.heldAccounts(githubrate.GraphQL)).Scan(&repo)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		account, name, _ := strings.Cut(repo, "/")
		if u.waits(ctx, githubrate.GraphQL, account, name, now) {
			continue
		}
		rows, err := u.pool.Query(ctx, `
			with due as (
				select i.repo, i.number from pull_request_items i where i.repo = $1 and `+storedUnreadPullRequest+`
				order by i.number desc limit $2 for no key update of i skip locked)
			update pull_request_items claimed set item_claims_retry_after = $3
			from due where claimed.repo = due.repo and claimed.number = due.number
			returning claimed.repo, claimed.number, claimed.xmin::text`, repo, storedWordsPulls, now.Add(unreadWordsScan))
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[storedPull])
	}
}

func (u *unreadWords) readBatch(ctx context.Context, batch []storedPull, now time.Time, budget *callBudget) error {
	answers, err := u.askWords(ctx, batch)
	var large *githubapp.ResponseTooLargeError
	if errors.As(err, &large) && len(batch) > 1 {
		half := len(batch) / 2
		if err := u.readBatch(ctx, batch[:half], now, budget); err != nil {
			return err
		}
		return u.readBatch(ctx, batch[half:], now, budget)
	}
	account, _, _ := strings.Cut(batch[0].Repo, "/")
	if limited, ok := githubapp.AsRateLimit(err); ok {
		u.hold(heldAccount{githubrate.GraphQL, account}, now.Add(max(limited.Wait, unreadWordsMore)))
		return u.giveBack(ctx, batch)
	}
	if err != nil && ctx.Err() == nil {
		u.logger().Warn("dispatch delivery: read the words of stored pull requests", "repo", batch[0].Repo, "pull_requests", len(batch), "error", err)
	}
	for _, pull := range batch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		key := PullRequestKey{Repo: pull.Repo, Number: pull.Number}
		if answer, found := answers[pull.Number]; found {
			if answer.payload.Commits > storedWordsCommits {
				if err := u.readLater(ctx, key, answer.payload.Commits, now); err != nil {
					u.logger().Warn("dispatch delivery: put off the read of a long pull request", "repo", pull.Repo, "number", pull.Number, "error", err)
				}
				continue
			}
			if err := u.storeItemRead(ctx, key, pull.Before, answer.payload, answer.messages, now); err == nil {
				continue
			} else if !errors.Is(err, errHeadOvertookRead) && !errors.Is(err, errParentHeadMoved) {
				u.logger().Warn("dispatch delivery: store the words of a stored pull request", "repo", pull.Repo, "number", pull.Number, "error", err)
			}
		}
		if err := u.read(ctx, key, now, budget); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (u *unreadWords) readLater(ctx context.Context, pull PullRequestKey, commits int, now time.Time) error {
	account, _, _ := strings.Cut(pull.Repo, "/")
	calls := maxCommitPages + (commits+storedWordsCommits-1)/storedWordsCommits
	u.mu.Lock()
	at := u.later[account]
	if at.Before(now) {
		at = now
	}
	u.later[account] = at.Add(time.Duration(calls) * time.Hour / storedWordsHourly)
	u.mu.Unlock()
	_, err := u.pool.Exec(ctx, `update pull_request_items set item_claims_retry_after = $3 where repo = $1 and number = $2`, pull.Repo, pull.Number, at)
	return err
}

func (u *unreadWords) giveBack(ctx context.Context, batch []storedPull) error {
	numbers := make([]int, len(batch))
	for i, pull := range batch {
		numbers[i] = pull.Number
	}
	if _, err := u.pool.Exec(ctx, `update pull_request_items set item_claims_retry_after = null
		where repo = $1 and number = any($2) and item_claims_gone_since is null`, batch[0].Repo, numbers); err != nil {
		u.logger().Warn("dispatch delivery: give back stored pull requests that were not read", "repo", batch[0].Repo, "error", err)
	}
	return ctx.Err()
}

type storedAnswer struct {
	payload  pullRequestPayload
	messages []string
}

type graphQLPullWords struct {
	Number         int
	Title          string
	Body           string
	URL            string
	State          string
	Merged         bool
	MergedAt       *time.Time
	UpdatedAt      *time.Time
	HeadRefName    string
	HeadRefOid     string
	HeadRepository *struct{ NameWithOwner string }
	BaseRefName    string
	Commits        struct {
		TotalCount int
		Nodes      []struct{ Commit struct{ Oid, Message string } }
	}
}

const graphQLPullWordsFields = `{number title body url state merged mergedAt updatedAt headRefName headRefOid headRepository{nameWithOwner} baseRefName ` +
	`commits(last:100){totalCount nodes{commit{oid message}}}}`

func (u *unreadWords) askWords(ctx context.Context, batch []storedPull) (map[int]storedAnswer, error) {
	owner, name, err := refs.SplitGitHubRepo(batch[0].Repo)
	if err != nil {
		return nil, err
	}
	token, err := u.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		if RepositoryUnreadable(err) {
			return nil, nil
		}
		return nil, err
	}
	vars := map[string]any{"owner": owner, "name": name}
	var declared, fields strings.Builder
	for i, pull := range batch {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d)%s", i, i, graphQLPullWordsFields)
		vars["n"+strconv.Itoa(i)] = pull.Number
	}
	body, status, header, err := askGitHubGraphQLPage(ctx, u.clock, func(asked context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
		return u.github.GraphQLTimed(asked, token, `query($owner:String!,$name:String!`+declared.String()+`){repository(owner:$owner,name:$name){nameWithOwner`+
			fields.String()+`}rateLimit{cost}}`, vars, githubapp.GraphQLBulk)
	})
	if err != nil {
		return nil, err
	}
	if err := githubapp.CheckResponse(status, header, body); err != nil {
		return nil, err
	}
	var result struct {
		Data struct {
			Repository map[string]json.RawMessage
		}
		Errors []windowGraphQLError
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("the words of stored pull requests: %w", err)
	}
	if result.Data.Repository == nil && len(result.Errors) != 0 {
		return nil, fmt.Errorf("the words of stored pull requests: GraphQL %s: %s", result.Errors[0].Type, result.Errors[0].Message)
	}
	var full string
	if err := json.Unmarshal(result.Data.Repository["nameWithOwner"], &full); err != nil {
		return nil, fmt.Errorf("the words of stored pull requests of %s: %w", batch[0].Repo, err)
	}
	answers := map[int]storedAnswer{}
	for i, pull := range batch {
		var words *graphQLPullWords
		if raw := result.Data.Repository["p"+strconv.Itoa(i)]; raw == nil || json.Unmarshal(raw, &words) != nil || words == nil {
			continue
		}
		payload, list := words.payload(full)
		if payload.Number == pull.Number && payload.Base.Ref != "" && payload.UpdatedAt != nil && (payload.Commits > storedWordsCommits || payloadCommitHead(payload).whole(list, false)) {
			answers[pull.Number] = storedAnswer{payload: payload, messages: list.Messages}
		}
	}
	return answers, nil
}

func (w *graphQLPullWords) payload(repo string) (pullRequestPayload, githubapp.CommitList) {
	payload := pullRequestPayload{
		Number: w.Number, Title: w.Title, HTMLURL: w.URL, Body: w.Body, State: strings.ToLower(w.State), Merged: w.Merged,
		UpdatedAt: w.UpdatedAt, MergedAt: w.MergedAt, Commits: w.Commits.TotalCount,
	}
	payload.Head.Ref, payload.Head.SHA, payload.Base.Ref, payload.Base.Repo.FullName = w.HeadRefName, w.HeadRefOid, w.BaseRefName, repo
	if w.HeadRepository != nil {
		payload.Head.Repo = &struct {
			FullName string `json:"full_name"`
		}{w.HeadRepository.NameWithOwner}
	}
	list := githubapp.CommitList{Pages: 1, FirstPageOnly: true}
	for _, node := range w.Commits.Nodes {
		list.Messages, list.Last = append(list.Messages, node.Commit.Message), node.Commit.Oid
	}
	return payload, list
}

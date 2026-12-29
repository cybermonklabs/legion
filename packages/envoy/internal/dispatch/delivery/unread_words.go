package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// UnreadWordsChannel wakes RunUnreadWords after the commit of a head whose commits the write did not read.
const UnreadWordsChannel = "dispatch_unread_words"

// UnreadWordsCaller is the caller kind of the requests that RunUnreadWords makes of GitHub (githubrate.WithCaller).
const UnreadWordsCaller = "unread_words"

const (
	unreadWordsCalls = 120
	unreadWordsGap   = 10 * time.Second
	unreadWordsMore  = time.Minute
	unreadWordsScan  = 5 * time.Minute
	unreadWordsShare = 4
)

type unreadWords struct {
	*Reconcile
	quota     func() githubrate.QuotaSnapshot
	readLimit time.Duration
	mu        sync.Mutex
	held      map[string]time.Time
}

// RunUnreadWords reads from GitHub the words that new heads still owe, after the write that stored them: at start, on each
// wake, and every five minutes for the retries and for the heads that a server of the release before stored. An account with
// less than a quarter of its hourly requests left, or whose rate limit stands, waits for its reset while the others go on.
// It takes no lease: each pull request is claimed before it is read, so the workers share them.
//
// It takes each head whose newest event is less than a day old, each pull request that is due a retry or that
// QueueObservedPullRequest queued, and each whose unread head was removed. The others were stored before their words were
// read after their events, and the search passes over them without a look at their heads. A parent's pull request (read_via)
// is left out, because the App of its own repository cannot read it.
func (r *Reconcile) RunUnreadWords(ctx context.Context, wake <-chan struct{}, quota func() githubrate.QuotaSnapshot) {
	if !r.HasApp() {
		return
	}
	words := r.unreadWords(quota)
	duty.RunWoken(ctx, duty.WokenLoop{Wake: wake, MinGap: unreadWordsGap, Pass: func(ctx context.Context) time.Time {
		return words.pass(ctx, r.clock.Now())
	}})
}

func (r *Reconcile) unreadWords(quota func() githubrate.QuotaSnapshot) *unreadWords {
	return &unreadWords{Reconcile: r, quota: quota, readLimit: time.Minute, held: map[string]time.Time{}}
}

func (u *unreadWords) pass(ctx context.Context, now time.Time) time.Time {
	ctx = githubrate.WithCaller(ctx, UnreadWordsCaller)
	maps.DeleteFunc(u.held, func(_ string, until time.Time) bool { return !until.After(now) })
	next := now.Add(unreadWordsScan)
	budget := newCallBudget(unreadWordsCalls)
	for {
		limit := budget.left / observedItemReadCalls
		if limit == 0 {
			next = now.Add(unreadWordsMore)
			break
		}
		claimed, err := claimUnreadPullRequests(ctx, u.pool, limit, now, slices.Collect(maps.Keys(u.held)))
		if err != nil {
			if ctx.Err() == nil {
				u.logger().Error("dispatch delivery: claim the pull requests whose words are unread", "error", err)
			}
			return next
		}
		if err := boundedFanOut(ctx, reconcilePartialConcurrency, claimed, func(ctx context.Context, pull PullRequestKey) error {
			return u.read(ctx, pull, now, budget)
		}); err != nil {
			return next
		}
		if len(claimed) < limit {
			break
		}
	}
	for _, until := range u.held {
		if until.Before(next) {
			next = until
		}
	}
	return next
}

const unreadPullRequests = `
	select i.repo, i.number
	from pull_request_items i
	where (i.item_claims_unread or i.own_words_owed_head is not null or i.item_words_unread)
		and (i.item_claims_retry_after <= $2::timestamptz
			or i.item_claims_retry_after is null and (i.own_claims_unread or (i.repo, i.number) in (
				select regexp_replace(lower(h.repo), '\.git$', ''), h.number from pull_request_heads h
				where h.read_via is null and h.event_at > $2::timestamptz - interval '1 day')))
		and split_part(i.repo, '/', 1) <> all($3::text[])
	order by i.item_claims_retry_after nulls first, i.repo collate "C", i.number
	limit $1`

func claimUnreadPullRequests(ctx context.Context, q store.Queryer, limit int, now time.Time, held []string) ([]PullRequestKey, error) {
	rows, err := q.Query(ctx, `
		with due as (`+unreadPullRequests+` for no key update of i skip locked)
		update pull_request_items claimed set item_claims_retry_after = $4
		from due where claimed.repo = due.repo and claimed.number = due.number
		returning claimed.repo, claimed.number`, limit, now, append([]string{}, held...), now.Add(unreadWordsScan))
	if err != nil {
		return nil, fmt.Errorf("claim the unread pull requests: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey])
}

func (u *unreadWords) read(ctx context.Context, pull PullRequestKey, now time.Time, budget *callBudget) error {
	account, name, _ := strings.Cut(pull.Repo, "/")
	if u.waits(ctx, account, name, now) {
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, u.readLimit)
	defer cancel()
	err := u.readObservedItemClaims(bounded, pull, now, budget)
	if err == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	if limited, ok := githubapp.AsRateLimit(err); ok {
		u.hold(account, now.Add(max(limited.Wait, unreadWordsMore)))
		return nil
	}
	if errors.Is(err, errHeadOvertookRead) {
		if again, claimErr := u.readAgain(ctx, pull, now); claimErr == nil && again {
			return nil
		}
	}
	u.logger().Warn("dispatch delivery: read the words of a pull request", "repo", pull.Repo, "number", pull.Number, "error", err)
	if refusal := itemRefusalOf(err); refusal != "" {
		err = refuseObservedItemRead(ctx, u.pool, pull, refusal, now)
	} else {
		err = deferObservedItemRead(ctx, u.pool, pull, now)
	}
	if err != nil {
		u.logger().Warn("dispatch delivery: defer the read of a pull request's words", "repo", pull.Repo, "number", pull.Number, "error", err)
	}
	return ctx.Err()
}

func (u *unreadWords) readAgain(ctx context.Context, pull PullRequestKey, now time.Time) (bool, error) {
	tag, err := u.pool.Exec(ctx, `
		update pull_request_items set item_claims_retry_after = $3
		where repo = $1 and number = $2 and exists (select from pull_request_heads h
			where regexp_replace(lower(h.repo), '\.git$', '') = $1 and h.number = $2 and h.event_at > $4)`,
		pull.Repo, pull.Number, now.Add(unreadWordsGap), now.Add(-unreadWordsMore))
	return tag.RowsAffected() == 1, err
}

func (u *unreadWords) waits(ctx context.Context, account, name string, now time.Time) bool {
	u.mu.Lock()
	_, held := u.held[account]
	u.mu.Unlock()
	if held {
		return true
	}
	id, err := u.github.RepositoryInstallation(ctx, account, name)
	if err != nil {
		return false
	}
	for _, window := range u.quota().Windows {
		if window.Installation == strconv.FormatInt(id, 10) && window.Resource == githubrate.Core &&
			window.Reset.After(now) && window.Remaining < window.Limit/unreadWordsShare {
			u.hold(account, window.Reset)
			return true
		}
	}
	return false
}

func (u *unreadWords) hold(account string, until time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, held := u.held[account]; !held {
		u.logger().Info("dispatch delivery: the read of unread words leaves an account its GitHub requests", "account", account, "until", until)
	}
	u.held[account] = until
}

package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, p windowGitHubPull, open, wrote bool, cost *windowPassCost) (bool, error) {
	var differs, linkOwed bool
	needsClaim := open && r.attributor.readsMergeBotClaims(repo.full)
	ownName := strings.EqualFold(repo.full, repo.gitHubName())
	err := r.pool.QueryRow(ctx, `
		select `+windowHeadDisagrees+`,
			exists (select from pull_request_link_reads l where l.repo = lower($1) and l.number = $2)
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'
		limit 1`, repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, needsClaim, p.LastEditedAt, ownName).Scan(&differs, &linkOwed)
	stored := err == nil
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if !open {
			return true, nil
		}
	case err != nil:
		return false, err
	case !wrote || linkOwed:
		return true, nil
	case open && (!differs || p.Head == "" || p.HeadRef == "" || p.BaseRef == ""):
		return true, nil
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return false, err
	}
	read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil, repo.gitHubName(), p.Number, r.clock.Now(), headReadMode{ownPullRequest: true})
	failure := errors.Join(err, read.refusal)
	if failure == nil && read.refused {
		failure = errors.New("the head row kept its stored facts against GitHub's answer")
	}
	if failure != nil {
		marked := false
		if open {
			cause := fmt.Sprintf("the read of its head row failed: %v", failure)
			writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if needsClaim {
				if _, claimErr := duty.ExecFenced(writeCtx, r.pool, windowClaimRetryOwed, repo.full, p.Number, p.Head, p.HeadRef,
					p.BaseRef, needsClaim, p.LastEditedAt, ownName, windowLinkRetryAfter, mergewindow.MergeWindowChannel); claimErr != nil {
					return false, errors.Join(failure, claimErr)
				}
			}
			apart, markErr := duty.CollectFenced(writeCtx, r.pool, pgx.RowTo[bool], `
				with apart as (
					select f.repo, f.number from pull_request_window_facts f
					where f.repo = $1 and f.number = $2 and f.head_sha = $3 and f.updated_at < $4
						and not exists (
							select from pull_request_heads h where lower(h.repo) = lower(f.repo)
								and h.number = f.number and h.state = 'open' and h.head_sha = f.head_sha)
				), marked as (
					update pull_request_window_facts f set `+unreadSetOf("f.", "$5", "'{}'", "$6")+`
					from apart where f.repo = apart.repo and f.number = apart.number
						and (not ($7 = any(f.unread)) or f.unread_causes->>$7 is distinct from $8)
				)
				select exists (select from apart)`,
				repo.full, p.Number, p.Head, started, windowNames(mergewindow.UnreadState), windowCauses(cause, mergewindow.UnreadState),
				mergewindow.UnreadState, windowStoredCause(cause))
			if markErr != nil {
				return false, errors.Join(err, markErr)
			}
			if marked = slices.Contains(apart, true); marked {
				cost.leftUnread(repo.full, p.Number, cause, mergewindow.UnreadState)
			}
		}
		if _, limited := githubapp.AsRateLimit(err); limited {
			return false, err
		}
		if marked {
			return false, nil
		}
		message := "dispatch: merge window reconcile: write the head row of a pull request no event reached"
		if stored {
			message = "dispatch: merge window reconcile: repair the head row of a pull request an event left behind"
		}
		r.logger.Warn(message, "repo", repo.full, "number", p.Number, "error", failure)
		return false, nil
	}
	if stored {
		cost.headsRepaired++
	} else {
		cost.headsWritten++
	}
	if open {
		if err := r.answerState(ctx, repo, p.Number); err != nil {
			return false, err
		}
		_, err = r.pool.Exec(ctx, `
			select pg_notify($6, ''), (
				select pg_notify($7, '') from pull_request_link_reads
				where repo = lower($1) and number = $2 and due_at <= clock_timestamp()
			) where exists (
				select from pull_request_heads
				where lower(repo) = lower($1) and number = $2 and state = 'open'
				and head_sha = $3 and head_ref = $4 and base_ref = $5)`,
			repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, mergewindow.MergeWindowChannel, MergeWindowRefreshChannel)
	}
	return err == nil, err
}

const windowHeadDisagrees = `h.head_sha <> $3 or h.head_ref <> $4 or h.base_ref <> $5
			or ($6 and merge_bot_claimed_issue(h, $7::timestamptz) is null)
			or ($8 and (` + store.HeadCrossRepository + `) is null)`

const windowClaimRetryOwed = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $9::interval
		where exists (
			select from pull_request_heads h
			where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and (` + windowHeadDisagrees + `))
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($10, '') from owed`

func (r *WindowReconcile) answerState(ctx context.Context, repo windowRepo, number int) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		update pull_request_window_facts set `+unreadSet("'{}'", "$3", "null")+`
		where repo = $1 and number = $2 and ($4 = any(unread) or unread_causes ? $4)`,
		repo.full, number, windowNames(mergewindow.UnreadState), mergewindow.UnreadState)
	return err
}

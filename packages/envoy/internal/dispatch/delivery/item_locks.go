package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockHeadNumber(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	batch := &store.LockBatch{}
	store.QueueLockWait(batch, "lock the head rows before the number", headsAheadOfHead, repo, number)
	batch.QueueExec("lock the number of the pull request", numberAheadOfHead, repo, number)
	return store.SendBatch(ctx, tx, batch)
}

const headsAheadOfHead = `select 1 from pull_request_heads h
	where regexp_replace(lower(h.repo), '\.git$', '') = lower($1::text) and h.number = $2
		and lower($1::text) = regexp_replace(lower($1::text), '\.git$', '')
	order by h.repo collate "C" for no key update`

const movedPullRequests = `select regexp_replace(lower(given.repo), '\.git$', '') as repo, given.number from unnest($1::text[], $2::int[]) given(repo, number)`

const (
	headsAheadOfDeliveries = `select 1 from pull_request_heads h join unnest($1::text[], $2::int[]) given(repo, number)
		on regexp_replace(lower(h.repo), '\.git$', '') = regexp_replace(lower(given.repo), '\.git$', '') and h.number = given.number
			and (lower(h.repo) = lower(given.repo) or lower(given.repo) = regexp_replace(lower(given.repo), '\.git$', ''))
		order by h.repo collate "C", h.number for no key update of h`
	itemsAheadOfDeliveries = `select 1 from pull_request_items i join (` + movedPullRequests + `) moved on i.repo = moved.repo and i.number = moved.number
		order by i.repo, i.number for update of i`
)

var (
	numberAheadOfHead        = store.NewItemLocksSQL(`select regexp_replace(lower($1::text), '\.git$', '') as repo, $2::integer as number`)
	numbersAheadOfDeliveries = store.NewItemLocksSQL(movedPullRequests)
)

package deliverystore

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var lockStoredHeadsStatement = store.NewStatement("delivery.lockStoredHeads", `
	select pg_advisory_xact_lock(key)
	from (select distinct `+refs.PullRequestHeadLockKeyPrefix+"pr.repo"+refs.PullRequestHeadLockKeySuffix+` as key
		from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`, store.Lock)
var lockedFollowedHeadsStatement = store.NewStatement("delivery.lockedFollowedHeads", `
	select h.repo, h.number, h.issue_key, h.state, h.attribution_complete from pull_request_heads h
	join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
	order by h.repo collate "C", h.number for no key update of h`, store.Lock)
var storedAttributionsAgainStatement = store.NewStatement("delivery.storedAttributionsAgain", `
	select pr.repo, pr.number, pr.issue_key, pr.attribution_head_repo, `+AttributionInputsUnread+`, pr.updated_at,
		h.repo, r.repo, r.issue_key
	from delivery_pull_requests pr
	join unnest($1::text[], $2::int[]) as judged(repo, number) on pr.repo = judged.repo and pr.number = judged.number
	`+followedHeadJoinPR+`
	`+ownerRowJoinPR, store.Read)
var lockWrittenDeliveryRowsStatement = store.NewStatement("delivery.lockWrittenDeliveryRows", `
	select pr.repo, pr.number, pr.updated_at from delivery_pull_requests pr
	join unnest($1::text[], $2::int[]) as written(repo, number) on pr.repo = written.repo and pr.number = written.number
	order by pr.repo collate "C", pr.number for no key update of pr`, store.Lock)
var moveStoredHeadStatement = store.NewStatement("delivery.moveStoredHead", `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`, store.Write)
var writeStoredRowsStatement = store.NewStatement("delivery.writeStoredRows", `
	update delivery_pull_requests pr
	set issue_key = case when given.write then given.issue else pr.issue_key end,
		updated_at = case when given.write and pr.issue_key is distinct from given.issue then now() else pr.updated_at end,
		attribution_checked_at = now()
	from unnest($1::text[], $2::int[], $3::text[], $4::boolean[], $5::timestamptz[]) as given(repo, number, issue, write, read_at)
	where pr.repo = given.repo and pr.number = given.number and pr.updated_at = given.read_at`, store.Write)
var completedHeadCreditStatement = store.NewStatement("delivery.completedHeadCredit", `
	select h.repo is not null, h.issue_key, r.issue_key, coalesce(h.reopen_event_at > $3::timestamptz, false)
	from (select $1::text as repo, $2::int as number) pr
	`+followedHeadJoinPR+`
	`+ownerRowJoinPR, store.Read)
var goneHeadRepositoryStatement = store.NewStatement("delivery.goneHeadRepository", `
	select coalesce(h.repo is not null and h.issue_key is null, false)
	from (select $1::text as repo, $2::int as number) pr
	`+followedHeadJoinPR, store.Read)

// FollowedHead is the stored head one delivery row currently follows.
type FollowedHead struct {
	Repo, State, Ref string
	Issue            *string
	Complete         bool
}

// AttributionOwner is the spelling that owns one delivery row's attribution.
type AttributionOwner struct {
	Repo  string
	Issue *string
}

// StoredAttribution contains persisted inputs and resolved candidates before orchestration decides a write.
type StoredAttribution struct {
	Repo           string
	Number         int
	URL            string
	Issue          *string
	ReadAt         time.Time
	Unread         bool
	HeadRepo       *string
	Cited          []string
	Picked, Passed *AttributionCandidate
	Head           *FollowedHead
	Owner          AttributionOwner
}

// JudgeStoredPullRequests reads one bounded, deterministically ordered population with candidate,
// followed-head, and owner-spelling projections before acquiring row or advisory locks.
func JudgeStoredPullRequests(ctx context.Context, tx pgx.Tx, limit int) ([]StoredAttribution, error) {
	rows, err := AttributionBatchStatement.Query(ctx, tx, limit)
	if err != nil {
		return nil, fmt.Errorf("judge stored pull requests: %w", err)
	}
	judged, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (StoredAttribution, error) {
		var j StoredAttribution
		var pickedKey, pickedSource, passedKey, headRepo, headState, headRef *string
		var pickedRank, pickedN, passedRank, passedN *int
		var headIssue *string
		var headComplete *bool
		err := row.Scan(&j.Repo, &j.Number, &j.URL, &j.Issue, &j.ReadAt, &j.Unread, &j.HeadRepo, &j.Cited,
			&pickedKey, &pickedSource, &pickedRank, &pickedN, &passedKey, &passedRank, &passedN,
			&headRepo, &headIssue, &headState, &headRef, &headComplete, &j.Owner.Repo, &j.Owner.Issue)
		if err != nil {
			return StoredAttribution{}, err
		}
		if pickedKey != nil {
			j.Picked = &AttributionCandidate{Key: *pickedKey, Source: deliverydata.AttributionSource(*pickedSource), Rank: *pickedRank, N: *pickedN, Held: true}
		}
		if passedKey != nil {
			j.Passed = &AttributionCandidate{Key: *passedKey, Rank: *passedRank, N: *passedN}
		}
		if headRepo != nil {
			j.Head = &FollowedHead{Repo: *headRepo, State: *headState, Ref: *headRef, Issue: headIssue, Complete: *headComplete}
		}
		return j, nil
	})
	if err != nil {
		return nil, fmt.Errorf("judge stored pull requests: %w", err)
	}
	return judged, nil
}

// LockStoredPullRequestHeads acquires pull-request head advisory locks in ascending key order
// to serialize stored-row attribution with head writes without deadlocking.
func LockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	return lockStoredHeadsStatement.ExecLockWait(ctx, tx, repos, numbers)
}

// LockFollowedHeads locks followed head rows in byte order (repo collate "C", number)
// and returns their current attribution state.
func LockFollowedHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) (map[deliverydata.PullRequestKey]FollowedHead, error) {
	rows, err := lockedFollowedHeadsStatement.Query(ctx, tx, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
	}
	type entry struct {
		key  deliverydata.PullRequestKey
		head FollowedHead
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var entry entry
		err := row.Scan(&entry.key.Repo, &entry.key.Number, &entry.head.Issue, &entry.head.State, &entry.head.Complete)
		return entry, err
	})
	if err != nil {
		return nil, fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
	}
	found := make(map[deliverydata.PullRequestKey]FollowedHead, len(heads))
	for _, entry := range heads {
		found[entry.key] = entry.head
	}
	return found, nil
}

// StoredAttributionAgain contains the rechecked facts whose changes invalidate a judgement.
type StoredAttributionAgain struct {
	Issue, HeadRepo *string
	Unread          bool
	ReadAt          time.Time
	Followed        *string
	Owner           AttributionOwner
}

// ReadStoredAttributionsAgain rechecks inputs, followed head, and owner spelling after head locks
// are acquired so judgements invalidated by concurrent writes are skipped.
func ReadStoredAttributionsAgain(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) (map[deliverydata.PullRequestKey]StoredAttributionAgain, error) {
	rows, err := storedAttributionsAgainStatement.Query(ctx, tx, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	type entry struct {
		key deliverydata.PullRequestKey
		row StoredAttributionAgain
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var entry entry
		err := row.Scan(&entry.key.Repo, &entry.key.Number, &entry.row.Issue, &entry.row.HeadRepo, &entry.row.Unread, &entry.row.ReadAt, &entry.row.Followed, &entry.row.Owner.Repo, &entry.row.Owner.Issue)
		return entry, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	again := make(map[deliverydata.PullRequestKey]StoredAttributionAgain, len(found))
	for _, entry := range found {
		again[entry.key] = entry.row
	}
	return again, nil
}

// LockWrittenDeliveryRows locks delivery rows in byte order after owner locks and returns their
// current updated_at timestamps for optimistic version-guarded writes.
func LockWrittenDeliveryRows(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) (map[deliverydata.PullRequestKey]time.Time, error) {
	rows, err := lockWrittenDeliveryRowsStatement.Query(ctx, tx, repos, numbers)
	if err != nil {
		return nil, fmt.Errorf("lock the delivery rows the pass writes: %w", err)
	}
	type entry struct {
		key deliverydata.PullRequestKey
		at  time.Time
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (entry, error) {
		var entry entry
		err := row.Scan(&entry.key.Repo, &entry.key.Number, &entry.at)
		return entry, err
	})
	if err != nil {
		return nil, fmt.Errorf("lock the delivery rows the pass writes: %w", err)
	}
	readAt := make(map[deliverydata.PullRequestKey]time.Time, len(found))
	for _, entry := range found {
		readAt[entry.key] = entry.at
	}
	return readAt, nil
}

// QueueMoveStoredHead appends the head attribution change after queued owner events.
func QueueMoveStoredHead(batch *store.WriteBatch, repo string, number int, issue *string, source string) {
	moveStoredHeadStatement.QueueWrite(batch, "move the head row", repo, number, issue, source)
}

// QueueWriteStoredRows appends the version-guarded delivery-row changes in the same write phase.
func QueueWriteStoredRows(batch *store.WriteBatch, repos []string, numbers []int, issues []*string, writes []bool, readAt []time.Time) {
	writeStoredRowsStatement.QueueWrite(batch, "write the stored rows", repos, numbers, issues, writes, readAt)
}

// CompletedHeadCredit reads the attribution and reopen fence for a completed pull request.
func CompletedHeadCredit(ctx context.Context, tx pgx.Tx, repo string, number int, orderedAt *time.Time) (bool, *string, *string, bool, error) {
	var headed, reopened bool
	var headIssue, ownerIssue *string
	err := completedHeadCreditStatement.QueryRow(ctx, tx, repo, number, orderedAt).Scan(&headed, &headIssue, &ownerIssue, &reopened)
	if err != nil {
		return false, nil, nil, false, fmt.Errorf("read the head row of %s#%d: %w", repo, number, err)
	}
	return headed, headIssue, ownerIssue, reopened, nil
}

// GoneHeadRepository preserves the explicit nobody verdict of a stored head.
func GoneHeadRepository(ctx context.Context, db any, repo string, number int) (string, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (string, error) {
		var creditsNobody bool
		if err := goneHeadRepositoryStatement.QueryRow(ctx, tx, repo, number).Scan(&creditsNobody); err != nil {
			return "", fmt.Errorf("read the head row of %s#%d: %w", repo, number, err)
		}
		if creditsNobody {
			return "", nil
		}
		return repo, nil
	})
}

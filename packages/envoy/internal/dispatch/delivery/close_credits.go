package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrCloseCreditsMoved reports that CloseCredits.Write no longer writes what Rehearse wrote: a row
// refused its answer, or an event goes to an issue whose owner lock the transaction does not hold.
var ErrCloseCreditsMoved = errors.New("the pull requests that a close credits changed since their rehearsal")

// CloseCredits are GitHub's answers about pull requests that one close needs in storage and whose
// events move the revision of the issue it closes, so the close writes them in its own transaction.
type CloseCredits struct {
	heads  []PullRequestHead
	owners []string
}

type joinedHeadWrite struct {
	rehearsed bool
	owners    []string
}

func (j *joinedHeadWrite) refuses(changes []model.Event) bool {
	return slices.ContainsFunc(changes, func(event model.Event) bool {
		return event.IssueKey != nil && !slices.Contains(j.owners, *event.IssueKey)
	})
}

func compareHeadRows(a, b PullRequestHead) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)), cmp.Compare(a.Number, b.Number))
}

// Add keeps head's answer, one per pull request, in the order in which every close locks them. It
// reports whether the pull request is new.
func (c *CloseCredits) Add(head PullRequestHead) bool {
	at, held := slices.BinarySearchFunc(c.heads, head, compareHeadRows)
	if !held {
		c.heads = slices.Insert(c.heads, at, head)
	}
	return !held
}

// Drop takes back every answer and returns them.
func (c *CloseCredits) Drop() []PullRequestHead {
	heads := c.heads
	c.heads, c.owners = nil, nil
	return heads
}

// Empty reports whether the close credits no pull request.
func (c *CloseCredits) Empty() bool {
	return len(c.heads) == 0
}

// Owners are the issues that get an event of the rehearsed credits. The closing transaction locks
// them with its own, between Lock and Write.
func (c *CloseCredits) Owners() []string {
	return c.owners
}

// Lock takes what UpsertPullRequestHead locks before an issue owner: the delivery evidence, the
// pull requests in one order, and the commit reads that their writes end.
func (c *CloseCredits) Lock(ctx context.Context, tx pgx.Tx) error {
	locks := &store.LockBatch{}
	store.QueueLockDeliveryEvidence(locks)
	for _, head := range c.heads {
		store.QueueLockWait(locks, "lock the pull request head", pullRequestHeadWriteLocks, head.Repo, head.Number)
	}
	if err := store.SendBatch(ctx, tx, locks); err != nil {
		return fmt.Errorf("lock the pull requests that a close credits: %w", err)
	}
	for _, head := range c.heads {
		if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
			return err
		}
	}
	return nil
}

// Rehearse writes the credits in tx, which the caller rolls back, and learns their owners. It
// appends no event and locks no owner. It drops each pull request whose row refuses the answer and
// returns them.
func (c *CloseCredits) Rehearse(ctx context.Context, tx pgx.Tx, broker *events.Broker) ([]PullRequestHead, error) {
	if err := c.Lock(ctx, tx); err != nil {
		return nil, err
	}
	changes, refused, err := c.write(ctx, tx, broker, &joinedHeadWrite{rehearsed: true})
	if err != nil {
		return nil, err
	}
	c.owners = nil
	for _, event := range changes {
		if event.IssueKey != nil {
			c.owners = append(c.owners, *event.IssueKey)
		}
	}
	slices.Sort(c.owners)
	c.owners = slices.Compact(c.owners)
	c.heads = slices.DeleteFunc(c.heads, func(head PullRequestHead) bool {
		_, dropped := slices.BinarySearchFunc(refused, head, compareHeadRows)
		return dropped
	})
	return refused, nil
}

// Write writes the credits with their events in tx, which holds Lock's locks and the owner locks of
// Owners. The caller publishes the events after its commit. On ErrCloseCreditsMoved the caller rolls
// back.
func (c *CloseCredits) Write(ctx context.Context, tx pgx.Tx, broker *events.Broker) ([]model.Event, error) {
	changes, refused, err := c.write(ctx, tx, broker, &joinedHeadWrite{owners: c.owners})
	if err != nil {
		return nil, err
	}
	if len(refused) > 0 {
		return nil, ErrCloseCreditsMoved
	}
	return changes, nil
}

// LeaveUnread marks each open or merged row of the credits unread in tx, which holds Lock's locks, so
// that the reconcile stores the answers that a refused close did not.
func (c *CloseCredits) LeaveUnread(ctx context.Context, tx pgx.Tx) error {
	for _, head := range c.heads {
		if _, err := tx.Exec(ctx, leaveHeadUnread, head.Repo, head.Number); err != nil {
			return fmt.Errorf("leave %s#%d unread after a refused close: %w", head.Repo, head.Number, err)
		}
	}
	return nil
}

func (c *CloseCredits) write(ctx context.Context, tx pgx.Tx, broker *events.Broker, joined *joinedHeadWrite) (changes []model.Event, refused []PullRequestHead, err error) {
	for _, head := range c.heads {
		head.joined = joined
		written, err := upsertPullRequestHeadLocked(ctx, tx, broker, head)
		if err != nil {
			return nil, nil, err
		}
		accepted := false
		if written.applied {
			if accepted, err = HeadStoredAs(ctx, tx, head); err != nil {
				return nil, nil, err
			}
		}
		if !accepted {
			refused = append(refused, head)
			continue
		}
		changes = append(changes, written.moved...)
	}
	return changes, refused, nil
}

// HeadStoredAs reports whether storage holds head's state, commit and credit, read and complete.
func HeadStoredAs(ctx context.Context, q store.Queryer, head PullRequestHead) (stored bool, err error) {
	err = q.QueryRow(ctx, `
		select exists (select from pull_request_heads h
			where lower(h.repo) = lower($1) and h.number = $2 and `+HeadWinsItsSpellings+`
				and h.state = $3 and h.head_sha = $4 and h.attribution_complete
				and h.checked_at is not null and h.issue_key is not distinct from $5::text)
	`, head.Repo, head.Number, head.State, head.HeadSHA, head.IssueKey).Scan(&stored)
	if err != nil {
		return false, fmt.Errorf("read the stored head of %s#%d: %w", head.Repo, head.Number, err)
	}
	return stored, nil
}

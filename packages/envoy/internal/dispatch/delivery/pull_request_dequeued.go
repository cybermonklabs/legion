package delivery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// DequeuedEventType is the event Dispatch appends on an issue's stream when GitHub removes a pull
// request attributed to that issue from its merge queue for any reason but the pull request's own
// merge. Legion's daemon reads it to tell the issue's current merger that its pull request left
// the queue; the daemon reads no GitHub of its own.
const DequeuedEventType = "pull_request.dequeued"

var DequeuedEventActor = model.Actor{Kind: "system", ID: "pull-request-dequeued"}

// PullRequestDequeuedEventPayload is a pull_request.dequeued event's payload: the pull request
// (its repository as the head row spells it, and its number), the head GitHub's dequeued envelope
// names, and GitHub's reason for the removal as the envelope gives it, which may be empty.
type PullRequestDequeuedEventPayload struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Reason     string `json:"reason"`
}

// headDequeue is a head write's merge-queue removal: the head and reason of a `pull_request`
// envelope whose action is `dequeued`.
type headDequeue struct {
	head, reason string
}

// envelopeDequeue answers the merge-queue removal a `pull_request` envelope records, or nil where
// it records none that an issue's merger is owed: an envelope of another action, a removal by the
// pull request's merge (reason MERGE, which its closed envelope records), and a removal of a pull
// request GitHub already calls merged.
func envelopeDequeue(payload map[string]string) *headDequeue {
	if payload["action"] != "dequeued" || payload["reason"] == "MERGE" || payload["merged"] == "true" {
		return nil
	}
	return &headDequeue{head: payload["head_sha"], reason: payload["reason"]}
}

// dequeuedIssue reads, in the head write's transaction, the issue repo#number's stored row is
// completely attributed to while the pull request is open. The head write runs before it, so the
// row it reads is the one this delivery left; a row credited to no issue, read incompletely, or
// closed or merged answers nothing.
const dequeuedIssue = `
	select issue_key from pull_request_heads
	where repo = $1 and number = $2 and state = 'open' and attribution_complete and issue_key is not null`

// appendDequeued appends the pull_request.dequeued event of removal on the issue repo#number is
// attributed to, in tx, and answers the event written, or none where the pull request is owed none
// (dequeuedIssue). Its caller runs it only for a write that claimed its delivery's head effect
// (upsertPullRequestHead), so a redelivery of the same GitHub delivery appends nothing.
func appendDequeued(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, removal headDequeue) ([]model.Event, error) {
	var issue string
	switch err := tx.QueryRow(ctx, dequeuedIssue, repo, number).Scan(&issue); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read the issue the merge-queue removal of %s#%d reaches: %w", repo, number, err)
	}
	dequeued := []model.Event{{IssueKey: &issue, Type: DequeuedEventType, Actor: DequeuedEventActor,
		Payload: PullRequestDequeuedEventPayload{Repository: repo, Number: number, Head: removal.head, Reason: removal.reason}}}
	if err := broker.LockOwners(ctx, tx, dequeued...); err != nil {
		return nil, fmt.Errorf("record the merge-queue removal of %s#%d: %w", repo, number, err)
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return broker.QueueAppend(batch, dequeued[0], func(written model.Event) { dequeued[0] = written })
	}); err != nil {
		return nil, fmt.Errorf("record the merge-queue removal of %s#%d: %w", repo, number, err)
	}
	return dequeued, nil
}

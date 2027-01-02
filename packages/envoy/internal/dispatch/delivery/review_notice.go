package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (in *Intake) recordReviewNotice(ctx context.Context, envelope *contracts.Envelope) error {
	tokens := strings.Split(envelope.Topic, ".")
	if envelope.Source != "github" || envelope.SourceEventID == "" || len(tokens) != 7 || tokens[4] != "pr" || tokens[6] != "review" {
		return nil
	}
	body, err := githubbody.Of(*envelope)
	if errors.Is(err, githubbody.ErrOtherObject) || errors.Is(err, githubbody.ErrNone) || body.Omitted != nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	event, err := githubbody.ReviewOf(body)
	if err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	review, pull, repository := event.Review, event.PullRequest, event.Repository
	state := strings.ToUpper(review.State)
	if event.Action != "submitted" || !wireevents.ReviewSubmissionState(state) || review.SubmittedAt == nil ||
		review.ID <= 0 || pull.ID <= 0 || repository.ID <= 0 || pull.Number <= 0 || pull.Number > math.MaxInt32 {
		return nil
	}
	var text struct {
		Body      string `json:"body"`
		Truncated string `json:"body_truncated"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &text); err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	fact := wireevents.GitHubReviewSubmitted{Repo: repository.FullName, Number: int(pull.Number), RepositoryID: repository.ID,
		PullID: pull.ID, ReviewID: review.ID, ReviewNodeID: review.NodeID, Author: review.User.Login, AuthorID: review.User.ID,
		AuthorNodeID: review.User.NodeID, AuthorType: review.User.Type, State: state, Body: text.Body,
		BodyTruncated: text.Truncated == "true", ReviewedCommit: review.CommitID, WebhookHead: pull.Head.SHA,
		WebhookHeadAt: pull.UpdatedAt, SubmittedAt: review.SubmittedAt.UTC(), DeliveryID: envelope.SourceEventID}
	if !fact.ValidSubmission() {
		return nil
	}
	if in.events == nil {
		return errors.New("the GitHub review intake has no event broker")
	}
	var lockedHead *workflowstore.TaskPullHead
	tx, err := in.pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		lockedHead = nil
		if err := duty.CheckFence(ctx, tx); err != nil {
			return err
		}
		if err := LockPullRequestHead(ctx, tx, fact.Repo, fact.Number); err != nil {
			return err
		}
		head, err := workflowstore.ReadTaskPullHead(ctx, tx, fact.Repo, fact.Number)
		if err != nil || !exactReviewPull(head, fact.RepositoryID, fact.PullID) {
			return err
		}
		lockedHead = &head
		return store.LockOwner(ctx, tx, store.IssueOwner(head.Issue))
	})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `insert into github_review_intake (repository_id, pull_id, review_id, repo, number, review)
		values ($1, $2, $3, lower($4), $5, $6) on conflict (repository_id, pull_id, review_id) do nothing`,
		fact.RepositoryID, fact.PullID, fact.ReviewID, fact.Repo, fact.Number, fact); err != nil {
		return err
	}
	var stored []model.Event
	if lockedHead != nil {
		stored, err = appendReadyReviews(ctx, tx, in.events, fact.Repo, fact.Number, lockedHead)
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, event := range stored {
		in.events.Publish(event)
	}
	return nil
}

func exactReviewPull(head workflowstore.TaskPullHead, repositoryID, pullID int64) bool {
	return head.Issue != "" && !head.Ambiguous && head.AttributionComplete && head.InRepository != nil &&
		*head.InRepository && head.RepositoryID == repositoryID && head.PullRequestID == pullID
}

func queueReviewPending(batch *store.WriteBatch, repo string, number int, pending *bool) {
	batch.Queue("read whether a GitHub review waits for its issue event", `select exists (select from github_review_intake
		where repo = lower($1) and number = $2 and event_id is null)`, repo, number).QueryRow(func(row pgx.Row) error {
		return row.Scan(pending)
	})
}

func appendReadyReviews(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, number int, lockedHead *workflowstore.TaskPullHead) ([]model.Event, error) {
	var head workflowstore.TaskPullHead
	if lockedHead != nil {
		head = *lockedHead
	} else {
		var err error
		head, err = workflowstore.ReadTaskPullHead(ctx, tx, repo, number)
		if err != nil || !head.Identified() || !exactReviewPull(head, head.RepositoryID, head.PullRequestID) {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `select review from github_review_intake
		where repo = lower($1) and number = $2 and repository_id = $3 and pull_id = $4 and event_id is null order by review_id`,
		repo, number, head.RepositoryID, head.PullRequestID)
	if err != nil {
		return nil, err
	}
	reviews, err := pgx.CollectRows(rows, pgx.RowTo[wireevents.GitHubReviewSubmitted])
	if err != nil || len(reviews) == 0 {
		return nil, err
	}
	if lockedHead == nil {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(head.Issue)); err != nil {
			return nil, err
		}
	}
	if held, _, err := RepositoryIDHeld(ctx, tx, head.Issue, head.RepositoryID); err != nil || !held {
		return nil, err
	}
	stored := make([]model.Event, 0, len(reviews))
	actor := model.Actor{Kind: "system", ID: wireevents.GitHubReviewIntakeActor}
	for _, fact := range reviews {
		fact.Repo, fact.Branch, fact.Body = head.Repository, head.Branch, ""
		if !fact.Valid() {
			continue
		}
		event, err := broker.Append(ctx, tx, model.GitHubReviewSubmitted.New(model.Event{IssueKey: &head.Issue}, actor, fact))
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `update github_review_intake set event_id = $1
			where repository_id = $2 and pull_id = $3 and review_id = $4`, event.ID, fact.RepositoryID, fact.PullID, fact.ReviewID); err != nil {
			return nil, err
		}
		stored = append(stored, event)
	}
	return stored, nil
}

// ReadIssueReview fills the private body and the latest head evidence of an already authorized issue event.
func ReadIssueReview(ctx context.Context, db store.Queryer, issue string, event model.Event) (model.Event, error) {
	if event.Type != wireevents.GitHubReviewSubmittedEvent || event.IssueKey == nil || *event.IssueKey != issue ||
		event.Actor.Kind != "system" || event.Actor.ID != wireevents.GitHubReviewIntakeActor {
		return event, nil
	}
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		return event, err
	}
	var fact wireevents.GitHubReviewSubmitted
	if err := json.Unmarshal(raw, &fact); err != nil {
		return event, err
	}
	var body string
	err = db.QueryRow(ctx, `select coalesce(review->>'body', '') from github_review_intake
		where event_id = $1 and repository_id = $2 and pull_id = $3 and review_id = $4`, event.ID,
		fact.RepositoryID, fact.PullID, fact.ReviewID).Scan(&body)
	if err == nil {
		fact.Body = body
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return event, err
	}
	fact.ScopedRead = err == nil || fact.Body != ""
	head, err := workflowstore.ReadTaskPullHead(ctx, db, fact.Repo, fact.Number)
	if err != nil {
		return event, err
	}
	fact.CurrentHead = ""
	if head.Issue == issue && exactReviewPull(head, fact.RepositoryID, fact.PullID) {
		fact.CurrentHead = reviewHeadAtRead(fact, head)
	}
	event.Payload = fact
	return event, nil
}

func reviewHeadAtRead(review wireevents.GitHubReviewSubmitted, head workflowstore.TaskPullHead) string {
	if !commitid.Valid(head.Head) || commitid.Zero(head.Head) {
		return ""
	}
	if strings.EqualFold(head.Head, review.WebhookHead) {
		return head.Head
	}
	if head.EventAt == nil {
		return ""
	}
	if review.WebhookHeadAt != nil {
		if head.EventAt.Before(*review.WebhookHeadAt) {
			return review.WebhookHead
		}
		if head.EventAt.Equal(*review.WebhookHeadAt) {
			return ""
		}
	} else if head.EventAt.Before(review.SubmittedAt) {
		return ""
	}
	return head.Head
}

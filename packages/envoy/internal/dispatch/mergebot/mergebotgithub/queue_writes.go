package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const enqueueQueueMutation = `mutation($id:ID!,$head:GitObjectID!,$intent:String!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head,clientMutationId:$intent}){clientMutationId mergeQueueEntry{id enqueuedAt position pullRequest{id headRefOid}}}}`
const dequeueQueueMutation = `mutation($id:ID!,$intent:String!){dequeuePullRequest(input:{id:$id,clientMutationId:$intent}){clientMutationId mergeQueueEntry{id enqueuedAt position pullRequest{id headRefOid}}}}`

// Enqueue supplies GitHub's expectedHeadOid; GitHub refuses a changed head.
// https://docs.github.com/en/graphql/reference/pulls#enqueuepullrequestinput
// The caller records the intent before sending. workflows says the entry changes a workflow
// file, which takes GITHUB_MERGE_BOT_QUEUE_WORKFLOWS.
func (w LandWrites) Enqueue(ctx context.Context, repo, node, head, intent string, workflows bool) (mergebot.QueueEntry, error) {
	profile := brokertokens.GITHUB_MERGE_BOT_QUEUE
	if workflows {
		profile = brokertokens.GITHUB_MERGE_BOT_QUEUE_WORKFLOWS
	}
	return w.queueMutation(ctx, repo, node, head, intent, profile, true)
}

// Dequeue removes the pull request's entry, whichever entry it is: GitHub's mutation takes the pull
// request, and the answer names the entry it removed. A removal writes no ref, so it takes
// GITHUB_MERGE_BOT_QUEUE.
func (w LandWrites) Dequeue(ctx context.Context, repo, node, head, intent string) (mergebot.QueueEntry, error) {
	return w.queueMutation(ctx, repo, node, head, intent, brokertokens.GITHUB_MERGE_BOT_QUEUE, false)
}

func (w LandWrites) queueMutation(ctx context.Context, repo, node, head, intent, profile string, enqueue bool) (mergebot.QueueEntry, error) {
	if node == "" || head == "" || intent == "" {
		return mergebot.QueueEntry{}, &mergebot.QueueRefusal{Reason: "queue mutation lacks a node, tested head or intent"}
	}
	ctx, _, _, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	ctx, token, _, err := w.grant(ctx, profile)
	if err != nil {
		return mergebot.QueueEntry{}, err
	}
	query, operation := dequeueQueueMutation, "dequeuePullRequest"
	variables := map[string]any{"id": node, "intent": intent}
	if enqueue {
		query, operation = enqueueQueueMutation, "enqueuePullRequest"
		variables["head"] = head
	}
	slog.InfoContext(ctx, "dispatch: merge bot: queue request", "repo", repo, "operation", operation, "node", node, "head", head, "intent", intent)
	body, status, _, callErr := w.client.GraphQL(ctx, token, query, variables)
	slog.InfoContext(ctx, "dispatch: merge bot: queue answer", "repo", repo, "operation", operation, "intent", intent, "status", status, "answer", string(body), "error", callErr)
	if callErr != nil {
		return mergebot.QueueEntry{}, callErr
	}
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		return mergebot.QueueEntry{}, fmt.Errorf("%s outcome unknown: HTTP %d", operation, status)
	}
	if status >= 400 && status < 500 {
		return mergebot.QueueEntry{}, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s returned HTTP %d", operation, status)}
	}
	if status != http.StatusOK {
		return mergebot.QueueEntry{}, fmt.Errorf("%s outcome unknown: HTTP %d", operation, status)
	}
	var answer struct {
		Errors []graphQLError `json:"errors"`
		Data   map[string]*struct {
			ClientMutationID string `json:"clientMutationId"`
			Entry            *struct {
				ID         string    `json:"id"`
				EnqueuedAt time.Time `json:"enqueuedAt"`
				Position   int       `json:"position"`
				Pull       *struct {
					ID   string `json:"id"`
					Head string `json:"headRefOid"`
				} `json:"pullRequest"`
			} `json:"mergeQueueEntry"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return mergebot.QueueEntry{}, fmt.Errorf("%s outcome unknown: unreadable answer: %w", operation, err)
	}
	if len(answer.Errors) != 0 {
		if slices.ContainsFunc(answer.Errors, graphQLError.unknownOutcome) {
			return mergebot.QueueEntry{}, fmt.Errorf("%s outcome unknown: %s", operation, body)
		}
		return mergebot.QueueEntry{}, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s refused by GitHub: %s", operation, body)}
	}
	payload := answer.Data[operation]
	if payload == nil || payload.Entry == nil || payload.Entry.Pull == nil || payload.Entry.Position <= 0 {
		return mergebot.QueueEntry{}, fmt.Errorf("%s outcome unknown: the answer names no queue entry", operation)
	}
	if payload.ClientMutationID != intent || payload.Entry.Pull.ID != node || payload.Entry.Pull.Head != head {
		return mergebot.QueueEntry{}, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s returned a mismatched queue entry", operation)}
	}
	if payload.Entry.ID == "" || payload.Entry.EnqueuedAt.IsZero() {
		return mergebot.QueueEntry{}, fmt.Errorf("%s outcome unknown: the answer names no entry identity", operation)
	}
	return mergebot.QueueEntry{Head: payload.Entry.Pull.Head, Position: payload.Entry.Position, ID: payload.Entry.ID, EnqueuedAt: payload.Entry.EnqueuedAt.UTC()}, nil
}

type graphQLError struct {
	Type string `json:"type"`
}

// unknownOutcome is whether GitHub may have applied the mutation despite this error. GitHub turns
// a mutation down unapplied with UNPROCESSABLE, NOT_FOUND or FORBIDDEN; a rate limit
// (RATE_LIMITED) or an untyped "Something went wrong" can follow an applied one, so the
// timeline settles it.
func (e graphQLError) unknownOutcome() bool {
	return e.Type != "UNPROCESSABLE" && e.Type != "NOT_FOUND" && e.Type != "FORBIDDEN"
}

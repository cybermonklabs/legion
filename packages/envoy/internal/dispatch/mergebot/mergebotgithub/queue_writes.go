package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const enqueueQueueMutation = `mutation($id:ID!,$head:GitObjectID!,$intent:String!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head,clientMutationId:$intent}){clientMutationId mergeQueueEntry{position pullRequest{id headRefOid}}}}`
const dequeueQueueMutation = `mutation($id:ID!,$intent:String!){dequeuePullRequest(input:{id:$id,clientMutationId:$intent}){clientMutationId mergeQueueEntry{position pullRequest{id headRefOid}}}}`

// Enqueue supplies GitHub's expectedHeadOid; GitHub refuses a changed head.
// https://docs.github.com/en/graphql/reference/pulls#enqueuepullrequestinput
// The caller records the intent before sending. workflows says the entry changes a workflow
// file, which takes GITHUB_MERGE_BOT_QUEUE_WORKFLOWS.
func (w LandWrites) Enqueue(ctx context.Context, repo, node, head, intent string, workflows bool) (int, error) {
	profile := brokertokens.GITHUB_MERGE_BOT_QUEUE
	if workflows {
		profile = brokertokens.GITHUB_MERGE_BOT_QUEUE_WORKFLOWS
	}
	return w.queueMutation(ctx, repo, node, head, intent, profile, true)
}

// Dequeue removes an entry, which writes no ref, so it takes GITHUB_MERGE_BOT_QUEUE.
func (w LandWrites) Dequeue(ctx context.Context, repo, node, head, intent string) (int, error) {
	return w.queueMutation(ctx, repo, node, head, intent, brokertokens.GITHUB_MERGE_BOT_QUEUE, false)
}

func (w LandWrites) queueMutation(ctx context.Context, repo, node, head, intent, profile string, enqueue bool) (int, error) {
	if node == "" || head == "" || intent == "" {
		return 0, &mergebot.QueueRefusal{Reason: "queue mutation lacks a node, tested head or intent"}
	}
	ctx, _, _, err := botRepo(ctx, repo)
	if err != nil {
		return 0, err
	}
	ctx, token, _, err := w.grant(ctx, profile)
	if err != nil {
		return 0, err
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
		return 0, callErr
	}
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		return 0, fmt.Errorf("%s outcome unknown: HTTP %d", operation, status)
	}
	if status >= 400 && status < 500 {
		return 0, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s returned HTTP %d", operation, status)}
	}
	if status != http.StatusOK {
		return 0, fmt.Errorf("%s outcome unknown: HTTP %d", operation, status)
	}
	var answer struct {
		Errors []graphQLError `json:"errors"`
		Data   map[string]*struct {
			ClientMutationID string `json:"clientMutationId"`
			Entry            *struct {
				Position int `json:"position"`
				Pull     *struct {
					ID   string `json:"id"`
					Head string `json:"headRefOid"`
				} `json:"pullRequest"`
			} `json:"mergeQueueEntry"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return 0, fmt.Errorf("%s outcome unknown: unreadable answer: %w", operation, err)
	}
	if len(answer.Errors) != 0 {
		if slices.ContainsFunc(answer.Errors, graphQLError.unknownOutcome) {
			return 0, fmt.Errorf("%s outcome unknown: %s", operation, body)
		}
		return 0, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s refused by GitHub: %s", operation, body)}
	}
	payload := answer.Data[operation]
	if payload == nil || payload.Entry == nil || payload.Entry.Pull == nil || payload.Entry.Position <= 0 {
		return 0, fmt.Errorf("%s outcome unknown: the answer names no queue entry", operation)
	}
	if payload.ClientMutationID != intent || payload.Entry.Pull.ID != node || payload.Entry.Pull.Head != head {
		return 0, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s returned a mismatched queue entry", operation)}
	}
	return payload.Entry.Position, nil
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

package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const enqueueQueueMutation = `mutation($id:ID!,$head:GitObjectID!,$intent:String!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head,clientMutationId:$intent}){clientMutationId mergeQueueEntry{position pullRequest{number headRefOid}}}}`
const dequeueQueueMutation = `mutation($id:ID!,$intent:String!){dequeuePullRequest(input:{id:$id,clientMutationId:$intent}){clientMutationId mergeQueueEntry{position pullRequest{number headRefOid}}}}`

// Enqueue supplies GitHub's expectedHeadOid; GitHub refuses a changed head.
// https://docs.github.com/en/graphql/reference/pulls#enqueuepullrequestinput
// The caller records the intent before sending.
func (w LandWrites) Enqueue(ctx context.Context, repo, node, head, intent string) (int, error) {
	return w.queueMutation(ctx, repo, node, head, intent, true)
}

// Dequeue removes a previously entered member; the caller records the intent first.
func (w LandWrites) Dequeue(ctx context.Context, repo, node, head, intent string) (int, error) {
	return w.queueMutation(ctx, repo, node, head, intent, false)
}

func (w LandWrites) queueMutation(ctx context.Context, repo, node, head, intent string, enqueue bool) (int, error) {
	if node == "" || head == "" || intent == "" {
		return 0, &mergebot.QueueRefusal{Reason: "queue mutation lacks a node, tested head or intent"}
	}
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return 0, err
	}
	token, _, err := w.client.RepositoryQueueToken(ctx, owner, name)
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
	var answer struct {
		Errors []json.RawMessage `json:"errors"`
		Data   map[string]*struct {
			ClientMutationID string `json:"clientMutationId"`
			Entry            *struct {
				Position int `json:"position"`
				Pull     *struct {
					Number int    `json:"number"`
					Head   string `json:"headRefOid"`
				} `json:"pullRequest"`
			} `json:"mergeQueueEntry"`
		} `json:"data"`
	}
	decodeErr := json.Unmarshal(body, &answer)
	if status == http.StatusOK && decodeErr == nil && len(answer.Errors) != 0 {
		return 0, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s refused by GitHub: %s", operation, body)}
	}
	if callErr != nil {
		return 0, callErr
	}
	if status >= 400 && status < 500 {
		return 0, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s returned HTTP %d", operation, status)}
	}
	if status != http.StatusOK {
		return 0, fmt.Errorf("%s outcome unknown: HTTP %d", operation, status)
	}
	payload := answer.Data[operation]
	if decodeErr != nil || payload == nil || payload.ClientMutationID != intent || payload.Entry == nil || payload.Entry.Position <= 0 || payload.Entry.Pull == nil || payload.Entry.Pull.Number <= 0 || payload.Entry.Pull.Head != head {
		return 0, &mergebot.QueueRefusal{Reason: fmt.Sprintf("%s returned an incomplete or mismatched queue entry", operation)}
	}
	return payload.Entry.Position, nil
}

package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const removalTimelineQuery = `query MergeBotRemoval($owner:String!,$repo:String!,$number:Int!,$after:String){
 repository(owner:$owner,name:$repo){pullRequest(number:$number){
  timelineItems(first:100,after:$after,itemTypes:[REMOVED_FROM_MERGE_QUEUE_EVENT]){
   nodes{__typename ... on RemovedFromMergeQueueEvent{id createdAt reason beforeCommit{oid}}}
   pageInfo{hasNextPage endCursor}
  }
 }}
}`

type removalTimelinePage struct {
	Nodes []struct {
		Type         string    `json:"__typename"`
		ID           string    `json:"id"`
		CreatedAt    time.Time `json:"createdAt"`
		Reason       *string   `json:"reason"`
		BeforeCommit *struct {
			OID string `json:"oid"`
		} `json:"beforeCommit"`
	} `json:"nodes"`
	PageInfo *struct {
		HasNextPage bool    `json:"hasNextPage"`
		EndCursor   *string `json:"endCursor"`
	} `json:"pageInfo"`
}

// RemovalEvent accepts only one exact-group event from a complete bounded read.
// GitHub's reason is nullable text; only the bot interprets the observed
// failed_checks value as failure authority. Other/missing reasons remain data,
// never a guessed failure. See GitHub's GraphQL Pull requests reference.
func (r Reads) RemovalEvent(ctx context.Context, repo string, number int, groupSHA string) (mergebot.RemovalEvent, bool, error) {
	if groupSHA == "" {
		return mergebot.RemovalEvent{}, false, nil
	}
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return mergebot.RemovalEvent{}, false, err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return mergebot.RemovalEvent{}, false, err
	}
	var after *string
	seenCursors := map[string]bool{}
	matches := 0
	var event mergebot.RemovalEvent
	for range 10 {
		body, status, _, err := r.client.GraphQL(ctx, token, removalTimelineQuery, map[string]any{"owner": owner, "repo": name, "number": number, "after": after})
		if err != nil {
			return mergebot.RemovalEvent{}, false, err
		}
		if status != http.StatusOK {
			return mergebot.RemovalEvent{}, false, fmt.Errorf("read removal timeline of %s#%d: HTTP %d", repo, number, status)
		}
		var answer struct {
			Errors []json.RawMessage `json:"errors"`
			Data   *struct {
				Repository *struct {
					PullRequest *struct {
						TimelineItems *removalTimelinePage `json:"timelineItems"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return mergebot.RemovalEvent{}, false, fmt.Errorf("decode removal timeline of %s#%d", repo, number)
		}
		if len(answer.Errors) != 0 || answer.Data == nil || answer.Data.Repository == nil || answer.Data.Repository.PullRequest == nil || answer.Data.Repository.PullRequest.TimelineItems == nil {
			return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d was not read whole", repo, number)
		}
		page := answer.Data.Repository.PullRequest.TimelineItems
		if page.PageInfo == nil || page.Nodes == nil {
			return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d is incomplete", repo, number)
		}
		for _, node := range page.Nodes {
			if node.Type != "RemovedFromMergeQueueEvent" {
				return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d answered another event type", repo, number)
			}
			if node.BeforeCommit == nil || node.BeforeCommit.OID != groupSHA {
				continue
			}
			if node.ID == "" || node.CreatedAt.IsZero() {
				return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d has an unread event", repo, number)
			}
			matches++
			event = mergebot.RemovalEvent{At: node.CreatedAt.UTC()}
			if node.Reason != nil {
				event.Reason = *node.Reason
			}
		}
		if !page.PageInfo.HasNextPage {
			return event, matches == 1, nil
		}
		after = page.PageInfo.EndCursor
		if after == nil || *after == "" || seenCursors[*after] {
			return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d did not advance", repo, number)
		}
		seenCursors[*after] = true
	}
	return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d exceeded 1000 events", repo, number)
}

// QueueRemovalObservation binds one removal after an intent without assuming a merge-group SHA.
func (r Reads) QueueRemovalObservation(ctx context.Context, repo string, number int, since time.Time) (mergebot.RemovalEvent, bool, error) {
	var after *string
	seen := map[string]bool{}
	var event mergebot.RemovalEvent
	matches := 0
	for range 10 {
		var data struct {
			Repository *struct {
				Pull *struct {
					Timeline *removalTimelinePage `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := r.queueQuery(ctx, repo, removalTimelineQuery, map[string]any{"number": number, "after": after}, &data); err != nil {
			return mergebot.RemovalEvent{}, false, err
		}
		if data.Repository == nil || data.Repository.Pull == nil || data.Repository.Pull.Timeline == nil || data.Repository.Pull.Timeline.PageInfo == nil || data.Repository.Pull.Timeline.Nodes == nil {
			return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d is incomplete", repo, number)
		}
		page := data.Repository.Pull.Timeline
		for _, node := range page.Nodes {
			if node.Type != "RemovedFromMergeQueueEvent" || node.ID == "" || node.CreatedAt.IsZero() {
				return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d contains an unread event", repo, number)
			}
			if node.CreatedAt.Truncate(time.Second).Equal(since.Truncate(time.Second)) {
				return mergebot.RemovalEvent{}, false, fmt.Errorf("removal time of %s#%d is ambiguous", repo, number)
			}
			if node.CreatedAt.Before(since) {
				continue
			}
			if node.Reason == nil || *node.Reason == "" {
				return mergebot.RemovalEvent{}, false, fmt.Errorf("removal reason of %s#%d is unread", repo, number)
			}
			matches++
			event = mergebot.RemovalEvent{At: node.CreatedAt.UTC(), Reason: *node.Reason}
		}
		if !page.PageInfo.HasNextPage {
			if matches > 1 {
				return mergebot.RemovalEvent{}, false, fmt.Errorf("multiple removals of %s#%d are ambiguous", repo, number)
			}
			return event, matches == 1, nil
		}
		after = page.PageInfo.EndCursor
		if after == nil || *after == "" || seen[*after] {
			return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d did not advance", repo, number)
		}
		seen[*after] = true
	}
	return mergebot.RemovalEvent{}, false, fmt.Errorf("removal timeline of %s#%d exceeded 1000 events", repo, number)
}

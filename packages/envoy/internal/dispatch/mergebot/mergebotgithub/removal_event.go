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
   nodes{__typename ... on RemovedFromMergeQueueEvent{id createdAt reason beforeCommit{oid} actor{login}}}
   pageInfo{hasNextPage endCursor}
  }
 }}
}`

type removalTimelineEvent struct {
	Type         string    `json:"__typename"`
	ID           string    `json:"id"`
	CreatedAt    time.Time `json:"createdAt"`
	Reason       *string   `json:"reason"`
	BeforeCommit *struct {
		OID string `json:"oid"`
	} `json:"beforeCommit"`
	// Actor is who removed the entry; GitHub names none for a deleted account.
	Actor *struct {
		Login string `json:"login"`
	} `json:"actor"`
}

// actor is the login of the event's actor, "" where the timeline names none.
func (e removalTimelineEvent) actor() string {
	if e.Actor == nil {
		return ""
	}
	return e.Actor.Login
}

type removalTimelinePage struct {
	Nodes    []removalTimelineEvent `json:"nodes"`
	PageInfo *struct {
		HasNextPage bool    `json:"hasNextPage"`
		EndCursor   *string `json:"endCursor"`
	} `json:"pageInfo"`
}

// walkRemovalTimeline reads a pull request's removal timeline whole, a page at a time through
// read, and gives visit each event in order. It refuses an incomplete page, an event of another
// type, a continuation cursor that is missing or repeated, and more than ten pages, so a reader
// never takes an unread timeline for one without the event it seeks.
func walkRemovalTimeline(repo string, number int, read func(after *string) (*removalTimelinePage, error), visit func(removalTimelineEvent) error) error {
	var after *string
	seen := map[string]bool{}
	for range 10 {
		page, err := read(after)
		if err != nil {
			return err
		}
		if page == nil || page.PageInfo == nil || page.Nodes == nil {
			return fmt.Errorf("removal timeline of %s#%d is incomplete", repo, number)
		}
		for _, node := range page.Nodes {
			if node.Type != "RemovedFromMergeQueueEvent" {
				return fmt.Errorf("removal timeline of %s#%d answered another event type", repo, number)
			}
			if err := visit(node); err != nil {
				return err
			}
		}
		if !page.PageInfo.HasNextPage {
			return nil
		}
		after = page.PageInfo.EndCursor
		if after == nil || *after == "" || seen[*after] {
			return fmt.Errorf("removal timeline of %s#%d did not advance", repo, number)
		}
		seen[*after] = true
	}
	return fmt.Errorf("removal timeline of %s#%d exceeded 1000 events", repo, number)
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
	read := func(after *string) (*removalTimelinePage, error) {
		body, status, _, err := r.client.GraphQL(ctx, token, removalTimelineQuery, map[string]any{"owner": owner, "repo": name, "number": number, "after": after})
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("read removal timeline of %s#%d: HTTP %d", repo, number, status)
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
			return nil, fmt.Errorf("decode removal timeline of %s#%d", repo, number)
		}
		if len(answer.Errors) != 0 || answer.Data == nil || answer.Data.Repository == nil || answer.Data.Repository.PullRequest == nil || answer.Data.Repository.PullRequest.TimelineItems == nil {
			return nil, fmt.Errorf("removal timeline of %s#%d was not read whole", repo, number)
		}
		return answer.Data.Repository.PullRequest.TimelineItems, nil
	}
	matches := 0
	var event mergebot.RemovalEvent
	err = walkRemovalTimeline(repo, number, read, func(node removalTimelineEvent) error {
		if node.BeforeCommit == nil || node.BeforeCommit.OID != groupSHA {
			return nil
		}
		if node.ID == "" || node.CreatedAt.IsZero() {
			return fmt.Errorf("removal timeline of %s#%d has an unread event", repo, number)
		}
		matches++
		event = mergebot.RemovalEvent{At: node.CreatedAt.UTC(), Actor: node.actor()}
		if node.Reason != nil {
			event.Reason = *node.Reason
		}
		return nil
	})
	if err != nil {
		return mergebot.RemovalEvent{}, false, err
	}
	return event, matches == 1, nil
}

// QueueRemovalObservation binds one removal after an intent without assuming a merge-group SHA.
func (r Reads) QueueRemovalObservation(ctx context.Context, repo string, number int, since time.Time) (mergebot.RemovalEvent, bool, error) {
	read := func(after *string) (*removalTimelinePage, error) {
		var data struct {
			Repository *struct {
				Pull *struct {
					Timeline *removalTimelinePage `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := r.queueQuery(ctx, repo, removalTimelineQuery, map[string]any{"number": number, "after": after}, &data); err != nil {
			return nil, err
		}
		if data.Repository == nil || data.Repository.Pull == nil {
			return nil, fmt.Errorf("removal timeline of %s#%d is incomplete", repo, number)
		}
		return data.Repository.Pull.Timeline, nil
	}
	matches := 0
	var event mergebot.RemovalEvent
	err := walkRemovalTimeline(repo, number, read, func(node removalTimelineEvent) error {
		if node.ID == "" || node.CreatedAt.IsZero() {
			return fmt.Errorf("removal timeline of %s#%d contains an unread event", repo, number)
		}
		if node.CreatedAt.Truncate(time.Second).Equal(since.Truncate(time.Second)) {
			return fmt.Errorf("removal time of %s#%d is ambiguous", repo, number)
		}
		if node.CreatedAt.Before(since) {
			return nil
		}
		if node.Reason == nil || *node.Reason == "" {
			return fmt.Errorf("removal reason of %s#%d is unread", repo, number)
		}
		matches++
		event = mergebot.RemovalEvent{At: node.CreatedAt.UTC(), Reason: *node.Reason, Actor: node.actor()}
		return nil
	})
	if err != nil {
		return mergebot.RemovalEvent{}, false, err
	}
	if matches > 1 {
		return mergebot.RemovalEvent{}, false, fmt.Errorf("multiple removals of %s#%d are ambiguous", repo, number)
	}
	return event, matches == 1, nil
}

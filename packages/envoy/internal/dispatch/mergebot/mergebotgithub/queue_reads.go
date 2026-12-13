package mergebotgithub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (r Reads) queueQuery(ctx context.Context, repo, query string, variables map[string]any, answer any) error {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return err
	}
	variables["owner"], variables["repo"] = owner, name
	body, status, _, err := r.client.GraphQL(ctx, token, query, variables)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("queue read returned HTTP %d", status)
	}
	var envelope struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Errors) != 0 || len(envelope.Data) == 0 || string(envelope.Data) == "null" {
		return errors.New("queue read returned incomplete GraphQL data")
	}
	return json.Unmarshal(envelope.Data, answer)
}

func (r Reads) QueueSnapshot(ctx context.Context, repo string) ([]mergebot.QueueEntry, error) {
	const query = `query($owner:String!,$repo:String!,$cursor:String){repository(owner:$owner,name:$repo){mergeQueue{entries(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{position pullRequest{number headRefOid}}}}}}`
	var cursor *string
	seen := map[string]bool{}
	var entries []mergebot.QueueEntry
	for range 100 {
		var data struct {
			Repository *struct {
				Queue *struct {
					Entries *struct {
						Page *struct {
							More   bool    `json:"hasNextPage"`
							Cursor *string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Position int `json:"position"`
							Pull     *struct {
								Number int    `json:"number"`
								Head   string `json:"headRefOid"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		}
		if err := r.queueQuery(ctx, repo, query, map[string]any{"cursor": cursor}, &data); err != nil {
			return nil, err
		}
		if data.Repository == nil || data.Repository.Queue == nil || data.Repository.Queue.Entries == nil || data.Repository.Queue.Entries.Page == nil || data.Repository.Queue.Entries.Nodes == nil {
			return nil, errors.New("merge queue snapshot is incomplete")
		}
		page := data.Repository.Queue.Entries
		for _, node := range page.Nodes {
			if node.Pull == nil || node.Pull.Number <= 0 || node.Pull.Head == "" || node.Position != len(entries)+1 {
				return nil, errors.New("merge queue snapshot has an unread or out-of-order entry")
			}
			entries = append(entries, mergebot.QueueEntry{Number: node.Pull.Number, Head: node.Pull.Head, Position: node.Position})
		}
		if !page.Page.More {
			return entries, nil
		}
		cursor = page.Page.Cursor
		if cursor == nil || *cursor == "" || seen[*cursor] {
			return nil, errors.New("merge queue pagination did not advance")
		}
		seen[*cursor] = true
	}
	return nil, errors.New("merge queue exceeded its page bound")
}

func (r Reads) QueuePull(ctx context.Context, repo string, number int) (string, string, string, bool, bool, error) {
	const query = `query($owner:String!,$repo:String!,$number:Int!){repository(owner:$owner,name:$repo){pullRequest(number:$number){id headRefOid baseRefName state merged}}}`
	var data struct {
		Repository *struct {
			Pull *struct {
				ID     string `json:"id"`
				Head   string `json:"headRefOid"`
				Base   string `json:"baseRefName"`
				State  string `json:"state"`
				Merged bool   `json:"merged"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := r.queueQuery(ctx, repo, query, map[string]any{"number": number}, &data); err != nil {
		return "", "", "", false, false, err
	}
	if data.Repository == nil || data.Repository.Pull == nil {
		return "", "", "", false, false, errors.New("pull request is unreadable")
	}
	p := data.Repository.Pull
	if p.ID == "" || p.Head == "" || p.Base == "" || (p.State != "OPEN" && p.State != "CLOSED" && p.State != "MERGED") {
		return "", "", "", false, false, errors.New("pull request identity or state is incomplete")
	}
	return p.ID, p.Head, p.Base, p.State != "OPEN", p.Merged, nil
}

func (r Reads) QueueHistory(ctx context.Context, repo string, number int, since time.Time) (string, time.Time, error) {
	return r.queueHistory(ctx, repo, number, since, false)
}

func (r Reads) QueueRemovalHistory(ctx context.Context, repo string, number int, since time.Time) (string, time.Time, error) {
	return r.queueHistory(ctx, repo, number, since, true)
}

func (r Reads) queueHistory(ctx context.Context, repo string, number int, since time.Time, removal bool) (string, time.Time, error) {
	const query = `query($owner:String!,$repo:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$repo){pullRequest(number:$number){timelineItems(first:100,after:$cursor,itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT]){pageInfo{hasNextPage endCursor} nodes{__typename ... on AddedToMergeQueueEvent{id createdAt actor{__typename login}} ... on RemovedFromMergeQueueEvent{id createdAt actor{__typename login}}}}}}}`
	_, slug, err := r.client.AppIdentity(ctx)
	if err != nil || slug == "" {
		return "", time.Time{}, errors.New("cannot identify the queue-writing App")
	}
	var cursor *string
	seen := map[string]bool{}
	state := "none"
	var added time.Time
	for range 10 {
		var data struct {
			Repository *struct {
				Pull *struct {
					Timeline *struct {
						Page *struct {
							More   bool    `json:"hasNextPage"`
							Cursor *string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							Type  string    `json:"__typename"`
							ID    string    `json:"id"`
							At    time.Time `json:"createdAt"`
							Actor *struct {
								Type  string `json:"__typename"`
								Login string `json:"login"`
							} `json:"actor"`
						} `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := r.queueQuery(ctx, repo, query, map[string]any{"number": number, "cursor": cursor}, &data); err != nil {
			return "", time.Time{}, err
		}
		if data.Repository == nil || data.Repository.Pull == nil || data.Repository.Pull.Timeline == nil || data.Repository.Pull.Timeline.Page == nil || data.Repository.Pull.Timeline.Nodes == nil {
			return "", time.Time{}, errors.New("queue timeline is incomplete")
		}
		page := data.Repository.Pull.Timeline
		for _, event := range page.Nodes {
			if event.At.IsZero() || (event.Type != "AddedToMergeQueueEvent" && event.Type != "RemovedFromMergeQueueEvent") {
				return "", time.Time{}, errors.New("queue timeline contains an unread event")
			}
			if event.At.Truncate(time.Second).Equal(since.Truncate(time.Second)) {
				return "ambiguous", time.Time{}, nil
			}
			if event.At.Before(since) {
				continue
			}
			if removal {
				if event.Type != "RemovedFromMergeQueueEvent" || state != "none" || event.Actor == nil || event.Actor.Type != "Bot" || !strings.EqualFold(event.Actor.Login, slug+"[bot]") {
					return "ambiguous", time.Time{}, nil
				}
				state, added = "removed", event.At
				continue
			}
			if event.Type == "AddedToMergeQueueEvent" {
				if state != "none" || event.Actor == nil || event.Actor.Type != "Bot" || !strings.EqualFold(event.Actor.Login, slug+"[bot]") {
					return "ambiguous", time.Time{}, nil
				}
				state, added = "added", event.At
			} else {
				if state != "added" {
					return "ambiguous", time.Time{}, nil
				}
				state = "removed"
			}
		}
		if !page.Page.More {
			return state, added, nil
		}
		cursor = page.Page.Cursor
		if cursor == nil || *cursor == "" || seen[*cursor] {
			return "", time.Time{}, errors.New("queue timeline pagination did not advance")
		}
		seen[*cursor] = true
	}
	return "", time.Time{}, errors.New("queue timeline exceeded its page bound")
}

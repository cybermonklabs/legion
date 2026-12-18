package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// openPullRequestsQuery lists a repository's open pull requests a page at a time, each by its
// number and head commit: a page of 100 costs one point, so the 800 of a large repository take 8
// queries.
const openPullRequestsQuery = `query MergeBotOpenPullRequests($owner:String!,$name:String!,$cursor:String){
 repository(owner:$owner,name:$name){pullRequests(states:OPEN,first:100,after:$cursor){
  nodes{number headRefOid}
  pageInfo{hasNextPage endCursor}
 }}
}`

// openPullRequestPages bounds the list at 10,000 open pull requests.
const openPullRequestPages = 100

// OpenPullRequests lists every open pull request of repo, by its number and its head now, each as
// a MergeLayer with no commit. A list it cannot read whole is an error: the start sweep that asks
// for it must reach every open head.
func (r Reads) OpenPullRequests(ctx context.Context, repo string) ([]mergebot.MergeLayer, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	var open []mergebot.MergeLayer
	var cursor *string
	seen := map[string]bool{}
	for range openPullRequestPages {
		body, status, _, err := r.client.GraphQL(ctx, token, openPullRequestsQuery, map[string]any{"owner": owner, "name": name, "cursor": cursor})
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("list the open pull requests of %s: HTTP %d", repo, status)
		}
		var answer struct {
			Errors []json.RawMessage `json:"errors"`
			Data   *struct {
				Repository *struct {
					PullRequests *struct {
						Nodes []struct {
							Number int    `json:"number"`
							Head   string `json:"headRefOid"`
						} `json:"nodes"`
						PageInfo *struct {
							HasNextPage bool    `json:"hasNextPage"`
							EndCursor   *string `json:"endCursor"`
						} `json:"pageInfo"`
					} `json:"pullRequests"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, fmt.Errorf("decode the open pull requests of %s", repo)
		}
		if len(answer.Errors) != 0 || answer.Data == nil || answer.Data.Repository == nil || answer.Data.Repository.PullRequests == nil ||
			answer.Data.Repository.PullRequests.PageInfo == nil {
			return nil, fmt.Errorf("the open pull requests of %s were not read whole", repo)
		}
		page := answer.Data.Repository.PullRequests
		for _, p := range page.Nodes {
			if p.Number <= 0 || p.Head == "" {
				return nil, fmt.Errorf("the open pull request list of %s answered a node with no number or head", repo)
			}
			open = append(open, mergebot.MergeLayer{Number: p.Number, Head: p.Head})
		}
		if !page.PageInfo.HasNextPage {
			return open, nil
		}
		cursor = page.PageInfo.EndCursor
		if cursor == nil || *cursor == "" || seen[*cursor] {
			return nil, fmt.Errorf("the open pull request list of %s did not advance", repo)
		}
		seen[*cursor] = true
	}
	return nil, fmt.Errorf("%s has more than %d open pull requests", repo, openPullRequestPages*100)
}

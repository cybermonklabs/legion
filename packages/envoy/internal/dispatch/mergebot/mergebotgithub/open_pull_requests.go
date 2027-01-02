package mergebotgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const openPullRequestsQuery = `query MergeBotOpenPullRequests($owner:String!,$name:String!,$cursor:String,$app:Int!,$check:String!){
 repository(owner:$owner,name:$name){pullRequests(states:OPEN,first:100,after:$cursor){
  nodes{number headRefOid commits(last:1){nodes{commit{oid checkSuites(first:2,filterBy:{appId:$app}){pageInfo{hasNextPage}
   nodes{app{databaseId} commit{oid} checkRuns(first:10,filterBy:{checkName:$check,checkType:ALL}){pageInfo{hasNextPage} nodes{databaseId name conclusion}}}}}}}}
  pageInfo{hasNextPage endCursor}
 }}
}`

type openPullRequestsVariables struct {
	App    int64   `json:"app"`
	Check  string  `json:"check"`
	Cursor *string `json:"cursor"`
	Name   string  `json:"name"`
	Owner  string  `json:"owner"`
}

const openPullRequestPages = 100

// OpenPullRequests lists every open pull request of repo, by its number and its head now, with the
// merge-bot check of the App that posts the bot's check (checkApp) at that head as the list's page
// holds it (mergeBotCheckOf). A list it cannot read whole is an error: the start sweep that asks
// for it must reach every open head.
func (r Reads) OpenPullRequests(ctx context.Context, repo string) ([]mergebot.HeadCheck, error) {
	app, err := r.checkApp()
	if err != nil {
		return nil, err
	}
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	var open []mergebot.HeadCheck
	var cursor *string
	seen := map[string]bool{}
	for range openPullRequestPages {
		body, status, _, _, err := r.client.GraphQLTimed(ctx, token, openPullRequestsQuery,
			openPullRequestsVariables{App: app, Check: checknames.MergeBotCheck, Cursor: cursor, Name: name, Owner: owner}, githubapp.GraphQLBulk)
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
							Number  int                  `json:"number"`
							Head    string               `json:"headRefOid"`
							Commits *mergeBotCheckAnswer `json:"commits"`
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
			check, read := mergeBotCheckOf(p.Commits, p.Head, app)
			open = append(open, mergebot.HeadCheck{Number: p.Number, Head: p.Head, Check: check, Read: read})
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

type mergeBotCheckAnswer struct {
	Nodes []*struct {
		Commit *struct {
			OID    string `json:"oid"`
			Suites *struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Nodes []*struct {
					App *struct {
						DatabaseID int64 `json:"databaseId"`
					} `json:"app"`
					Commit *struct {
						OID string `json:"oid"`
					} `json:"commit"`
					Runs *struct {
						PageInfo struct {
							HasNextPage bool `json:"hasNextPage"`
						} `json:"pageInfo"`
						Nodes []*struct {
							DatabaseID int64  `json:"databaseId"`
							Name       string `json:"name"`
							Conclusion string `json:"conclusion"`
						} `json:"nodes"`
					} `json:"checkRuns"`
				} `json:"nodes"`
			} `json:"checkSuites"`
		} `json:"commit"`
	} `json:"nodes"`
}

// mergeBotCheckOf is the conclusion of the newest merge-bot run of App app at head as answer gives
// it, "" where none counts, and whether answer is a read of it. A filter is a request, not proof: a run counts
// only where the answer itself names app as its suite's App, head as its suite's commit and
// merge-bot as its own name, and of those the newest is the one with the greatest id, as
// MergeBotCheck takes it. The conclusion is GitHub's word in lower case, as REST spells it. An
// answer whose last commit is not head, one with a null where a counting suite or run should be or
// a counting run with no id, and one with more suites or runs than a page holds is no read.
func mergeBotCheckOf(answer *mergeBotCheckAnswer, head string, app int64) (string, bool) {
	if answer == nil || len(answer.Nodes) == 0 {
		return "", false
	}
	last := answer.Nodes[len(answer.Nodes)-1]
	if last == nil || last.Commit == nil || last.Commit.OID != head || last.Commit.Suites == nil || last.Commit.Suites.PageInfo.HasNextPage {
		return "", false
	}
	var newest int64
	var conclusion string
	for _, suite := range last.Commit.Suites.Nodes {
		switch {
		case suite == nil:
			return "", false
		case suite.App == nil || suite.App.DatabaseID != app || suite.Commit == nil || suite.Commit.OID != head:
			continue
		case suite.Runs == nil || suite.Runs.PageInfo.HasNextPage:
			return "", false
		}
		for _, run := range suite.Runs.Nodes {
			switch {
			case run == nil:
				return "", false
			case run.Name != checknames.MergeBotCheck:
				continue
			case run.DatabaseID <= 0:
				return "", false
			case run.DatabaseID > newest:
				newest, conclusion = run.DatabaseID, strings.ToLower(run.Conclusion)
			}
		}
	}
	return conclusion, true
}

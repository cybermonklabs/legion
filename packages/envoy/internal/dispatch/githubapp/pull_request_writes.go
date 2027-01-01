package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/sjawhar/envoy/commitid"
)

type IssueComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	HTMLURL   string    `json:"html_url"`
	UserLogin string    `json:"-"`
	AppID     int64     `json:"-"`
}

func (c *IssueComment) UnmarshalJSON(data []byte) error {
	type fields IssueComment
	var wire struct {
		fields
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		App struct {
			ID int64 `json:"id"`
		} `json:"performed_via_github_app"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*c = IssueComment(wire.fields)
	c.UserLogin, c.AppID = wire.User.Login, wire.App.ID
	return nil
}

func (c *Client) CreateIssueComment(ctx context.Context, token, owner, repo string, number int, body string) (IssueComment, error) {
	if c == nil {
		return IssueComment{}, ErrNoAppKey
	}
	answer, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, issueCommentsPath(owner, repo, number), http.StatusCreated,
		struct {
			Body string `json:"body"`
		}{body})
	if err != nil {
		return IssueComment{}, err
	}
	var comment IssueComment
	if err := json.Unmarshal(answer, &comment); err != nil {
		return IssueComment{}, fmt.Errorf("decode created issue comment: %w", ShownErr(err))
	}
	return comment, nil
}

func (c *Client) ListIssueCommentsSince(ctx context.Context, token, owner, repo string, number int, since time.Time) ([]IssueComment, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	path := issueCommentsPath(owner, repo, number) + "?since=" + url.QueryEscape(since.UTC().Format(time.RFC3339))
	options := restOptions{scope: c.TokenScope(token)}
	var comments []IssueComment
	var items int
	err := c.walkPages(path, pageWalk{perPage: objectsPerPage, items: &items}, func(target string, _ int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, options, nil)
		if err != nil {
			return nil, false, err
		}
		if err := checkStatus(status, body); err != nil {
			return nil, false, err
		}
		var page []IssueComment
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, false, fmt.Errorf("decode issue comments: %w", ShownErr(err))
		}
		comments = append(comments, page...)
		items = len(page)
		return response, false, nil
	})
	if err != nil {
		return nil, err
	}
	return comments, nil
}

func issueCommentsPath(owner, repo string, number int) string {
	return RepoPath(owner, repo) + "/issues/" + strconv.Itoa(number) + "/comments"
}

func (c *Client) ClosePullRequest(ctx context.Context, token, owner, repo string, number int) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPatch, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number), http.StatusOK,
		struct {
			State string `json:"state"`
		}{"closed"})
	return err
}

func (c *Client) SquashMergePullRequest(ctx context.Context, token, owner, repo string, number int, sha, message string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPut, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number)+"/merge", http.StatusOK,
		struct {
			MergeMethod   string `json:"merge_method"`
			SHA           string `json:"sha"`
			CommitMessage string `json:"commit_message,omitempty"`
		}{"squash", sha, message})
	if err != nil {
		return "", err
	}
	var answer struct {
		SHA    string `json:"sha"`
		Merged bool   `json:"merged"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || !answer.Merged || !commitid.Valid(answer.SHA) {
		return "", fmt.Errorf("merge of %s/%s#%d: GitHub answered 200 with no merge commit (%v)", owner, repo, number, err)
	}
	return answer.SHA, nil
}

type MergeRequest struct {
	Status, Message, SHA string
}

func (c *Client) MergePullRequestAsync(ctx context.Context, token, owner, repo string, number int, sha, message string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPut, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number)+"/merge-async", http.StatusAccepted,
		struct {
			MergeMethod   string `json:"merge_method"`
			SHA           string `json:"sha"`
			CommitMessage string `json:"commit_message,omitempty"`
		}{"squash", sha, message})
	if err != nil {
		return "", err
	}
	var answer struct {
		Details struct {
			UUID string `json:"uuid"`
		} `json:"details"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Details.UUID == "" {
		return "", fmt.Errorf("asynchronous merge of %s/%s#%d: GitHub answered 202 with no request id (%v)", owner, repo, number, err)
	}
	return answer.Details.UUID, nil
}

func (c *Client) MergeRequestStatus(ctx context.Context, token, owner, repo string, number int, id string) (MergeRequest, error) {
	if c == nil {
		return MergeRequest{}, ErrNoAppKey
	}
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number)+"/merge-async/"+url.PathEscape(id), owner+"/"+repo)
	if err != nil {
		return MergeRequest{}, err
	}
	var answer struct {
		Status  string `json:"status"`
		Details struct {
			Message string `json:"message"`
			SHA     string `json:"sha"`
		} `json:"details"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.Status == "" {
		return MergeRequest{}, fmt.Errorf("asynchronous merge %s of %s/%s#%d: GitHub answered no status (%v)", id, owner, repo, number, err)
	}
	return MergeRequest{Status: answer.Status, Message: answer.Details.Message, SHA: answer.Details.SHA}, nil
}

// PullRequestStack is a GitHub stack of pull requests (https://docs.github.com/en/rest/pulls/stacks):
// its number, its base branch, whether it is open, and its layers from the bottom up.
type PullRequestStack struct {
	Number int
	Base   string
	Open   bool
	Layers []PullRequestStackLayer
}

// PullRequestStackLayer is one pull request of a GitHub stack: its number and whether it is open
// and whether it merged.
type PullRequestStackLayer struct {
	Number int
	Open   bool
	Merged bool
}

// PullRequestStackOf reads the GitHub stack that holds pull request number of owner/repo, with ok
// false where no stack holds it.
func (c *Client) PullRequestStackOf(ctx context.Context, token, owner, repo string, number int) (stack PullRequestStack, ok bool, err error) {
	if c == nil {
		return PullRequestStack{}, false, ErrNoAppKey
	}
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/stacks?pull_request="+strconv.Itoa(number), owner+"/"+repo)
	if err != nil {
		return PullRequestStack{}, false, err
	}
	var answer []struct {
		Number int `json:"number"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Open         *bool `json:"open"`
		PullRequests []struct {
			Number   int        `json:"number"`
			State    string     `json:"state"`
			MergedAt *time.Time `json:"merged_at"`
		} `json:"pull_requests"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return PullRequestStack{}, false, fmt.Errorf("the stacks of %s/%s#%d: GitHub answered no list of stacks: %w", owner, repo, number, err)
	}
	if answer == nil {
		return PullRequestStack{}, false, fmt.Errorf("the stacks of %s/%s#%d: GitHub answered null instead of a list of stacks", owner, repo, number)
	}
	if len(answer) == 0 {
		return PullRequestStack{}, false, nil
	}
	if len(answer) > 1 {
		return PullRequestStack{}, false, fmt.Errorf("the stacks of %s/%s#%d: GitHub answered %d stacks, not one", owner, repo, number, len(answer))
	}
	a := answer[0]
	if a.Open == nil || *a.Open && a.Base.Ref == "" {
		return PullRequestStack{}, false, fmt.Errorf("the stacks of %s/%s#%d: GitHub did not answer whether stack %d is open or where it lands", owner, repo, number, a.Number)
	}
	stack = PullRequestStack{Number: a.Number, Base: a.Base.Ref, Open: *a.Open}
	held := false
	numbers := make(map[int]bool, len(a.PullRequests))
	for _, p := range a.PullRequests {
		if p.Number <= 0 || numbers[p.Number] || p.State != "open" && p.State != "closed" {
			return PullRequestStack{}, false, fmt.Errorf("the stacks of %s/%s#%d: GitHub answered an invalid layer #%d of stack %d", owner, repo, number, p.Number, a.Number)
		}
		numbers[p.Number] = true
		stack.Layers = append(stack.Layers, PullRequestStackLayer{Number: p.Number, Open: p.State == "open", Merged: p.MergedAt != nil})
		held = held || p.Number == number
	}
	if stack.Number <= 0 || !held {
		return PullRequestStack{}, false, fmt.Errorf("the stacks of %s/%s#%d: GitHub answered stack %d, which does not hold it", owner, repo, number, stack.Number)
	}
	return stack, true, nil
}

// CreatePullRequestStack makes a GitHub stack of owner/repo's pull requests numbers, bottom first,
// and answers its number.
func (c *Client) CreatePullRequestStack(ctx context.Context, token, owner, repo string, numbers []int) (int, error) {
	if c == nil {
		return 0, ErrNoAppKey
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/stacks", http.StatusCreated,
		struct {
			PullRequests []int `json:"pull_requests"`
		}{numbers})
	if err != nil {
		return 0, err
	}
	var answer struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return 0, fmt.Errorf("the stack of %s/%s %v: GitHub answered 201 with no readable stack: %w", owner, repo, numbers, err)
	}
	if answer.Number <= 0 {
		return 0, fmt.Errorf("the stack of %s/%s %v: GitHub answered 201 with no stack number", owner, repo, numbers)
	}
	return answer.Number, nil
}

// AddToPullRequestStack puts owner/repo's pull requests numbers, lowest first, on top of GitHub
// stack stack.
func (c *Client) AddToPullRequestStack(ctx context.Context, token, owner, repo string, stack int, numbers []int) error {
	if c == nil {
		return ErrNoAppKey
	}
	_, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, RepoPath(owner, repo)+"/stacks/"+strconv.Itoa(stack)+"/add", http.StatusOK,
		struct {
			PullRequests []int `json:"pull_requests"`
		}{numbers})
	return err
}

func (c *Client) writeRepositoryJSON(ctx context.Context, token, method, path string, want int, payload any) ([]byte, error) {
	var encoded []byte
	if payload != nil {
		var err error
		if encoded, err = json.Marshal(payload); err != nil {
			return nil, fmt.Errorf("encode %s %s: %w", method, path, err)
		}
	}
	target := c.base + path
	body, status, headers, _, err := c.readRESTResponse(ctx, method, target, token,
		restOptions{scope: c.TokenScope(token)}, encoded)
	if err != nil {
		return nil, err
	}
	if status != want {
		return nil, fmt.Errorf("%s %s: %w", method, ShownBody(target), &StatusError{
			Status: status, Body: string(body), ProxyNotForwarded: headers.Get("Cipher-Proxy-Forwarded") == "false",
		})
	}
	return body, nil
}

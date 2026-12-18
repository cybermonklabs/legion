package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// IssueComment is a comment on a GitHub issue or pull request.
type IssueComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
	HTMLURL   string    `json:"html_url"`
	UserLogin string    `json:"-"`
	AppID     int64     `json:"-"` // Zero when GitHub does not name an App.
}

// UnmarshalJSON reads the author from GitHub's nested user and App objects.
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

// CreateIssueComment posts a comment on the pull request before Dispatch closes it.
// The caller supplies the repository's close token.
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

// ListIssueCommentsSince reads every page of comments GitHub lists since the given time, oldest
// first. The caller supplies an ordinary installation read token. GitHub pages the comments by
// number, and each page is one request at that page's URL under the reader's own path,
// conditional on the answer the client kept for it (ConditionalReads). A 304 is read as the kept
// page with the Link kept with it, since a 304 carries none, and that Link can be out of date: a
// full page whose comments have not changed can since have gained a page after it. So the reader
// reads the page a page's Link names next, and the page after a replayed full page of comments
// (numberedPerPage) whose Link names none, and stops at a page that is neither. Where a replayed
// page is the last and full, that is one request more, for the page after it.
func (c *Client) ListIssueCommentsSince(ctx context.Context, token, owner, repo string, number int, since time.Time) ([]IssueComment, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	target, q, err := c.pageTarget(issueCommentsPath(owner, repo, number)+"?since="+url.QueryEscape(since.UTC().Format(time.RFC3339)), numberedPerPage)
	if err != nil {
		return nil, err
	}
	options := restOptions{scope: c.TokenScope(token)}
	var comments []IssueComment
	for page := 1; ; {
		q.Set("page", strconv.Itoa(page))
		target.RawQuery = q.Encode()
		body, status, _, response, err := c.readListPage(ctx, token, target.String(), options, nil)
		if err != nil {
			return nil, err
		}
		if err := checkStatus(status, body); err != nil {
			return nil, err
		}
		var items []IssueComment
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, fmt.Errorf("decode issue comments: %w", ShownErr(err))
		}
		comments = append(comments, items...)
		next, err := c.linkedPage(response.Header, "next", response.NextPage)
		switch {
		case err != nil:
			return nil, err
		case next != 0:
			page = next
		case len(items) == numberedPerPage && replayedPage(response):
			page++
		default:
			return comments, nil
		}
	}
}

func issueCommentsPath(owner, repo string, number int) string {
	return RepoPath(owner, repo) + "/issues/" + strconv.Itoa(number) + "/comments"
}

// ClosePullRequest sets the pull request's state to closed using the repository's close token.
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

func (c *Client) writeRepositoryJSON(ctx context.Context, token, method, path string, want int, payload any) ([]byte, error) {
	var encoded []byte
	if payload != nil {
		var err error
		if encoded, err = json.Marshal(payload); err != nil {
			return nil, fmt.Errorf("encode %s %s: %w", method, path, err)
		}
	}
	target := c.base + path
	body, status, _, _, err := c.readRESTResponse(ctx, method, target, token,
		restOptions{scope: c.TokenScope(token)}, encoded)
	if err != nil {
		return nil, err
	}
	if status != want {
		return nil, fmt.Errorf("%s %s: %w", method, ShownBody(target), &StatusError{Status: status, Body: string(body)})
	}
	return body, nil
}

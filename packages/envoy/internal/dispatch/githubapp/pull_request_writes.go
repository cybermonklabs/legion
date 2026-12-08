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
// number, and each page is one request at that page's URL (numberedPage), conditional on the
// answer the client kept for it (ConditionalReads). A 304 is read as the kept page with the Link
// kept with it, since a 304 carries none, and that Link can be out of date: a full page whose
// comments have not changed can since have gained a page after it. So the reader takes a page's
// Link as a hint: it reads the page after one whose Link names a next page or that holds a full
// page of comments (numberedPerPage), and stops at a page that does neither. Where the comments
// fill their last page exactly, that is one request more, for the page after it.
func (c *Client) ListIssueCommentsSince(ctx context.Context, token, owner, repo string, number int, since time.Time) ([]IssueComment, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	first := c.base + issueCommentsPath(owner, repo, number) + "?since=" + url.QueryEscape(since.UTC().Format(time.RFC3339)) + "&per_page=" + strconv.Itoa(numberedPerPage)
	scope, authorization := c.TokenScope(token), "Bearer "+token
	var comments []IssueComment
	for n := 1; ; n++ {
		body, status, header, err := c.do(ctx, scope, http.MethodGet, numberedPage(first, n), authorization)
		if err != nil {
			return nil, err
		}
		if err := checkResponseAt(status, header, body, c.limitNow()); err != nil {
			return nil, err
		}
		var page []IssueComment
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("decode issue comments: %w", ShownErr(err))
		}
		comments = append(comments, page...)
		next, err := nextLink(header.Get("Link"), c.base)
		if err != nil {
			return nil, err
		}
		if next == "" && len(page) < numberedPerPage {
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

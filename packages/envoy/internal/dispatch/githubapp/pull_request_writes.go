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
// first, following GitHub's next-page links, each page conditional on the answer the client kept
// for it (ConditionalReads). The caller supplies an ordinary installation read token. A 304 is
// read as the kept page with the Link kept with it, and a full page of comments (numberedPerPage)
// whose comments have not changed can since have gained a page after it, so after such a replayed
// page the walk reads the page after it whatever its Link says (walkPages).
func (c *Client) ListIssueCommentsSince(ctx context.Context, token, owner, repo string, number int, since time.Time) ([]IssueComment, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	path := issueCommentsPath(owner, repo, number) + "?since=" + url.QueryEscape(since.UTC().Format(time.RFC3339))
	options := restOptions{scope: c.TokenScope(token)}
	var comments []IssueComment
	var items int
	err := c.walkPages(path, pageWalk{perPage: numberedPerPage, items: &items}, func(target string, _ int) (*github.Response, bool, error) {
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

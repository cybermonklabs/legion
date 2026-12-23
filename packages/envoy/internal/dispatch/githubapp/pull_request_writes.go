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

// SquashMergePullRequest squash-merges pull request number at its head sha
// (`PUT /repos/{owner}/{repo}/pulls/{number}/merge`, merge_method squash) and answers the commit
// GitHub made on the base branch. GitHub merges nothing and answers 405, 409 or 422 where the pull
// request cannot merge at sha: a rule that does not pass, another head, a conflict. Each is a
// *StatusError, and a rate limit a *RateLimitError.
func (c *Client) SquashMergePullRequest(ctx context.Context, token, owner, repo string, number int, sha string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPut, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number)+"/merge", http.StatusOK,
		struct {
			MergeMethod string `json:"merge_method"`
			SHA         string `json:"sha"`
		}{"squash", sha})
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

// MergeRequest is an asynchronous merge request's state as GitHub answers it: pending, enqueued,
// merged with SHA the base branch's commit, or failed with GitHub's Message.
type MergeRequest struct {
	Status, Message, SHA string
}

// MergePullRequestAsync asks GitHub to squash-merge pull request number at its head sha in the
// background, and with it each open pull request below it in its GitHub stack, one squash commit
// each in stack order (`PUT /repos/{owner}/{repo}/pulls/{number}/merge-async`, merge_method
// squash), and answers the request's id. It sends no merge_action: the merge_queue action refuses
// a GitHub App ("Enqueuer is not authorized to merge"). Its 202 merges nothing yet
// (MergeRequestStatus reads the result). Errors are SquashMergePullRequest's.
func (c *Client) MergePullRequestAsync(ctx context.Context, token, owner, repo string, number int, sha string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	body, err := c.writeRepositoryJSON(ctx, token, http.MethodPut, RepoPath(owner, repo)+"/pulls/"+strconv.Itoa(number)+"/merge-async", http.StatusAccepted,
		struct {
			MergeMethod string `json:"merge_method"`
			SHA         string `json:"sha"`
		}{"squash", sha})
	if err != nil {
		return "", err
	}
	var answer struct {
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.UUID == "" {
		return "", fmt.Errorf("asynchronous merge of %s/%s#%d: GitHub answered 202 with no request id (%v)", owner, repo, number, err)
	}
	return answer.UUID, nil
}

// MergeRequestStatus reads the asynchronous merge request id of pull request number
// (`GET /repos/{owner}/{repo}/pulls/{number}/merge-async/{id}`).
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

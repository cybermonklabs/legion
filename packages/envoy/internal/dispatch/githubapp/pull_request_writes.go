package githubapp

import (
	"context"
	"encoding/json"
	"errors"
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
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal(body, &answer); err != nil || answer.UUID == "" {
		return "", fmt.Errorf("asynchronous merge of %s/%s#%d: GitHub answered 202 with no request id (%v)", owner, repo, number, err)
	}
	return answer.UUID, nil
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

// ErrWriteUnanswered marks a repository write for which GitHub's answer could not be established.
var ErrWriteUnanswered = errors.New("the GitHub write outcome is unknown")

type unansweredWrite struct{ error }

func (e unansweredWrite) Is(target error) bool { return target == ErrWriteUnanswered }
func (e unansweredWrite) Unwrap() error        { return e.error }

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
	forwarded := headers.Get("Cipher-Proxy-Forwarded")
	if err == nil && status != want {
		err = fmt.Errorf("%s %s: %w", method, ShownBody(target), &StatusError{
			Status: status, Body: string(body), ProxyNotForwarded: forwarded == "false", ProxyOutcomeUnknown: forwarded == "unknown",
		})
	}
	var noAnswer *noAnswerError
	var incomplete *ResponseReadError
	if forwarded == "unknown" || errors.As(err, &noAnswer) || errors.As(err, &incomplete) {
		if err == nil {
			err = ErrWriteUnanswered
		} else {
			err = unansweredWrite{err}
		}
	}
	if err != nil {
		return nil, err
	}
	return body, nil
}

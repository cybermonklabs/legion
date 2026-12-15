// Package github reads repository workflow runs, attempts, jobs, job logs and artifacts
// through GitHub's REST API.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// DefaultAPI is the REST API the job's GITHUB_API_URL names, else GitHub's own.
func DefaultAPI() string {
	if api := os.Getenv("GITHUB_API_URL"); api != "" {
		return api
	}
	return "https://api.github.com"
}

// CIWorkflow is the workflow path a recorded CI run must match.
const CIWorkflow = ".github/workflows/ci.yaml"

// Repository is a run's repository or its head repository.
type Repository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

// Run is a workflow run (GET /repos/{owner}/{repo}/actions/runs/{run_id}), or one of its attempts
// (…/runs/{run_id}/attempts/{attempt_number}: the run's resource as that attempt left it).
type Run struct {
	ID         int64  `json:"id"`
	RunAttempt int    `json:"run_attempt"`
	Path       string `json:"path"`
	// DisplayTitle is the run's title.
	DisplayTitle string    `json:"display_title"`
	CreatedAt    time.Time `json:"created_at"`
	Event        string    `json:"event"`
	HeadBranch   string    `json:"head_branch"`
	HeadSHA      string    `json:"head_sha"`
	Status       string    `json:"status"`
	// Conclusion is empty while the attempt runs (null).
	Conclusion     string      `json:"conclusion"`
	RunStartedAt   time.Time   `json:"run_started_at"`
	UpdatedAt      time.Time   `json:"updated_at"`
	Repository     Repository  `json:"repository"`
	HeadRepository *Repository `json:"head_repository"`
	// HeadCommit is the run's head commit, with the tree it holds.
	HeadCommit *struct {
		ID     string `json:"id"`
		TreeID string `json:"tree_id"`
	} `json:"head_commit"`
	// ReferencedWorkflows are the reusable workflows the run called, each at the commit the run
	// checked out: for a pull-request run, the merge of its head that GitHub tested.
	ReferencedWorkflows []struct {
		Path string `json:"path"`
		SHA  string `json:"sha"`
	} `json:"referenced_workflows"`
}

// CheckedOut is the one commit the run's reusable workflows were called at, "" where it called
// none or they name more than one.
func (r *Run) CheckedOut() string {
	sha := ""
	for _, w := range r.ReferencedWorkflows {
		if sha != "" && w.SHA != sha {
			return ""
		}
		sha = w.SHA
	}
	return sha
}

// Fork says the run's head repository is another than the repository's own, by id and by name,
// or GitHub names none.
func (r *Run) Fork() bool {
	return r.HeadRepository == nil || r.HeadRepository.ID != r.Repository.ID || r.HeadRepository.FullName != r.Repository.FullName
}

// Artifact is one artifact of a run (…/runs/{run_id}/artifacts).
type Artifact struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// SizeInBytes is the size of the artifact's zip archive, the bytes its download sends.
	SizeInBytes int64     `json:"size_in_bytes"`
	Expired     bool      `json:"expired"`
	CreatedAt   time.Time `json:"created_at"`
	// ExpiresAt is the end of the artifact's retention, when GitHub expires it.
	ExpiresAt   time.Time `json:"expires_at"`
	WorkflowRun struct {
		ID               int64  `json:"id"`
		HeadSHA          string `json:"head_sha"`
		HeadBranch       string `json:"head_branch"`
		RepositoryID     int64  `json:"repository_id"`
		HeadRepositoryID int64  `json:"head_repository_id"`
	} `json:"workflow_run"`
}

// ErrNotFound is the API's 404.
var ErrNotFound = errors.New("not found")

// Client reads one repository's runs through the REST API.
type Client struct {
	base   string
	repo   string
	token  string
	http   *http.Client
	budget *budget
	// backoff is the wait before read's second try; the third waits twice as long.
	backoff time.Duration
}

// requestTimeout bounds one try of a read, its body included: a stalled read is a fault of the
// moment, which read tries again and then leaves to the next reading, inside the reading's step.
const requestTimeout = 10 * time.Minute

// NewClient is a client of the repository repo (owner/name) at the REST API base, whose requests
// carry token; an empty token sends none.
func NewClient(base, repo, token string) *Client {
	b := &budget{}
	return &Client{base: strings.TrimSuffix(base, "/"), repo: repo, token: token,
		http: &http.Client{Transport: b.transport(http.DefaultTransport), Timeout: requestTimeout}, budget: b, backoff: time.Second}
}

// newRequest is a request of the repository's path, with the API's headers.
func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/repos/"+c.repo+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

func unwrapURL(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

// ErrTransient is a read that failed with a 5xx answer, a transport error or a body cut short on
// each of its tries: a fault of the moment, which a later read can clear.
var ErrTransient = errors.New("GitHub answered no try of the read")

// errBody marks an answer's body that could not be read whole, which read tries again.
var errBody = errors.New("the answer's body was cut short")

// bodyReader marks each error of reading an answer's body, but its end, with errBody.
type bodyReader struct{ r io.Reader }

func (b bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		err = fmt.Errorf("%w: %w", errBody, unwrapURL(err))
	}
	return n, err
}

// tries is how many times read asks before it answers ErrTransient.
const tries = 3

// read reads the repository's path and hands a 200 answer's body to consume. Each try is the whole
// read: the request, the answer and the body consume reads. It tries again, after c.backoff and
// then twice that, on a 5xx answer, a transport error, or an error of consume's that wraps
// errBody, and wraps the last in ErrTransient. A 404 is ErrNotFound; any other answer, and any
// other error of consume's, fails at once. Transport errors unwrap *url.Error so redirected signed
// storage URLs never appear in error text.
func (c *Client) read(ctx context.Context, path string, consume func(io.Reader) error) error {
	var last error
	for try := range tries {
		if try > 0 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, ctx.Err())
			case <-time.After(c.backoff << (try - 1)):
			}
		}
		if err := c.budget.check(); err != nil {
			return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, err)
		}
		req, err := c.newRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, unwrapURL(err))
		}
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, unwrapURL(err))
			}
			last = unwrapURL(err)
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, ErrNotFound)
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
			resp.Body.Close()
			if resp.StatusCode >= 500 {
				last = fmt.Errorf("%s: %s", resp.Status, body)
				continue
			}
			// GitHub's primary or secondary rate limit: the budget's refusal, which a later
			// reading reads past.
			if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden &&
				(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" || strings.Contains(strings.ToLower(string(body)), "rate limit")) {
				return fmt.Errorf("GET /repos/%s%s: %w: GitHub answered %s: %s", c.repo, path, ErrBudget, resp.Status, body)
			}
			return fmt.Errorf("GET /repos/%s%s: %s: %s", c.repo, path, resp.Status, body)
		}
		err = consume(bodyReader{resp.Body})
		resp.Body.Close()
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, errBody):
			return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, err)
		case ctx.Err() != nil:
			return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, err)
		}
		last = err
	}
	return fmt.Errorf("GET /repos/%s%s: %w after %d tries: %v", c.repo, path, ErrTransient, tries, last)
}

// getJSON decodes the answer to path into v, which is set only from a whole answer.
func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	return c.read(ctx, path, func(body io.Reader) error {
		fresh := reflect.New(reflect.TypeOf(v).Elem())
		if err := json.NewDecoder(body).Decode(fresh.Interface()); err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, errBody) {
				return fmt.Errorf("%w: %w", errBody, err)
			}
			return err
		}
		reflect.ValueOf(v).Elem().Set(fresh.Elem())
		return nil
	})
}

// Run reads the run id.
func (c *Client) Run(ctx context.Context, id int64) (*Run, error) {
	var run Run
	if err := c.getJSON(ctx, "/actions/runs/"+strconv.FormatInt(id, 10), &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// Attempt reads the run id as its attempt left it.
func (c *Client) Attempt(ctx context.Context, id int64, attempt int) (*Run, error) {
	var run Run
	if err := c.getJSON(ctx, fmt.Sprintf("/actions/runs/%d/attempts/%d", id, attempt), &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// ArtifactByID reads the repository's artifact id.
func (c *Client) ArtifactByID(ctx context.Context, id int64) (*Artifact, error) {
	var a Artifact
	if err := c.getJSON(ctx, "/actions/artifacts/"+strconv.FormatInt(id, 10), &a); err != nil {
		return nil, err
	}
	if a.ID != id {
		return nil, fmt.Errorf("GET /repos/%s/actions/artifacts/%d: the answer names artifact %d", c.repo, id, a.ID)
	}
	return &a, nil
}

// Artifacts lists every artifact of the run, of every attempt: GitHub lists them for the run.
func (c *Client) Artifacts(ctx context.Context, id int64) ([]Artifact, error) {
	var all []Artifact
	for page := 1; ; page++ {
		var list struct {
			TotalCount int        `json:"total_count"`
			Artifacts  []Artifact `json:"artifacts"`
		}
		if err := c.getJSON(ctx, fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100&page=%d", id, page), &list); err != nil {
			return nil, err
		}
		all = append(all, list.Artifacts...)
		if len(list.Artifacts) == 0 || len(all) >= list.TotalCount {
			return all, nil
		}
	}
}

// PullRequest is the part of a pull request a provenance reader binds: its current head commit
// and the branch it merges into.
type PullRequest struct {
	Number int64 `json:"number"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// PullRequest reads pull request number. GitHub serves a public repository's pull requests to a
// token without the pull-requests permission.
func (c *Client) PullRequest(ctx context.Context, number int64) (*PullRequest, error) {
	var pr PullRequest
	if err := c.getJSON(ctx, "/pulls/"+strconv.FormatInt(number, 10), &pr); err != nil {
		return nil, err
	}
	if pr.Number != number || pr.Head.SHA == "" || pr.Base.Ref == "" {
		return nil, fmt.Errorf("GET /repos/%s/pulls/%d: the answer has no head or base", c.repo, number)
	}
	return &pr, nil
}

// MergeBase reads the merge base GitHub's comparison of head with base names.
func (c *Client) MergeBase(ctx context.Context, base, head string) (string, error) {
	var cmp struct {
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	path := "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head) + "?per_page=1"
	if err := c.getJSON(ctx, path, &cmp); err != nil {
		return "", err
	}
	if cmp.MergeBase.SHA == "" {
		return "", fmt.Errorf("GET /repos/%s%s: the answer has no merge base", c.repo, path)
	}
	return cmp.MergeBase.SHA, nil
}

// Download writes the artifact's zip archive into the file dst. It takes exactly the SizeInBytes
// the listing gave: an archive longer than that fails, named, and one that ends short of it is a
// read that did not complete, which read tries again, writing dst afresh.
func (c *Client) Download(ctx context.Context, a Artifact, dst string) error {
	path := fmt.Sprintf("/actions/artifacts/%d/zip", a.ID)
	err := c.read(ctx, path, func(body io.Reader) error {
		f, err := os.Create(dst)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, io.LimitReader(body, a.SizeInBytes+1))
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		switch {
		case err != nil:
			return err
		case n > a.SizeInBytes:
			return fmt.Errorf("its archive holds more than the %d bytes its listing gives", a.SizeInBytes)
		case n < a.SizeInBytes:
			return fmt.Errorf("%w: its download ended after %d of the %d bytes its listing gives", errBody, n, a.SizeInBytes)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("download of artifact %s (%d): %w", a.Name, a.ID, err)
	}
	return nil
}

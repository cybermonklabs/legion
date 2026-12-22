// Package github reads repository workflow runs, attempts, jobs, job logs and artifacts
// through GitHub's REST API.
package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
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
	ExpiresAt time.Time `json:"expires_at"`
	// Digest is GitHub's digest of the archive, "sha256:<hex>".
	Digest      string `json:"digest"`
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
	base  string
	repo  string
	token string
	http  *http.Client
	now   func() time.Time
	sleep func(context.Context, time.Duration) error

	mu       sync.Mutex
	readings []RateReading
	first    *RateHeaders
}

// NewClient is a client of the repository repo (owner/name) at the REST API base, whose requests
// carry token; an empty token sends none.
func NewClient(base, repo, token string) *Client {
	return &Client{base: strings.TrimSuffix(base, "/"), repo: repo, token: token, http: &http.Client{}, now: time.Now, sleep: sleep}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// RateReading is one hour of the rate headers GitHub answered the client's calls with: the
// budget's limit and the lowest remaining it reported.
type RateReading struct {
	Hour   time.Time `json:"hour"`
	Limit  int       `json:"limit"`
	Lowest int       `json:"lowest_remaining"`
	Calls  int       `json:"calls"`
}

// Low says the hour's lowest remaining fell below a fifth of its limit.
func (r RateReading) Low() bool { return r.Limit > 0 && r.Lowest*5 < r.Limit }

// RateHeaders are the rate headers of one answer: the token's hourly limit and what remained of it.
type RateHeaders struct {
	At        time.Time `json:"at"`
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
}

// Readings are the hours of the client's calls, oldest first.
func (c *Client) Readings() []RateReading {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]RateReading(nil), c.readings...)
}

// First is the rate headers of the client's first answer that carried them.
func (c *Client) First() (RateHeaders, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.first == nil {
		return RateHeaders{}, false
	}
	return *c.first, true
}

// observe keeps an answer's rate headers in its hour's reading, and the first answer's whole.
func (c *Client) observe(h http.Header) {
	limit, errLimit := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	remaining, errRemaining := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if errLimit != nil || errRemaining != nil {
		return
	}
	now := c.now().UTC()
	hour := now.Truncate(time.Hour)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.first == nil {
		c.first = &RateHeaders{At: now, Limit: limit, Remaining: remaining}
	}
	if n := len(c.readings); n > 0 && c.readings[n-1].Hour.Equal(hour) {
		r := &c.readings[n-1]
		r.Calls++
		r.Limit, r.Lowest = limit, min(r.Lowest, remaining)
		return
	}
	c.readings = append(c.readings, RateReading{Hour: hour, Limit: limit, Lowest: remaining, Calls: 1})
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

// tries is how many times get asks for a path that GitHub answers with a server fault or a spent
// budget.
const tries = 3

// get reads the repository's path, refusing an answer other than 200: a 404 is ErrNotFound. It
// asks again after a 5xx answer (one second, then two), and after GitHub's answer to a spent
// budget: a 429 or 403 with Retry-After waits that long, and one with X-RateLimit-Remaining 0 waits
// until X-RateLimit-Reset. Transport errors unwrap *url.Error so redirected signed storage URLs
// never appear in error text.
func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	for try := 1; ; try++ {
		req, err := c.newRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, unwrapURL(err))
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, unwrapURL(err))
		}
		c.observe(resp.Header)
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, ErrNotFound)
		}
		wait, again := c.retryWait(resp, try)
		if !again || try == tries {
			return nil, fmt.Errorf("GET /repos/%s%s: %s: %s", c.repo, path, resp.Status, body)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, fmt.Errorf("GET /repos/%s%s: %s, then %w", c.repo, path, resp.Status, err)
		}
	}
}

// retryWait is how long to wait before asking again after the answer, and whether to ask again.
func (c *Client) retryWait(resp *http.Response, try int) (time.Duration, bool) {
	if resp.StatusCode >= 500 {
		return time.Duration(try) * time.Second, true
	}
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return 0, false
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
		return time.Duration(s) * time.Second, true
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			return max(time.Unix(reset, 0).Sub(c.now()), 0), true
		}
	}
	return 0, false
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	resp, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, err)
	}
	return nil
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

// Artifacts lists every artifact of the run, of every attempt: GitHub lists them for the run. The
// list must hold as many distinct ids as GitHub counts (counted).
func (c *Client) Artifacts(ctx context.Context, id int64) ([]Artifact, error) {
	return counted(ctx, c, fmt.Sprintf("/actions/runs/%d/artifacts?per_page=100", id), func(list *struct {
		TotalCount int        `json:"total_count"`
		Items      []Artifact `json:"artifacts"`
	}) (int, []Artifact) {
		return list.TotalCount, list.Items
	}, func(a Artifact) int64 { return a.ID })
}

// counted reads every page of a list GitHub counts, path with &page=<n> appended, decoding each
// page into a new L and taking its count and items with page. The list must hold as many distinct
// ids as GitHub counts: one that ends short of that (a cap, a lost page) or repeats an id in place
// of another is an error, since what it did not list is unknown.
func counted[L any, T any](ctx context.Context, c *Client, path string, page func(*L) (int, []T), id func(T) int64) ([]T, error) {
	var all []T
	seen := map[int64]bool{}
	for n := 1; ; n++ {
		var list L
		if err := c.getJSON(ctx, fmt.Sprintf("%s&page=%d", path, n), &list); err != nil {
			return nil, err
		}
		total, items := page(&list)
		for _, x := range items {
			if !seen[id(x)] {
				seen[id(x)] = true
				all = append(all, x)
			}
		}
		if len(items) == 0 || len(seen) >= total {
			if len(seen) != total {
				return nil, fmt.Errorf("GET /repos/%s%s: the list ended at %d distinct of the %d GitHub counts", c.repo, path, len(seen), total)
			}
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
// the listing gave, and bytes whose SHA-256 is the listing's digest: an archive longer than that
// fails, named, and so does one that ends short of it or whose digest differs. A read of GitHub
// that did not complete is one a new read can change.
func (c *Client) Download(ctx context.Context, a Artifact, dst string) error {
	want, ok := strings.CutPrefix(a.Digest, "sha256:")
	if !ok || len(want) != 64 {
		return fmt.Errorf("download of artifact %s (%d): its listing gives no sha256 digest (%q)", a.Name, a.ID, a.Digest)
	}
	path := fmt.Sprintf("/actions/artifacts/%d/zip", a.ID)
	resp, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(resp.Body, a.SizeInBytes+1))
	switch {
	case err != nil:
		err = fmt.Errorf("GET /repos/%s%s: %w", c.repo, path, unwrapURL(err))
	case n > a.SizeInBytes:
		err = fmt.Errorf("its archive holds more than the %d bytes its listing gives", a.SizeInBytes)
	case n < a.SizeInBytes:
		err = fmt.Errorf("its download ended after %d of the %d bytes its listing gives", n, a.SizeInBytes)
	case hex.EncodeToString(sum.Sum(nil)) != want:
		err = fmt.Errorf("its archive's SHA-256 is %x, and its listing gives %s", sum.Sum(nil), a.Digest)
	}
	if err != nil {
		f.Close()
		return fmt.Errorf("download of artifact %s (%d): %w", a.Name, a.ID, err)
	}
	return f.Close()
}

package delivery

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ErrRunNotFound is a 404 from GitHub reading a specific run (FetchWorkflowRun) or listing its
// jobs, one attempt's jobs or its artifacts: the run or its repository no longer exists, or no
// longer reaches this token. A permanent condition, unlike every other failure of those reads (a
// transient 5xx, a rate limit) -- reconcile.reconcileRun marks the run's jobs unfetchable rather
// than retrying forever, the same treatment github_prs.go's ErrPullRequestNotFound gives a
// permanently-gone pull request.
var ErrRunNotFound = errors.New("workflow run not found or gone")

// ErrRunRefused is GitHub's 403 that is no rate limit to a read of a run, a listing of its jobs,
// one attempt's jobs or its artifacts, or an artifact's download: the installation may not read the
// repository's Actions. A rate limit behind a 403 is the *githubapp.RateLimitError instead.
var ErrRunRefused = errors.New("GitHub refused the read of the workflow run")

// The refusals of ReadArtifactFile, each wrapped with what it found, so a caller tells them apart
// with errors.Is.
var (
	// ErrArtifactNotFound is GitHub's 404 to an artifact's download, an artifact it does not hold,
	// or its 410, an artifact past its retention.
	ErrArtifactNotFound = errors.New("artifact not found, expired or gone")
	// ErrArtifactTooLarge is an artifact GitHub lists over the caller's bound, a zip past it, or a
	// zip whose file is past it.
	ErrArtifactTooLarge = errors.New("artifact is over the bound")
	// ErrArtifactDigestMismatch is a zip whose sha256 is not the digest GitHub lists for the
	// artifact, or an artifact whose digest is no sha256 (sha256:<hex>), whose bytes nothing holds.
	ErrArtifactDigestMismatch = errors.New("artifact bytes are not its sha256 digest")
	// ErrArtifactShape is a zip of another shape than one file of the name asked for: bytes that
	// are no zip, a zip of no entry or of more than one, an entry of another name or one that is
	// no regular file, or a file that does not read whole.
	ErrArtifactShape = errors.New("artifact is not a zip of the one file asked for")
)

// FetchedRun is one workflow run's GitHub facts.
//
// Conclusion carries GitHub's raw conclusion verbatim. A run stores it only where delivery_runs'
// check constraint accepts it (mapRunConclusionPtr), so a conclusion GitHub adds is stored as none
// rather than refused.
//
// Path, Status, Repository and HeadRepository are what the reader of CI runs holds a run to:
// GitHub's path (the workflow file the run is of, .github/workflows/<file>), its status (queued,
// in_progress, completed, ...), repository.full_name, and head_repository.full_name, the
// repository whose code the run ran, another for a pull request from a fork (empty where GitHub
// names none).
type FetchedRun struct {
	RunID          int64
	RunAttempt     *int
	HeadSHA        string
	HeadCommitAt   time.Time
	StartedAt      time.Time // GitHub's run_started_at (created_at when it sends none): a re-run's start
	CreatedAt      time.Time // GitHub's created_at, which a re-run keeps
	CompletedAt    *time.Time
	Conclusion     *string
	PRNumber       *int // non-nil only when GitHub associates the run with exactly one pull request
	URL            string
	HeadBranch     *string // GitHub's head_branch; nil when it sends none or an empty one
	Event          *string // GitHub's event (push, pull_request, workflow_dispatch, ...); nil likewise
	Path           string
	Status         string
	Repository     string
	HeadRepository string
	DisplayTitle   string
}

// FetchedJob is one job of a FetchedRun, with its steps: the apply step's result is what tells a
// production job that applied from one that stood down (Production.Conclusion).
//
// CheckRunID is the id of the job's check run, read from the check_run_url GitHub gives each job
// (`…/check-runs/<id>`), and zero where that URL names none: GitHub does not document that a job's
// id is its check run's, so the check run is read from that URL alone. HeadSHA is the commit the
// job ran at. Status is GitHub's status of the job (queued, in_progress, completed, ...), empty
// where GitHub sent none.
type FetchedJob struct {
	CheckRunID  int64
	Name        string
	HeadSHA     string
	Status      string
	StartedAt   *time.Time
	CompletedAt *time.Time
	Conclusion  *string
	Steps       []FetchedStep
}

// FetchedStep is one step of a FetchedJob: its name, GitHub's status of it (empty where GitHub
// sent none) and its conclusion (nil before it completes).
type FetchedStep struct {
	Name       string
	Status     string
	Conclusion *string
}

// workflowRunsPageSize bounds one page of the Actions run listing, so that a page fits inside
// githubapp's 1 MiB response cap even when the largest runs land together. A run object carries
// its head commit's whole message, which GitHub truncates at 65,536 characters, so one run
// measures up to about 80 KB: measured against the live API over 300 runs of a busy deploy
// repository, a run is 13.7 KB at its smallest, 16 KB at the median, 77 KB at the 99th
// percentile and 79,943 bytes at its largest. Ten runs is 800 KB at that worst case and
// 148-208 KB in practice; 40 is past the cap whenever a handful of long squash-merge messages
// fall in one page.
const workflowRunsPageSize = 10

// runJobsPageSize bounds one page of a run's jobs listing, which is a different shape and sized
// separately: measured live, one job with its steps is at most 12,376 bytes and a run carries
// 27-33 jobs, so 40 jobs is 33-55 KB in practice and under 500 KB at that worst case -- one
// request per run, with the same margin under the 1 MiB cap.
const runJobsPageSize = 40

// artifactsPageSize is one page of a run's artifacts listing: GitHub's most. An artifact is under
// 1 KB (id, name, size, digest, three URLs, three times and its run's ids), so a page is about
// 100 KB, far under the 1 MiB cap.
const artifactsPageSize = 100

// workflowRunsPayload is GET /repos/{owner}/{repo}/actions/workflows/{workflow_path}/runs's
// answer, limited to the fields ListWorkflowRuns reads.
type workflowRunsPayload struct {
	TotalCount   int               `json:"total_count"`
	WorkflowRuns []workflowRunItem `json:"workflow_runs"`
}

type workflowRunItem struct {
	ID             int64           `json:"id"`
	RunAttempt     *int            `json:"run_attempt"`
	HeadSHA        string          `json:"head_sha"`
	HTMLURL        string          `json:"html_url"`
	Status         string          `json:"status"`
	DisplayTitle   string          `json:"display_title"`
	Conclusion     *string         `json:"conclusion"`
	RunStartedAt   *time.Time      `json:"run_started_at"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
	HeadBranch     string          `json:"head_branch"`
	Event          string          `json:"event"`
	Path           string          `json:"path"`
	Repository     *repositoryItem `json:"repository"`
	HeadRepository *repositoryItem `json:"head_repository"`
	PullRequests   []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
	HeadCommit *struct {
		Timestamp time.Time `json:"timestamp"`
	} `json:"head_commit"`
}

// repositoryItem is a repository a run names, as far as the run reads read it.
type repositoryItem struct {
	FullName string `json:"full_name"`
}

// fullName is the repository's owner/name, empty where GitHub names no repository.
func (r *repositoryItem) fullName() string {
	if r == nil {
		return ""
	}
	return r.FullName
}

func fetchedRunFromItem(item workflowRunItem) FetchedRun {
	run := FetchedRun{
		RunID:          item.ID,
		RunAttempt:     item.RunAttempt,
		HeadSHA:        item.HeadSHA,
		StartedAt:      item.CreatedAt,
		CreatedAt:      item.CreatedAt,
		Conclusion:     item.Conclusion,
		URL:            item.HTMLURL,
		HeadBranch:     nonEmpty(item.HeadBranch),
		Event:          nonEmpty(item.Event),
		Path:           item.Path,
		Status:         item.Status,
		DisplayTitle:   item.DisplayTitle,
		Repository:     item.Repository.fullName(),
		HeadRepository: item.HeadRepository.fullName(),
	}
	if item.HeadCommit != nil {
		run.HeadCommitAt = item.HeadCommit.Timestamp
	} else {
		// GitHub's head_commit is nullable; fall back to the run's own creation time rather than
		// leave the zero time, which would sort before every real commit.
		run.HeadCommitAt = item.CreatedAt
	}
	if item.RunStartedAt != nil {
		run.StartedAt = *item.RunStartedAt
	}
	if item.Status == "completed" {
		completedAt := item.UpdatedAt
		run.CompletedAt = &completedAt
	}
	if len(item.PullRequests) == 1 {
		number := item.PullRequests[0].Number
		run.PRNumber = &number
	}
	return run
}

// nonEmpty is s, or nil when GitHub sent an empty string: a stored empty branch or event would
// match neither a "main" filter nor tell a reader the value was never known.
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ListWorkflowRuns walks every run of the workflow at workflowPath in owner/repo created in
// [since, until], oldest window first, via GET
// /repos/{owner}/{repo}/actions/workflows/{workflow_path}/runs?created=ISO..ISO (GitHub accepts
// the workflow file's path, URL-encoded, in place of its numeric id). Paginated fully and halved
// on overflow through the same walkWindowed (windowed.go) searchMergedPullRequests uses -- the
// Actions API shares the same 1,000-result-per-query cap.
//
// visit is called once per window with that window's own upper bound and its runs, so the caller
// can record how far it has imported after each one rather than only at the end: maxRuns bounds
// how much work one window is, and so how much a failed pass redoes. Every completed run costs
// its own jobs request, so a window is far more work than its listing pages alone.
//
// beforePage, where it is not nil, is called before each page is asked for, so a caller can pace
// the listing's requests and count them; an error it answers ends the walk with that error,
// wrapped, as a failed page does. nil asks every page with no pause.
//
// Each page asks for its own installation token (fetchWorkflowRunsPage), as every read of more
// than one page does: readGitHubPage states the rule. Each page waits between its tries on waits.
func ListWorkflowRuns(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, workflowPath string, since, until time.Time, maxRuns int, beforePage func() error, visit func(windowUntil time.Time, runs []FetchedRun) error) error {
	scope := fmt.Sprintf("%s workflow runs for %s/%s", workflowPath, owner, repo)
	newFetcher := func(since, until time.Time) func() ([]FetchedRun, int, error) {
		page := 0
		return func() ([]FetchedRun, int, error) {
			if beforePage != nil {
				if err := beforePage(); err != nil {
					return nil, 0, err
				}
			}
			page++
			return fetchWorkflowRunsPage(ctx, waits, client, owner, repo, workflowPath, "", since, until, page)
		}
	}
	return walkWindowed(since, until, scope, maxRuns, newFetcher, visit)
}

// ListWorkflowEventRuns answers every run of the workflow at workflowPath in owner/repo that event
// started (GitHub's event filter: merge_group, push, ...) and that was created in [since, until],
// both ends included, oldest window first and in GitHub's order within a window. It walks the
// range as ListWorkflowRuns does (walkWindowed, windows of at most githubResultCap runs), and it
// refuses a window whose pages end before the runs GitHub named for it, so a reader that judges a
// day by its runs reads every one of them or none. A range that ends before the request is made
// is a closed listing: a run created later is outside it, so no page moves under the walk. Its
// pages wait between their tries on the real clock (readGitHubPage): the merge bot's shadow read,
// its one caller, passes none.
func ListWorkflowEventRuns(ctx context.Context, client *githubapp.Client, owner, repo, workflowPath, event string, since, until time.Time) ([]FetchedRun, error) {
	scope := fmt.Sprintf("%s %s runs for %s/%s", workflowPath, event, owner, repo)
	// named is the total GitHub gave on the first page of the window being paged. walkWindowed
	// pages a window whole and visits it before it asks for the next window's first page, so at
	// each visit it is the visited window's own.
	named := 0
	newFetcher := func(since, until time.Time) func() ([]FetchedRun, int, error) {
		page := 0
		return func() ([]FetchedRun, int, error) {
			page++
			runs, total, err := fetchWorkflowRunsPage(ctx, clock.Real(), client, owner, repo, workflowPath, event, since, until, page)
			if page == 1 {
				named = total
			}
			return runs, total, err
		}
	}
	var runs []FetchedRun
	err := walkWindowed(since, until, scope, githubResultCap, newFetcher, func(windowUntil time.Time, window []FetchedRun) error {
		if len(window) < named {
			return fmt.Errorf("%s: GitHub's listing of the window ending %s ended at %d of the %d runs it named",
				scope, formatWindowBound(windowUntil), len(window), named)
		}
		runs = append(runs, window...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

// fetchWorkflowRunsPage reads one page of the workflow's runs created in [since, until], of the
// runs event started where event is not empty and of every event where it is, waiting between its
// tries on waits.
func fetchWorkflowRunsPage(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, workflowPath, event string, since, until time.Time, page int) ([]FetchedRun, int, error) {
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, 0, fmt.Errorf("page %d: mint installation token: %w", page, err)
	}
	created := since.UTC().Format(time.RFC3339) + ".." + until.UTC().Format(time.RFC3339)
	path := fmt.Sprintf("/repos/%s/%s/actions/workflows/%s/runs?created=%s&per_page=%d&page=%d",
		url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(workflowPath), url.QueryEscape(created), workflowRunsPageSize, page)
	if event != "" {
		path += "&event=" + url.QueryEscape(event)
	}
	body, status, header, err := readGitHubPage(ctx, waits, client, token, path)
	if err != nil {
		return nil, 0, fmt.Errorf("page %d (%s): %w", page, pageAttemptsNote(), err)
	}
	if err := githubapp.CheckResponse(status, header, body); err != nil {
		return nil, 0, fmt.Errorf("page %d (%s): %w", page, pageAttemptsNote(), err)
	}
	var payload workflowRunsPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, 0, fmt.Errorf("decode page %d: %w", page, err)
	}
	runs := make([]FetchedRun, len(payload.WorkflowRuns))
	for i, item := range payload.WorkflowRuns {
		runs[i] = fetchedRunFromItem(item)
	}
	return runs, payload.TotalCount, nil
}

// FetchWorkflowRun fetches one run by id via GET /repos/{owner}/{repo}/actions/runs/{run_id} --
// the same object shape as one element of ListWorkflowRuns' workflow_runs array, decoded with the
// same workflowRunItem/fetchedRunFromItem. Used by intake.go to re-verify a live NATS
// workflow-run envelope's run_id against GitHub's own answer before trusting anything about it:
// an Envoy /v1 bearer can publish an arbitrary envelope naming any repo/run_id/conclusion, so the
// envelope is only ever used to know which run to look up, never to supply the facts stored. A
// 404 is ErrRunNotFound and a 403 that is no rate limit ErrRunRefused (checkActionsAnswer). The
// read waits between its tries on waits.
func FetchWorkflowRun(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, runID int64) (FetchedRun, error) {
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return FetchedRun{}, fmt.Errorf("mint installation token for %s/%s run %d: %w", owner, repo, runID, err)
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d", url.PathEscape(owner), url.PathEscape(repo), runID)
	body, status, header, err := readGitHubPage(ctx, waits, client, token, path)
	if err != nil {
		return FetchedRun{}, fmt.Errorf("fetch %s/%s run %d: %w", owner, repo, runID, err)
	}
	if err := checkActionsAnswer(status, header, body, ErrRunNotFound); err != nil {
		return FetchedRun{}, fmt.Errorf("fetch %s/%s run %d: %w", owner, repo, runID, err)
	}
	var item workflowRunItem
	if err := json.Unmarshal(body, &item); err != nil {
		return FetchedRun{}, fmt.Errorf("decode %s/%s run %d: %w", owner, repo, runID, err)
	}
	return fetchedRunFromItem(item), nil
}

// checkActionsAnswer reads GitHub's answer to a read of a run, a listing of one of its parts or an
// artifact's download: a 200 is no error; a 404 is notFound and a 403 ErrRunRefused, each beside
// the *githubapp.StatusError CheckResponse makes of the answer; and any other answer is
// CheckResponse's error, a rate limit's *githubapp.RateLimitError at a 403 among them.
func checkActionsAnswer(status int, header http.Header, body []byte, notFound error) error {
	err := githubapp.CheckResponse(status, header, body)
	var limited *githubapp.RateLimitError
	switch {
	case err == nil, errors.As(err, &limited):
		return err
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %w", notFound, err)
	case status == http.StatusForbidden:
		return fmt.Errorf("%w: %w", ErrRunRefused, err)
	default:
		return err
	}
}

// jobsPayload is the answer of GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs and of
// …/attempts/{attempt}/jobs, one shape, limited to the fields DecodeJobsPage reads.
type jobsPayload struct {
	TotalCount int       `json:"total_count"`
	Jobs       []jobItem `json:"jobs"`
}

type jobItem struct {
	CheckRunURL string     `json:"check_run_url"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	Steps       []stepItem `json:"steps"`
}

type stepItem struct {
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Conclusion *string `json:"conclusion"`
}

// ListWorkflowRunJobs lists every job of one run's latest attempt via GET
// /repos/{owner}/{repo}/actions/runs/{run_id}/jobs?filter=latest, paginated fully (readRunPages),
// a short listing taken as it stands. Named distinctly from store.go's ListRunJobs (a Postgres read
// of already-stored jobs): this is the GitHub fetch that feeds it.
func ListWorkflowRunJobs(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, runID int64) ([]FetchedJob, error) {
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/jobs?filter=latest&", url.PathEscape(owner), url.PathEscape(repo), runID)
	return readRunPages(ctx, waits, client, owner, repo, fmt.Sprintf("jobs of %s/%s run %d", owner, repo, runID), path, runJobsPageSize, false, DecodeJobsPage)
}

// ListWorkflowRunAttemptJobs lists every job of one attempt of a run, whichever attempt is the
// run's latest, via GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs,
// paginated fully as ListWorkflowRunJobs is (readRunPages), each job with its check run's id and
// its commit. A listing that ends short of the total GitHub names, or whose total changes between
// its pages, is an error.
func ListWorkflowRunAttemptJobs(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, runID int64, attempt int) ([]FetchedJob, error) {
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/attempts/%d/jobs?", url.PathEscape(owner), url.PathEscape(repo), runID, attempt)
	return readRunPages(ctx, waits, client, owner, repo, fmt.Sprintf("jobs of %s/%s run %d attempt %d", owner, repo, runID, attempt), path, runJobsPageSize, true, DecodeJobsPage)
}

// readRunPages reads every page of one of a run's listings whose answer names how many items it
// holds in all (total_count): path is the listing's, its query ending in `?` or `&`, what names
// the listing in errors, and decode reads one page's items and that count. Each page asks for its
// own token, by readGitHubPage's rule, and waits between its tries on waits. A 404 is
// ErrRunNotFound and a 403 that is no rate limit ErrRunRefused (checkActionsAnswer).
//
// The listing ends at the first empty page. Where whole, an empty page that comes before the
// listing holds the total GitHub named is an error that names the page and the items listed of
// that total; a total of 0 with an empty first page is a whole, empty listing. Where whole, a page
// whose total differs from the first page's is also an error, which names the page and both
// totals: the listing changed between the reads of its pages, and an item gone from or added to a
// page already read moves each later item a place, so that one item is on neither page read or on
// both, even where the items listed add up to the new total. Where not whole, each page's total
// replaces the one before, and the listing is what the pages before the empty one held. The reads
// of a CI-results run (ListWorkflowRunAttemptJobs, ListWorkflowRunArtifacts) read it whole, since
// their reader judges a run on every job and artifact it has, and a listing short of one would
// judge it on part of it. ListWorkflowRunJobs does not: intake, the jobs read and the reconcile
// pass read with it a run that may still be running, and take a short listing as it stands, as
// they always have.
func readRunPages[Item any](ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, what, path string, pageSize int, whole bool, decode func([]byte) ([]Item, int, error)) ([]Item, error) {
	var items []Item
	total := -1
	for page := 1; total < 0 || len(items) < total; page++ {
		token, err := client.RepositoryToken(ctx, owner, repo)
		if err != nil {
			return nil, fmt.Errorf("mint installation token for %s (page %d): %w", what, page, err)
		}
		body, status, header, err := readGitHubPage(ctx, waits, client, token, fmt.Sprintf("%sper_page=%d&page=%d", path, pageSize, page))
		if err != nil {
			return nil, fmt.Errorf("list %s (page %d, %s): %w", what, page, pageAttemptsNote(), err)
		}
		if err := checkActionsAnswer(status, header, body, ErrRunNotFound); err != nil {
			return nil, fmt.Errorf("list %s (page %d): %w", what, page, err)
		}
		fetched, pageTotal, err := decode(body)
		if err != nil {
			return nil, fmt.Errorf("decode %s (page %d): %w", what, page, err)
		}
		if whole && page > 1 && pageTotal != total {
			return nil, fmt.Errorf("list %s (page %d): GitHub counts %d items, and counted %d on page 1", what, page, pageTotal, total)
		}
		total = pageTotal
		if len(fetched) == 0 {
			if whole && len(items) < total {
				return nil, fmt.Errorf("list %s (page %d): the page is empty with %d of the %d items GitHub counts listed", what, page, len(items), total)
			}
			break
		}
		items = append(items, fetched...)
	}
	return items, nil
}

// DecodeJobsPage decodes one page of GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs, or of
// one attempt's jobs: its jobs, and how many jobs the listing has in all.
func DecodeJobsPage(body []byte) ([]FetchedJob, int, error) {
	var payload jobsPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, 0, err
	}
	jobs := make([]FetchedJob, len(payload.Jobs))
	for i, j := range payload.Jobs {
		steps := make([]FetchedStep, len(j.Steps))
		for n, step := range j.Steps {
			steps[n] = FetchedStep{Name: step.Name, Status: step.Status, Conclusion: step.Conclusion}
		}
		jobs[i] = FetchedJob{
			CheckRunID: checkRunOf(j.CheckRunURL), Name: j.Name, HeadSHA: j.HeadSHA, Status: j.Status,
			StartedAt: j.StartedAt, CompletedAt: j.CompletedAt, Conclusion: j.Conclusion, Steps: steps,
		}
	}
	return jobs, payload.TotalCount, nil
}

// checkRunOf is the id a job's check_run_url ends in (`…/check-runs/<id>`), and zero for a URL
// that ends in no such id.
func checkRunOf(checkRunURL string) int64 {
	const segment = "/check-runs/"
	at := strings.LastIndex(checkRunURL, segment)
	if at < 0 {
		return 0
	}
	id, err := strconv.ParseInt(checkRunURL[at+len(segment):], 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// FetchedArtifact is one artifact of a run, as GitHub's artifacts listing names it. Digest is
// GitHub's `sha256:<hex>` of the artifact's zip, empty where it names none (GitHub's schema lets it
// be null). RunID is the run GitHub says made it (workflow_run.id), zero where it names none.
// CreatedAt is GitHub's created_at, zero where it names none: an upload over an artifact of the
// same name (upload-artifact's overwrite) makes a new artifact, created then.
// ReadArtifactFile asks for the zip's download by the artifact's id under the client's own API
// base.
type FetchedArtifact struct {
	ID          int64
	Name        string
	SizeInBytes int64
	Digest      string
	Expired     bool
	RunID       int64
	CreatedAt   time.Time
}

// artifactsPayload is GET /repos/{owner}/{repo}/actions/runs/{run_id}/artifacts's answer, limited
// to the fields decodeArtifactsPage reads. A null digest, created_at or workflow_run decodes as
// its zero value.
type artifactsPayload struct {
	TotalCount int `json:"total_count"`
	Artifacts  []struct {
		ID          int64      `json:"id"`
		Name        string     `json:"name"`
		SizeInBytes int64      `json:"size_in_bytes"`
		Digest      string     `json:"digest"`
		Expired     bool       `json:"expired"`
		CreatedAt   *time.Time `json:"created_at"`
		WorkflowRun struct {
			ID int64 `json:"id"`
		} `json:"workflow_run"`
	} `json:"artifacts"`
}

// ListWorkflowRunArtifacts lists the artifacts of one run via GET
// /repos/{owner}/{repo}/actions/runs/{run_id}/artifacts, paginated fully (readRunPages); name,
// where it is not empty, keeps the artifacts of that name alone (GitHub's name filter). An expired
// artifact is listed as GitHub lists it, with Expired set. A listing that ends short of the total
// GitHub names, or whose total changes between its pages, is an error.
func ListWorkflowRunArtifacts(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, runID int64, name string) ([]FetchedArtifact, error) {
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/artifacts?", url.PathEscape(owner), url.PathEscape(repo), runID)
	what := fmt.Sprintf("artifacts of %s/%s run %d", owner, repo, runID)
	if name != "" {
		path += "name=" + url.QueryEscape(name) + "&"
		what += fmt.Sprintf(" named %q", name)
	}
	return readRunPages(ctx, waits, client, owner, repo, what, path, artifactsPageSize, true, decodeArtifactsPage)
}

// decodeArtifactsPage decodes one page of a run's artifacts listing: its artifacts, and how many
// the listing has in all.
func decodeArtifactsPage(body []byte) ([]FetchedArtifact, int, error) {
	var payload artifactsPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, 0, err
	}
	artifacts := make([]FetchedArtifact, len(payload.Artifacts))
	for i, a := range payload.Artifacts {
		artifacts[i] = FetchedArtifact{
			ID: a.ID, Name: a.Name, SizeInBytes: a.SizeInBytes, Digest: a.Digest, Expired: a.Expired,
			RunID: a.WorkflowRun.ID,
		}
		if a.CreatedAt != nil {
			artifacts[i].CreatedAt = *a.CreatedAt
		}
	}
	return artifacts, payload.TotalCount, nil
}

// SpecReportZipLimit and SpecReportLimit are the bounds a reader of a leg's spec report gives
// ReadArtifactEntries: the artifact's zip, which the read holds whole to check its digest, and the
// report inside it, which the read unzips as specgraph.ReadGoTestJSON reads it, keeping 64 KiB of
// each test's output, and never holds whole. The client's own limits do not fit a report: its
// 1 MiB bounds one JSON page of an API answer. A report is the go test -json events of every Go
// test result of one leg, executed or reused; the nine executed Go results of one arm64 leg of a
// merge group's run measured 37.9 MB of events, 2.1 MB zipped. The bounds are about 30 times
// those, and a report past one is refused (ErrArtifactTooLarge), never cut, since a cut report
// would read as tests that did not run. SpecTreeLimit bounds the report's other file, the tree the
// leg tested: a tree's 40 hex digits and a line feed.
const (
	SpecReportZipLimit = 64 << 20
	SpecReportLimit    = 1 << 30
	SpecTreeLimit      = 41
)

// ReadArtifactFile reads name, the one file of artifact's zip, of a run of owner/repo. The zip is
// GitHub's download of the artifact (githubapp.Client.ArtifactZip, which carries the installation
// token to GitHub and none to the storage GitHub redirects to), read within limit, and its sha256
// must be the artifact's digest before anything inside it is read. The zip must hold exactly one
// entry, the regular file name, of at most limit bytes, which reads whole and matches its
// checksum.
//
// Each refusal is an error a caller tells apart: an expired artifact, before any request, and
// GitHub's 404 or 410 (ErrArtifactNotFound); an artifact GitHub lists over limit, before any
// request, a zip past limit and a file past it (ErrArtifactTooLarge); an artifact whose digest is
// no sha256, before any request, and a zip whose sha256 is not the digest
// (ErrArtifactDigestMismatch); GitHub's 403 that is no rate limit (ErrRunRefused); and a zip of
// another shape (ErrArtifactShape). Any other failure -- a rate limit, a 5xx, storage refusing or
// not answering -- is an error of none of those.
//
// The download is one read under one token, asked again on a timeout or GitHub's gateway timeout
// as a page is (askGitHubPage), waiting between its tries on waits; each try is a new redirect,
// since GitHub's lasts a minute.
func ReadArtifactFile(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, artifact FetchedArtifact, name string, limit int64) ([]byte, error) {
	what, zipped, err := downloadArtifact(ctx, waits, client, owner, repo, artifact, limit)
	if err != nil {
		return nil, err
	}
	return zipFile(what, zipped, name, limit)
}

// ArtifactEntry is one file of an artifact's zip that ReadArtifactEntries reads: its name, the
// most bytes its zip entry may name as its size, and what reads its bytes.
type ArtifactEntry struct {
	Name  string
	Limit int64
	Read  func(io.Reader) error
}

// ReadArtifactEntries reads the files of artifact's zip as ReadArtifactFile reads its one file,
// with the same refusals, where the zip holds exactly the regular files entries names, each of at
// most its Limit bytes as its zip entry names its size. It hands each, in the order of entries, to
// its Read as it is unzipped rather than holding it whole: the zip is held within zipLimit and its
// digest checked before any Read is called, and each file is read to its end after its Read
// returns, so its length and checksum are checked whatever the Read read of it. A failure of a
// file's bytes reaches its Read, and this answers it, as an error that wraps ErrArtifactShape. An
// error a Read answers of its own is answered as it is, and no later file is read.
func ReadArtifactEntries(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, artifact FetchedArtifact, zipLimit int64, entries ...ArtifactEntry) error {
	what, zipped, err := downloadArtifact(ctx, waits, client, owner, repo, artifact, zipLimit)
	if err != nil {
		return err
	}
	files, err := zipEntries(what, zipped, entries)
	if err != nil {
		return err
	}
	for i, entry := range entries {
		if err := readEntry(what, files[i], entry); err != nil {
			return err
		}
	}
	return nil
}

// readEntry hands file, the zip entry of entry, to entry's Read, and reads it to its end after.
func readEntry(what string, file *zip.File, entry ArtifactEntry) error {
	opened, err := file.Open()
	if err != nil {
		return fmt.Errorf("%s: %w: open %q: %w", what, ErrArtifactShape, entry.Name, err)
	}
	defer opened.Close()
	body := &shapeReader{entry: opened, what: what, name: entry.Name}
	if err := entry.Read(body); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, body)
	return err
}

// shapeReader is a zip entry's bytes, each of its failures but its end wrapped in
// ErrArtifactShape: the zip reader fails an entry whose bytes outrun its size, or do not match
// its length or its checksum at its end.
type shapeReader struct {
	entry      io.Reader
	what, name string
}

func (s *shapeReader) Read(p []byte) (int, error) {
	n, err := s.entry.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("%s: %w: read %q: %w", s.what, ErrArtifactShape, s.name, err)
	}
	return n, err
}

// downloadArtifact is artifact's zip, GitHub's download of it within limit whose sha256 is its
// digest, and what names the artifact in a refusal, or the refusal ReadArtifactFile documents.
func downloadArtifact(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, artifact FetchedArtifact, limit int64) (what string, zipped []byte, err error) {
	what = fmt.Sprintf("artifact %d of %s/%s", artifact.ID, owner, repo)
	if artifact.Expired {
		return what, nil, fmt.Errorf("%s: %w: GitHub lists it expired", what, ErrArtifactNotFound)
	}
	if artifact.SizeInBytes > limit {
		return what, nil, fmt.Errorf("%s: %w: GitHub lists %d bytes, over %d", what, ErrArtifactTooLarge, artifact.SizeInBytes, limit)
	}
	want, ok := sha256Digest(artifact.Digest)
	if !ok {
		return what, nil, fmt.Errorf("%s: %w: GitHub names the digest %q, not sha256:<hex>", what, ErrArtifactDigestMismatch, githubapp.ShownBody(artifact.Digest))
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return what, nil, fmt.Errorf("mint installation token for %s: %w", what, err)
	}
	zipped, status, header, err := askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.ArtifactZip(asked, token, owner, repo, artifact.ID, limit)
	})
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return what, nil, fmt.Errorf("download %s: %w: %w", what, ErrArtifactTooLarge, err)
	case err != nil:
		return what, nil, fmt.Errorf("download %s (%s): %w", what, pageAttemptsNote(), err)
	case status == http.StatusGone:
		return what, nil, fmt.Errorf("download %s: %w (status %d)", what, ErrArtifactNotFound, status)
	}
	if err := checkActionsAnswer(status, header, zipped, ErrArtifactNotFound); err != nil {
		return what, nil, fmt.Errorf("download %s: %w", what, err)
	}
	if sum := sha256.Sum256(zipped); sum != want {
		return what, nil, fmt.Errorf("%s: %w: its zip's sha256 is %x, GitHub names %s", what, ErrArtifactDigestMismatch, sum, artifact.Digest)
	}
	return what, zipped, nil
}

// sha256Digest is the sum a digest of GitHub's names, `sha256:<64 hex>`, and false for any other
// digest, an empty one among them.
func sha256Digest(digest string) (sum [sha256.Size]byte, ok bool) {
	hexed, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexed) != hex.EncodedLen(sha256.Size) {
		return sum, false
	}
	_, err := hex.Decode(sum[:], []byte(hexed))
	return sum, err == nil
}

// zipFile is the file name inside zipped, what's zip, read whole within limit: the zip holds one
// entry, that regular file (zipEntry), whose bytes match its length and its checksum.
func zipFile(what string, zipped []byte, name string, limit int64) ([]byte, error) {
	file, err := zipEntry(what, zipped, name, limit)
	if err != nil {
		return nil, err
	}
	opened, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: open %q: %w", what, ErrArtifactShape, name, err)
	}
	defer opened.Close()
	content := make([]byte, file.UncompressedSize64)
	if _, err := io.ReadFull(opened, content); err != nil {
		return nil, fmt.Errorf("%s: %w: read %q: %w", what, ErrArtifactShape, name, err)
	}
	// The read past the file's last byte is where the zip reader checks the file's length and
	// checksum.
	var past [1]byte
	if n, err := opened.Read(past[:]); n != 0 || !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w: %q does not end as its zip entry says: %v", what, ErrArtifactShape, name, err)
	}
	return content, nil
}

// zipEntry is the one entry of zipped, what's zip, where it is the regular file name of at most
// limit bytes as the entry names its size: a zip of another shape is ErrArtifactShape, and a file
// past limit ErrArtifactTooLarge.
func zipEntry(what string, zipped []byte, name string, limit int64) (*zip.File, error) {
	archive, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", what, ErrArtifactShape, err)
	}
	if len(archive.File) != 1 {
		return nil, fmt.Errorf("%s: %w: its zip holds %d entries, not the one file %q", what, ErrArtifactShape, len(archive.File), name)
	}
	file := archive.File[0]
	if file.Name != name || !file.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w: its zip holds %q (%s), not the file %q", what, ErrArtifactShape, githubapp.ShownBody(file.Name), file.Mode(), name)
	}
	if file.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("%s: %w: its file %q is %d bytes, over %d", what, ErrArtifactTooLarge, name, file.UncompressedSize64, limit)
	}
	return file, nil
}

// zipEntries is the entries of zipped, what's zip, in the order of entries, where the zip holds
// exactly the regular files entries names, each of at most its Limit bytes as its zip entry names
// its size: a zip of another shape is ErrArtifactShape, and a file past its Limit
// ErrArtifactTooLarge.
func zipEntries(what string, zipped []byte, entries []ArtifactEntry) ([]*zip.File, error) {
	archive, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %w", what, ErrArtifactShape, err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name
	}
	if len(archive.File) != len(entries) {
		return nil, fmt.Errorf("%s: %w: its zip holds %d entries, not the files %q", what, ErrArtifactShape, len(archive.File), names)
	}
	files := make([]*zip.File, len(entries))
	for _, file := range archive.File {
		i := slices.Index(names, file.Name)
		if i < 0 || files[i] != nil || !file.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: %w: its zip holds %q (%s), not only the files %q, each once", what, ErrArtifactShape, githubapp.ShownBody(file.Name), file.Mode(), names)
		}
		if file.UncompressedSize64 > uint64(entries[i].Limit) {
			return nil, fmt.Errorf("%s: %w: its file %q is %d bytes, over %d", what, ErrArtifactTooLarge, file.Name, file.UncompressedSize64, entries[i].Limit)
		}
		files[i] = file
	}
	return files, nil
}

// StoredRun is a fetched run as intake, the reconcile and its backfills store it (UpsertRun), its
// GitHub conclusion mapped to the schema's (mapRunConclusionPtr).
func StoredRun(repo string, kind DeliveryRunKind, run FetchedRun) DeliveryRun {
	createdAt := run.CreatedAt
	return DeliveryRun{
		Repo: repo, RunID: run.RunID, Kind: kind, PRNumber: run.PRNumber, HeadSHA: run.HeadSHA,
		HeadCommitAt: run.HeadCommitAt, StartedAt: run.StartedAt, CreatedAt: &createdAt, CompletedAt: run.CompletedAt,
		Conclusion: mapRunConclusionPtr(run.Conclusion), URL: run.URL,
		HeadBranch: run.HeadBranch, Event: run.Event, RunAttempt: run.RunAttempt,
	}
}

func RunJobs(repo string, runID int64, fetched []FetchedJob, production Production) []DeliveryRunJob {
	jobs := make([]DeliveryRunJob, len(fetched))
	for i, job := range fetched {
		jobs[i] = DeliveryRunJob{
			Repo: repo, RunID: runID, Name: job.Name, StartedAt: job.StartedAt,
			CompletedAt: job.CompletedAt, Conclusion: mapJobConclusion(job.Conclusion),
		}
		if production.ApplyStep == nil || !slices.Contains(production.JobNames, job.Name) {
			continue
		}
		jobs[i].ApplyStep = production.ApplyStep
		for _, step := range job.Steps {
			if step.Name == *production.ApplyStep {
				jobs[i].ApplyStepConclusion = mapJobConclusion(step.Conclusion)
				break
			}
		}
	}
	return jobs
}

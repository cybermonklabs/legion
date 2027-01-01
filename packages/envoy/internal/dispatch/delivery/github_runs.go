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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// ErrRunNotFound is a 404 from GitHub reading a specific run (FetchWorkflowRun) or listing its
// jobs, one attempt's jobs or its artifacts: the run or its repository no longer exists, or no
// longer reaches this token.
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
// Conclusion carries GitHub's raw conclusion verbatim.
type FetchedRun struct {
	RunID        int64
	RunAttempt   *int
	HeadSHA      string
	HeadCommitAt time.Time
	StartedAt    time.Time
	RunStartedAt *time.Time
	CreatedAt    time.Time
	CompletedAt  *time.Time
	Conclusion   *string
	PRNumber     *int
	URL          string
	HeadBranch   *string
	Event        *string
	Path         string
	Status       string
	Repository   string
	DisplayTitle string
	Actor        string
}

// FetchedJob is one job of a FetchedRun, with its steps.
//
// CheckRunID is the id of the job's check run, read from the check_run_url GitHub gives each job
// (`…/check-runs/<id>`), and zero where that URL names none: GitHub does not document that a job's
// id is its check run's, so the check run is read from that URL alone. HeadSHA is the commit the
// job ran at. Status is GitHub's status of the job (queued, in_progress, completed, ...), empty
// where GitHub sent none. RunAttempt is the attempt of the run GitHub says the job belongs to, 0
// where it sent none.
type FetchedJob struct {
	CheckRunID  int64
	Name        string
	HeadSHA     string
	RunAttempt  int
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

const runJobsPageSize = 40

const artifactsPageSize = 100

type workflowRunsPayload struct {
	TotalCount   int               `json:"total_count"`
	WorkflowRuns []workflowRunItem `json:"workflow_runs"`
}

type workflowRunItem struct {
	ID           int64           `json:"id"`
	RunAttempt   *int            `json:"run_attempt"`
	HeadSHA      string          `json:"head_sha"`
	HTMLURL      string          `json:"html_url"`
	Status       string          `json:"status"`
	DisplayTitle string          `json:"display_title"`
	Conclusion   *string         `json:"conclusion"`
	RunStartedAt *time.Time      `json:"run_started_at"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	HeadBranch   string          `json:"head_branch"`
	Event        string          `json:"event"`
	Path         string          `json:"path"`
	Repository   *repositoryItem `json:"repository"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
	HeadCommit *struct {
		Timestamp time.Time `json:"timestamp"`
	} `json:"head_commit"`
	Actor *struct {
		Login string `json:"login"`
	} `json:"actor"`
}

type repositoryItem struct {
	FullName string `json:"full_name"`
}

func (r *repositoryItem) fullName() string {
	if r == nil {
		return ""
	}
	return r.FullName
}

func fetchedRunFromItem(item workflowRunItem) FetchedRun {
	run := FetchedRun{
		RunID:        item.ID,
		RunAttempt:   item.RunAttempt,
		HeadSHA:      item.HeadSHA,
		StartedAt:    item.CreatedAt,
		CreatedAt:    item.CreatedAt,
		Conclusion:   item.Conclusion,
		URL:          item.HTMLURL,
		HeadBranch:   nonEmpty(item.HeadBranch),
		Event:        nonEmpty(item.Event),
		Path:         item.Path,
		Status:       item.Status,
		DisplayTitle: item.DisplayTitle,
		Repository:   item.Repository.fullName(),
	}
	if item.Actor != nil {
		run.Actor = item.Actor.Login
	}
	if item.HeadCommit != nil {
		run.HeadCommitAt = item.HeadCommit.Timestamp
	} else {
		run.HeadCommitAt = item.CreatedAt
	}
	if item.RunStartedAt != nil {
		run.StartedAt = *item.RunStartedAt
		run.RunStartedAt = item.RunStartedAt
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

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ListWorkflowEventRuns answers every run of the workflow at workflowPath in owner/repo that event
// started (GitHub's event filter: merge_group, push, ...) and that was created in [since, until],
// both ends included, oldest window first and in GitHub's order within a window. It splits the
// range (walkWindowed, windows of at most githubResultCap runs), and it
// refuses a window whose pages end before the runs GitHub named for it, so a reader that judges a
// day by its runs reads every one of them or none. A range that ends before the request is made
// is a closed listing: a run created later is outside it, so no page moves under the walk. Its
// pages wait between their tries on the real clock (pageRetry): the merge bot's shadow read, its
// one caller, passes none.
func ListWorkflowEventRuns(ctx context.Context, client *githubapp.Client, owner, repo, workflowPath, event string, since, until time.Time) ([]FetchedRun, error) {
	scope := fmt.Sprintf("%s %s runs for %s/%s", workflowPath, event, owner, repo)
	windows := workflowRunsWindows(ctx, client, pageRetry(clock.Real()), owner, repo, workflowPath, event, githubResultCap, githubapp.WorkflowRunsPageSize)
	named := 0
	newFetcher := func(since, until time.Time) func() ([]FetchedRun, int, error) {
		fetch, first := windows(since, until), true
		return func() ([]FetchedRun, int, error) {
			runs, total, err := fetch()
			if first {
				named, first = total, false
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

func workflowRunsWindows(ctx context.Context, client *githubapp.Client, askPage githubapp.PageRetry, owner, repo, workflowPath, event string, maxRuns, perPage int) func(since, until time.Time) func() ([]FetchedRun, int, error) {
	return func(since, until time.Time) func() ([]FetchedRun, int, error) {
		splitAt := wholeWindowLimit(since, until, maxRuns)
		consumed := false
		return func() ([]FetchedRun, int, error) {
			if consumed {
				return nil, 0, nil
			}
			consumed = true
			var runs []FetchedRun
			total, err := client.ListWorkflowRuns(ctx, owner, repo, workflowPath, event, since, until, perPage, splitAt, askPage, func(body []byte) (int, int, error) {
				var payload workflowRunsPayload
				if err := json.Unmarshal(body, &payload); err != nil {
					return 0, 0, err
				}
				for _, item := range payload.WorkflowRuns {
					runs = append(runs, fetchedRunFromItem(item))
				}
				return len(payload.WorkflowRuns), payload.TotalCount, nil
			})
			return runs, total, err
		}
	}
}

// FetchWorkflowRun fetches one run by id via GET /repos/{owner}/{repo}/actions/runs/{run_id}, whose
// answer has the form of one element of a run list. A 404 is ErrRunNotFound and a 403 that is no rate
// limit ErrRunRefused (checkActionsAnswer). The read waits between its tries on waits.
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

func checkActionsAnswer(status int, header http.Header, body []byte, notFound error) error {
	return classifyActionsRead(githubapp.CheckResponse(status, header, body), status, notFound)
}

func classifyActionsRead(err error, status int, notFound error) error {
	if _, limited := githubapp.AsRateLimit(err); err == nil || limited {
		return err
	}
	switch status {
	case http.StatusNotFound:
		return fmt.Errorf("%w: %w", notFound, err)
	case http.StatusForbidden:
		return fmt.Errorf("%w: %w", ErrRunRefused, err)
	default:
		return err
	}
}

type jobsPayload struct {
	TotalCount int       `json:"total_count"`
	Jobs       []jobItem `json:"jobs"`
}

type jobItem struct {
	CheckRunURL string     `json:"check_run_url"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	RunAttempt  int        `json:"run_attempt"`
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

// ListWorkflowRunAttemptJobs lists every job of one attempt of a run, whichever attempt is the
// run's latest, via GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs,
// each with its check run's id and commit. A listing that ends short of the total
// GitHub names, or whose total changes between pages, is an error.
// Each page waits between its tries on waits.
func ListWorkflowRunAttemptJobs(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, runID int64, attempt int) ([]FetchedJob, error) {
	return readActionsItems(DecodeJobsPage, func(decode githubapp.ActionsPageDecode) error {
		return client.ListWorkflowRunAttemptJobs(ctx, owner, repo, runID, attempt, runJobsPageSize, pageRetry(waits), decode)
	})
}

func readActionsItems[Item any](decode func([]byte) ([]Item, int, error), list func(githubapp.ActionsPageDecode) error) ([]Item, error) {
	var items []Item
	err := list(func(body []byte) (int, int, error) {
		page, total, err := decode(body)
		if err != nil {
			return 0, 0, err
		}
		items = appendPage(items, page)
		return len(page), total, nil
	})
	if err != nil {
		var refused *githubapp.ActionsPageStatusError
		if errors.As(err, &refused) {
			err = classifyActionsRead(err, refused.Status, ErrRunNotFound)
		}
		return nil, err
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
			CheckRunID: checkRunOf(j.CheckRunURL), Name: j.Name, HeadSHA: j.HeadSHA, RunAttempt: j.RunAttempt, Status: j.Status,
			StartedAt: j.StartedAt, CompletedAt: j.CompletedAt, Conclusion: j.Conclusion, Steps: steps,
		}
	}
	return jobs, payload.TotalCount, nil
}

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
// be null). RunID is the run GitHub says made it (workflow_run.id), zero where it names none, and
// HeadSHA that run's commit (workflow_run.head_sha), empty where it names none. CreatedAt is when
// GitHub says the artifact was made, zero where it names none. ReadArtifactFile asks for the zip's
// download by the artifact's id under the client's own API base.
type FetchedArtifact struct {
	ID          int64
	Name        string
	SizeInBytes int64
	Digest      string
	Expired     bool
	RunID       int64
	HeadSHA     string
	CreatedAt   time.Time
}

type artifactsPayload struct {
	TotalCount int `json:"total_count"`
	Artifacts  []struct {
		ID          int64     `json:"id"`
		Name        string    `json:"name"`
		SizeInBytes int64     `json:"size_in_bytes"`
		Digest      string    `json:"digest"`
		Expired     bool      `json:"expired"`
		CreatedAt   time.Time `json:"created_at"`
		WorkflowRun struct {
			ID      int64  `json:"id"`
			HeadSHA string `json:"head_sha"`
		} `json:"workflow_run"`
	} `json:"artifacts"`
}

// ListWorkflowRunArtifacts lists the artifacts of one run via GET
// /repos/{owner}/{repo}/actions/runs/{run_id}/artifacts; name, where it is not
// empty, keeps the artifacts of that name alone (GitHub's name filter). An expired
// artifact is listed as GitHub lists it, with Expired set. A listing that ends short of the total
// GitHub names, or whose total changes between its pages, is an error.
// Each page waits between its tries on waits.
func ListWorkflowRunArtifacts(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, runID int64, name string) ([]FetchedArtifact, error) {
	return readActionsItems(decodeArtifactsPage, func(decode githubapp.ActionsPageDecode) error {
		return client.ListWorkflowRunArtifacts(ctx, owner, repo, runID, name, artifactsPageSize, pageRetry(waits), decode)
	})
}

func decodeArtifactsPage(body []byte) ([]FetchedArtifact, int, error) {
	var payload artifactsPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, 0, err
	}
	artifacts := make([]FetchedArtifact, len(payload.Artifacts))
	for i, a := range payload.Artifacts {
		artifacts[i] = FetchedArtifact{
			ID: a.ID, Name: a.Name, SizeInBytes: a.SizeInBytes, Digest: a.Digest, Expired: a.Expired,
			RunID: a.WorkflowRun.ID, HeadSHA: a.WorkflowRun.HeadSHA, CreatedAt: a.CreatedAt,
		}
	}
	return artifacts, payload.TotalCount, nil
}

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
	zipped, what, err := downloadArtifactZip(ctx, waits, client, owner, repo, artifact, limit)
	if err != nil {
		return nil, err
	}
	return zipFile(what, zipped, name, limit)
}

// VisitArtifactArchive downloads and verifies an archive once, then lets its reader select entries.
func VisitArtifactArchive(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, artifact FetchedArtifact, zipLimit int64, visit func(*zip.Reader) error) error {
	zipped, what, err := downloadArtifactZip(ctx, waits, client, owner, repo, artifact, zipLimit)
	if err != nil {
		return err
	}
	archive, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		return fmt.Errorf("%s: %w", what, ErrArtifactShape)
	}
	if err := visit(archive); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// VisitArtifactEntry reads one exact regular entry through its ZIP checksum.
func VisitArtifactEntry(archive *zip.Reader, name string, fileLimit int64, visit func(io.Reader) error) error {
	var entry *zip.File
	for _, file := range archive.File {
		if file.Name != name {
			continue
		}
		if entry != nil || !file.Mode().IsRegular() {
			return fmt.Errorf("%w: want exactly one regular %s", ErrArtifactShape, name)
		}
		entry = file
	}
	if entry == nil {
		return fmt.Errorf("%w: missing %s", ErrArtifactShape, name)
	}
	if entry.UncompressedSize64 > uint64(fileLimit) {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrArtifactTooLarge, name, fileLimit)
	}
	input, err := entry.Open()
	if err != nil {
		return fmt.Errorf("%w: open %s: %w", ErrArtifactShape, name, err)
	}
	defer input.Close()
	bounded := &io.LimitedReader{R: input, N: fileLimit + 1}
	if err := visit(bounded); err != nil {
		return err
	}
	var past [1]byte
	if n, err := bounded.Read(past[:]); bounded.N == 0 || n != 0 || !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %s was not read through its ZIP checksum", ErrArtifactShape, name)
	}
	return nil
}

func downloadArtifactZip(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, artifact FetchedArtifact, limit int64) ([]byte, string, error) {
	what := fmt.Sprintf("artifact %d of %s/%s", artifact.ID, owner, repo)
	if artifact.Expired {
		return nil, what, fmt.Errorf("%s: %w: GitHub lists it expired", what, ErrArtifactNotFound)
	}
	if artifact.SizeInBytes > limit {
		return nil, what, fmt.Errorf("%s: %w: GitHub lists %d bytes, over %d", what, ErrArtifactTooLarge, artifact.SizeInBytes, limit)
	}
	want, ok := sha256Digest(artifact.Digest)
	if !ok {
		return nil, what, fmt.Errorf("%s: %w: GitHub names the digest %q, not sha256:<hex>", what, ErrArtifactDigestMismatch, githubapp.ShownBody(artifact.Digest))
	}
	token, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, what, fmt.Errorf("mint installation token for %s: %w", what, err)
	}
	zipped, status, header, err := askGitHubPage(ctx, waits, func(asked context.Context) ([]byte, int, http.Header, error) {
		return client.ArtifactZip(asked, token, owner, repo, artifact.ID, limit)
	})
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		return nil, what, fmt.Errorf("download %s: %w: %w", what, ErrArtifactTooLarge, err)
	case err != nil:
		return nil, what, fmt.Errorf("download %s (%s): %w", what, pageAttemptsNote(), err)
	case status == http.StatusGone:
		return nil, what, fmt.Errorf("download %s: %w (status %d)", what, ErrArtifactNotFound, status)
	}
	if err := checkActionsAnswer(status, header, zipped, ErrArtifactNotFound); err != nil {
		return nil, what, fmt.Errorf("download %s: %w", what, err)
	}
	if sum := sha256.Sum256(zipped); sum != want {
		return nil, what, fmt.Errorf("%s: %w: its zip's sha256 is %x, GitHub names %s", what, ErrArtifactDigestMismatch, sum, artifact.Digest)
	}
	return zipped, what, nil
}

func sha256Digest(digest string) (sum [sha256.Size]byte, ok bool) {
	hexed, ok := strings.CutPrefix(digest, "sha256:")
	if !ok || len(hexed) != hex.EncodedLen(sha256.Size) {
		return sum, false
	}
	_, err := hex.Decode(sum[:], []byte(hexed))
	return sum, err == nil
}

func zipFile(what string, zipped []byte, name string, limit int64) ([]byte, error) {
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
	opened, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: open %q: %w", what, ErrArtifactShape, name, err)
	}
	defer opened.Close()
	content := make([]byte, file.UncompressedSize64)
	if _, err := io.ReadFull(opened, content); err != nil {
		return nil, fmt.Errorf("%s: %w: read %q: %w", what, ErrArtifactShape, name, err)
	}
	var past [1]byte
	if n, err := opened.Read(past[:]); n != 0 || !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w: %q does not end as its zip entry says: %v", what, ErrArtifactShape, name, err)
	}
	return content, nil
}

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

var ErrRunNotFound = errors.New("workflow run not found or gone")

var ErrRunRefused = errors.New("GitHub refused the read of the workflow run")

var (
	ErrArtifactNotFound       = errors.New("artifact not found, expired or gone")
	ErrArtifactTooLarge       = errors.New("artifact is over the bound")
	ErrArtifactDigestMismatch = errors.New("artifact bytes are not its sha256 digest")
	ErrArtifactShape          = errors.New("artifact is not a zip of the one file asked for")
)

type FetchedRun struct {
	RunID               int64
	RunAttempt          *int
	HeadSHA             string
	HeadCommitAt        time.Time
	StartedAt           time.Time
	CreatedAt           time.Time
	CompletedAt         *time.Time
	Conclusion          *string
	PRNumber            *int
	URL                 string
	HeadBranch          *string
	Event               *string
	Path                string
	Status              string
	Repository          string
	ReferencedWorkflows []ReferencedWorkflow
	DisplayTitle        string
	Actor               string
}

type ReferencedWorkflow struct {
	Path string `json:"path"`
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
}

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
	ID                  int64                `json:"id"`
	RunAttempt          *int                 `json:"run_attempt"`
	HeadSHA             string               `json:"head_sha"`
	HTMLURL             string               `json:"html_url"`
	Status              string               `json:"status"`
	DisplayTitle        string               `json:"display_title"`
	Conclusion          *string              `json:"conclusion"`
	RunStartedAt        *time.Time           `json:"run_started_at"`
	CreatedAt           time.Time            `json:"created_at"`
	UpdatedAt           time.Time            `json:"updated_at"`
	HeadBranch          string               `json:"head_branch"`
	Event               string               `json:"event"`
	Path                string               `json:"path"`
	Repository          *repositoryItem      `json:"repository"`
	ReferencedWorkflows []ReferencedWorkflow `json:"referenced_workflows"`
	PullRequests        []struct {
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
		RunID:               item.ID,
		RunAttempt:          item.RunAttempt,
		HeadSHA:             item.HeadSHA,
		StartedAt:           item.CreatedAt,
		CreatedAt:           item.CreatedAt,
		Conclusion:          item.Conclusion,
		URL:                 item.HTMLURL,
		HeadBranch:          nonEmpty(item.HeadBranch),
		Event:               nonEmpty(item.Event),
		Path:                item.Path,
		Status:              item.Status,
		DisplayTitle:        item.DisplayTitle,
		Repository:          item.Repository.fullName(),
		ReferencedWorkflows: item.ReferencedWorkflows,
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

func ListWorkflowRuns(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo, workflowPath string, since, until time.Time, maxRuns int, beforePage func() error, visit func(windowUntil time.Time, runs []FetchedRun) error) error {
	scope := fmt.Sprintf("%s workflow runs for %s/%s", workflowPath, owner, repo)
	return walkWindowed(since, until, scope, maxRuns, workflowRunsWindows(ctx, client, pageRetry(waits), beforePage, owner, repo, workflowPath, "", maxRuns), visit)
}

func ListWorkflowEventRuns(ctx context.Context, client *githubapp.Client, owner, repo, workflowPath, event string, since, until time.Time) ([]FetchedRun, error) {
	scope := fmt.Sprintf("%s %s runs for %s/%s", workflowPath, event, owner, repo)
	windows := workflowRunsWindows(ctx, client, pageRetry(clock.Real()), nil, owner, repo, workflowPath, event, githubResultCap)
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

func workflowRunsWindows(ctx context.Context, client *githubapp.Client, askPage githubapp.PageRetry, beforePage func() error, owner, repo, workflowPath, event string, maxRuns int) func(since, until time.Time) func() ([]FetchedRun, int, error) {
	return func(since, until time.Time) func() ([]FetchedRun, int, error) {
		splitAt := wholeWindowLimit(since, until, maxRuns)
		consumed := false
		return func() ([]FetchedRun, int, error) {
			if consumed {
				return nil, 0, nil
			}
			consumed = true
			var runs []FetchedRun
			total, err := client.ListWorkflowRuns(ctx, owner, repo, workflowPath, event, since, until, splitAt, beforePage, askPage, func(body []byte) (int, int, error) {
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

func ListWorkflowRunJobs(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, runID int64) ([]FetchedJob, bool, error) {
	total, oneTotal := -1, true
	decode := func(body []byte) ([]FetchedJob, int, error) {
		page, pageTotal, err := DecodeJobsPage(body)
		if err == nil {
			if total < 0 {
				total = pageTotal
			}
			oneTotal = oneTotal && pageTotal == total
		}
		return page, pageTotal, err
	}
	jobs, err := readActionsItems(decode, func(decode githubapp.ActionsPageDecode) error {
		return client.ListWorkflowRunJobs(ctx, owner, repo, runID, runJobsPageSize, pageRetry(waits), decode)
	})
	if err != nil {
		return nil, false, err
	}
	names := make(map[string]struct{}, len(jobs))
	for _, job := range jobs {
		names[job.Name] = struct{}{}
	}
	return jobs, oneTotal && len(names) >= total, nil
}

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

type FetchedArtifact struct {
	ID          int64
	Name        string
	SizeInBytes int64
	Digest      string
	Expired     bool
	RunID       int64
}

type artifactsPayload struct {
	TotalCount int `json:"total_count"`
	Artifacts  []struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		SizeInBytes int64  `json:"size_in_bytes"`
		Digest      string `json:"digest"`
		Expired     bool   `json:"expired"`
		WorkflowRun struct {
			ID int64 `json:"id"`
		} `json:"workflow_run"`
	} `json:"artifacts"`
}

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
			RunID: a.WorkflowRun.ID,
		}
	}
	return artifacts, payload.TotalCount, nil
}

const SpecReportLimit = 8 << 20

func ReadArtifactFile(ctx context.Context, waits pageClock, client *githubapp.Client, owner, repo string, artifact FetchedArtifact, name string, limit int64) ([]byte, error) {
	zipped, what, err := downloadArtifactZip(ctx, waits, client, owner, repo, artifact, limit)
	if err != nil {
		return nil, err
	}
	return zipFile(what, zipped, name, limit)
}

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

package runner

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// GitHub is what FetchNative reads a run with: the reads of Dispatch's GitHub App client
// (githubapp.Client), each under the installation token the caller passes, the shadow report's
// reading App's.
type GitHub interface {
	// ReadWithin answers GET path under the API origin, following a redirect, within limit bytes.
	ReadWithin(ctx context.Context, token, path string, limit int64) ([]byte, int, http.Header, error)
	// File is a repository file at a commit.
	File(ctx context.Context, token, owner, repo, sha, path string) ([]byte, error)
	// ArtifactZip is an Actions artifact's zip, read from the storage GitHub redirects to.
	ArtifactZip(ctx context.Context, token, owner, repo string, id, limit int64) ([]byte, int, http.Header, error)
}

const (
	// pageLimit bounds one API answer FetchNative reads: the run, a page of 100 jobs with their
	// steps, a page of 100 artifacts.
	pageLimit = 8 << 20
	// logLimit bounds ci-ok's job log, which FetchNative reads for the untouched verdict.
	logLimit = 64 << 20
	// artifactLimit bounds one artifact's zip, and each file FetchNative writes from one: the
	// bound of a leg archive that merge-bot-check staging reads. FetchNative holds one zip at a
	// time.
	artifactLimit = 1 << 30
)

var rowsArtifact = regexp.MustCompile(`^ci-rows-(test-[a-z0-9_]+)-([0-9]+)$`)

// untouchedLine is the line of ci-ok's job log that prints the untouched verdict, the env of its
// step "Judge every job of this run": `<time> UNTOUCHED: <verdict>`.
var untouchedLine = regexp.MustCompile(`(?m)^\S+ +UNTOUCHED: ?(.*?)\r?$`)

// FetchNative writes GitHub run runID of repo (owner/name), a completed run of
// .github/workflows/ci.yaml, into dir in LoadNative's layout (testdata/native/README.md): the run,
// the jobs of its own attempt, its ci.yaml at its head, the selection of its ci-targets artifact,
// each leg's bazel-bep artifact's ordinary build events and test results, each leg's ci-rows
// artifact's result rows, and the untouched verdict from ci-ok's job log where that step ran. It
// reads the newest artifact of each name. It refuses a run that has not completed, a run of
// another workflow, an expired artifact it reads, a zip whose sha256 is not the digest GitHub
// lists, and an artifact past artifactLimit.
func FetchNative(ctx context.Context, gh GitHub, token, repo string, runID int64, dir string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("repository %q is not owner/name", repo)
	}
	var run struct {
		ID         int64   `json:"id"`
		Attempt    int     `json:"run_attempt"`
		Event      string  `json:"event"`
		HeadBranch string  `json:"head_branch"`
		HeadSHA    string  `json:"head_sha"`
		Conclusion *string `json:"conclusion"`
		Status     string  `json:"status"`
		Path       string  `json:"path"`
	}
	if err := readAPI(ctx, gh, token, fmt.Sprintf("/repos/%s/actions/runs/%d", repo, runID), &run); err != nil {
		return err
	}
	if run.Status != "completed" {
		return fmt.Errorf("run %d of %s is %s, not completed", runID, repo, run.Status)
	}
	if run.Path != ".github/workflows/ci.yaml" {
		return fmt.Errorf("run %d of %s is a run of %s, not of .github/workflows/ci.yaml", runID, repo, run.Path)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "run.json"), map[string]any{
		"id": run.ID, "run_attempt": run.Attempt, "event": run.Event, "head_branch": run.HeadBranch, "head_sha": run.HeadSHA, "conclusion": run.Conclusion,
	}); err != nil {
		return err
	}
	type step struct {
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
	}
	type job struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
		Steps      []step `json:"steps"`
	}
	type keptJob struct {
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
		Steps      []step `json:"steps"`
	}
	workflowText, err := gh.File(ctx, token, owner, name, run.HeadSHA, ".github/workflows/ci.yaml")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "ci.yaml"), workflowText, 0o644); err != nil {
		return err
	}
	workflow, err := ParseWorkflow(workflowText)
	if err != nil {
		return fmt.Errorf("ci.yaml of run %d: %w", runID, err)
	}
	jobs, err := readPages[job](ctx, gh, token, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/%d/jobs", repo, runID, run.Attempt), "jobs")
	if err != nil {
		return err
	}
	var ciOk *job
	kept := make([]keptJob, len(jobs))
	for i, j := range jobs {
		if key, _ := jobKey(workflow, j.Name); key == "ci-ok" {
			ciOk = &jobs[i]
		}
		kept[i] = keptJob{Name: j.Name, Conclusion: j.Conclusion, Steps: j.Steps}
	}
	if err := writeJSON(filepath.Join(dir, "jobs.json"), kept); err != nil {
		return err
	}
	if err := fetchArtifacts(ctx, gh, token, owner, name, runID, dir); err != nil {
		return err
	}
	if ciOk == nil {
		return nil
	}
	untouched := slices.IndexFunc(ciOk.Steps, func(s step) bool { return s.Name == "Judge the failed test legs against the group's change" })
	if untouched < 0 {
		return nil
	}
	if o := conclusionOutcome(ciOk.Steps[untouched].Conclusion); o == Missing || o == NotOwed {
		return nil
	}
	log, status, _, err := gh.ReadWithin(ctx, token, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repo, ciOk.ID), logLimit)
	if err != nil {
		return fmt.Errorf("read ci-ok's log of run %d: %w", runID, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("read ci-ok's log of run %d: GitHub answered %d", runID, status)
	}
	verdicts := untouchedLine.FindAllSubmatch(log, -1)
	if len(verdicts) == 0 {
		return fmt.Errorf("ci-ok's log of run %d prints no UNTOUCHED: line, yet its untouched step ran", runID)
	}
	return os.WriteFile(filepath.Join(dir, "untouched-verdict.txt"), append(bytes.TrimSpace(verdicts[len(verdicts)-1][1]), '\n'), 0o644)
}

// fetchArtifacts writes the files LoadNative reads from the run's ci-targets, bazel-bep and
// ci-rows artifacts.
func fetchArtifacts(ctx context.Context, gh GitHub, token, owner, name string, runID int64, dir string) error {
	type artifact struct {
		ID          int64     `json:"id"`
		Name        string    `json:"name"`
		SizeInBytes int64     `json:"size_in_bytes"`
		Expired     bool      `json:"expired"`
		Digest      string    `json:"digest"`
		CreatedAt   time.Time `json:"created_at"`
	}
	listed, err := readPages[artifact](ctx, gh, token, fmt.Sprintf("/repos/%s/%s/actions/runs/%d/artifacts", owner, name, runID), "artifacts")
	if err != nil {
		return err
	}
	newest := map[string]artifact{}
	for _, a := range listed {
		if a.Name != "ci-targets" && !legArtifact.MatchString(a.Name) && !rowsArtifact.MatchString(a.Name) {
			continue
		}
		if prior, ok := newest[a.Name]; !ok || a.CreatedAt.After(prior.CreatedAt) || a.CreatedAt.Equal(prior.CreatedAt) && a.ID > prior.ID {
			newest[a.Name] = a
		}
	}
	if _, ok := newest["ci-targets"]; !ok {
		return fmt.Errorf("run %d of %s/%s has no ci-targets artifact", runID, owner, name)
	}
	for _, artifactName := range slices.Sorted(maps.Keys(newest)) {
		a := newest[artifactName]
		what := fmt.Sprintf("artifact %s (%d) of run %d", a.Name, a.ID, runID)
		if a.Expired {
			return fmt.Errorf("%s expired", what)
		}
		if a.SizeInBytes > artifactLimit {
			return fmt.Errorf("%s is %d bytes, over %d", what, a.SizeInBytes, artifactLimit)
		}
		want, ok := strings.CutPrefix(a.Digest, "sha256:")
		if !ok {
			return fmt.Errorf("%s: GitHub lists the digest %q, not sha256:<hex>", what, a.Digest)
		}
		zipped, status, _, err := gh.ArtifactZip(ctx, token, owner, name, a.ID, artifactLimit)
		if err != nil {
			return fmt.Errorf("download %s: %w", what, err)
		}
		if status != http.StatusOK {
			return fmt.Errorf("download %s: GitHub answered %d", what, status)
		}
		if sum := sha256.Sum256(zipped); hex.EncodeToString(sum[:]) != want {
			return fmt.Errorf("%s: its zip's sha256 is %x, GitHub lists %s", what, sum, a.Digest)
		}
		// A leg's artifact holds an ordinary run's files only where that run left them.
		files, optional := map[string]string{a.Name + "/rows.jsonl": filepath.Join(a.Name, "rows.jsonl")}, false
		switch {
		case a.Name == "ci-targets":
			files = map[string]string{"selection.json": filepath.Join("ci-targets", "selection.json")}
		case legArtifact.MatchString(a.Name):
			files, optional = map[string]string{
				"ordinary/bep.json":           filepath.Join(a.Name, "ordinary", "bep.json"),
				"ordinary/test-results.jsonl": filepath.Join(a.Name, "ordinary", "test-results.jsonl"),
			}, true
		}
		if err := unzipFiles(what, zipped, dir, files, optional); err != nil {
			return err
		}
	}
	return nil
}

// unzipFiles writes each entry of zipped that files names to its path under dir; each is required
// unless optional.
func unzipFiles(what string, zipped []byte, dir string, files map[string]string, optional bool) error {
	archive, err := zip.NewReader(bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	written := map[string]bool{}
	for _, f := range archive.File {
		path, ok := files[f.Name]
		if !ok {
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("%s: %s is no regular file", what, f.Name)
		}
		if err := unzipFile(what, f, filepath.Join(dir, path)); err != nil {
			return err
		}
		written[f.Name] = true
	}
	for entry := range files {
		if !written[entry] && !optional {
			return fmt.Errorf("%s holds no %s", what, entry)
		}
	}
	return nil
}

func unzipFile(what string, f *zip.File, path string) error {
	opened, err := f.Open()
	if err != nil {
		return fmt.Errorf("%s: open %s: %w", what, f.Name, err)
	}
	defer opened.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(opened, artifactLimit+1))
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("%s: read %s: %w", what, f.Name, err)
	}
	if n > artifactLimit {
		return fmt.Errorf("%s: %s is over %d bytes", what, f.Name, artifactLimit)
	}
	return nil
}

// readAPI decodes GitHub's answer to GET path.
func readAPI(ctx context.Context, gh GitHub, token, path string, v any) error {
	body, status, _, err := gh.ReadWithin(ctx, token, path, pageLimit)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("GET %s: GitHub answered %d", path, status)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	return nil
}

// readPages is every row of a listing GitHub pages 100 at a time under key, read until it holds
// the total_count GitHub names.
func readPages[T any](ctx context.Context, gh GitHub, token, path, key string) ([]T, error) {
	var all []T
	for page := 1; ; page++ {
		var answer map[string]json.RawMessage
		if err := readAPI(ctx, gh, token, fmt.Sprintf("%s?per_page=100&page=%d", path, page), &answer); err != nil {
			return nil, err
		}
		var total int
		var rows []T
		if err := json.Unmarshal(answer["total_count"], &total); err != nil {
			return nil, fmt.Errorf("GET %s page %d: total_count: %w", path, page, err)
		}
		if err := json.Unmarshal(answer[key], &rows); err != nil {
			return nil, fmt.Errorf("GET %s page %d: %s: %w", path, page, key, err)
		}
		all = append(all, rows...)
		if len(all) >= total {
			return all, nil
		}
		if len(rows) == 0 {
			return nil, fmt.Errorf("GET %s: GitHub names %d rows, and its page %d holds none after %d", path, total, page, len(all))
		}
	}
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

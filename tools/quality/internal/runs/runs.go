// Package runs reads the quality-report artifacts of a window of pull-request runs: for each pull
// request, the report.json of its newest run, which is the head a later slice would refuse or let
// merge. It stores each report it fetched and never fetches it again, since a finished run does
// not change, and it keeps 5,000 calls of the hour's GitHub API budget for the other sessions that
// share it.
package runs

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/process"
	"github.com/sjawhar/legion/tools/quality/internal/report"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/textout"
)

// Floor is the count of the hour's API calls the command leaves to other sessions: it fetches
// nothing while the last answer said this many or fewer remain.
const Floor = 5000

// parallel is the most artifact downloads at once.
const parallel = 4

// Options is one reading of a window.
type Options struct {
	Repo  string    // owner/name
	Since time.Time // the window's start
	Store string    // the directory of stored reports, one <run id>.json each
	GH    string
	Out   io.Writer
}

type listed struct {
	id, run int64
	created time.Time
}

// budget is what the last answer said of the hour's API calls.
type budget struct {
	mu        sync.Mutex
	remaining int
}

func (b *budget) spend() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.remaining >= 0 && b.remaining <= Floor {
		return false
	}
	if b.remaining > 0 {
		b.remaining-- // an answer that carries no count (a redirected download) still spent a call
	}
	return true
}

func (b *budget) read(header map[string]string) {
	if v, ok := header["x-ratelimit-remaining"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			b.mu.Lock()
			b.remaining = n
			b.mu.Unlock()
		}
	}
}

// Run lists the window's artifacts, fetches what the store lacks while the budget allows, and
// prints each tool's counts over the newest report of each pull request.
func Run(ctx context.Context, opts Options) error {
	b := &budget{remaining: -1}
	var arts []listed
	exhausted := false
	for page := 1; ; page++ {
		if !b.spend() {
			exhausted = true
			break
		}
		path := fmt.Sprintf("repos/%s/actions/artifacts?name=quality-report&per_page=100&page=%d", opts.Repo, page)
		header, body, err := call(ctx, opts.GH, path)
		if err != nil {
			return err
		}
		b.read(header)
		var answer struct {
			Artifacts []struct {
				ID          int64     `json:"id"`
				Name        string    `json:"name"`
				CreatedAt   time.Time `json:"created_at"`
				Expired     bool      `json:"expired"`
				WorkflowRun struct {
					ID int64 `json:"id"`
				} `json:"workflow_run"`
			} `json:"artifacts"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return fmt.Errorf("UNKNOWN: %s: %v", path, err)
		}
		older := false
		for _, a := range answer.Artifacts {
			if a.CreatedAt.Before(opts.Since) {
				older = true
				continue
			}
			if a.Name == "quality-report" && !a.Expired {
				arts = append(arts, listed{id: a.ID, run: a.WorkflowRun.ID, created: a.CreatedAt})
			}
		}
		if older || len(answer.Artifacts) < 100 {
			break
		}
	}
	if len(arts) == 0 {
		if exhausted {
			return fmt.Errorf("UNKNOWN: at most %d calls of the hour's API budget remain, so no artifact was listed", Floor)
		}
		return fmt.Errorf("UNKNOWN: no quality-report artifact of %s since %s", opts.Repo, opts.Since.Format("2006-01-02"))
	}
	if err := os.MkdirAll(opts.Store, 0o755); err != nil {
		return err
	}
	var fetch []listed
	storedCount := 0
	for _, a := range arts {
		if _, err := os.Stat(storePath(opts.Store, a.run)); err == nil {
			storedCount++
		} else {
			fetch = append(fetch, a)
		}
	}
	fetched, notFetched, err := download(ctx, opts, b, fetch)
	if err != nil {
		return err
	}
	newest := map[int]struct {
		run    int64
		report report.Report
	}{}
	read := 0
	for _, a := range arts {
		data, err := os.ReadFile(storePath(opts.Store, a.run))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		r, err := report.ParseJSON(data)
		if err != nil {
			return fmt.Errorf("UNKNOWN: the stored report of run %d: %v", a.run, err)
		}
		read++
		if cur, ok := newest[r.PullRequest]; !ok || a.run > cur.run {
			newest[r.PullRequest] = struct {
				run    int64
				report report.Report
			}{a.run, r}
		}
	}
	if read == 0 {
		return fmt.Errorf("UNKNOWN: no report of the window was read (fetched %d, stored %d, not fetched %d)", fetched, storedCount, notFetched)
	}
	prs := slices.Sorted(func(yield func(int) bool) {
		for pr := range newest {
			if !yield(pr) {
				return
			}
		}
	})
	p := textout.Printer{W: opts.Out}
	for _, tool := range census.ToolNames {
		var selected, partialPRs, failedPRs, skippedPRs []string
		var newCount, fixedCount int
		var times []time.Duration
		for _, pr := range prs {
			for _, row := range newest[pr].report.Rows {
				if row.Tool != tool {
					continue
				}
				switch row.Status {
				// A PARTIAL row ran and read some of the change: it counts with ran.
				case run.StatusRan, run.StatusPartial, run.StatusFailed:
					selected = append(selected, prLabel(pr))
					times = append(times, row.Elapsed)
					newCount += len(row.Delta.New)
					fixedCount += len(row.Delta.Fixed)
					switch row.Status {
					case run.StatusPartial:
						partialPRs = append(partialPRs, prLabel(pr))
					case run.StatusFailed:
						failedPRs = append(failedPRs, prLabel(pr))
					}
				case run.StatusSkipped:
					skippedPRs = append(skippedPRs, prLabel(pr))
				}
			}
		}
		median, largest := spread(times)
		p.Printf("%s: selected in %d pull requests%s, PARTIAL in %d%s, FAILED in %d%s, skipped in %d%s, new %d, fixed %d, time median %s largest %s\n",
			tool, len(selected), names(selected), len(partialPRs), names(partialPRs), len(failedPRs), names(failedPRs), len(skippedPRs), names(skippedPRs),
			newCount, fixedCount, median, largest)
	}
	p.Printf("fetched %d, stored %d, not fetched %d\n", fetched, storedCount, notFetched)
	if p.Err != nil {
		return fmt.Errorf("write runs: %w", p.Err)
	}
	return nil
}

// download fetches each artifact of fetch into the store, at most parallel at once, and stops
// fetching once the budget's floor is reached.
func download(ctx context.Context, opts Options, b *budget, fetch []listed) (fetched, notFetched int, err error) {
	var (
		mu    sync.Mutex
		errs  []error
		wg    sync.WaitGroup
		slots = make(chan struct{}, parallel)
	)
	for _, a := range fetch {
		if !b.spend() {
			mu.Lock()
			notFetched++
			mu.Unlock()
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			err := fetchOne(ctx, opts, b, a)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err)
				return
			}
			fetched++
		}()
	}
	wg.Wait()
	return fetched, notFetched, errors.Join(errs...)
}

func fetchOne(ctx context.Context, opts Options, b *budget, a listed) error {
	path := fmt.Sprintf("repos/%s/actions/artifacts/%d/zip", opts.Repo, a.id)
	header, body, err := call(ctx, opts.GH, path)
	if err != nil {
		return err
	}
	b.read(header)
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return fmt.Errorf("UNKNOWN: %s is not a zip: %v", path, err)
	}
	for _, f := range zr.File {
		if f.Name != "report.json" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		if closeErr := rc.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		tmp := storePath(opts.Store, a.run) + ".partial"
		if err := os.WriteFile(tmp, data, 0o644); err != nil {
			return err
		}
		return os.Rename(tmp, storePath(opts.Store, a.run))
	}
	return fmt.Errorf("UNKNOWN: %s holds no report.json", path)
}

// call runs `gh api -i path` and returns the answer's headers (lower-cased keys) and body. An
// answer of 400 or more is an UNKNOWN error naming its status, whatever its body: a refusal is
// never read as an empty list.
// Cancellation, cleanup and I/O errors take precedence over any partial response.
func call(ctx context.Context, gh, path string) (map[string]string, []byte, error) {
	cmd := process.CommandContext(ctx, gh, "api", "-i", path)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		// gh uses ordinary nonzero exits for HTTP refusals, whose status is read below.
		exitErr, ok := runErr.(*exec.ExitError)
		if ctx.Err() != nil || !ok || exitErr.ExitCode() < 0 {
			return nil, nil, fmt.Errorf("UNKNOWN: gh api %s: %w: %s", path, runErr, strings.TrimSpace(stderr.String()))
		}
	}
	r := bufio.NewReader(&stdout)
	statusLine, err := r.ReadString('\n')
	if err != nil {
		if runErr != nil {
			err = runErr
		}
		return nil, nil, fmt.Errorf("UNKNOWN: gh api %s printed no status line: %w: %s", path, err, strings.TrimSpace(stderr.String()))
	}
	fields := strings.Fields(statusLine)
	status := 0
	if len(fields) >= 2 {
		status, _ = strconv.Atoi(fields[1])
	}
	header := map[string]string{}
	for {
		line, err := r.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line == "" || err != nil {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			header[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	body, _ := io.ReadAll(r)
	if status == 0 || status >= 400 {
		return nil, nil, fmt.Errorf("UNKNOWN: %d %s", status, path)
	}
	if runErr != nil {
		return nil, nil, fmt.Errorf("UNKNOWN: gh api %s: %w: %s", path, runErr, strings.TrimSpace(stderr.String()))
	}
	return header, body, nil
}

func storePath(store string, run int64) string {
	return filepath.Join(store, strconv.FormatInt(run, 10)+".json")
}

func prLabel(pr int) string {
	if pr == 0 {
		return "#?"
	}
	return "#" + strconv.Itoa(pr)
}

func names(prs []string) string {
	if len(prs) == 0 {
		return ""
	}
	return " (" + strings.Join(prs, ", ") + ")"
}

func spread(times []time.Duration) (median, largest time.Duration) {
	if len(times) == 0 {
		return 0, 0
	}
	sorted := slices.Clone(times)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[len(sorted)/2], sorted[len(sorted)-1]
}

// Package busy reads the timing of the job that runs the quality report: how long it waited for
// its runner, which sheds the report's whole-tree tools when the shared runner pool is full, and
// when it started, which bounds the report inside the job's own limit.
package busy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Query names one job attempt's run and the runner the job holds.
type Query struct {
	API, Token, Repo, RunID, Attempt, Runner string
}

// FromEnv reads the Query of the running GitHub Actions job: GITHUB_API_URL (api.github.com when
// unset), GH_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT and RUNNER_NAME. It
// reports false when any of the last five is unset, as it is off CI.
func FromEnv(getenv func(string) string) (Query, bool) {
	q := Query{
		API:     getenv("GITHUB_API_URL"),
		Token:   getenv("GH_TOKEN"),
		Repo:    getenv("GITHUB_REPOSITORY"),
		RunID:   getenv("GITHUB_RUN_ID"),
		Attempt: getenv("GITHUB_RUN_ATTEMPT"),
		Runner:  getenv("RUNNER_NAME"),
	}
	if q.API == "" {
		q.API = "https://api.github.com"
	}
	ok := q.Token != "" && q.Repo != "" && q.RunID != "" && q.Attempt != "" && q.Runner != ""
	return q, ok
}

// maxPages bounds the pages of jobs Read reads: a run of ci.yaml has fewer than 300 jobs.
const maxPages = 10

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// Job is when the running job was queued and when a runner took it.
type Job struct {
	Created, Started time.Time
}

// Wait is how long the job waited for its runner.
func (j Job) Wait() time.Duration { return j.Started.Sub(j.Created) }

// Read returns the times of the job of the run attempt whose runner_name is q.Runner, read from
// GET /repos/{repo}/actions/runs/{id}/attempts/{n}/jobs, page by page.
func Read(ctx context.Context, client *http.Client, q Query) (Job, error) {
	url := fmt.Sprintf("%s/repos/%s/actions/runs/%s/attempts/%s/jobs?per_page=100", q.API, q.Repo, q.RunID, q.Attempt)
	for page := 0; url != "" && page < maxPages; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return Job{}, err
		}
		req.Header.Set("Authorization", "Bearer "+q.Token)
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			return Job{}, err
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if closeErr := resp.Body.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return Job{}, err
		}
		if resp.StatusCode != http.StatusOK {
			return Job{}, fmt.Errorf("GET %s: %s", url, resp.Status)
		}
		var answer struct {
			Jobs []struct {
				RunnerName string    `json:"runner_name"`
				CreatedAt  time.Time `json:"created_at"`
				StartedAt  time.Time `json:"started_at"`
			} `json:"jobs"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return Job{}, fmt.Errorf("GET %s: %v", url, err)
		}
		for _, j := range answer.Jobs {
			if j.RunnerName == q.Runner {
				return Job{Created: j.CreatedAt, Started: j.StartedAt}, nil
			}
		}
		url = ""
		if m := nextLink.FindStringSubmatch(resp.Header.Get("Link")); m != nil {
			url = m[1]
		}
	}
	return Job{}, fmt.Errorf("no job of run %s attempt %s ran on runner %q", q.RunID, q.Attempt, q.Runner)
}

// clockTicks is USER_HZ, the clock ticks of a second that /proc/<pid>/stat counts a start in: 100
// on every Linux architecture GitHub's runners use.
const clockTicks = 100

// WorkerStart is when this job started: the start of the Runner.Worker process among the parents
// of the process pid, read from the /proc tree at proc (the start in clock ticks since boot, plus
// the boot time), as .github/scripts/gh-read.sh's _gh_read_deadline reads it. The report reads it
// when the job's record cannot be read, so the job's time left is still known.
func WorkerStart(proc string, pid int) (time.Time, error) {
	for pid > 1 {
		fields, comm, err := statAfterComm(proc, pid)
		if err != nil {
			return time.Time{}, err
		}
		if comm == "Runner.Worker" {
			if len(fields) < 20 {
				return time.Time{}, fmt.Errorf("%s/%d/stat holds %d fields after its comm, not the start's 20th", proc, pid, len(fields))
			}
			ticks, err := strconv.ParseInt(fields[19], 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("%s/%d/stat: the start %q: %v", proc, pid, fields[19], err)
			}
			boot, err := bootTime(proc)
			if err != nil {
				return time.Time{}, err
			}
			return time.Unix(boot+ticks/clockTicks, (ticks%clockTicks)*int64(time.Second/clockTicks)), nil
		}
		if len(fields) < 2 {
			return time.Time{}, fmt.Errorf("%s/%d/stat names no parent", proc, pid)
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			return time.Time{}, fmt.Errorf("%s/%d/stat: the parent %q: %v", proc, pid, fields[1], err)
		}
		pid = parent
	}
	return time.Time{}, errors.New("no Runner.Worker process is among this process's parents")
}

// statAfterComm reads /proc/<pid>/stat: `<pid> (<comm>) <state> <ppid> ...`. The comm can hold
// spaces and parentheses, so the fields are those after its last ")".
func statAfterComm(proc string, pid int) (fields []string, comm string, err error) {
	data, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil, "", err
	}
	line := strings.TrimSpace(string(data))
	open, end := strings.IndexByte(line, '('), strings.LastIndexByte(line, ')')
	if open < 0 || end < open {
		return nil, "", fmt.Errorf("%s/%d/stat holds no (comm): %q", proc, pid, line)
	}
	return strings.Fields(line[end+1:]), line[open+1 : end], nil
}

// bootTime is the btime line of /proc/stat: the boot's Unix time.
func bootTime(proc string) (int64, error) {
	data, err := os.ReadFile(filepath.Join(proc, "stat"))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			return strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		}
	}
	return 0, fmt.Errorf("%s/stat holds no btime line", proc)
}

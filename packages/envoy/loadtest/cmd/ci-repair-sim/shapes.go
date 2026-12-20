package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

// busiestHour is ci-busiest-hour.json: the CI of the busiest hour, 2026-12-18T20Z, read from
// BigQuery's ci_job_times, with its queries and the time each was read (its about member).
//
//go:embed ci-busiest-hour.json
var busiestHour []byte

// Shapes is ci-busiest-hour.json as the simulator reads it.
type Shapes struct {
	Source       string            `json:"source"`
	Hour         string            `json:"hour"`
	ReadAt       map[string]string `json:"read_at"`
	Queries      map[string]string `json:"queries"`
	Daily        []DailyCount      `json:"daily"`
	PullRequests PullRequestCount  `json:"pull_requests"`
	Heads        []HeadShape       `json:"heads"`
}

// DailyCount is one day of ci_job_times: its jobs, run attempts, heads and pull requests.
type DailyCount struct {
	Day      string `json:"day"`
	Jobs     int    `json:"jobs"`
	Attempts int    `json:"attempts"`
	Heads    int    `json:"heads"`
	PRs      int    `json:"prs"`
}

// PullRequestCount is the pull requests ci_job_times saw over its days and their heads, and those
// whose last run was in the last two days of the read: what the run estimates the askable heads
// from (seed.go, askableEstimate).
type PullRequestCount struct {
	PRs           int    `json:"prs"`
	Heads         int    `json:"heads"`
	RecentPRs     int    `json:"recent_prs"`
	RecentPRHeads int    `json:"recent_pr_heads"`
	FirstLastDay  string `json:"first_last_day"`
}

// HeadShape is one head of the busiest hour: its kind and its attempt-1 runs.
type HeadShape struct {
	Kind    string     `json:"kind"`
	PushToo bool       `json:"push_too"`
	Runs    []RunShape `json:"runs"`
}

// RunShape is one run of a head: its creation in seconds after the head's first run, its event,
// whether its branch is the default one, and its jobs.
type RunShape struct {
	At      int64      `json:"at"`
	Event   string     `json:"event"`
	Default bool       `json:"default"`
	Jobs    []JobShape `json:"jobs"`
}

// JobShape is one job: created after its run, queued before it started, its duration, all in
// seconds, and its conclusion. It is read from the file's [o, q, d, conclusion] arrays.
type JobShape struct {
	Offset, Queue, Duration int64
	Conclusion              string
}

// UnmarshalJSON reads a job's [created, queued, duration, conclusion] array.
func (j *JobShape) UnmarshalJSON(b []byte) error {
	var fields []json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	if len(fields) != 4 {
		return fmt.Errorf("a job holds %d fields, want 4", len(fields))
	}
	for i, into := range []*int64{&j.Offset, &j.Queue, &j.Duration} {
		if err := json.Unmarshal(fields[i], into); err != nil {
			return err
		}
	}
	return json.Unmarshal(fields[3], &j.Conclusion)
}

// loadShapes reads the embedded busiest hour, and refuses one with no head or a run with no job.
func loadShapes() (*Shapes, error) {
	var s Shapes
	if err := json.Unmarshal(busiestHour, &s); err != nil {
		return nil, fmt.Errorf("ci-busiest-hour.json: %w", err)
	}
	if len(s.Heads) == 0 {
		return nil, fmt.Errorf("ci-busiest-hour.json holds no head")
	}
	for i, h := range s.Heads {
		if len(h.Runs) == 0 {
			return nil, fmt.Errorf("ci-busiest-hour.json: head %d holds no run", i)
		}
		for _, r := range h.Runs {
			if len(r.Jobs) == 0 {
				return nil, fmt.Errorf("ci-busiest-hour.json: head %d holds a run with no job", i)
			}
		}
	}
	return &s, nil
}

// runs is the number of attempt-1 runs of the hour, and jobs the number of their jobs.
func (s *Shapes) runsAndJobs() (runs, jobs int) {
	for _, h := range s.Heads {
		runs += len(h.Runs)
		for _, r := range h.Runs {
			jobs += len(r.Jobs)
		}
	}
	return runs, jobs
}

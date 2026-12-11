package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

// eventFields is ci.yaml's event-fields.json: the event, commit, pull request and dispatch
// inputs a run selected its suites by. The ref is read but not retained: a branch name can hold a
// private identifier.
type eventFields struct {
	EventName   string          `json:"event_name"`
	SHA         string          `json:"sha"`
	MergeGroup  json.RawMessage `json:"merge_group"`
	PullRequest *struct {
		Number  *int64   `json:"number"`
		Draft   bool     `json:"draft"`
		BaseSHA *string  `json:"base_sha"`
		Labels  []string `json:"labels"`
	} `json:"pull_request"`
	SelectsAsPullRequest bool                       `json:"selects_as_pull_request"`
	Inputs               map[string]json.RawMessage `json:"inputs"`
	ref                  string
}

type checkoutRecord struct {
	JobID   int64    `json:"job_id"`
	Job     string   `json:"job"`
	Commits []string `json:"commits"`
	Trees   []string `json:"trees"`
}

type measurementRecord struct {
	Parents []string `json:"parents"`
	Changed []string `json:"changed"`
}

// runRecord is one run attempt joined to the commit it claims, its event and selection, the
// checkout of each counted job, its jobs and the executed reports it supplied.
type runRecord struct {
	RunID       int64              `json:"run_id"`
	Attempt     int                `json:"attempt"`
	Side        string             `json:"side"`
	Commit      string             `json:"commit"`
	Tree        string             `json:"tree,omitempty"`
	Path        string             `json:"path,omitempty"`
	Event       string             `json:"event"`
	CreatedAt   *time.Time         `json:"created_at,omitempty"`
	Selection   *eventFields       `json:"selection,omitempty"`
	Checkouts   []checkoutRecord   `json:"checkouts"`
	Jobs        []jobObservation   `json:"jobs,omitempty"`
	Reports     []string           `json:"reports"`
	Measurement *measurementRecord `json:"measurement,omitempty"`
	Problems    []string           `json:"problems"`
}

// checkoutCommits reads the commits actions/checkout printed in a job log: the line after each
// `[command]<git> log -1 --format=%H`, which checkout runs with no shell.
func checkoutCommits(name string) ([]string, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var commits []string
	expect := false
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		line = strings.TrimPrefix(line, "\ufeff")
		if stamp, rest, ok := strings.Cut(line, " "); ok {
			if _, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
				line = rest
			}
		}
		if expect {
			expect = false
			if !commitPattern.MatchString(line) {
				return nil, fmt.Errorf("checkout printed %q, not a commit", line)
			}
			commits = append(commits, line)
			continue
		}
		if strings.HasPrefix(line, "[command]") && strings.HasSuffix(line, " log -1 --format=%H") {
			expect = true
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if expect {
		return nil, fmt.Errorf("job log ends before the checkout's commit")
	}
	return commits, nil
}

func readEventFields(name string) (*eventFields, error) {
	content, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var fields eventFields
	var ref struct {
		Ref string `json:"ref"`
	}
	if err := errors.Join(json.Unmarshal(content, &fields), json.Unmarshal(content, &ref)); err != nil {
		return nil, fmt.Errorf("event-fields.json: %w", err)
	}
	fields.ref = ref.Ref
	if fields.EventName == "" || !commitPattern.MatchString(fields.SHA) {
		return nil, fmt.Errorf("event-fields.json has no event name or commit")
	}
	return &fields, nil
}

func (f *eventFields) input(name string) string {
	return strings.Trim(string(f.Inputs[name]), `"`)
}

// everyJob is ci.yaml's own every-job rule for a dispatch that runs no job alone: the every-job
// input, or a dispatch of main or of a ref that is not a branch.
func (f *eventFields) everyJob() bool {
	if f.EventName != "workflow_dispatch" || f.input("two-builds-previous") != "" || f.input("formal-models-deep") == "true" {
		return false
	}
	return f.input("every-job") == "true" || f.ref == "refs/heads/main" || !strings.HasPrefix(f.ref, "refs/heads/")
}

// runsRecorded joins each bound run attempt to the commit it claims and checks its route: a head
// run is a pull request run or a dispatch of the exact head, a base run a dispatch of the exact
// base or of the bound measurement commit whose sole parent is the base, never a merge group,
// push, schedule or every-job run. Each counted job checked out the tree of the run's commit.
func runsRecorded(ctx context.Context, m *proofManifest, files *sourceFiles, reports []preparedReport, src *sourceRepo) ([]runRecord, error) {
	var keys []runKey
	byRun := make(map[runKey]*runRecord)
	for _, s := range m.Sources {
		key := runKey{s.RunID, s.Attempt}
		r := byRun[key]
		if r == nil {
			r = &runRecord{RunID: s.RunID, Attempt: s.Attempt, Commit: s.HeadSHA, Checkouts: []checkoutRecord{}, Reports: []string{}, Problems: []string{}}
			byRun[key] = r
			keys = append(keys, key)
		}
		if r.Commit != s.HeadSHA {
			return nil, fmt.Errorf("run %d attempt %d sources declare two head commits", s.RunID, s.Attempt)
		}
	}
	for _, key := range keys {
		r := byRun[key]
		switch r.Commit {
		case m.HeadSHA:
			r.Side = "head"
		case m.BaseSHA:
			r.Side = "base"
		case m.Binding.MeasurementCommit:
			r.Side = "measurement"
		default:
			r.Side = "none"
			r.Problems = append(r.Problems, "its commit is neither head_sha, base_sha nor the bound measurement commit")
		}
		commit, err := src.commit(ctx, r.Commit)
		if err != nil {
			return nil, err
		}
		r.Tree = commit.Tree
		if live, ok := files.runs[key]; ok {
			r.Path, r.Event, r.CreatedAt, r.Jobs = live.Path, live.Event, new(live.CreatedAt), files.jobs[key]
			if live.Path != gh.CIWorkflow {
				r.Problems = append(r.Problems, "it is a run of "+live.Path+", not "+gh.CIWorkflow)
			}
		}
	}
	// Event fields: exactly one bound event-fields artifact for each run attempt.
	for _, s := range m.Sources {
		if s.Artifact == nil || s.Artifact.Name != "event-fields" {
			continue
		}
		r := byRun[runKey{s.RunID, s.Attempt}]
		if r.Selection != nil {
			return nil, fmt.Errorf("run %d attempt %d binds two event-fields artifacts", s.RunID, s.Attempt)
		}
		name, err := files.get(inputRef{s.Key, "event-fields.json"})
		if err != nil {
			return nil, fmt.Errorf("event-fields source %s: %w", s.Key, err)
		}
		if r.Selection, err = readEventFields(name); err != nil {
			return nil, fmt.Errorf("event-fields source %s: %w", s.Key, err)
		}
	}
	// Checkouts: each bound job log is a counted job's.
	for _, s := range m.Sources {
		if s.Log == nil {
			continue
		}
		r := byRun[runKey{s.RunID, s.Attempt}]
		name, err := files.get(inputRef{Source: s.Key})
		if err != nil {
			return nil, err
		}
		commits, err := checkoutCommits(name)
		if err != nil {
			return nil, fmt.Errorf("job log %s: %w", s.Key, err)
		}
		c := checkoutRecord{JobID: s.JobID, Job: s.JobName, Commits: commits, Trees: []string{}}
		if len(commits) == 0 {
			r.Problems = append(r.Problems, fmt.Sprintf("job %d printed no checkout commit", s.JobID))
		}
		for _, commit := range commits {
			info, err := src.commit(ctx, commit)
			if err != nil {
				return nil, err
			}
			c.Trees = append(c.Trees, info.Tree)
			if info.Tree != r.Tree {
				r.Problems = append(r.Problems, fmt.Sprintf("job %d checked out %s, whose tree is not the tree of %s", s.JobID, commit, r.Commit))
			}
		}
		r.Checkouts = append(r.Checkouts, c)
	}
	for _, p := range reports {
		r := byRun[runKey{p.source.RunID, p.source.Attempt}]
		r.Reports = append(r.Reports, p.input.Name)
		if !slices.ContainsFunc(r.Checkouts, func(c checkoutRecord) bool { return c.JobID == p.source.JobID }) {
			r.Problems = append(r.Problems, fmt.Sprintf("report %s's job %d has no bound job log for its checkout", p.input.Name, p.source.JobID))
		}
	}
	for _, key := range keys {
		r := byRun[key]
		if len(r.Checkouts) == 0 {
			r.Problems = append(r.Problems, "no counted job's log shows its checkout")
		}
		sel := r.Selection
		if sel == nil {
			r.Problems = append(r.Problems, "no bound event-fields artifact proves its selection")
			continue
		}
		if r.Event == "" {
			r.Event = sel.EventName
		} else if r.Event != sel.EventName {
			r.Problems = append(r.Problems, fmt.Sprintf("event-fields names event %s, the run is %s", sel.EventName, r.Event))
		}
		if len(sel.MergeGroup) != 0 && string(sel.MergeGroup) != "null" {
			r.Problems = append(r.Problems, "it is a merge-group run")
		}
		if sel.everyJob() {
			r.Problems = append(r.Problems, "it is an every-job dispatch")
		}
		switch {
		case r.Event == "workflow_dispatch":
			if sel.SHA != r.Commit {
				r.Problems = append(r.Problems, "its event-fields commit is not the run's commit")
			}
			if sel.PullRequest != nil && sel.PullRequest.Number != nil {
				r.Problems = append(r.Problems, "a dispatch that names a pull request")
			}
		case r.Event == "pull_request" && r.Side == "head":
			if sel.PullRequest == nil || sel.PullRequest.Number == nil {
				r.Problems = append(r.Problems, "a pull request run whose event-fields names no pull request")
			}
			info, err := src.commit(ctx, sel.SHA)
			if err != nil {
				return nil, err
			}
			if info.Tree != r.Tree {
				r.Problems = append(r.Problems, "its pull request commit's tree is not the head's tree")
			}
		default:
			r.Problems = append(r.Problems, fmt.Sprintf("a %s run supplies no %s evidence", r.Event, r.Side))
		}
		if r.Side == "measurement" {
			if m.Binding.OriginalBaseSHA != m.BaseSHA || m.Binding.SoleParentSHA != m.BaseSHA {
				r.Problems = append(r.Problems, "the measurement binding does not name base_sha as original base and sole parent")
			}
			info, err := src.commit(ctx, r.Commit)
			if err != nil {
				return nil, err
			}
			changed, err := src.changed(ctx, m.BaseSHA, r.Commit)
			if err != nil {
				return nil, err
			}
			r.Measurement = &measurementRecord{Parents: info.Parents, Changed: changed}
			if len(info.Parents) != 1 || info.Parents[0] != m.BaseSHA {
				r.Problems = append(r.Problems, fmt.Sprintf("measurement commit has parents %v, not the sole parent base_sha", info.Parents))
			}
		}
	}
	var records []runRecord
	for _, key := range keys {
		records = append(records, *byRun[key])
	}
	return records, nil
}

func runRunsRecorded(ctx context.Context, m *proofManifest, files *sourceFiles, reports []preparedReport, src *sourceRepo, output string, record *invocation) (int, error) {
	runs, err := runsRecorded(ctx, m, files, reports, src)
	if err != nil {
		return -1, err
	}
	var lines []string
	failed := 0
	for _, r := range runs {
		line := fmt.Sprintf("RUN %d/%d side=%s event=%s commit=%s checkouts=%d reports=%d", r.RunID, r.Attempt, r.Side, r.Event, r.Commit, len(r.Checkouts), len(r.Reports))
		if len(r.Problems) == 0 {
			lines = append(lines, line+" ok")
			continue
		}
		failed++
		lines = append(lines, line+" FAIL: "+strings.Join(r.Problems, "; "))
	}
	lines = append(lines, fmt.Sprintf("RUNS-RECORDED runs=%d failed=%d", len(runs), failed))
	model := struct {
		BaseSHA string      `json:"base_sha"`
		HeadSHA string      `json:"head_sha"`
		Runs    []runRecord `json:"runs"`
	}{m.BaseSHA, m.HeadSHA, runs}
	return writeModel(output, "runs-model", "runs.json", model, lines, failed, record)
}

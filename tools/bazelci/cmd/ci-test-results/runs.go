package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
	"gopkg.in/yaml.v3"
)

// eventFields is ci.yaml's event-fields.json, which the targets job writes on each pull-request
// run and each dispatch: the event, the commit the run checked out (GITHUB_SHA, a pull request's
// merge commit), the pull request's number and the dispatch inputs. The ref is read but not
// retained: a branch name can hold a private identifier.
type eventFields struct {
	EventName   string                     `json:"event_name"`
	SHA         string                     `json:"sha"`
	PullRequest *pullRequestFields         `json:"pull_request"`
	Inputs      map[string]json.RawMessage `json:"inputs"`
	ref         string
}

type pullRequestFields struct {
	Number *int64 `json:"number"`
}

// appliedSelection is the selection a run's targets job applied, ci-targets/selection.json
// (.github/scripts/ci-targets/targets.py): the route .github/scripts/ci-route.sh gave the run and
// the test jobs that route started, with the run, attempt and commit (GITHUB_SHA) it was written
// in.
type appliedSelection struct {
	RunID   json.Number `json:"run_id"`
	Attempt json.Number `json:"run_attempt"`
	HeadSHA string      `json:"head_sha"`
	Route   string      `json:"route"`
	Started []string    `json:"started"`
}

type checkoutRecord struct {
	JobID   int64    `json:"job_id"`
	Job     string   `json:"job"`
	Commits []string `json:"commits"`
	Trees   []string `json:"trees"`
}

type measurementRecord struct {
	Parents []string          `json:"parents"`
	Files   []measurementFile `json:"files"`
}

// candidateRecord is the pull request the runs are proof for: its current head and the merge base
// of that head with its base branch, as GitHub (or, in a diagnostic, the local repository) gives
// them.
type candidateRecord struct {
	PullRequest int64    `json:"pull_request"`
	BaseRef     string   `json:"base_ref"`
	Head        string   `json:"head"`
	MergeBase   string   `json:"merge_base"`
	Problems    []string `json:"problems"`
}

// runRecord is one run attempt joined to the commit it claims, its event and selection, the
// checkout of each counted job, its jobs and the executed reports it supplied.
type runRecord struct {
	RunID      int64             `json:"run_id"`
	Attempt    int               `json:"attempt"`
	Side       string            `json:"side"`
	Commit     string            `json:"commit"`
	Tree       string            `json:"tree,omitempty"`
	Path       string            `json:"path,omitempty"`
	Event      string            `json:"event"`
	Conclusion string            `json:"conclusion,omitempty"`
	CreatedAt  *time.Time        `json:"created_at,omitempty"`
	Selection  *eventFields      `json:"selection,omitempty"`
	Applied    *appliedSelection `json:"applied_selection,omitempty"`
	// InputsCommit is the run's creation commit, whose ci.yaml declares its inputs' defaults.
	InputsCommit string             `json:"inputs_commit,omitempty"`
	Inputs       map[string]string  `json:"effective_inputs,omitempty"`
	Suites       []string           `json:"suites"`
	Checkouts    []checkoutRecord   `json:"checkouts"`
	Jobs         []jobObservation   `json:"jobs,omitempty"`
	Reports      []string           `json:"reports"`
	Measurement  *measurementRecord `json:"measurement,omitempty"`
	Problems     []string           `json:"problems"`
	reports      []preparedReport
}

// scanLog calls each with every line of a job log, without the runner's timestamp and byte-order
// mark, until each returns an error.
func scanLog(name string, each func(line string) error) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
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
		if err := each(line); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// checkoutCommits reads the commits actions/checkout printed in a job log: the line after each
// `[command]<git> log -1 --format=%H`, which checkout runs with no shell.
func checkoutCommits(name string) ([]string, error) {
	var commits []string
	expect := false
	err := scanLog(name, func(line string) error {
		if expect {
			expect = false
			if !commitPattern.MatchString(line) {
				return fmt.Errorf("checkout printed %q, not a commit", line)
			}
			commits = append(commits, line)
			return nil
		}
		if strings.HasPrefix(line, "[command]") && strings.HasSuffix(line, " log -1 --format=%H") {
			expect = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if expect {
		return nil, fmt.Errorf("job log ends before the checkout's commit")
	}
	return commits, nil
}

// usesLine is the line a job log of a reusable workflow's job opens with:
// `Uses: <owner>/<repo>/<workflow path>@<ref> (<commit>)`.
var usesLine = regexp.MustCompile(`^Uses: ([^/ ]+/[^/ ]+)/([^@ ]+)@\S+ \([0-9a-f]{40}\)$`)

// producingStep names the step of a job log that printed a native report's declared command, as
// <workflow path>:<job>:<step>. The workflow path is the log's Uses: line. The step is the display
// name of its `##[start-action display=...]` line where it runs inside a composite action, else the
// log's `Run <first script line>` header of the step, the only name a job log gives a run step.
// Only the header group of a step, where the runner prints its script, is read, and exactly one
// step must print the command.
func producingStep(name, job string, command []string) (string, error) {
	want := strings.Join(command, " ")
	var workflow, step, found string
	composite, header, matched, steps := false, false, false, 0
	err := scanLog(name, func(line string) error {
		switch {
		case workflow == "" && strings.HasPrefix(line, "Uses: "):
			m := usesLine.FindStringSubmatch(line)
			if m == nil || m[1] != proofRepository {
				return fmt.Errorf("job log's Uses: line names no workflow of %s", proofRepository)
			}
			workflow = m[2]
		case strings.HasPrefix(line, "##[start-action display="):
			step, _, _ = strings.Cut(strings.TrimPrefix(line, "##[start-action display="), ";id=")
			composite = true
		case strings.HasPrefix(line, "##[end-action "):
			composite = false
		case strings.HasPrefix(line, "##[group]Run "):
			if !composite {
				step = strings.TrimPrefix(line, "##[group]")
			}
			header, matched = true, false
		case strings.HasPrefix(line, "##[endgroup]"):
			header = false
		case header && !matched && strings.Contains(line, want):
			matched, found = true, step
			steps++
		}
		return nil
	})
	switch {
	case err != nil:
		return "", err
	case workflow == "":
		return "", fmt.Errorf("job log has no Uses: line naming its workflow")
	case steps != 1:
		return "", fmt.Errorf("%d steps of the job log print %q, not one", steps, want)
	}
	return workflow + ":" + job + ":" + found, nil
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

func readAppliedSelection(name string) (*appliedSelection, error) {
	content, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var s appliedSelection
	if err := json.Unmarshal(content, &s); err != nil {
		return nil, fmt.Errorf("selection.json: %w", err)
	}
	if !positiveInteger(s.RunID) || !positiveInteger(s.Attempt) || !commitPattern.MatchString(s.HeadSHA) || s.Route == "" || s.Started == nil {
		return nil, fmt.Errorf("selection.json names no run, attempt, commit, route or started jobs")
	}
	return &s, nil
}

func positiveInteger(n json.Number) bool {
	i, err := strconv.ParseInt(n.String(), 10, 64)
	return err == nil && i > 0
}

func (f *eventFields) input(name string) string {
	return strings.Trim(string(f.Inputs[name]), `"`)
}

// dispatchDefaults reads the workflow_dispatch inputs a ci.yaml declares, each with its default
// as the run receives it: a declared default as text, else empty.
func dispatchDefaults(content []byte) (map[string]string, error) {
	var w struct {
		On struct {
			WorkflowDispatch struct {
				Inputs map[string]struct {
					Default any `yaml:"default"`
				} `yaml:"inputs"`
			} `yaml:"workflow_dispatch"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal(content, &w); err != nil {
		return nil, err
	}
	defaults := make(map[string]string, len(w.On.WorkflowDispatch.Inputs))
	for name, input := range w.On.WorkflowDispatch.Inputs {
		defaults[name] = ""
		if input.Default != nil {
			defaults[name] = fmt.Sprint(input.Default)
		}
	}
	return defaults, nil
}

// effectiveInputs are the inputs a run ran with: ci.yaml's dispatch defaults at its creation
// commit, overridden by the dispatch inputs its event fields record. A pull-request run records
// none and runs with the defaults.
func effectiveInputs(defaults map[string]string, sel *eventFields) map[string]string {
	effective := maps.Clone(defaults)
	for name, raw := range sel.Inputs {
		var value string
		if json.Unmarshal(raw, &value) != nil {
			value = string(raw)
		}
		effective[name] = value
	}
	return effective
}

// differentInputs names the inputs whose effective values differ between two runs, but for
// request_id: legion gh gives each dispatch its own, and it only titles the run (ci.yaml's
// run-name).
func differentInputs(a, b map[string]string) []string {
	keys := slices.AppendSeq(slices.Collect(maps.Keys(a)), maps.Keys(b))
	slices.Sort(keys)
	var differ []string
	for _, k := range slices.Compact(keys) {
		if k == "request_id" {
			continue
		}
		x, xok := a[k]
		y, yok := b[k]
		if xok != yok || x != y {
			differ = append(differ, k)
		}
	}
	return differ
}

// reportSuite is the ci.yaml job that ran a report: its job name without the matrix suffix
// GitHub gives each matrix job, as in `test-arm64 (7)`.
func reportSuite(s sourceInput) string {
	suite, _, _ := strings.Cut(s.JobName, " (")
	return suite
}

func readCandidate(ctx context.Context, m *proofManifest, live bool, src *sourceRepo) (candidateRecord, error) {
	pr := m.PullRequest
	c := candidateRecord{PullRequest: pr.Number, BaseRef: pr.BaseRef, Problems: []string{}}
	var err error
	if live {
		client := gh.NewClient(gh.DefaultAPI(), m.Repository, os.Getenv("GITHUB_TOKEN"))
		actual, err := client.PullRequest(ctx, pr.Number)
		if err != nil {
			return c, err
		}
		if actual.Base.Ref != pr.BaseRef {
			c.Problems = append(c.Problems, fmt.Sprintf("the pull request merges into %s, not base_ref %s", actual.Base.Ref, pr.BaseRef))
		}
		c.Head = actual.Head.SHA
		if c.MergeBase, err = client.MergeBase(ctx, actual.Base.Ref, actual.Head.SHA); err != nil {
			return c, err
		}
	} else if c.Head, c.MergeBase, err = src.localCandidate(ctx, pr.Number, pr.BaseRef); err != nil {
		return c, err
	}
	if m.HeadSHA != c.Head {
		c.Problems = append(c.Problems, fmt.Sprintf("head_sha %s is not the pull request's head %s", m.HeadSHA, c.Head))
	}
	if m.BaseSHA != c.MergeBase {
		c.Problems = append(c.Problems, fmt.Sprintf("base_sha %s is not the actual merge base %s", m.BaseSHA, c.MergeBase))
	}
	return c, nil
}

// runsRecorded joins each bound run attempt to the commit it claims and checks its route: a head
// run is the pull request's own run or a one-job dispatch of the exact head, a base run a one-job
// dispatch of the exact base or of the bound measurement commit whose sole parent is the base,
// never a merge group, schedule, full, group or release run. Each counted job checked out the
// tree of the run's commit and supplied an executed report of a declared suite.
func runsRecorded(ctx context.Context, m *proofManifest, files *sourceFiles, reports []preparedReport, src *sourceRepo) ([]*runRecord, error) {
	var runs []*runRecord
	byRun := make(map[runKey]*runRecord)
	for _, s := range m.Sources {
		key := runKey{s.RunID, s.Attempt}
		r := byRun[key]
		if r == nil {
			r = &runRecord{RunID: s.RunID, Attempt: s.Attempt, Commit: s.HeadSHA, Suites: []string{}, Checkouts: []checkoutRecord{}, Reports: []string{}, Problems: []string{}}
			byRun[key] = r
			runs = append(runs, r)
		}
		if r.Commit != s.HeadSHA {
			return nil, fmt.Errorf("run %d attempt %d sources declare two head commits", s.RunID, s.Attempt)
		}
	}
	slow := declaredSuites(m)
	for _, r := range runs {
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
		key := runKey{r.RunID, r.Attempt}
		if live, ok := files.runs[key]; ok {
			r.Path, r.Event, r.Conclusion, r.CreatedAt, r.Jobs = live.Path, live.Event, live.Conclusion, new(live.CreatedAt), files.jobs[key]
			if live.Path != gh.CIWorkflow {
				r.Problems = append(r.Problems, "it is a run of "+live.Path+", not "+gh.CIWorkflow)
			}
			if live.Conclusion != "success" {
				r.Problems = append(r.Problems, "its attempt concluded "+live.Conclusion)
			}
		}
	}
	for _, s := range m.Sources {
		r := byRun[runKey{s.RunID, s.Attempt}]
		switch {
		case s.Artifact != nil && s.Artifact.Name == "event-fields":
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
		case s.Artifact != nil && s.Artifact.Name == "ci-targets":
			if r.Applied != nil {
				return nil, fmt.Errorf("run %d attempt %d binds two ci-targets artifacts", s.RunID, s.Attempt)
			}
			name, err := files.get(inputRef{s.Key, "selection.json"})
			if err != nil {
				return nil, fmt.Errorf("ci-targets source %s: %w", s.Key, err)
			}
			if r.Applied, err = readAppliedSelection(name); err != nil {
				return nil, fmt.Errorf("ci-targets source %s: %w", s.Key, err)
			}
		case s.Log != nil:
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
			for _, j := range r.Jobs {
				if j.ID == s.JobID && j.Conclusion != "success" {
					r.Problems = append(r.Problems, fmt.Sprintf("counted job %d concluded %s", s.JobID, j.Conclusion))
				}
			}
			r.Checkouts = append(r.Checkouts, c)
		}
	}
	for _, p := range reports {
		r := byRun[runKey{p.source.RunID, p.source.Attempt}]
		r.Reports = append(r.Reports, p.input.Name)
		r.reports = append(r.reports, p)
		suite := reportSuite(p.source)
		if !slices.Contains(r.Suites, suite) {
			r.Suites = append(r.Suites, suite)
		}
		if _, ok := slow[suite]; !ok {
			r.Problems = append(r.Problems, fmt.Sprintf("report %s comes from suite %s, which is not a declared suite", p.input.Name, suite))
		}
		if !slices.ContainsFunc(r.Checkouts, func(c checkoutRecord) bool { return c.JobID == p.source.JobID }) {
			r.Problems = append(r.Problems, fmt.Sprintf("report %s's job %d has no bound job log for its checkout", p.input.Name, p.source.JobID))
		}
	}
	for _, r := range runs {
		for _, c := range r.Checkouts {
			if !slices.ContainsFunc(r.reports, func(p preparedReport) bool { return p.source.JobID == c.JobID }) {
				r.Problems = append(r.Problems, fmt.Sprintf("counted job %d supplies no executed report", c.JobID))
			}
		}
		if len(r.Checkouts) == 0 {
			r.Problems = append(r.Problems, "no counted job's log shows its checkout")
		}
		sel := r.Selection
		if sel == nil {
			r.Problems = append(r.Problems, "no bound event-fields artifact records its event")
			continue
		}
		if r.Event == "" {
			r.Event = sel.EventName
		} else if r.Event != sel.EventName {
			r.Problems = append(r.Problems, fmt.Sprintf("event-fields names event %s, the run is %s", sel.EventName, r.Event))
		}
		r.Problems = append(r.Problems, selectionProblems(m, r)...)
		if r.Event == "pull_request" && r.Side == "head" {
			info, err := src.commit(ctx, sel.SHA)
			if err != nil {
				return nil, err
			}
			if info.Tree != r.Tree {
				r.Problems = append(r.Problems, "its pull request commit's tree is not the head's tree")
			}
		}
		// The run's creation commit is the commit its event fields name: a dispatch's own commit, or
		// a pull-request run's merge commit, whose ci.yaml the run read.
		r.InputsCommit = sel.SHA
		ci, err := src.fileAt(ctx, sel.SHA, gh.CIWorkflow)
		var defaults map[string]string
		if err == nil {
			defaults, err = dispatchDefaults(ci)
		}
		if err != nil {
			r.Problems = append(r.Problems, fmt.Sprintf("its inputs are unread: ci.yaml's dispatch inputs at its creation commit %s: %v", sel.SHA, err))
		} else {
			r.Inputs = effectiveInputs(defaults, sel)
		}
		if r.Side == "measurement" {
			if m.Binding.OriginalBaseSHA != m.BaseSHA || m.Binding.SoleParentSHA != m.BaseSHA {
				r.Problems = append(r.Problems, "the measurement binding does not name base_sha as original base and sole parent")
			}
			info, err := src.commit(ctx, r.Commit)
			if err != nil {
				return nil, err
			}
			changes, err := src.measurementFiles(ctx, m.BaseSHA, r.Commit)
			if err != nil {
				return nil, err
			}
			r.Measurement = &measurementRecord{Parents: info.Parents, Files: changes}
			if len(info.Parents) != 1 || info.Parents[0] != m.BaseSHA {
				r.Problems = append(r.Problems, fmt.Sprintf("measurement commit has parents %v, not the sole parent base_sha", info.Parents))
			}
			if other := otherPaths(changes); len(other) > 0 {
				r.Problems = append(r.Problems, "measurement changes more than an external tag: "+strings.Join(other, "; "))
			}
		}
	}
	checkInputs(m, runs)
	return runs, nil
}

// declaredSuites are the consumer's declared suites, each with its declared slow class.
func declaredSuites(m *proofManifest) map[string]bool {
	slow := make(map[string]bool)
	for _, s := range m.Suites {
		slow[s.Suite] = s.Slow
	}
	return slow
}

// selectionProblems are what a run's event fields and applied selection refuse in the route its
// side takes. The selection must be the run's own: of its run, of its attempt or an earlier one,
// since a re-run of failed jobs keeps the selection that an earlier attempt's targets job wrote,
// and of the commit its event fields record, which on a pull-request run is the merge commit it
// ran. A head run is the pull request's own run or a one-job dispatch, as the class each of its
// suites declares; a base or measurement run is a one-job dispatch. Any other event is refused.
func selectionProblems(m *proofManifest, r *runRecord) []string {
	sel, applied := r.Selection, r.Applied
	if applied == nil {
		return []string{"no bound ci-targets artifact proves its applied selection"}
	}
	var problems []string
	if applied.RunID.String() != strconv.FormatInt(r.RunID, 10) {
		problems = append(problems, fmt.Sprintf("it binds the selection.json of run %s", applied.RunID))
	}
	if attempt, err := strconv.Atoi(applied.Attempt.String()); err != nil || attempt < 1 || attempt > r.Attempt {
		problems = append(problems, fmt.Sprintf("it binds the selection.json of attempt %s, after its own %d", applied.Attempt, r.Attempt))
	}
	if applied.HeadSHA != sel.SHA {
		problems = append(problems, fmt.Sprintf("it binds the selection.json of commit %s, not of %s, the commit its event fields record", applied.HeadSHA, sel.SHA))
	}
	switch {
	case r.Event == "pull_request" && r.Side == "head":
		if sel.PullRequest == nil || sel.PullRequest.Number == nil || *sel.PullRequest.Number != m.PullRequest.Number {
			problems = append(problems, "a pull request run whose event fields name another pull request")
		}
		if applied.Route != "pull_request" {
			problems = append(problems, fmt.Sprintf("a pull request run on route %s", applied.Route))
		}
	case r.Event == "workflow_dispatch":
		problems = append(problems, oneJobProblems(r)...)
	default:
		problems = append(problems, fmt.Sprintf("a %s run supplies no %s evidence", r.Event, r.Side))
	}
	if r.Side == "head" {
		slow := declaredSuites(m)
		for _, suite := range r.Suites {
			isSlow, declared := slow[suite]
			switch {
			case !declared:
			case isSlow && r.Event != "workflow_dispatch":
				problems = append(problems, fmt.Sprintf("slow suite %s needs a one-job dispatch of the head, not a %s run", suite, r.Event))
			case !isSlow && r.Event != "pull_request":
				problems = append(problems, fmt.Sprintf("fast suite %s needs the pull request's own run, not a %s run", suite, r.Event))
			}
		}
	}
	return problems
}

// oneJobProblems are what refuse a dispatch as a one-job dispatch: one of a branch other than main,
// at the run's commit, that records no pull request and ran on the named route, whose one started
// job is the job it requested and the suite of each of its reports. The ref is compared exactly,
// as ci-route.sh compares it in the shell, and is not printed: a branch name can hold a private
// identifier.
func oneJobProblems(r *runRecord) []string {
	sel, applied := r.Selection, r.Applied
	var problems []string
	if sel.SHA != r.Commit {
		problems = append(problems, "its event-fields commit is not the run's commit")
	}
	if sel.PullRequest != nil {
		problems = append(problems, "a dispatch that records a pull request")
	}
	switch branch, ok := strings.CutPrefix(sel.ref, "refs/heads/"); {
	case !ok || branch == "":
		problems = append(problems, "a dispatch of a ref that is no branch")
	case branch == "main":
		problems = append(problems, "a dispatch of refs/heads/main")
	}
	if applied.Route != "named" {
		problems = append(problems, fmt.Sprintf("it ran on route %s, not named, so it is no one-job dispatch", applied.Route))
	}
	job := sel.input("job")
	if !slices.Equal(applied.Started, []string{job}) {
		problems = append(problems, fmt.Sprintf("its selection started %v, not the one job %q it requested", applied.Started, job))
	}
	for _, suite := range r.Suites {
		if suite != job {
			problems = append(problems, fmt.Sprintf("report suite %s is not its one job %s", suite, job))
		}
	}
	return problems
}

// checkInputs requires equal effective inputs between each head run and each base or measurement
// run that supply reports of one suite. A difference stands only in the keys an input exception
// names for the report: migration-base, and job where the baseline is a one-job dispatch whose
// requested job, applied job and the report's suite agree.
func checkInputs(m *proofManifest, runs []*runRecord) {
	for _, h := range runs {
		if h.Side != "head" || h.Inputs == nil {
			continue
		}
		for _, b := range runs {
			if (b.Side != "base" && b.Side != "measurement") || b.Inputs == nil {
				continue
			}
			differ := differentInputs(b.Inputs, h.Inputs)
			if len(differ) == 0 {
				continue
			}
			for _, p := range append(slices.Clone(b.reports), h.reports...) {
				suite := reportSuite(p.source)
				if !slices.Contains(h.Suites, suite) || !slices.Contains(b.Suites, suite) {
					continue
				}
				covered := slices.ContainsFunc(m.InputExceptions, func(e inputException) bool {
					return slices.Contains(e.Reports, p.input.Name) && !slices.ContainsFunc(differ, func(k string) bool { return !slices.Contains(e.Keys, k) })
				})
				var requested string
				var started []string
				if b.Selection != nil {
					requested = b.Selection.input("job")
				}
				if b.Applied != nil {
					started = b.Applied.Started
				}
				switch {
				case !covered:
					h.Problems = append(h.Problems, fmt.Sprintf("report %s: inputs %v differ from base run %d with no exception", p.input.Name, differ, b.RunID))
				case slices.Contains(differ, "job") && (b.Applied == nil || b.Applied.Route != "named" || requested != suite || !slices.Equal(started, []string{suite})):
					h.Problems = append(h.Problems, fmt.Sprintf("report %s: input job differs from base run %d, whose requested job %s, applied job %v and report suite %s do not agree", p.input.Name, b.RunID, requested, started, suite))
				}
			}
		}
	}
}

func runRunsRecorded(ctx context.Context, m *proofManifest, files *sourceFiles, reports []preparedReport, src *sourceRepo, live bool, output string, record *invocation) (int, error) {
	candidate, err := readCandidate(ctx, m, live, src)
	if err != nil {
		return -1, err
	}
	runs, err := runsRecorded(ctx, m, files, reports, src)
	if err != nil {
		return -1, err
	}
	failed := 0
	line := fmt.Sprintf("CANDIDATE pr=%d base_ref=%s head=%s merge_base=%s", candidate.PullRequest, candidate.BaseRef, candidate.Head, candidate.MergeBase)
	lines := []string{line + " ok"}
	if len(candidate.Problems) > 0 {
		failed++
		lines[0] = line + " FAIL: " + strings.Join(candidate.Problems, "; ")
	}
	var suites []string
	for _, s := range m.Suites {
		class := "fast"
		if s.Slow {
			class = "slow"
		}
		suites = append(suites, s.Suite+"="+class)
	}
	lines = append(lines, "SUITES "+strings.Join(suites, " ")+" (each class is the consumer's declaration, not read from ci.yaml)")
	for _, r := range runs {
		// The live API lists every job of the attempt, kept whole in runs.json; a diagnostic has none.
		jobs := "unread"
		if r.Jobs != nil {
			executed := 0
			for _, j := range r.Jobs {
				if j.Conclusion != "skipped" {
					executed++
				}
			}
			jobs = strconv.Itoa(executed)
		}
		line := fmt.Sprintf("RUN %d/%d side=%s event=%s commit=%s suites=%s checkouts=%d reports=%d executed_jobs=%s", r.RunID, r.Attempt, r.Side, r.Event, r.Commit, strings.Join(r.Suites, ","), len(r.Checkouts), len(r.Reports), jobs)
		if len(r.Problems) == 0 {
			lines = append(lines, line+" ok")
			continue
		}
		failed++
		lines = append(lines, line+" FAIL: "+strings.Join(r.Problems, "; "))
	}
	lines = append(lines, fmt.Sprintf("RUNS-RECORDED runs=%d failed=%d", len(runs), failed))
	model := struct {
		BaseSHA   string          `json:"base_sha"`
		HeadSHA   string          `json:"head_sha"`
		Candidate candidateRecord `json:"candidate"`
		// Suites are the consumer's declared suites; their fast/slow class is declared, not read
		// from ci.yaml.
		Suites []suiteInput `json:"declared_suites"`
		Runs   []*runRecord `json:"runs"`
	}{m.BaseSHA, m.HeadSHA, candidate, m.Suites, runs}
	return writeModel(output, "runs-model", "runs.json", model, lines, failed, record)
}

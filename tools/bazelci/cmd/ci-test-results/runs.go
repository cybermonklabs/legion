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

// eventFields is ci.yaml's event-fields.json: the event, commit, pull request and dispatch
// inputs a run selected its suites by. The ref is read but not retained: a branch name can hold a
// private identifier.
type eventFields struct {
	EventName            string                     `json:"event_name"`
	SHA                  string                     `json:"sha"`
	MergeGroup           json.RawMessage            `json:"merge_group"`
	PullRequest          *pullRequestFields         `json:"pull_request"`
	SelectsAsPullRequest bool                       `json:"selects_as_pull_request"`
	Inputs               map[string]json.RawMessage `json:"inputs"`
	ref                  string
}

// pullRequestFields are the fields of the recorded pull request the reader keeps; the rest of the
// pull request ci.yaml records, its labels among them, is not decoded.
type pullRequestFields struct {
	Number  *int64  `json:"number"`
	Draft   bool    `json:"draft"`
	BaseSHA *string `json:"base_sha"`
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
	RunID      int64        `json:"run_id"`
	Attempt    int          `json:"attempt"`
	Side       string       `json:"side"`
	Commit     string       `json:"commit"`
	Tree       string       `json:"tree,omitempty"`
	Path       string       `json:"path,omitempty"`
	Event      string       `json:"event"`
	Conclusion string       `json:"conclusion,omitempty"`
	CreatedAt  *time.Time   `json:"created_at,omitempty"`
	Selection  *eventFields `json:"selection,omitempty"`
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

func (f *eventFields) input(name string) string {
	return strings.Trim(string(f.Inputs[name]), `"`)
}

// everyJob is ci.yaml's own every-job rule: a dispatch that names no job, with the every-job
// input, or of main or of a ref that is not a branch. A dispatch that names a job runs that job
// alone on any ref, main and tags included, as do a two-builds-previous and a formal-models-deep
// dispatch.
func (f *eventFields) everyJob() bool {
	if f.EventName != "workflow_dispatch" || f.input("job") != "" || f.input("two-builds-previous") != "" || f.input("formal-models-deep") == "true" {
		return false
	}
	return f.input("every-job") == "true" || f.ref == "refs/heads/main" || !strings.HasPrefix(f.ref, "refs/heads/")
}

// The selections a run's recorded event fields name, read from those fields alone.
const (
	// pullRequestSelection is a pull request's own run.
	pullRequestSelection = "pull request"
	// selectedDispatch is a dispatch that selected as a pull request with the labels it was given,
	// which only the producer before #8936 recorded, as a pull request with no number.
	selectedDispatch = "selected dispatch"
	// singleJob is a dispatch of ci.yaml's `job` input, which since #9174 runs that job alone; it
	// records no pull request and does not select as one.
	singleJob = "single job"
	// fullPopulation is an ordinary dispatch: one that records no pull request, does not select
	// as one and names no job, which since #8936 requests the full eligible population.
	fullPopulation = "full population"
)

// selection names the population a run's recorded event fields select, or "" for a shape that is
// none of those.
func (f *eventFields) selection() string {
	switch {
	case f.EventName == "pull_request" && f.SelectsAsPullRequest && f.PullRequest != nil && f.PullRequest.Number != nil:
		return pullRequestSelection
	case f.EventName == "workflow_dispatch" && f.SelectsAsPullRequest && f.PullRequest != nil && f.PullRequest.Number == nil:
		return selectedDispatch
	case f.EventName == "workflow_dispatch" && !f.SelectsAsPullRequest && f.PullRequest == nil && f.input("job") != "":
		return singleJob
	case f.EventName == "workflow_dispatch" && !f.SelectsAsPullRequest && f.PullRequest == nil:
		return fullPopulation
	}
	return ""
}

// suiteJob is the ci.yaml job that ran a suite: for a matrix leg, which GitHub names
// `<job> (<leg>)`, that job, and otherwise the suite itself.
func suiteJob(suite string) string {
	if i := strings.LastIndex(suite, " ("); i > 0 && strings.HasSuffix(suite, ")") {
		return suite[:i]
	}
	return suite
}

// namesSuiteJob reports whether a single-job dispatch's job is the ci.yaml job that ran a suite.
func namesSuiteJob(job, suite string) bool {
	return job != "" && (suite == job || suiteJob(suite) == job)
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

// differentInputs names the inputs whose effective values differ between two runs. It leaves out
// request_id, which `legion gh` sets anew on each dispatch it sends so that it can find the run
// (docs/deployment.md): it names the run and changes nothing the run tests.
func differentInputs(a, b map[string]string) []string {
	keys := slices.AppendSeq(slices.Collect(maps.Keys(a)), maps.Keys(b))
	slices.Sort(keys)
	var differ []string
	for _, k := range slices.Compact(keys) {
		x, xok := a[k]
		y, yok := b[k]
		if k != "request_id" && (xok != yok || x != y) {
			differ = append(differ, k)
		}
	}
	return differ
}

func reportSuite(s sourceInput) string {
	suite, _, _ := strings.Cut(s.JobName, " / ")
	return suite
}

// nativeLeg is a native leg job of envoy-go or envoy-go-race-docs, the only reports whose base and
// head dispatch inputs an input exception may let differ.
var nativeLeg = regexp.MustCompile(`^(envoy-go|envoy-go-race-docs) / .* \(leg [1-9][0-9]*\)$`)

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
// run is a pull request run or a single-job dispatch of the exact head, a base run a dispatch of
// the exact base or of the bound measurement commit whose sole parent is the base, never a merge
// group, push, schedule or every-job run. A single-job dispatch supplies only the suites its job
// ran. Each counted job checked out the tree of the run's commit and supplied an executed report
// of a declared suite.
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
	declared := make(map[string]bool, len(m.Suites))
	for _, s := range m.Suites {
		declared[s.Suite] = true
	}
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
		if !declared[suite] {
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
			r.Problems = append(r.Problems, "no bound event-fields artifact proves its selection")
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

// selectionProblems are what a run's recorded event fields refuse in the route its side takes: a
// merge-group or every-job run, a full-population dispatch in any route, a single-job dispatch of
// a suite its job did not run, a selection no shape ci.yaml records names, a dispatch of another
// commit or one that names a pull request, a pull request run of another pull request, any other
// event, and a head run that is neither the pull request's own run nor a single-job dispatch.
func selectionProblems(m *proofManifest, r *runRecord) []string {
	sel := r.Selection
	var problems []string
	if len(sel.MergeGroup) != 0 && string(sel.MergeGroup) != "null" {
		problems = append(problems, "it is a merge-group run")
	}
	if sel.everyJob() {
		problems = append(problems, "it is an every-job dispatch")
	}
	switch sel.selection() {
	case fullPopulation:
		route := map[string]string{"head": "selective head proof", "base": "base proof", "measurement": "measurement proof"}[r.Side]
		if route == "" {
			route = "proof"
		}
		problems = append(problems, "it is an ordinary dispatch, which runs the full eligible population, so it is no "+route)
	case singleJob:
		job := sel.input("job")
		for _, suite := range r.Suites {
			if !namesSuiteJob(job, suite) {
				problems = append(problems, fmt.Sprintf("it is a single-job dispatch of %s, which names no job of suite %s", job, suite))
			}
		}
	case "":
		number := "no pull request"
		if pr := sel.PullRequest; pr != nil && pr.Number != nil {
			number = fmt.Sprintf("pull request %d", *pr.Number)
		} else if pr != nil {
			number = "a pull request with no number"
		}
		problems = append(problems, fmt.Sprintf("its recorded selection (a %s event, %s, selects_as_pull_request %t) matches no selection ci.yaml records", sel.EventName, number, sel.SelectsAsPullRequest))
	}
	switch {
	case r.Event == "workflow_dispatch":
		if sel.SHA != r.Commit {
			problems = append(problems, "its event-fields commit is not the run's commit")
		}
		if sel.PullRequest != nil && sel.PullRequest.Number != nil {
			problems = append(problems, "a dispatch that names a pull request")
		}
	case r.Event == "pull_request" && r.Side == "head":
		if sel.PullRequest == nil || sel.PullRequest.Number == nil || *sel.PullRequest.Number != m.PullRequest.Number {
			problems = append(problems, "a pull request run whose event-fields names another pull request")
		}
	default:
		problems = append(problems, fmt.Sprintf("a %s run supplies no %s evidence", r.Event, r.Side))
	}
	if r.Side == "head" && r.Event != "pull_request" && sel.selection() != singleJob {
		problems = append(problems, fmt.Sprintf("a %s run supplies no head report: a head report comes from the pull request's own run or a single-job dispatch of the head", r.Event))
	}
	return problems
}

// checkInputs requires equal effective inputs between each head run, a pull-request run or a
// dispatch, and each base dispatch that supply reports of one ci.yaml job, the suiteJob of the
// reports' suites. So a test that runs in another matrix leg of the job at the head is still
// compared with its base. For a single-job dispatch that job is its `job` input, since
// namesSuiteJob refuses a suite of any other. A difference stands only in keys an input exception
// names, for the native envoy-go and envoy-go-race-docs leg reports it names.
func checkInputs(m *proofManifest, runs []*runRecord) {
	ranJob := func(r *runRecord, job string) bool {
		return slices.ContainsFunc(r.Suites, func(suite string) bool { return suiteJob(suite) == job })
	}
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
				if job := suiteJob(reportSuite(p.source)); !ranJob(h, job) || !ranJob(b, job) {
					continue
				}
				covered := slices.ContainsFunc(m.InputExceptions, func(e inputException) bool {
					return slices.Contains(e.Reports, p.input.Name) && !slices.ContainsFunc(differ, func(k string) bool { return !slices.Contains(e.Keys, k) })
				})
				if !covered {
					h.Problems = append(h.Problems, fmt.Sprintf("report %s: inputs %v differ from base run %d with no exception", p.input.Name, differ, b.RunID))
				} else if len(p.input.NativeCommand) == 0 || !nativeLeg.MatchString(p.source.JobName) {
					h.Problems = append(h.Problems, fmt.Sprintf("report %s: an input exception covers only native envoy-go and envoy-go-race-docs leg reports", p.input.Name))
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
		suites = append(suites, s.Suite)
	}
	lines = append(lines, "SUITES "+strings.Join(suites, " "))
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
		// Suites are the consumer's declared suites.
		Suites []suiteInput `json:"declared_suites"`
		Runs   []*runRecord `json:"runs"`
	}{m.BaseSHA, m.HeadSHA, candidate, m.Suites, runs}
	return writeModel(output, "runs-model", "runs.json", model, lines, failed, record)
}

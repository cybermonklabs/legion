package prepush

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// CIJob is one job of one attempt of a CI run, as GitHub's jobs API records it.
type CIJob struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Attempt    int      `json:"run_attempt"`
	Conclusion string   `json:"conclusion"`
	HeadSHA    string   `json:"head_sha"`
	Steps      []CIStep `json:"steps"`
}

// CIStep is one step of a job's record: GitHub numbers them from 1, "Set up job" first, and a
// local action is one step.
type CIStep struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
}

// ran reports whether CI ran the step: it ended in success or failure. A skipped step, one
// cancelled before it started or one with no conclusion did not run, so it proves nothing.
func (s CIStep) ran() bool {
	return s.Conclusion == "success" || s.Conclusion == "failure"
}

// latest is each job's record from the last attempt that holds it.
func latest(jobs []CIJob) map[string]CIJob {
	out := map[string]CIJob{}
	for _, j := range jobs {
		if prev, ok := out[j.Name]; !ok || j.Attempt > prev.Attempt {
			out[j.Name] = j
		}
	}
	return out
}

// liveJobs are the jobs whose checks read GitHub's state as it is now (the queue's priority pull
// requests, the pull request's title): a recorded run read that state as it was, so they are held
// to CI on today's pull requests, and never compared with a record.
var liveJobs = map[string]bool{"pr-title": true, "priority-conflicts": true}

// liveSteps are the steps of other jobs that read GitHub's state as it is now, by their names: the
// daemon API contract check reads main's tip through the API, and private-names.yaml's text
// check the pull request's text. A replayed record cannot hold that state, so they are held to
// CI with the live jobs.
var liveSteps = map[string]bool{
	"Check the daemon API contract: the files that hold its number agree, and a change to it declares a number above the base's": true,
	// private-names.yaml's check of the pull request's text, as pr-title's is.
	"Check the title, body, branch name, commits, comments and reviews": true,
}

// liveScripts are the scripts whose steps read GitHub's state as it is now, whatever a tree names
// the step: the daemon API contract check reads main's tip through the API.
var liveScripts = []string{"check-daemon-api-contract.sh"}

// isLive reports whether a local step reads GitHub's state as it is now.
func isLive(r run.StepResult) bool {
	_, name, _ := strings.Cut(r.Name, "/")
	return liveJobs[r.Job] || liveSteps[name] || slices.ContainsFunc(liveScripts, func(s string) bool { return strings.Contains(r.Command, s) })
}

// CompareParity holds a local run's checks and completions, each a step of a job (a local
// action's own children are one step on CI's record), to the CI records of the same head: every
// one CI's conditions selected ran here exactly where it ran in the pull request's run, with the
// same verdict, and every one only the lane rewrite selected (a slow suite CI holds back on the
// pull request) did not run in the pull request's run and did run in the full run. It returns
// one line per disagreement; a local step that is incomplete, or a comparison of no step, is
// UNKNOWN, never agreement.
func CompareParity(local run.CIResult, pr, full []CIJob) []string {
	prJobs, fullJobs := latest(pr), latest(full)
	var findings []string
	compared := 0
	stepOf := func(jobs map[string]CIJob, r run.StepResult) (CIStep, bool) {
		job, ok := jobs[r.Job]
		if !ok {
			return CIStep{}, false
		}
		return ciStepAt(job, r.Index)
	}
	for _, r := range local.Steps {
		if r.Index < 0 || (r.Class != string(run.ClassCheck) && r.Class != string(run.ClassCompletion)) || isLive(r) {
			continue
		}
		name := fmt.Sprintf("%s: %s (step %d)", r.Job, r.Name, ciNumber(prJobs[r.Job], r.Index))
		ranHere := r.Status != run.StepNotApplicable
		ci, onCI := stepOf(prJobs, r)
		if onCI && !sameStep(r, ci) {
			findings = append(findings, fmt.Sprintf("%s: CI's record names step %d %q, not this step", name, ci.Number, ci.Name))
			continue
		}
		if onCI && stoppedBefore(prJobs[r.Job], ci) {
			continue
		}
		if cancelledUnrecorded(prJobs, r, onCI) {
			continue
		}
		compared++
		ranOnCI := onCI && ci.ran()
		switch {
		case r.Status == run.StepIncomplete:
			findings = append(findings, fmt.Sprintf("%s: UNKNOWN: the local run could not complete it (%s)", name, r.Reason))
		case r.SelectedBy == "lane" && ranHere:
			if ranOnCI {
				findings = append(findings, fmt.Sprintf("%s: only the lane rewrite selected it here, and CI held it back yet ran it", name))
				continue
			}
			if full == nil {
				findings = append(findings, fmt.Sprintf("UNKNOWN: %s: the lane rewrite selected it, and no full run of the same tree was recorded to show CI runs it", name))
				continue
			}
			f, ok := stepOf(fullJobs, r)
			if !ok || !f.ran() {
				findings = append(findings, fmt.Sprintf("%s: the lane rewrite selected it, and the full run did not run it", name))
				continue
			}
			findings = append(findings, verdictFinding(name, r, f)...)
		case ranHere && !ranOnCI:
			findings = append(findings, fmt.Sprintf("%s: the local run ran it and CI did not (%s)", name, conclusion(onCI, ci)))
		case !ranHere && ranOnCI:
			findings = append(findings, fmt.Sprintf("%s: CI ran it and the local run did not (%s)", name, r.Reason))
		case ranHere:
			findings = append(findings, verdictFinding(name, r, ci)...)
		}
	}

	if compared == 0 {
		findings = append(findings, "UNKNOWN: no step of the local run was held to CI's record, so nothing was compared")
	}
	return findings
}

// cancelledUnrecorded reports whether r's job is on CI's record, cancelled before its steps were
// recorded: CI never judged r.
func cancelledUnrecorded(jobs map[string]CIJob, r run.StepResult, onCI bool) bool {
	job, ok := jobs[r.Job]
	return ok && !onCI && job.Conclusion == "cancelled"
}

// stoppedBefore reports whether CI never judged step s of job: the run was cancelled before it
// (superseded by a later push), or CI skipped it because a step before it failed, since CI stops
// a job at its first failure.
func stoppedBefore(job CIJob, s CIStep) bool {
	if s.Conclusion == "cancelled" || (job.Conclusion == "cancelled" && !s.ran()) {
		return true
	}
	if s.Conclusion != "skipped" {
		return false
	}
	for _, earlier := range job.Steps {
		if earlier.Number < s.Number && earlier.Conclusion == "failure" {
			return true
		}
	}
	return false
}

// NotCompared names each check of local that CompareParity did not hold to the record pr, and
// why: it reads GitHub's state as it is now (isLive), so it is compared on today's pull requests;
// or CI never judged it, its run cancelled or its job stopped at an earlier failure.
func NotCompared(local run.CIResult, pr []CIJob) []string {
	jobs := latest(pr)
	var out []string
	for _, r := range local.Steps {
		if isLive(r) && r.Index >= 0 && (r.Class == string(run.ClassCheck) || r.Class == string(run.ClassCompletion)) {
			out = append(out, fmt.Sprintf("%s: %s: it reads GitHub's state now, so it is compared on today's pull requests, not with a record", r.Job, r.Name))
			continue
		}
		if r.Index < 0 || r.Class != string(run.ClassCheck) {
			continue
		}
		job, ok := jobs[r.Job]
		if !ok {
			continue
		}
		if s, ok := ciStepAt(job, r.Index); ok && stoppedBefore(job, s) {
			out = append(out, fmt.Sprintf("%s: %s (step %d): CI never judged it", r.Job, r.Name, s.Number))
		} else if !ok && job.Conclusion == "cancelled" {
			out = append(out, fmt.Sprintf("%s: %s: CI never judged it, its job cancelled before its steps were recorded", r.Job, r.Name))
		}
	}
	return out
}

func conclusion(onCI bool, s CIStep) string {
	if !onCI {
		return "CI's record holds no such step or job"
	}
	if s.Conclusion == "" {
		return "its record has no conclusion"
	}
	return "its conclusion is " + s.Conclusion
}

// verdictFinding compares a step both ran: passed and success, failed and failure. A report-only
// step's verdict is not compared: CI's record keeps its outcome under a successful conclusion.
func verdictFinding(name string, r run.StepResult, ci CIStep) []string {
	if r.Advisory || r.Status == run.StepSelected {
		return nil
	}
	if (r.Status == run.StepPassed) != (ci.Conclusion == "success") {
		if why := unreplayable(r); why != "" {
			return []string{fmt.Sprintf("UNKNOWN: %s: %s, so the recorded run cannot be replayed for it (%s here, %s on CI)", name, why, r.Status, ci.Conclusion)}
		}
		return []string{fmt.Sprintf("%s: %s here and %s on CI", name, r.Status, ci.Conclusion)}
	}
	return nil
}

// unreplayable is why a step's log shows the recorded run cannot be replayed for it, or "": it
// read GitHub's state the records do not hold (state as it is now, such as main's tip through the
// API), or the recorded tree's script fetched the local merge from GitHub, which does not hold it.
func unreplayable(r run.StepResult) string {
	if r.Log == "" {
		return ""
	}
	raw, err := os.ReadFile(r.Log)
	if err != nil {
		return ""
	}
	switch log := string(raw); {
	case strings.Contains(log, "UNKNOWN: no record of gh "):
		return "it read GitHub's state the records do not hold"
	case strings.Contains(log, "upload-pack: not our ref"):
		return "the recorded tree's script fetches the local merge from GitHub"
	}
	return ""
}

// sameStep reports whether CI's record of a step is the local step: the same name where the
// step has one. A step with no name is "Run <its command or action>" on CI, and its local name
// is its id or its index, so only its number holds it.
func sameStep(r run.StepResult, ci CIStep) bool {
	_, local, _ := strings.Cut(r.Name, "/")
	if strings.HasPrefix(ci.Name, "Run ") && !strings.Contains(local, " ") {
		return true
	}
	return local == ci.Name
}

// ghRetryDelay is the first wait before a gh read that GitHub answered with HTTP 502 is tried
// again; each later wait doubles it.
var ghRetryDelay = 5 * time.Second

// ghRetry is ghJSON, tried again after GitHub answers HTTP 502 (a transient server error), five
// times with a doubling wait; any other error, a 404 among them, is returned at once.
func ghRetry(ctx context.Context, gh, path string, v any) error {
	return ghRetryArgs(ctx, gh, []string{path}, v)
}

// ghRetryArgs is ghRetry of `gh api <args>`, which can carry flags: a GraphQL query's fields.
func ghRetryArgs(ctx context.Context, gh string, args []string, v any) error {
	delay := ghRetryDelay
	for try := 0; ; try++ {
		err := ghArgsJSON(ctx, gh, args, v)
		if err == nil || try == 5 || !strings.Contains(err.Error(), "HTTP 502") {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// ReadRunJobs is every job of every attempt of the CI run id of repo, through gh, each page of
// each attempt: actions/runs/<id>/attempts/<n>/jobs, 50 a page (GitHub answers some runs' pages
// of 100 with HTTP 502 every time, and their pages of 50 at once).
func ReadRunJobs(ctx context.Context, gh, repo string, id int64) ([]CIJob, error) {
	var meta struct {
		Attempts int    `json:"run_attempt"`
		HeadSHA  string `json:"head_sha"`
		Event    string `json:"event"`
	}
	if err := ghRetry(ctx, gh, fmt.Sprintf("repos/%s/actions/runs/%d", repo, id), &meta); err != nil {
		return nil, err
	}
	const perPage = 50
	var all []CIJob
	for attempt := 1; attempt <= meta.Attempts; attempt++ {
		for page := 1; ; page++ {
			var body struct {
				Total int     `json:"total_count"`
				Jobs  []CIJob `json:"jobs"`
			}
			if err := ghRetry(ctx, gh, fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d/jobs?per_page=%d&page=%d", repo, id, attempt, perPage, page), &body); err != nil {
				return nil, err
			}
			all = append(all, body.Jobs...)
			if len(body.Jobs) < perPage || page*perPage >= body.Total {
				break
			}
		}
	}
	if len(all) == 0 {
		return nil, &NoJobsError{Run: id, Attempts: meta.Attempts}
	}
	return all, nil
}

// mergeLine is what actions/checkout prints for a pull request's merge: HEAD is now at <C>
// Merge <H> into <T>.
var mergeLine = regexp.MustCompile(`HEAD is now at [0-9a-f]+ Merge ([0-9a-f]{40}) into ([0-9a-f]{40})`)

// ReadMergeTarget is the head H and target T of the merge a pull request run checked out, read
// from the first job's log, changes first, that holds the line actions/checkout prints for it:
// every job of a run checks out the same merge, and a run whose changes job checked nothing out
// names it in another job's log. A job that was skipped or holds no step has no log. ghArgs are
// added to the gh call (a gh wrapper that refuses a log's terminal escapes takes a flag for them).
func ReadMergeTarget(ctx context.Context, gh, repo string, jobs []CIJob, ghArgs ...string) (head, target string, err error) {
	var order []CIJob
	for _, j := range latest(jobs) {
		if len(j.Steps) > 0 && j.Conclusion != "skipped" {
			order = append(order, j)
		}
	}
	slices.SortFunc(order, func(a, b CIJob) int {
		if (a.Name == "changes") != (b.Name == "changes") {
			if a.Name == "changes" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	var tried []string
	for _, j := range order {
		log, err := proc.Output(ctx, proc.Command{ID: "the log of job " + j.Name, Args: append([]string{gh, "api", fmt.Sprintf("repos/%s/actions/jobs/%d/logs", repo, j.ID)}, ghArgs...), Timeout: 2 * time.Minute})
		if err != nil {
			tried = append(tried, err.Error())
			continue
		}
		if m := mergeLine.FindStringSubmatch(log); m != nil {
			return m[1], m[2], nil
		}
		tried = append(tried, j.Name+": no merge line")
	}
	return "", "", fmt.Errorf("UNKNOWN: no job's log names the merge actions/checkout made (%s)", strings.Join(tried, "; "))
}

// parityRun is the JSON shape of a jobs record kept as evidence.
type parityRun struct {
	Run  int64   `json:"run"`
	Jobs []CIJob `json:"jobs"`
}

func evidence(id int64, jobs []CIJob) []byte {
	raw, _ := json.MarshalIndent(parityRun{Run: id, Jobs: jobs}, "", "  ")
	return raw
}

// DropCallInput removes input from the `with:` of the job of file that calls a reusable
// workflow: one of the parity driver's post-selector controls.
func DropCallInput(plan *run.CIPlan, file, job, input string) error {
	j := planJob(*plan, file, job)
	if j == nil || j.Called == nil {
		return fmt.Errorf("%s holds no job %s that calls a reusable workflow", file, job)
	}
	if _, ok := j.With[input]; !ok {
		return fmt.Errorf("the call %s of %s passes no %s", job, file, input)
	}
	delete(j.With, input)
	return nil
}

// FlipCondition negates the `if:` of the step identity names: the other post-selector control.
func FlipCondition(plan *run.CIPlan, identity string) error {
	for _, s := range plan.Steps {
		if s.Identity != identity {
			continue
		}
		cond := strings.TrimSpace(s.If)
		if strings.HasPrefix(cond, "${{") && strings.HasSuffix(cond, "}}") {
			cond = strings.TrimSpace(cond[3 : len(cond)-2])
		}
		if cond == "" {
			cond = "success()"
		}
		s.If = "!(" + cond + ")"
		return nil
	}
	return fmt.Errorf("the plan holds no step %s", identity)
}

// overlayLoader is a loader for Options.load that reads a tree whose definitions carry no
// markers (a CI run's recorded tree, from before them), taking each step's class from marked's
// same step: the same file, job and name, else the same action, else the same script. A step
// marked holds no match for is out of scope, and unclassified names it, for the driver to count
// as a failed comparison. A step that does carry a marker keeps its own.
func overlayLoader(marked run.CIPlan, unclassified *[]string) func(context.Context, string) (run.CIPlan, error) {
	return overlayLoaderOf(marked, unclassified, rootEvents)
}

func overlayLoaderOf(marked run.CIPlan, unclassified *[]string, events []string) func(context.Context, string) (run.CIPlan, error) {
	census, err := loadCensus()
	if err != nil {
		return func(context.Context, string) (run.CIPlan, error) { return run.CIPlan{}, err }
	}
	return overlayLoaderFor(marked, census, unclassified, events)
}

// overlayLoaderWith is overlayLoader with the census given: the class of each step of a recorded
// tree no marked step matches, by its censusKey.
func overlayLoaderWith(marked run.CIPlan, census map[string]run.Marker, unclassified *[]string) func(context.Context, string) (run.CIPlan, error) {
	return overlayLoaderFor(marked, census, unclassified, rootEvents)
}

// overlayLoaderFor is overlayLoaderWith of the workflows that run on one of events.
func overlayLoaderFor(marked run.CIPlan, census map[string]run.Marker, unclassified *[]string, events []string) func(context.Context, string) (run.CIPlan, error) {
	classes := map[string]run.Marker{}
	// moved is each marked step by its job and its name (else what it runs) alone, for a step a
	// later change moved to another file; a key two marked steps of different classes share
	// matches nothing.
	moved := map[string]run.Marker{}
	shared := map[string]bool{}
	for _, s := range marked.Steps {
		if _, ok := classes[overlayKey(s)]; !ok {
			classes[overlayKey(s)] = s.Marker
		}
		k := movedKey(s)
		if prev, ok := moved[k]; ok && prev != s.Marker {
			shared[k] = true
		}
		moved[k] = s.Marker
	}
	return func(ctx context.Context, root string) (run.CIPlan, error) {
		*unclassified = nil
		return load(ctx, root, func(s *run.Step) run.Marker {
			if m, ok := classes[overlayKey(s)]; ok {
				return m
			}
			if m, ok := moved[movedKey(s)]; ok && !shared[movedKey(s)] {
				return m
			}
			if m, ok := census[censusKey(s)]; ok {
				return m
			}
			// A tool setup is a preparation, and transport out of scope, whatever tree it is in.
			if name, ok := run.RemoteName(s.Uses); ok {
				switch remoteActions[name] {
				case remoteSetup:
					return run.Marker{Class: run.ClassPrepare}
				case remoteTransport:
					return run.Marker{Class: run.ClassOutOfScope, Reason: "transport"}
				}
			}
			*unclassified = append(*unclassified, s.Identity)
			return run.Marker{Class: run.ClassOutOfScope, Reason: "no step of the marked definitions matches it"}
		}, events)
	}
}

// movedKey matches a step a later change moved to another file: its job and its name, else what
// it runs.
func movedKey(s *run.Step) string {
	return s.Job + "|" + overlayWhat(s)
}

// overlayKey is what matches one step to the same step of another tree.
func overlayKey(s *run.Step) string {
	return s.File + "|" + s.Job + "|" + overlayWhat(s)
}

// overlayWhat is a step's name, else the action it uses, else the hash of its script.
func overlayWhat(s *run.Step) string {
	switch {
	case s.Name != "":
		return "name:" + s.Name
	case s.Uses != "":
		name, _, _ := strings.Cut(s.Uses, "@")
		return "uses:" + name
	}
	sum := sha256.Sum256([]byte(s.Run))
	return "run:" + hex.EncodeToString(sum[:])
}

// unclassifiedFindings is a failed comparison for each recorded step no marked step matches: CI
// ran it under definitions this tree's markers do not classify, so nothing held it to CI's record.
func unclassifiedFindings(unclassified []string) []string {
	var out []string
	for _, id := range unclassified {
		out = append(out, "UNKNOWN: "+id+" matches no step of the marked definitions, so it is not compared")
	}
	return out
}

// planJob is the job of file named id in p, or nil.
func planJob(p run.CIPlan, file, id string) *run.Job {
	w := p.Workflows[file]
	if w == nil {
		return nil
	}
	for _, j := range w.Jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// ciStepAt is CI's record of the step of job at index, by the number ciNumber gives it.
func ciStepAt(job CIJob, index int) (CIStep, bool) {
	for _, s := range job.Steps {
		if s.Number == ciNumber(job, index) {
			return s, true
		}
	}
	return CIStep{}, false
}

// ciNumber is the number CI's record gives the step of job at index: "Set up job" is 1, and a
// job with service containers or a container has "Initialize containers" next.
func ciNumber(job CIJob, index int) int {
	for _, s := range job.Steps {
		if s.Name == "Initialize containers" {
			return index + 3
		}
	}
	return index + 2
}

// fullOfTree is full, the jobs of a full run whose head commit has the tree tree, when that is the
// tree the local run checked; else nil, so each lane-only check is not held to it.
func fullOfTree(local run.CIResult, full []CIJob, tree string) []CIJob {
	if tree == "" || tree != local.Selection.TreeID {
		return nil
	}
	return full
}

// CompareWithMergeGroup holds a local run of a merge group's own head, merged into the group's
// base (so the tree is the group's), to that group's run, which runs every check, the ones CI
// holds back on a pull request among them: each check or completion that ran here ran there,
// with the same verdict. It returns one line per disagreement, an incomplete local step being
// UNKNOWN, and the lane-only checks it compared.
func CompareWithMergeGroup(local run.CIResult, group []CIJob) (findings, lane []string) {
	jobs := latest(group)
	compared := 0
	for _, r := range local.Steps {
		if r.Index < 0 || (r.Class != string(run.ClassCheck) && r.Class != string(run.ClassCompletion)) || r.Status == run.StepNotApplicable {
			continue
		}
		job, onCI := jobs[r.Job]
		if isLive(r) || !onCI {
			// A live check is compared on today's pull requests; a job the group does not start
			// (a pull-request-only one) is compared in a pull request's run.
			continue
		}
		name := fmt.Sprintf("%s: %s (step %d)", r.Job, r.Name, ciNumber(job, r.Index))
		if r.Status == run.StepIncomplete {
			findings = append(findings, fmt.Sprintf("%s: UNKNOWN: the local run could not complete it (%s)", name, r.Reason))
			continue
		}
		ci, found := ciStepAt(job, r.Index)
		switch {
		case !found:
			findings = append(findings, fmt.Sprintf("%s: the merge group's run holds no such step", name))
			continue
		case !sameStep(r, ci):
			findings = append(findings, fmt.Sprintf("%s: the merge group's record names step %d %q, not this step", name, ci.Number, ci.Name))
			continue
		case stoppedBefore(job, ci):
			continue
		case !ci.ran():
			findings = append(findings, fmt.Sprintf("%s: the local run ran it and the merge group did not (%s)", name, ci.Conclusion))
			continue
		}
		compared++
		findings = append(findings, verdictFinding(name, r, ci)...)
		if r.SelectedBy == "lane" {
			lane = append(lane, name)
		}
	}
	if compared == 0 {
		findings = append(findings, "UNKNOWN: no step of the local run was held to the merge group's record, so nothing was compared")
	}
	return findings, lane
}

// CompareLive holds the live checks of a local run on today's pull request to its latest CI run:
// each check of liveJobs that ran here ran there with the same verdict. It returns one line per
// disagreement; no live check compared is UNKNOWN.
func CompareLive(local run.CIResult, pr []CIJob) []string {
	jobs := latest(pr)
	var findings []string
	compared := 0
	for _, r := range local.Steps {
		if !isLive(r) || r.Index < 0 || r.Class != string(run.ClassCheck) {
			continue
		}
		job := jobs[r.Job]
		name := fmt.Sprintf("%s: %s (step %d)", r.Job, r.Name, ciNumber(job, r.Index))
		ci, found := ciStepAt(job, r.Index)
		switch {
		case r.Status == run.StepIncomplete:
			findings = append(findings, fmt.Sprintf("%s: UNKNOWN: the local run could not complete it (%s)", name, r.Reason))
		case !found || !sameStep(r, ci):
			findings = append(findings, fmt.Sprintf("%s: the pull request's run holds no such step", name))
		case (r.Status != run.StepNotApplicable) != ci.ran():
			findings = append(findings, fmt.Sprintf("%s: it ran %v here and %v on CI (%s)", name, r.Status != run.StepNotApplicable, ci.ran(), ci.Conclusion))
		case ci.ran():
			compared++
			findings = append(findings, verdictFinding(name, r, ci)...)
		}
	}
	if compared == 0 {
		findings = append(findings, "UNKNOWN: no live check of the local run was held to the pull request's run")
	}
	return findings
}

// labelsAt is the labels pull request number of repo held at the time at (RFC 3339), replayed
// from the issue's labeled and unlabeled events, page by page (GitHub lists them oldest first),
// sorted.
func labelsAt(ctx context.Context, gh, repo string, number int, at string) ([]string, error) {
	type issueEvent struct {
		Event string `json:"event"`
		Label struct {
			Name string `json:"name"`
		} `json:"label"`
		CreatedAt string `json:"created_at"`
	}
	held := map[string]bool{}
	for page := 1; ; page++ {
		var events []issueEvent
		if err := ghRetry(ctx, gh, fmt.Sprintf("repos/%s/issues/%d/events?per_page=100&page=%d", repo, number, page), &events); err != nil {
			return nil, err
		}
		for _, e := range events {
			if e.CreatedAt > at {
				continue
			}
			switch e.Event {
			case "labeled":
				held[e.Label.Name] = true
			case "unlabeled":
				delete(held, e.Label.Name)
			}
		}
		if len(events) < 100 {
			return slices.Sorted(maps.Keys(held)), nil
		}
	}
}

// ghArgsJSON runs `gh api <args>` and decodes its standard output into v.
func ghArgsJSON(ctx context.Context, gh string, args []string, v any) error {
	name := "gh api " + strings.Join(args, " ")
	out, err := proc.Output(ctx, proc.Command{ID: name, Args: append([]string{gh, "api"}, args...), Timeout: time.Minute})
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return fmt.Errorf("%s printed no JSON of the expected shape: %w", name, err)
	}
	return nil
}

// pullAt is pull request number of repo as a run at the time at saw it: its base branch then
// (baseAt), the base sha GitHub holds for it, and its labels then (labelsAt).
func pullAt(ctx context.Context, gh, repo string, number int, at string) (*PullRequest, error) {
	var pull struct {
		Base struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
	}
	if err := ghRetry(ctx, gh, fmt.Sprintf("repos/%s/pulls/%d", repo, number), &pull); err != nil {
		return nil, err
	}
	base, err := baseAt(ctx, gh, repo, number, at, pull.Base.Ref)
	if err != nil {
		return nil, err
	}
	labels, err := labelsAt(ctx, gh, repo, number, at)
	if err != nil {
		return nil, err
	}
	// GitHub keeps a pull request's base sha from its opening, or its last base change, which
	// the run's event carried; a base that changed after the run leaves it unknown, and the
	// event takes the target's.
	baseSHA := pull.Base.SHA
	if base != pull.Base.Ref {
		baseSHA = ""
	}
	return &PullRequest{Number: number, Base: base, BaseSHA: baseSHA, Labels: labels}, nil
}

// baseChanges lists a pull request's base changes, oldest first: a person's
// (BaseRefChangedEvent) and GitHub's own when a stacked pull request's base branch merged
// (AutomaticBaseChangeSucceededEvent), each with the branch it left. REST's issue events carry
// neither branch name.
const baseChanges = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      timelineItems(itemTypes: [BASE_REF_CHANGED_EVENT, AUTOMATIC_BASE_CHANGE_SUCCEEDED_EVENT], first: 100) {
        filteredCount
        nodes {
          ... on BaseRefChangedEvent { createdAt previousRefName }
          ... on AutomaticBaseChangeSucceededEvent { createdAt oldBase }
        }
      }
    }
  }
}`

// baseAt is the base branch pull request number of repo had at the time at (RFC 3339): the
// branch the first base change after at left, else current, the base it has now.
func baseAt(ctx context.Context, gh, repo string, number int, at, current string) (string, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var page struct {
		Data struct {
			Repository struct {
				PullRequest struct {
					TimelineItems struct {
						FilteredCount int `json:"filteredCount"`
						Nodes         []struct {
							CreatedAt       string `json:"createdAt"`
							PreviousRefName string `json:"previousRefName"`
							OldBase         string `json:"oldBase"`
						} `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	args := []string{"graphql", "-f", "query=" + baseChanges, "-f", "owner=" + owner, "-f", "name=" + name, "-F", fmt.Sprintf("number=%d", number)}
	if err := ghRetryArgs(ctx, gh, args, &page); err != nil {
		return "", err
	}
	items := page.Data.Repository.PullRequest.TimelineItems
	if items.FilteredCount != len(items.Nodes) {
		return "", fmt.Errorf("#%d has %d base changes and GitHub listed %d, so its base at %s cannot be replayed", number, items.FilteredCount, len(items.Nodes), at)
	}
	for _, n := range items.Nodes {
		if n.CreatedAt <= at {
			continue
		}
		if left := n.PreviousRefName + n.OldBase; left != "" {
			return left, nil
		}
		return "", fmt.Errorf("#%d's base change at %s names no branch it left", number, n.CreatedAt)
	}
	return current, nil
}

// loadCensus reads testdata/overlay-census.json: each row's census key and class. A row with a
// class the loader does not know, no rule, no line it rests on, or a key another row has is
// refused.
func loadCensus() (map[string]run.Marker, error) {
	raw, err := os.ReadFile(filepath.Join("testdata", "overlay-census.json"))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Rows []map[string]any `json:"rows"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	out := map[string]run.Marker{}
	for i, r := range doc.Rows {
		key, _ := r["key"].(string)
		class, _ := r["class"].(string)
		reason, _ := r["reason"].(string)
		rule, _ := r["rule"].(string)
		rests, _ := r["rests_on"].(string)
		m := run.Marker{Class: run.Class(class), Reason: reason}
		switch {
		case key == "" || rule == "" || rests == "":
			return nil, fmt.Errorf("census row %d names no key, rule or line it rests on", i)
		case m.Class != run.ClassCheck && m.Class != run.ClassPrepare && m.Class != run.ClassCompletion && m.Class != run.ClassOutOfScope:
			return nil, fmt.Errorf("census row %d (%s) names the class %q", i, key, class)
		case m.Class == run.ClassOutOfScope && reason == "":
			return nil, fmt.Errorf("census row %d (%s) is out of scope with no reason", i, key)
		}
		if _, ok := out[key]; ok {
			return nil, fmt.Errorf("census row %d repeats the key %s", i, key)
		}
		out[key] = m
	}
	return out, nil
}

// baseHeld is nil when origin of the clone dir holds the branch base that run id tested against.
// A base origin no longer holds is UNKNOWN: the merge CI tested cannot be made again from it.
func baseHeld(ctx context.Context, dir string, id int64, base string) error {
	cmd := proc.Command{ID: "git ls-remote " + base, Args: []string{"git", "-C", dir, "ls-remote", "--exit-code", "origin", "refs/heads/" + base}, Timeout: time.Minute}
	r, err := proc.RunCommand(ctx, cmd)
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", cmd.ID, err)
	case r.StartErr != nil || r.Incomplete != "":
		return fmt.Errorf("%s did not run: %v %s", cmd.ID, r.StartErr, r.Incomplete)
	case r.ExitCode == 0 && strings.TrimSpace(r.Stdout) != "":
		return nil
	case r.ExitCode == 2:
		// --exit-code: origin answered, and holds no such ref.
		return fmt.Errorf("UNKNOWN: run %d tested against %s, its pull request's base then, which origin no longer holds", id, base)
	}
	return fmt.Errorf("%s: exit %d: %s", cmd.ID, r.ExitCode, strings.TrimSpace(r.Stderr))
}

// KeepSecretJobs leaves the jobs of plan holding a step whose environment reads the secret name,
// the call jobs whose workflow holds one, and every job they need; it skips every other job (its
// if: becomes false). It returns the place (stepPlace) of each step that reads it: none for a
// plan that holds no such step, every job of which is skipped.
func KeepSecretJobs(plan *run.CIPlan, name string) (map[string]bool, error) {
	secretRead := regexp.MustCompile(`(?i)^\$\{\{\s*secrets\.` + regexp.QuoteMeta(name) + `\s*\}\}$`)
	steps := map[string]bool{}
	keep := map[*run.Job]bool{}
	held := map[*run.Workflow]bool{}
	var holds func(w *run.Workflow) bool
	holds = func(w *run.Workflow) bool {
		if h, ok := held[w]; ok {
			return h
		}
		held[w] = false
		for _, j := range w.Jobs {
			if j.Called != nil && holds(j.Called) {
				keep[j] = true
			}
			for _, s := range j.Steps {
				for _, v := range s.Env {
					if secretRead.MatchString(strings.TrimSpace(v)) {
						steps[stepPlace(s.File, s.Line)], keep[j] = true, true
					}
				}
			}
			held[w] = held[w] || keep[j]
		}
		return held[w]
	}
	// A job a kept job needs runs whole: a needed call job with every job of its workflow.
	var keepAll func(w *run.Workflow)
	keepAll = func(w *run.Workflow) {
		for _, j := range w.Jobs {
			keep[j] = true
			if j.Called != nil {
				keepAll(j.Called)
			}
		}
	}
	for _, w := range plan.Roots {
		holds(w)
	}
	for _, w := range plan.Workflows {
		for changed := true; changed; {
			changed = false
			for _, j := range w.Jobs {
				if !keep[j] {
					continue
				}
				for _, need := range j.Needs {
					for _, n := range w.Jobs {
						if n.ID == need && !keep[n] {
							keep[n], changed = true, true
							if n.Called != nil {
								keepAll(n.Called)
							}
						}
					}
				}
			}
		}
	}
	for _, w := range plan.Workflows {
		for _, j := range w.Jobs {
			if !keep[j] {
				j.If = "false"
			}
		}
	}
	return steps, nil
}

// addedTermBroker writes into dir a secrets broker client named agent-secrets that runs real and
// hands secret with one more line, term: the break of the private-name family. It returns its path.
func addedTermBroker(dir, real, secret, term string) (string, error) {
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	add := secret + `=$(printf '%s\n%s' "$` + secret + `" ` + q(term) + `); export ` + secret + `; exec "$@"`
	script := "#!/bin/sh\n" +
		"add=\nfor a in \"$@\"; do [ \"$a\" = -- ] && break; [ \"$a\" = " + secret + " ] && add=1; done\n" +
		"[ -n \"$add\" ] || exec " + q(real) + " \"$@\"\n" +
		"names=\nwhile [ \"$1\" != -- ]; do names=\"$names $1\"; shift; done\nshift\n" +
		"# shellcheck disable=SC2086\nexec " + q(real) + " $names -- sh -c " + q(add) + " sh \"$@\"\n"
	bin := filepath.Join(dir, "agent-secrets")
	return bin, os.WriteFile(bin, []byte(script), 0o755)
}

// refusingBroker writes into dir a secrets broker client named agent-secrets that refuses every
// request, as the broker does a secret it does not hold. It returns its path.
func refusingBroker(dir string) (string, error) {
	bin := filepath.Join(dir, "agent-secrets")
	script := "#!/bin/sh\necho \"agent-secrets: UNKNOWN_SECRET: the parity control's broker holds no secret\" >&2\nexit 1\n"
	return bin, os.WriteFile(bin, []byte(script), 0o755)
}

// stepPlace is where a step is defined, its file and line: a result carries both, while its
// identity is its job node's (a called workflow's step is named under the call).
func stepPlace(file string, line int) string {
	return fmt.Sprintf("%s:%d", file, line)
}

// onlySteps is res with the results of the steps at places (stepPlace) alone.
func onlySteps(res run.CIResult, places map[string]bool) run.CIResult {
	var kept []run.StepResult
	for _, r := range res.Steps {
		if places[stepPlace(r.File, r.Line)] {
			kept = append(kept, r)
		}
	}
	res.Steps = kept
	return res
}

// noneRefusedPassed is nil when results holds a step and none of them passed: the control of a
// broker that refuses the secret.
func noneRefusedPassed(results []run.StepResult) error {
	if len(results) == 0 {
		return fmt.Errorf("UNKNOWN: the run holds no result of a step that reads the secret, so the control checked nothing")
	}
	for _, r := range results {
		if r.Status == run.StepPassed {
			return fmt.Errorf("with a broker that refuses the secret, %s passed", r.Name)
		}
	}
	return nil
}

// termTheTreeHolds is a term the private-name scan finds in a few files of the checkout dir: the
// first require line of packages/daemon/go.mod, its module and version.
func termTheTreeHolds(ctx context.Context, dir string) (string, error) {
	mod, err := os.ReadFile(filepath.Join(dir, "packages", "daemon", "go.mod"))
	if err != nil {
		return "", fmt.Errorf("UNKNOWN: the checkout holds no packages/daemon/go.mod to take the control's term from: %w", err)
	}
	inRequire := false
	for _, line := range strings.Split(string(mod), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "require (":
			inRequire = true
		case line == ")":
			inRequire = false
		case inRequire && line != "" && !strings.HasPrefix(line, "//"):
			if f := strings.Fields(line); len(f) >= 2 {
				return f[0] + " " + f[1], nil
			}
		}
	}
	return "", fmt.Errorf("UNKNOWN: packages/daemon/go.mod holds no require line to take the control's term from")
}

// verdictFindings are the findings of findings that name a verdict, not an UNKNOWN.
func verdictFindings(findings []string) []string {
	var out []string
	for _, f := range findings {
		if !strings.Contains(f, "UNKNOWN") {
			out = append(out, f)
		}
	}
	return out
}

// HeadRuns is the id of the latest completed run of head for event, by its workflow's path: the
// CI record of each root workflow a push starts besides the one the driver was given, and of each
// pull_request_target workflow.
func HeadRuns(ctx context.Context, gh, repo, head, event string) (map[string]int64, error) {
	var page struct {
		Runs []struct {
			ID        int64  `json:"id"`
			Path      string `json:"path"`
			CreatedAt string `json:"created_at"`
			Status    string `json:"status"`
		} `json:"workflow_runs"`
	}
	if err := ghRetry(ctx, gh, fmt.Sprintf("repos/%s/actions/runs?head_sha=%s&event=%s&per_page=100", repo, head, event), &page); err != nil {
		return nil, err
	}
	runs, at := map[string]int64{}, map[string]string{}
	for _, r := range page.Runs {
		if r.Status == "completed" && r.CreatedAt > at[r.Path] {
			runs[r.Path], at[r.Path] = r.ID, r.CreatedAt
		}
	}
	return runs, nil
}

// overlayTargetLoader is overlayLoader of a recorded tree's pull_request_target workflows, each
// step's class from marked, today's target plan (LoadTarget).
func overlayTargetLoader(marked run.CIPlan, unclassified *[]string) func(context.Context, string) (run.CIPlan, error) {
	return overlayLoaderOf(marked, unclassified, targetEvents)
}

// draftAt reports whether pull request number of repo was a draft at the time at (RFC 3339):
// its convert_to_draft and ready_for_review events replayed, from the state the first of them
// changed, or its state now when it has none.
func draftAt(ctx context.Context, gh, repo string, number int, at string) (bool, error) {
	var pull struct {
		Draft bool `json:"draft"`
	}
	if err := ghRetry(ctx, gh, fmt.Sprintf("repos/%s/pulls/%d", repo, number), &pull); err != nil {
		return false, err
	}
	type event struct {
		Event     string `json:"event"`
		CreatedAt string `json:"created_at"`
	}
	var changes []event
	for page := 1; ; page++ {
		var events []event
		if err := ghRetry(ctx, gh, fmt.Sprintf("repos/%s/issues/%d/events?per_page=100&page=%d", repo, number, page), &events); err != nil {
			return false, err
		}
		for _, e := range events {
			if e.Event == "convert_to_draft" || e.Event == "ready_for_review" {
				changes = append(changes, e)
			}
		}
		if len(events) < 100 {
			break
		}
	}
	if len(changes) == 0 {
		return pull.Draft, nil
	}
	draft := changes[0].Event == "ready_for_review"
	for _, e := range changes {
		if e.CreatedAt > at {
			break
		}
		draft = e.Event == "convert_to_draft"
	}
	return draft, nil
}

// missFindings is a finding for each read of GitHub the records could not answer, one line each
// of the misses file ("<job>\t<arguments>"), but a live job's (liveJobs), which is compared on
// today's pull requests and never with a record.
func missFindings(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		job, args, ok := strings.Cut(line, "\t")
		if !ok {
			job, args = "", line
		}
		if liveJobs[job] {
			continue
		}
		if job == "" {
			job = "an unnamed job"
		}
		out = append(out, fmt.Sprintf("UNKNOWN: a step of %s read gh %s, which the records do not hold", job, args))
	}
	return out
}

// routerUnreplayable names the router job's (changes') step that failed only because the records
// cannot replay it: the run's selection is then unknown.
func routerUnreplayable(res run.CIResult) (string, bool) {
	for _, r := range res.Steps {
		if r.Job != "changes" || r.Status != run.StepFailed {
			continue
		}
		if why := unreplayable(r); why != "" {
			return fmt.Sprintf("UNKNOWN: the router's step %s failed because %s, so the run's selection, and every check it would select, is unknown", r.Name, why), true
		}
	}
	return "", false
}

// ciRouterCancelled names a CI record whose router job (changes) was cancelled in its latest
// attempt: CI's selection never happened, so no check of the run is judged.
func ciRouterCancelled(jobs []CIJob) (string, bool) {
	if router, ok := latest(jobs)["changes"]; ok && router.Conclusion == "cancelled" {
		return "UNKNOWN: CI's run was cancelled before its router (changes) decided, so it judged no check the router selects", true
	}
	return "", false
}

// byRoot parts res by the root workflow each step's identity begins with: a called workflow's
// steps under the root that calls it.
func byRoot(res run.CIResult) map[string]run.CIResult {
	out := map[string]run.CIResult{}
	for _, r := range res.Steps {
		root, _, _ := strings.Cut(r.Identity, "#")
		part, ok := out[root]
		if !ok {
			part = res
			part.Steps = nil
		}
		part.Steps = append(part.Steps, r)
		out[root] = part
	}
	return out
}

// ranAny reports whether a step of res ran here.
func ranAny(res run.CIResult) bool {
	return slices.ContainsFunc(res.Steps, func(r run.StepResult) bool { return r.Status != run.StepNotApplicable })
}

// NoJobsError is a run that holds no job in any attempt.
type NoJobsError struct {
	Run      int64
	Attempts int
}

func (e *NoJobsError) Error() string {
	return fmt.Sprintf("UNKNOWN: run %d holds no job in any of its %d attempts", e.Run, e.Attempts)
}

package prepush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// Options is one prepush run.
type Options struct {
	// Repo is the caller checkout; "" is the repository holding the working directory.
	Repo string
	// Target is the branch the change merges into; "" is the open pull request's base, else main.
	Target string
	// loadTarget, when set, reads the target's pull_request_target workflows in place of
	// LoadTarget (the parity driver's overlay of a tree recorded before the markers).
	loadTarget func(context.Context, string) (run.CIPlan, error)
	// mutateTarget, when set, changes the target's plan before it runs, as mutate does the pull
	// request's (the parity driver's secret mode).
	mutateTarget func(*run.CIPlan) error
	// Out, when set, is where the run's result is written as JSON. It is never read.
	Out string
	// Jobs bounds the step processes that run at once; 0 is defaultJobs of this machine's CPUs and
	// memory.
	Jobs int
	// GH is the gh program that reads the pull request and the repository's variables, and that
	// answers the steps' reads of GitHub through their gh shim (startStepShims); with "" nothing is
	// read from GitHub, and a step that runs gh is incomplete.
	GH string

	// For the package's tests: repository is the GitHub repository, owner/name ("" is read from
	// the caller's origin URL); overrides replace local actions, and runnerBin the runner image's
	// tool directories (the pinned Node); targetCommit holds the target to one commit of Target's
	// history (a CI run's merge base, for the parity driver); selectOnly decides every step
	// outside the router without running it; mutate changes the loaded definitions, for the
	// parity driver's post-selector controls; load, when set, reads the definitions in Load's
	// place (the parity driver's overlay for a tree recorded before the markers).
	repository   string
	overrides    map[string]run.LocalAction
	runnerBin    []string
	targetCommit string
	selectOnly   bool
	mutate       func(*run.CIPlan) error
	load         func(context.Context, string) (run.CIPlan, error)
	// pull, for the parity driver, is the pull request as a recorded run saw it (its labels then),
	// in place of the one GitHub holds now.
	pull *PullRequest
}

// runnerPath is the PATH of a GitHub-hosted Ubuntu runner before any step adds to it: no tool of
// this machine's own PATH stands in for one a step installs.
var runnerPath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// passed is the environment a step takes from this process: locale, identity, proxies and
// certificates, which reach the network as this machine does and change no verdict.
var passed = []string{"USER", "LOGNAME", "TZ", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// hostOS is the operating system this process runs on.
var hostOS = runtime.GOOS

// Run checks the change the caller's HEAD makes: it locks the checkout's execution tree, fetches
// the target, builds the merge of HEAD into it, reads CI's definitions from that merge, builds
// the pull request event, and runs through run.ExecuteCI every check CI selects for the change,
// with CI's commands, tools and conditions. It prints a summary to stdout and each step's start
// and end to stderr, and writes the result to o.Out. A result whose caller HEAD moved while the
// checks ran is incomplete: it judged a head that is no longer the one to push. So is one whose
// pull request could not be read: its number, labels and base decide what CI selects. A run
// that cannot start its checks writes an incomplete result naming why. It runs on Linux alone:
// the tools the pinned images hold are Linux programs.
func Run(ctx context.Context, o Options, stdout, stderr io.Writer) (run.CIResult, error) {
	if hostOS != "linux" {
		err := fmt.Errorf("quality prepush runs on Linux alone, and this is %s: run it in the Linux checkout you push from (over SSH from a laptop)", hostOS)
		writeIncomplete(o.Out, err)
		return run.CIResult{}, err
	}
	res, err := check(ctx, o, stdout, stderr)
	if err != nil {
		writeIncomplete(o.Out, err)
	}
	return res, err
}

// writeIncomplete writes, to out when one is named, the result of a run whose checks could not
// start: incomplete, with why.
func writeIncomplete(out string, cause error) {
	if out == "" {
		return
	}
	if err := WriteJSON(out, run.CIResult{Verdict: run.StepIncomplete, Reasons: []string{cause.Error()}}); err != nil {
		fmt.Fprintf(os.Stderr, "quality prepush: write %s: %v\n", out, err)
	}
}

func check(ctx context.Context, o Options, stdout, stderr io.Writer) (run.CIResult, error) {
	repo, err := callerRoot(ctx, o.Repo)
	if err != nil {
		return run.CIResult{}, err
	}
	tree, err := gitx.OpenTree(ctx, repo)
	if err != nil {
		return run.CIResult{}, err
	}
	defer tree.Close()
	var notes, unknown []string
	repository := o.repository
	if repository == "" {
		origin, err := gitx.Run(ctx, repo, nil, "config", "--get", "remote.origin.url")
		if err != nil {
			return run.CIResult{}, fmt.Errorf("%s has no origin to name its repository: %w", repo, err)
		}
		if repository, err = Repository(string(origin)); err != nil {
			return run.CIResult{}, err
		}
	}
	branch := strings.TrimSpace(gitx.Value(ctx, repo, "symbolic-ref", "--short", "-q", "HEAD"))
	var pr *PullRequest
	switch {
	case o.pull != nil:
		pr = o.pull
	case o.GH == "":
		unknown = append(unknown, "no gh is on PATH, so whether this branch has a pull request, and its number, labels and base, are unknown")
	case branch == "":
		unknown = append(unknown, "HEAD is detached, so no pull request of a branch can be read: its number, labels and base are unknown")
	default:
		if pr, err = ReadPullRequest(ctx, o.GH, repository, branch, o.Target); err != nil {
			unknown = append(unknown, "the pull request could not be read, so its number, labels and base are unknown: "+err.Error())
		}
	}
	target := o.Target
	if target == "" {
		target = "main"
		if pr != nil {
			target = pr.Base
		}
	}
	var checked gitx.Checked
	if o.targetCommit != "" {
		checked, err = tree.CheckCommit(ctx, target, o.targetCommit)
	} else {
		checked, err = tree.Check(ctx, target)
	}
	if err != nil {
		return run.CIResult{}, err
	}
	// The run's files (each job's runner temp, logs, artifacts) live beside the tree, on its disk:
	// a pod's TMPDIR can be memory (gVisor's root filesystem), where a cross-compile's build cache
	// alone would take two gigabytes of the pod's memory limit.
	runs := filepath.Join(filepath.Dir(tree.Dir), "runs")
	if err := os.MkdirAll(runs, 0o755); err != nil {
		return run.CIResult{}, err
	}
	inv, err := os.MkdirTemp(runs, "run-*")
	if err != nil {
		return run.CIResult{}, err
	}
	// Under the tree's lock no other run of the checkout is live: an earlier run that was killed
	// (OOM, SIGKILL) left its scratch, which goes, and only the newest keptRuns runs keep logs.
	pruneRuns(runs, inv, stderr)
	// A run that stops before its jobs start has no logs to keep: its directory goes.
	started := false
	defer func() {
		if !started {
			removeTree(inv, stderr)
		}
	}()
	loadPlan := Load
	if o.load != nil {
		loadPlan = o.load
	}
	plan, err := loadPlan(ctx, tree.Dir)
	if err != nil {
		return run.CIResult{}, fmt.Errorf("the checked merge %s: %w", checked.Merge, err)
	}
	if o.mutate != nil {
		if err := o.mutate(&plan); err != nil {
			return run.CIResult{}, fmt.Errorf("the control's change of the definitions: %w", err)
		}
	}
	changed, err := ChangedFiles(ctx, tree.Dir, checked.MergeBase, checked.Head)
	if err != nil {
		return run.CIResult{}, err
	}
	var vars map[string]string
	varsRead := false
	var repositoryID int64
	if o.GH != "" {
		if vars, err = ReadVariables(ctx, o.GH, repository); err != nil {
			notes = append(notes, "the repository's variables could not be read, so a step that reads one is incomplete: "+err.Error())
		} else {
			varsRead = true
		}
		if repositoryID, err = ReadRepositoryID(ctx, o.GH, repository); err != nil {
			notes = append(notes, "the repository's id could not be read, so a condition that reads a repo id is unknown: "+err.Error())
		}
	}
	defaultBranch := strings.TrimPrefix(strings.TrimSpace(gitx.Value(ctx, repo, "symbolic-ref", "-q", "refs/remotes/origin/HEAD")), "refs/remotes/origin/")
	// The title the squash makes main's commit subject: the open pull request's, else the head
	// commit's subject.
	title := strings.TrimSpace(gitx.Value(ctx, tree.Dir, "log", "-1", "--format=%s", checked.Head))
	if pr != nil {
		title = pr.Title
	}
	sel, err := Event(EventInputs{
		Checked: checked, Repository: repository, Branch: branch, DefaultBranch: defaultBranch, PullRequest: pr,
		Vars: vars, VarsRead: varsRead, Workspace: tree.Dir, EventPath: filepath.Join(inv, "event.json"), Changed: len(changed),
		Title: title, RepositoryID: repositoryID,
	})
	if err != nil {
		return run.CIResult{}, err
	}
	selectRepo := filepath.Join(inv, "select.git")
	if err := SelectionRepo(ctx, tree.Dir, selectRepo, checked.Head); err != nil {
		return run.CIResult{}, err
	}
	cache, err := fetch.DefaultCache()
	if err != nil {
		return run.CIResult{}, err
	}
	// A GitHub runner's image holds programs that steps run with no setup step of their own. The
	// ones the worker image pins (Node, yq) come from those pins; gh is the run's shim of GH; the
	// host prerequisites
	// README.md lists come from this machine, each version recorded; any other the census names
	// and this machine lacks is a shim that leaves its step incomplete (missing.go).
	runnerBin := o.runnerBin
	if runnerBin == nil {
		if runnerBin, err = runnerTools(ctx, cache, tree.Dir); err != nil {
			return run.CIResult{}, err
		}
	}
	basePath := append(slices.Clone(runnerBin), runnerPath...)
	hostVersion, hostNotes, hostMissing := hostVersions(ctx, basePath)
	notes = append(notes, hostNotes...)
	for _, m := range hostMissing {
		if m == "PyYAML" {
			// A Python module has no program a shim could stand in for.
			unknown = append(unknown, "the host prerequisite PyYAML is missing from the runner PATH's python3, so every check that imports it is unknown")
			continue
		}
		notes = append(notes, fmt.Sprintf("host %s is not on the runner PATH: a shim makes a check that runs it incomplete", m))
	}
	missingBin, err := missingShims(inv, basePath)
	if err != nil {
		return run.CIResult{}, err
	}
	basePath = append(basePath, missingBin)
	actions := LocalActions(cache, tree.Dir, &Artifacts{Dir: filepath.Join(inv, "artifacts")})
	actions["dorny/paths-filter"] = pinnedPathsFilter(cache, selectRepo, checked.MergeBase)
	maps.Copy(actions, o.overrides)
	bin, ghEnv, stopShims, err := startStepShims(ctx, inv, o.GH, repository, stderr)
	if err != nil {
		return run.CIResult{}, err
	}
	defer stopShims()
	var baseEnv []string
	for _, k := range passed {
		if v, ok := os.LookupEnv(k); ok {
			baseEnv = append(baseEnv, k+"="+v)
		}
	}
	token, err := tree.StartRun()
	if err != nil {
		return run.CIResult{}, err
	}
	baseEnv = append(baseEnv, "LANG=C.UTF-8", "QUALITY_PREPUSH_TOOL_CACHE="+cache.Dir, MissingEnv+"="+missingBin, gitx.RunTokenEnv+"="+token)
	if ghEnv != "" {
		baseEnv = append(baseEnv, ghEnv)
	}
	// The steps' TMPDIR, and the run's own captures and scripts, are the run's, beside the tree.
	tmp := filepath.Join(inv, "tmp")
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return run.CIResult{}, err
	}
	baseEnv = append(baseEnv, "TMPDIR="+tmp)
	runIncomplete := filepath.Join(inv, "run-incomplete")
	if err := os.WriteFile(runIncomplete, nil, 0o644); err != nil {
		return run.CIResult{}, err
	}
	var secret func([]string) ([]string, []string, error)
	client, err := exec.LookPath("agent-secrets")
	if err == nil {
		// A mise shim resolves through mise and the person's HOME, which a step's own HOME is not.
		client, err = brokerClient(ctx, client)
	}
	if err == nil {
		var brokerEnv []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "AGENT_SECRETS_") || strings.HasPrefix(kv, "OMP_SESSION_ID=") {
				brokerEnv = append(brokerEnv, kv)
			}
		}
		secret = BrokerSecrets(client, brokerEnv)
		sel.Contexts.Secrets = map[string]string{"PRIVATE_NAME_TERMS": ""}
	} else {
		notes = append(notes, "no broker client a step can run is on PATH, so a step that reads a secret is incomplete: "+err.Error())
	}
	jobs := o.Jobs
	if jobs <= 0 {
		// GOMAXPROCS is the CPUs this process may use, a container's CPU limit among them.
		jobs = defaultJobs(runtime.GOMAXPROCS(0), machineMemory())
	}
	started = true
	execOpts := run.ExecOptions{
		Workspace: tree.Dir, Home: filepath.Join(filepath.Dir(tree.Dir), "home"), Out: inv, Jobs: jobs,
		Path: []string{bin}, BasePath: basePath, BaseEnv: baseEnv, TempDir: tmp, StepEnv: stepEnv,
		Actions: actions, Secret: secret, Changed: changed, Log: stderr, RunIncomplete: runIncomplete, SelectOnly: o.selectOnly,
		RecordGroup: tree.RecordGroup, RunToken: token,
		// A step of the local memory table holds a few GiB: it runs alone.
		Exclusive: func(s *run.Step) bool { return len(stepEnv(s, nil)) > 0 },
	}
	res, err := run.ExecuteCI(ctx, plan, sel, execOpts)
	if err == nil {
		err = runTargetWorkflows(ctx, tree.Dir, checked, sel, execOpts, o.loadTarget, o.mutateTarget, &res)
	}
	if endErr := tree.EndRun(); endErr != nil {
		fmt.Fprintf(stderr, "quality prepush: empty the record of this run's process groups: %v\n", endErr)
	}
	cleanScratch(inv, stderr)
	if err != nil {
		return run.CIResult{}, err
	}
	res.Notes, res.Logs, res.HostTools = notes, inv, hostVersion
	incomplete := func(reasons ...string) {
		if res.Verdict != run.StepFailed {
			res.Verdict = run.StepIncomplete
		}
		res.Reasons = append(res.Reasons, reasons...)
	}
	if len(unknown) > 0 {
		incomplete(unknown...)
	}
	if now, err := tree.CallerHead(ctx); err != nil || now != checked.Head {
		incomplete(movedHead(checked.Head, now, err))
	}
	if o.Out != "" {
		if err := WriteJSON(o.Out, res); err != nil {
			return res, err
		}
	}
	summary(stdout, res)
	return res, nil
}

// movedHead is why a run whose caller HEAD moved, or could not be read again, judged no head to
// push.
func movedHead(checked, now string, err error) string {
	if err != nil {
		return fmt.Sprintf("the caller's HEAD could not be read again after the checks of %s ran: %v", checked, err)
	}
	return fmt.Sprintf("the caller's HEAD moved from %s to %s while the checks ran, so they judged a head that is not the one to push", checked, now)
}

// oneCompile is the setting of a Go step whose compiles each hold several GiB: one compile at a
// time, and a 3 GiB soft heap limit.
var oneCompile = map[string]string{"GOFLAGS": "-p=1", "GOMEMLIMIT": "3GiB"}

// localStepEnv sets in a step's environment, by the step (file#job/name), what keeps it within
// the default issue pod's memory (2 CPU, 8Gi) with its verdict unchanged. GOFLAGS is added after
// the step's own flags; any other name replaces the step's value. None changes what a check finds.
var localStepEnv = map[string]map[string]string{
	// One compile of this vet's live-test packages (pulumilive) holds about 5.5 GiB live. With two
	// compiles at once and Go's default GC the vet's processes held 10.1 GiB at peak on a cold
	// build cache, and the run was OOMKilled in an 8Gi pod; with one compile at a time and a 3 GiB
	// soft limit they held 6.1 GiB, one compile 5.9 GiB. Vet's findings do not change.
	".github/workflows/ci-job-envoy-infra-go.yaml#envoy-infra-build/Vet envoy-infra for darwin, its live-test tags included": oneCompile,
	// The same vet for linux: 10.2 GiB at peak with two compiles and the default GC, 5.3 GiB with
	// one and the 3 GiB soft limit.
	".github/workflows/ci-job-envoy-infra-go.yaml#envoy-infra-build/Vet envoy-infra, its live-test tags included": oneCompile,
	// The notices step cross-builds envoy-infra's commands for each release target: for darwin,
	// 10.2 GiB at peak with two compiles and the default GC, 5.4 GiB with one and the 3 GiB soft
	// limit. The builds and the notices do not change.
	".github/workflows/ci-job-lint.yaml#lint/Check every Go release archive's third-party notices can be written and the cross-built commands compile": oneCompile,
}

// stepEnv is run.ExecOptions.StepEnv over localStepEnv: the entry of the step's identity, else
// the one entry of its name under another file or job (a job renamed or moved to a file of its
// own since, as a recorded tree's is), and none when two entries share that name.
func stepEnv(s *run.Step, env map[string]string) map[string]string {
	add, ok := localStepEnv[s.File+"#"+s.Job+"/"+s.Name]
	if !ok {
		var found []map[string]string
		for key, v := range localStepEnv {
			_, jobAndName, _ := strings.Cut(key, "#")
			if _, name, _ := strings.Cut(jobAndName, "/"); name == s.Name {
				found = append(found, v)
			}
		}
		if len(found) == 1 {
			add = found[0]
		}
	}
	out := map[string]string{}
	for k, v := range add {
		if old := env[k]; old != "" && k == "GOFLAGS" {
			v = old + " " + v
		}
		out[k] = v
	}
	return out
}

// keptRuns is how many runs of a checkout keep their step logs beside its tree.
const keptRuns = 20

// pruneRuns removes the scratch of every run under runs but the new one, current, and the whole
// directory of each run older than the newest keptRuns, current among them. It is called under
// the tree's lock, so none of them is live.
func pruneRuns(runs, current string, stderr io.Writer) {
	entries, err := os.ReadDir(runs)
	if err != nil {
		fmt.Fprintf(stderr, "quality prepush: read %s: %v\n", runs, err)
		return
	}
	type earlier struct {
		path string
		at   time.Time
	}
	var all []earlier
	for _, e := range entries {
		path := filepath.Join(runs, e.Name())
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "run-") || path == current {
			continue
		}
		cleanScratch(path, stderr)
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		all = append(all, earlier{path, info.ModTime()})
	}
	slices.SortFunc(all, func(a, b earlier) int { return b.at.Compare(a.at) })
	for i, r := range all {
		if i >= keptRuns-1 {
			removeTree(r.path, stderr)
		}
	}
}

// cleanScratch removes what a run wrote beside its step logs (each job's runner temp, its
// artifacts, its selection repository and shims), which can be gigabytes: a Go build cache of a
// cross-compile alone is two. The logs stay, under jobs/*/logs.
func cleanScratch(inv string, stderr io.Writer) {
	entries, err := os.ReadDir(inv)
	if err != nil {
		return
	}
	for _, e := range entries {
		p := filepath.Join(inv, e.Name())
		if e.Name() != "jobs" {
			removeTree(p, stderr)
			continue
		}
		jobs, err := os.ReadDir(p)
		if err != nil {
			continue
		}
		for _, j := range jobs {
			parts, err := os.ReadDir(filepath.Join(p, j.Name()))
			if err != nil {
				continue
			}
			for _, part := range parts {
				if part.Name() != "logs" {
					removeTree(filepath.Join(p, j.Name(), part.Name()), stderr)
				}
			}
		}
	}
}

// removeTree removes path whole, making each directory writable first: the Go module cache a
// step fills is read-only.
func removeTree(path string, stderr io.Writer) {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
	if err := os.RemoveAll(path); err != nil {
		fmt.Fprintf(stderr, "quality prepush: remove %s: %v\n", path, err)
	}
}

func callerRoot(ctx context.Context, dir string) (string, error) {
	if dir == "" {
		dir = "."
	}
	out, err := gitx.Run(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// pinnedPathsFilter is the paths filter of the step's pinned commit, on the Node the worker
// image pins, both fetched when the router's step runs.
func pinnedPathsFilter(cache fetch.Cache, selectRepo, base string) run.LocalAction {
	return func(ctx context.Context, call run.ActionCall) (run.ActionEffect, error) {
		name, sha, ok := strings.Cut(call.Uses, "@")
		if !ok {
			return run.ActionEffect{Incomplete: call.Uses + " names no commit"}, nil
		}
		version, digest, err := workerNode(call.Workspace)
		if err != nil {
			return run.ActionEffect{Incomplete: err.Error()}, nil
		}
		node, err := cache.Node(ctx, version, digest)
		if err != nil {
			return run.ActionEffect{Incomplete: "the pinned Node could not be installed: " + err.Error()}, nil
		}
		dir, err := cache.Action(ctx, name, sha)
		if err != nil {
			return run.ActionEffect{Incomplete: "the pinned " + call.Uses + " could not be fetched: " + err.Error()}, nil
		}
		return PathsFilter(node, dir, selectRepo, base)(ctx, call)
	}
}

// startStepShims makes the directory a step finds first on its PATH: this program as `docker`
// (DockerMain) and, when the run has a gh, as `gh` (GHMain), whose calls the run answers through
// gh, making only the reads repo's CI scripts make (parseGHCall). It returns the directory, the
// environment entry that names the gh shim's socket (none with no gh: a step's gh is then not
// found, and the step incomplete), and what stops the shims.
func startStepShims(ctx context.Context, inv, gh, repo string, stderr io.Writer) (bin, env string, stop func(), err error) {
	self, err := os.Executable()
	if err != nil {
		return "", "", nil, err
	}
	bin = filepath.Join(inv, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return "", "", nil, err
	}
	names := []string{"docker"}
	if gh != "" {
		names = append(names, "gh")
	}
	for _, name := range names {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			return "", "", nil, err
		}
	}
	if gh == "" {
		return bin, "", func() {}, nil
	}
	dir, socket, err := ghSocket()
	if err != nil {
		return "", "", nil, err
	}
	serve, err := serveGH(ctx, socket, gh, os.Environ(), repo)
	if err != nil {
		removeTree(dir, stderr)
		return "", "", nil, err
	}
	return bin, GHEnv + "=" + socket, func() { serve(); removeTree(dir, stderr) }, nil
}

// WriteJSON writes result to path whole: to a temporary file beside it, then renamed.
func WriteJSON(path string, result run.CIResult) error {
	raw, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".prepush-*.json")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(raw, '\n'))
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// summary prints each check and completion the run judged, then the verdict and why.
func summary(w io.Writer, res run.CIResult) {
	counts := map[string]int{}
	var lines []string
	for _, r := range res.Steps {
		if r.Class != string(run.ClassCheck) && r.Class != string(run.ClassCompletion) {
			continue
		}
		counts[r.Status]++
		if r.Status == run.StepNotApplicable {
			continue
		}
		line := fmt.Sprintf("%-14s %s: %s", r.Status, r.Job, r.Name)
		if r.Advisory {
			line += " (report only)"
		}
		if r.SelectedBy == "lane" {
			line += " (a slow lane CI holds back on this pull request)"
		}
		if r.Status != run.StepPassed && r.Reason != "" {
			line += "\n               " + r.Reason
		}
		for _, n := range r.Notes {
			line += "\n               note: " + n
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	s := res.Selection
	fmt.Fprintf(w, "prepush: the merge %s of HEAD %s into %s %s (merge base %s)\n", short(s.Merge), short(s.Head), s.TargetRef, short(s.Target), short(s.MergeBase))
	for _, l := range lines {
		fmt.Fprintln(w, l)
	}
	fmt.Fprintf(w, "prepush: %d passed, %d failed, %d incomplete, %d not applicable\n", counts[run.StepPassed], counts[run.StepFailed], counts[run.StepIncomplete], counts[run.StepNotApplicable])
	for _, n := range res.Notes {
		fmt.Fprintln(w, "note:", n)
	}
	fmt.Fprintf(w, "prepush: %s\n", res.Verdict)
	for _, r := range res.Reasons {
		fmt.Fprintln(w, "  -", r)
	}
	if res.Logs != "" {
		fmt.Fprintln(w, "logs:", res.Logs)
	}
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// runnerTools installs the runner-image programs the worker image pins (Node, yq) and
// returns their directories.
func runnerTools(ctx context.Context, cache fetch.Cache, tree string) ([]string, error) {
	dockerfile, err := workerDockerfile(tree)
	if err != nil {
		return nil, err
	}
	type pinned struct {
		name    string
		pin     func([]byte) (string, string, error)
		install func(context.Context, string, string) (fetch.Tool, error)
	}
	var bins []string
	for _, p := range []pinned{{"Node", fetch.NodePin, cache.Node}, {"yq", fetch.YqPin, cache.Yq}} {
		version, digest, err := p.pin(dockerfile)
		if err != nil {
			return nil, err
		}
		tool, err := p.install(ctx, version, digest)
		if err != nil {
			return nil, fmt.Errorf("the runner's %s %s could not be installed: %w", p.name, version, err)
		}
		bins = append(bins, tool.Bin)
	}
	return bins, nil
}

// runTargetWorkflows runs, after the pull request's own run, each pull_request_target workflow
// the pull request starts, as GitHub does: from the target's definitions (a checkout of T, read
// by loadTarget, LoadTarget with none), with github.event_name pull_request_target, github.sha
// T and github.ref the base branch, in a workspace of its own where actions/checkout makes the
// checkouts its steps name (T by default). Its steps join res, and its verdict and reasons too.
func runTargetWorkflows(ctx context.Context, repo string, checked gitx.Checked, sel run.CISelection, opts run.ExecOptions, loadTarget func(context.Context, string) (run.CIPlan, error), mutate func(*run.CIPlan) error, res *run.CIResult) error {
	dir := filepath.Join(opts.Out, "target")
	defs := filepath.Join(dir, "definitions")
	if err := checkoutInto(ctx, repo, checked.Target, defs); err != nil {
		return fmt.Errorf("check out the target %s's definitions: %w", checked.Target, err)
	}
	if loadTarget == nil {
		loadTarget = LoadTarget
	}
	plan, err := loadTarget(ctx, defs)
	if err != nil {
		// The pull request's own results stand; what the target's workflows would judge is unknown.
		if res.Verdict != run.StepFailed {
			res.Verdict = run.StepIncomplete
		}
		res.Reasons = append(res.Reasons, fmt.Sprintf("UNKNOWN: the target %s's pull_request_target workflows cannot be run: %v", checked.Target, err))
		return nil
	}
	if mutate != nil {
		if err := mutate(&plan); err != nil {
			return fmt.Errorf("the control's change of the target's definitions: %w", err)
		}
	}
	tsel := targetSelection(sel, checked, filepath.Join(dir, "workspace"))
	started, err := run.Started(plan, tsel, opts.Changed)
	if err != nil || len(started) == 0 {
		return err
	}
	if err := os.MkdirAll(tsel.Contexts.Workspace, 0o755); err != nil {
		return err
	}
	opts.Workspace, opts.Out, opts.Unrouted = tsel.Contexts.Workspace, dir, true
	opts.Actions = maps.Clone(opts.Actions)
	opts.Actions["actions/checkout"] = Checkout(repo, checked.Target)
	tres, err := run.ExecuteCI(ctx, plan, tsel, opts)
	if err != nil {
		return err
	}
	res.Steps = append(res.Steps, tres.Steps...)
	res.Reasons = append(res.Reasons, tres.Reasons...)
	for _, wf := range started {
		res.TargetWorkflows = append(res.TargetWorkflows, wf.Path)
	}
	switch {
	case res.Verdict == run.StepFailed || tres.Verdict == run.StepFailed:
		res.Verdict = run.StepFailed
	case res.Verdict == run.StepIncomplete || tres.Verdict == run.StepIncomplete:
		res.Verdict = run.StepIncomplete
	}
	return nil
}

// targetSelection is sel as a pull_request_target run of the same pull request reads it: the
// event's name, github.sha the target T, github.ref the base branch, and the workspace ws.
func targetSelection(sel run.CISelection, checked gitx.Checked, ws string) run.CISelection {
	t := sel
	t.Event = "pull_request_target"
	gh := maps.Clone(sel.Contexts.Github)
	gh["event_name"], gh["sha"], gh["ref"], gh["ref_name"], gh["workspace"] = "pull_request_target", checked.Target, "refs/heads/"+checked.TargetRef, checked.TargetRef, ws
	t.Contexts.Github, t.Contexts.Workspace = gh, ws
	return t
}

// slotMemory is the memory one slot's step may take: a Go step of the local memory table peaked at
// 5.4 GiB with its setting, and two Go steps side by side OOMKilled a pod of 8Gi.
const slotMemory = int64(6) << 30

// defaultJobs is the slots a run takes with no --jobs: cpus, at most eight, and at most as many
// as mem (the machine's memory, 0 when unknown) holds at slotMemory each, one at least.
func defaultJobs(cpus int, mem int64) int {
	n := min(cpus, 8)
	if mem > 0 {
		n = max(1, min(n, int(mem/slotMemory)))
	}
	return n
}

// machineMemory is the memory this process may use: the cgroup's limit (a container's), else the
// machine's total, or 0 when neither can be read.
func machineMemory() int64 {
	var total int64
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
				if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil {
					total = kb << 10
				}
			}
		}
	}
	if raw, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
		if limit, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && limit > 0 && (total == 0 || limit < total) {
			return limit
		}
	}
	return total
}

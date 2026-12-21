package runnerserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// Settings are a runner's settings, which cmd/merge-bot-runner reads from its environment.
type Settings struct {
	// Repo is the repository the runner tests, owner/name.
	Repo string
	// Origin is the server it fetches the repository from, https://github.com.
	Origin string
	// Workdir holds the runner's mirror, checkouts, Bazel clients and records of runs: the runner's
	// volume.
	Workdir string
	// Bazelrc is the operator's file, which names the executor service; the repository holds none.
	Bazelrc string
	// StagingUser is the user a staging's code runs as, which reads none of the server's
	// credentials and writes none of its git data or tools.
	StagingUser string
	// Arch is the architecture of the host and of every test the runner runs, x86_64 or arm64.
	Arch string
	// ExcludeTags are the tags of the tests whose preparation the runner has not taken over.
	ExcludeTags []string
	// RunBound ends a run that has not ended, unavailable: run_bound.
	RunBound time.Duration
	// DetectBound is how long after its first Bazel command a run whose executor shows no start of
	// its work ends unavailable: executor_stalled, and how long after its request its history step
	// may run before the run ends unavailable: history_stalled.
	DetectBound time.Duration
	// Bazel is the path of the Bazel client (Bazelisk).
	Bazel string
	// Path is the PATH the runner's commands run with, after the directory of its Bazel wrapper.
	Path string
}

// Runner is one architecture's runner. It tests one staging push at a time on its warm staging
// client, beside at most one record run of main on its warm record client, and keeps each run's
// record on its volume, so a run it held when its process stopped ends unavailable: runner_lost
// when it starts again.
type Runner struct {
	s    Settings
	user stagingUser
	// id tells this runner's runs from those of another runner process on the host, whose run
	// names may be the same.
	id      string
	now     func() time.Time
	execute func(context.Context, *record)
	// detectBound passes a run's detection bound, which falls at at: on the clock, as clockBound
	// passes it. A test passes it on a fact of the run and of its start signal w instead, since the
	// steps before the run's commands take a time the test cannot bound.
	detectBound func(at time.Time, w *startSignal) <-chan time.Time
	// prepare is held by the run that reads or changes the clients' install directory.
	prepare sync.Mutex

	mu sync.Mutex
	// runs is each run the volume holds a record of, by its identity.
	runs map[string]runner.Request
	// activeStaging and activeRecord hold the run of their kind in flight, or one whose end the
	// runner could not record yet.
	activeStaging *record
	activeRecord  *record
	// closed refuses every start once Close has begun.
	closed bool
	// servers is the Bazel server of each client that a Bazel command of the runner's own started,
	// the only process of the staging user that outlives a run. The staging user writes each
	// output base's pid file, and its code can start a process of its own there, so a server is
	// kept only by this record, which that user cannot write.
	servers map[client]server
}

// record is a run as the volume holds it; its read access never reaches the volume.
type record struct {
	Request runner.Request `json:"request"`
	Result  runner.Result  `json:"result"`
	read    runner.ReadAccess
	cancel  context.CancelCauseFunc
	done    chan struct{}
}

var (
	errCancelled = errors.New("the bot cancelled the run")
	errRunBound  = errors.New("the run passed its bound")
	errStopped   = errors.New("the runner stopped during the run")
)

// recordsKept is how long the volume keeps a finished run's record: the bot reads a run's result
// once, at its verdict, so an older record serves no reader.
const recordsKept = 30 * 24 * time.Hour

// Open opens the runner of s: it refuses settings it cannot run with, a staging user that cannot
// read the operator's file, execute the Bazel client or enter the work directory, and a checkout
// whose .bazelrc names a remote executor, and ends each run its volume holds as running, since
// this process did not start it. A record it cannot read it moves aside, so its run is unknown.
func Open(s Settings) (*Runner, error) {
	switch {
	case !repoName.MatchString(s.Repo):
		return nil, fmt.Errorf("the repository %q is not owner/name", s.Repo)
	case s.Origin == "":
		return nil, errors.New("no origin to fetch the repository from")
	case !filepath.IsAbs(s.Workdir) || strings.ContainsRune(s.Workdir, '\''):
		return nil, fmt.Errorf("the workdir %q is not an absolute path without a quote", s.Workdir)
	case s.Arch != "x86_64" && s.Arch != "arm64":
		return nil, fmt.Errorf("the architecture %q is neither x86_64 nor arm64", s.Arch)
	case s.RunBound <= 0 || s.DetectBound <= 0:
		return nil, errors.New("the run bound and the detection bound must be positive")
	case !filepath.IsAbs(s.Bazel) || strings.ContainsRune(s.Bazel, '\''):
		return nil, fmt.Errorf("the Bazel client %q is not an absolute path without a quote", s.Bazel)
	case strings.ContainsRune(s.Bazelrc, '\''):
		return nil, fmt.Errorf("the operator's file %q holds a quote", s.Bazelrc)
	case s.StagingUser == "":
		return nil, errors.New("no staging user to run a staging's code as")
	}
	if f, err := os.Open(s.Bazelrc); err != nil {
		return nil, fmt.Errorf("the operator's file cannot be read: %w", err)
	} else {
		_ = f.Close()
	}
	user, err := lookupStagingUser(s.StagingUser)
	if err != nil {
		return nil, err
	}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	r := &Runner{s: s, user: user, id: hex.EncodeToString(id), now: time.Now, detectBound: clockBound, runs: map[string]runner.Request{}, servers: map[client]server{}}
	r.execute = r.run
	if line, err := RemoteExecutorIn(r.checkoutDir()); err != nil {
		return nil, err
	} else if line != "" {
		return nil, fmt.Errorf("the checkout's .bazelrc names a remote executor (%s): the operator's file names the executor, and the repository none", line)
	}
	if err := becomeSubreaper(); err != nil {
		return nil, err
	}
	if err := r.layout(); err != nil {
		return nil, err
	}
	if err := r.reachable(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(r.recordsDir())
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		rec, err := r.load(name)
		if err != nil {
			slog.Error("merge bot runner: a run's record cannot be read, and is moved aside", "run", name, "error", err)
			if err := os.Rename(r.recordPath(name), r.recordPath(name)+".unreadable"); err != nil {
				return nil, err
			}
			continue
		}
		if rec.Result.State == runner.StateRunning {
			rec.Result.State, rec.Result.Verdict, rec.Result.Reason, rec.Result.EndedAt = runner.StateFinished, runner.Unavailable, runner.ReasonRunnerLost, r.now()
			if err := r.save(rec); err != nil {
				return nil, err
			}
			slog.Warn("merge bot runner: a run this runner held when it stopped ended unavailable", "run", name, "reason", runner.ReasonRunnerLost)
		}
		if !rec.Result.EndedAt.IsZero() && r.now().Sub(rec.Result.EndedAt) > recordsKept {
			if err := os.Remove(r.recordPath(name)); err != nil {
				return nil, err
			}
			continue
		}
		r.runs[name] = rec.Request
	}
	return r, nil
}

// reachable refuses a staging user that cannot read the operator's file, execute the Bazel client
// or enter the work directory and each directory above it, naming what it cannot: each run would
// fail there, as the staging user's Bazel or as the chdir of each of its commands.
func (r *Runner) reachable() error {
	const probe = `true 2>/dev/null <"$1" || { echo "read the operator's file $1"; exit 1; }
[ -x "$2" ] || { echo "execute the Bazel client $2"; exit 1; }
cd "$3" 2>/dev/null || { echo "enter the work directory $3"; exit 1; }`
	cmd := exec.Command("/bin/sh", "-c", probe, "sh", r.s.Bazelrc, r.s.Bazel, r.archDir("work"))
	cmd.Env = []string{}
	if r.user.credential != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: r.user.credential}
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := children.run(cmd)
	switch {
	case err == nil:
		return nil
	case cmd.Process == nil:
		return fmt.Errorf("no command starts as the staging user %s: %w", r.s.StagingUser, err)
	}
	return fmt.Errorf("the staging user %s cannot %s", r.s.StagingUser, strings.TrimSpace(out.String()))
}

func quoteAll(args []string) []string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = "'" + arg + "'"
	}
	return quoted
}

func (r *Runner) recordsDir() string { return filepath.Join(r.s.Workdir, "runs") }

func (r *Runner) recordPath(run string) string { return filepath.Join(r.recordsDir(), run+".json") }

// archDir is a path of this architecture's on the volume, the volume's table of paths names.
func (r *Runner) archDir(names ...string) string {
	return filepath.Join(append([]string{r.s.Workdir, r.s.Arch}, names...)...)
}

// checkoutDir is the staging's fixed checkout; recordCheckoutDir the record runs' beside it.
func (r *Runner) checkoutDir() string { return r.archDir("checkout") }

func (r *Runner) recordCheckoutDir() string { return r.archDir("record", "checkout") }

func (r *Runner) mirrorDir() string { return filepath.Join(r.s.Workdir, "mirror.git") }

// recordMirrorDir is the record runs' own mirror, which their checkout's origin names, so a record
// run never writes the refs a staging's checks read, and its own checks read the refs it fetched.
func (r *Runner) recordMirrorDir() string { return r.archDir("record", "mirror.git") }

// gitconfig is the global git configuration of the staging user's commands: git admits the
// checkouts and the mirrors, which the server owns, to it (safe.directory). A file and not
// GIT_CONFIG_COUNT, since git drops the latter from the environment of the upload-pack a fetch or
// ls-remote of the mirror starts, and keeps GIT_CONFIG_GLOBAL.
func (r *Runner) gitconfig() string { return r.archDir("bin", "gitconfig") }

// layout makes the volume's fixed paths, each owned as the staging user may touch it: the
// server's records, logs, tools and Bazel releases out of its reach, and the Bazel clients' state
// its own.
func (r *Runner) layout() error {
	for _, dir := range []struct {
		path string
		mode os.FileMode
	}{
		{r.s.Workdir, 0o755}, {r.recordsDir(), 0o700}, {r.archDir(), 0o755}, {r.archDir("bin"), 0o755}, {r.archDir("logs"), 0o700},
		{r.archDir("ob"), 0o755}, {r.archDir("record"), 0o755}, {r.archDir("work"), 0o755},
		{r.archDir("bazel"), 0o755}, {r.bazeliskHome(), 0o755}, {r.archDir("bazel", "prepare"), 0o700},
	} {
		if err := errors.Join(os.MkdirAll(dir.path, dir.mode), os.Chmod(dir.path, dir.mode)); err != nil {
			return err
		}
	}
	staging := []string{r.outputUserRoot(), r.archDir("bazel", "repository_cache"), r.downloaderDir()}
	for _, c := range clients {
		staging = append(staging, r.archDir("ob", string(c)))
	}
	for _, dir := range staging {
		if err := r.user.own(dir, 0o755); err != nil {
			return err
		}
	}
	if err := r.ownInstall(); err != nil {
		return err
	}
	quote := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	var config strings.Builder
	config.WriteString("[safe]\n")
	for _, dir := range []string{r.checkoutDir(), r.recordCheckoutDir(), r.mirrorDir(), r.recordMirrorDir()} {
		config.WriteString("\tdirectory = \"" + quote.Replace(dir) + "\"\n")
	}
	if err := os.WriteFile(r.gitconfig(), []byte(config.String()), 0o644); err != nil {
		return err
	}
	return r.writeClients()
}

// downloaderDir is RUNNER_TEMP to setup-bazel's home-rc.sh, which writes the downloader config
// there: one path from run to run, so the options of every Bazel command stay the same.
func (r *Runner) downloaderDir() string { return r.archDir("bazel", "downloader") }

func (r *Runner) load(run string) (*record, error) {
	data, err := os.ReadFile(r.recordPath(run))
	if err != nil {
		return nil, err
	}
	rec := &record{}
	if err := json.Unmarshal(data, rec); err != nil {
		return nil, fmt.Errorf("the record of run %s: %w", run, err)
	}
	return rec, nil
}

// save writes rec whole under its name, never with its read access.
func (r *Runner) save(rec *record) error {
	stored := *rec
	stored.Request.Read = runner.ReadAccess{}
	data, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	return writeWhole(r.recordPath(rec.Request.Run), data)
}

// writeWhole writes data to path through a file beside it, synced before its rename and its
// directory after, so a reader, or the volume after a power loss, finds the old file or the new
// one and never part of either.
func writeWhole(path string, data []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	_, err = temp.Write(data)
	if err == nil {
		err = temp.Sync()
	}
	err = errors.Join(err, temp.Close())
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// Start starts the run req names, or answers the run of that name where the runner holds it: a
// repeat of a start whose answer was lost finds the same run. It refuses another request under a
// name it holds, and a new run while one of its kind is in flight or ended with its end not yet
// recorded, which each start tries to record again: a staging refuses only a staging, and a record
// run of main only a record run.
func (r *Runner) Start(req runner.Request) (runner.Result, bool, error) {
	if err := check(req, r.s.Repo); err != nil {
		return runner.Result{}, false, err
	}
	return r.begin(req)
}

// recordRun says req is a record run of main, which runs on the record client beside a staging.
func recordRun(req runner.Request) bool { return req.Staging == "" }

// begin is Start once the request is one the runner can run.
func (r *Runner) begin(req runner.Request) (runner.Result, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if held, ok := r.runs[req.Run]; ok {
		if !same(held, req) {
			return runner.Result{}, false, &runner.APIError{Status: http.StatusConflict, Code: runner.CodeRunConflict, Message: "this runner holds run " + strconv.Quote(req.Run) + " for another push"}
		}
		result, ok := r.resultLocked(req.Run)
		if !ok {
			return runner.Result{}, false, fmt.Errorf("the record of run %s cannot be read", req.Run)
		}
		return result, false, nil
	}
	if r.closed {
		return runner.Result{}, false, &runner.APIError{Status: http.StatusServiceUnavailable, Code: runner.CodeStopping, Message: "the runner is stopping"}
	}
	slot := &r.activeStaging
	if recordRun(req) {
		slot = &r.activeRecord
	}
	if active := *slot; active != nil && active.Result.State == runner.StateFinished {
		if err := r.save(active); err != nil {
			return runner.Result{}, false, fmt.Errorf("the end of run %s cannot be recorded yet: %w", active.Request.Run, err)
		}
		*slot = nil
	}
	if active := *slot; active != nil {
		what := "staging " + active.Request.Staging
		if recordRun(req) {
			what = "main at " + active.Request.SHA
		}
		return runner.Result{}, false, &runner.APIError{Status: http.StatusConflict, Code: runner.CodeInFlight, Message: "run " + strconv.Quote(active.Request.Run) + " of " + what + " is in flight"}
	}
	rec := &record{Request: req, read: req.Read, done: make(chan struct{})}
	rec.Request.Read = runner.ReadAccess{}
	rec.Result = runner.Result{Run: req.Run, Repo: req.Repo, SHA: req.SHA, State: runner.StateRunning, RequestedAt: r.now(),
		ExitCodes: map[string]int{}, ServerRestarted: map[string]bool{}, Checks: []runner.CheckResult{}, Targets: []runner.TargetResult{}, Outputs: runner.Outputs{Invocations: []runner.Invocation{}}}
	if err := r.save(rec); err != nil {
		return runner.Result{}, false, err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	rec.cancel = cancel
	r.runs[req.Run], *slot = rec.Request, rec
	go func() {
		defer close(rec.done)
		defer cancel(nil)
		r.execute(ctx, rec)
	}()
	slog.Info("merge bot runner: a run started", "run", req.Run, "staging", req.Staging, "push", req.Push, "sha", req.SHA, "read", req.Read)
	return clone(rec.Result), true, nil
}

// Result is the run of that name, where the runner holds it.
func (r *Runner) Result(run string) (runner.Result, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resultLocked(run)
}

// inFlight is the run of that name the runner holds in its kind's place, in flight or ended with
// its end not yet recorded, and nil where it holds none.
func (r *Runner) inFlight(run string) *record {
	for _, active := range []*record{r.activeStaging, r.activeRecord} {
		if active != nil && active.Request.Run == run {
			return active
		}
	}
	return nil
}

func (r *Runner) resultLocked(run string) (runner.Result, bool) {
	if active := r.inFlight(run); active != nil {
		return clone(active.Result), true
	}
	if _, ok := r.runs[run]; !ok {
		return runner.Result{}, false
	}
	rec, err := r.load(run)
	if err != nil {
		slog.Error("merge bot runner: a run's record cannot be read", "run", run, "error", err)
		return runner.Result{}, false
	}
	return rec.Result, true
}

// Cancel stops the run of that name where it is in flight; it ends unavailable: cancelled.
func (r *Runner) Cancel(run string) (runner.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if active := r.inFlight(run); active != nil {
		active.cancel(errCancelled)
		return clone(active.Result), nil
	}
	result, ok := r.resultLocked(run)
	if !ok {
		return runner.Result{}, &runner.APIError{Status: http.StatusNotFound, Code: runner.CodeUnknownRun, Message: "this runner holds no run " + strconv.Quote(run)}
	}
	return result, nil
}

// healthWait is how long the health waits for each set's probe to show a worker start it.
const healthWait = 20 * time.Second

// Health is the runner's architecture, the tags it leaves out, and the state of a probe of each
// property set its checkout owes, after at most healthWait.
func (r *Runner) Health(ctx context.Context) runner.Health {
	return runner.Health{Arch: r.s.Arch, ExcludeTags: append([]string{}, r.s.ExcludeTags...), Probes: r.healthProbes(ctx, healthWait)}
}

// Close stops the runs in flight, which end unavailable: runner_lost, as a run this runner held
// when its process stopped ends at its next start, refuses every later start, and returns once
// the runs have ended, each end recorded where the volume takes it.
func (r *Runner) Close() {
	r.mu.Lock()
	r.closed = true
	active := []*record{r.activeStaging, r.activeRecord}
	r.mu.Unlock()
	for _, rec := range active {
		if rec != nil {
			rec.cancel(errStopped)
		}
	}
	for _, rec := range active {
		if rec != nil {
			<-rec.done
		}
	}
}

// wait blocks until the run of that name, started by this process, has ended.
func (r *Runner) wait(run string) {
	r.mu.Lock()
	var done chan struct{}
	if active := r.inFlight(run); active != nil {
		done = active.done
	}
	r.mu.Unlock()
	if done != nil {
		<-done
	}
}

// clone is a copy of res that shares no map or slice with it, so a caller reads a run that the
// run's own goroutine goes on writing.
func clone(res runner.Result) runner.Result {
	c := res
	c.ExitCodes = cloneMap(res.ExitCodes)
	c.ServerRestarted = cloneMap(res.ServerRestarted)
	c.Checks = slices.Clone(res.Checks)
	c.Targets = slices.Clone(res.Targets)
	c.Outputs.Invocations = slices.Clone(res.Outputs.Invocations)
	return c
}

func cloneMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// run is one run, from its checkout to its verdict, inside the run bound.
func (r *Runner) run(ctx context.Context, rec *record) {
	started := r.now()
	r.mu.Lock()
	rec.Result.StartedAt = started
	r.mu.Unlock()
	bounded, stop := context.WithTimeoutCause(ctx, r.s.RunBound, errRunBound)
	defer stop()
	watched, stopRun := context.WithCancelCause(bounded)
	p := r.newPass(rec)
	p.stopRun = stopRun
	before := r.serverPID(p.testClient())
	// The run starts each of its clients on the server the runner recorded or cold, whether or not
	// it runs a Bazel command on that client: a process the files of a client name that no command
	// of the runner's started ends now, not at the next command that reaches it. A process that
	// cannot be ended leaves the run no step to run.
	for _, c := range p.clients() {
		if _, err := r.takeServer(c); err != nil {
			p.unavailable(runner.ReasonRunnerSetup, "the "+string(c)+" client's server: "+err.Error())
		}
	}
	if p.reason == "" {
		p.execute(watched)
	}
	// The steps' end ends the watch: a stall it finds later judges no work of the run.
	stopRun(nil)
	if err := p.end(); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, "the end of the run's processes and directories: "+err.Error())
	}
	after := r.serverPID(p.testClient())
	// A run cut before its verdict step, the reader of its test command's results, still keeps
	// each result its test command wrote: a failure it saw stays recorded.
	if _, judged := p.checks["verdict"]; p.ran && !judged {
		wanted := map[string]bool{}
		for _, label := range p.part {
			wanted[runner.CanonicalLabel(label)] = true
		}
		p.keepResults(p.bep(), wanted, nil, p.partKeys)
	}
	p.leaveMain()
	// A cut run failed where it was cut: the cut is its reason, not the failure the cut caused.
	var stalled *noExecutor
	if errors.As(context.Cause(watched), &stalled) {
		p.reason, p.reasonDetail = stalled.reason, stalled.detail
	}
	switch context.Cause(watched) {
	case errCancelled:
		p.reason, p.reasonDetail = runner.ReasonCancelled, "the bot cancelled the run"
	case errStopped:
		p.reason, p.reasonDetail = runner.ReasonRunnerLost, errStopped.Error()
	case errRunBound:
		p.reason, p.reasonDetail = runner.ReasonRunBound, "the run passed its bound of "+r.s.RunBound.String()
	}
	evidence := runner.RunnerEvidence{Selection: p.selection, Checks: p.checks, Targets: p.targets, ExcludedTags: r.s.ExcludeTags}
	verdict, reason := verdictOf(verdictInput{Arches: []string{r.s.Arch}, Evidence: evidence, Commands: p.outcomes(),
		Elapsed: r.now().Sub(started), Bound: r.s.RunBound, Unavailable: p.reason})
	evidence.Verdict = verdict
	r.finish(rec, func(res *runner.Result) {
		res.Verdict, res.Reason = verdict, reason
		res.ExitCodes = p.exits
		res.ServerRestarted = map[string]bool{r.s.Arch: before == "" || before != after}
		res.Targets = p.targets
		res.Checks = checkResults(evidenceOn(evidence, []string{r.s.Arch}), p.details)
		if p.reasonDetail != "" {
			res.Checks = append(res.Checks, runner.CheckResult{ID: "runner", Outcome: runner.Missing, Detail: p.reasonDetail})
		}
	})
	slog.Info("merge bot runner: a run ended", "run", rec.Request.Run, "verdict", verdict, "reason", reason, "seconds", r.now().Sub(started).Seconds())
}

// outcomes is each Bazel command of the run as the verdict reads it. A build event file the
// staging user could have replaced is read only through serverCopy. A command with no such file
// never started; one whose file the copy refuses, such as a link planted in its place, is taken as
// started with no event read, so the staging's own planting is judged by the checks it left
// without a result, never as a fault of the service.
func (p *pass) outcomes() map[string]bazelOutcome {
	out := make(map[string]bazelOutcome, len(p.commands))
	for key, c := range p.commands {
		copied, err := p.serverCopy(c.BEP)
		switch {
		case err == nil:
			out[key] = readBazelOutcome(c.Exit, copied, c.Stderr)
		case errors.Is(err, fs.ErrNotExist):
			out[key] = readBazelOutcome(c.Exit, "", c.Stderr)
		default:
			slog.Warn("merge bot runner: a command's build event file is refused, and none of its events is read", "command", key, "error", err)
			out[key] = bazelOutcome{Exit: c.Exit, Started: true}
		}
	}
	return out
}

// finish records the run's end, as set sets it, and frees the runner for the next run of its kind.
// An end it cannot record keeps the run in its kind's place, answered from memory, until a later
// start records it, so the volume never says running for a run that a later one replaced.
func (r *Runner) finish(rec *record, set func(*runner.Result)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	set(&rec.Result)
	rec.Result.State, rec.Result.EndedAt = runner.StateFinished, r.now()
	if err := r.save(rec); err != nil {
		slog.Error("merge bot runner: a run's end cannot be recorded, and the runner admits no run of its kind until it is", "run", rec.Request.Run, "error", err)
		return
	}
	if r.activeStaging == rec {
		r.activeStaging = nil
	}
	if r.activeRecord == rec {
		r.activeRecord = nil
	}
}

// checkResults is each check the runner owes, in the table's order, with its outcome on the
// evidence and the detail the run recorded for it.
func checkResults(evidence runner.RunnerEvidence, details map[string]string) []runner.CheckResult {
	var out []runner.CheckResult
	for _, check := range owedChecks() {
		out = append(out, runner.CheckResult{ID: check.ID, Outcome: check.Runner(evidence), Detail: details[check.ID]})
	}
	return out
}

// pass is one run's work: its paths, what it found and each check's outcome.
type pass struct {
	r   *Runner
	req runner.Request
	job string
	// recordRun is a record run of main, on the record client and its own checkout.
	recordRun bool
	// temp is the run's directory, RUNNER_TEMP to the repository's scripts, which holds each of its
	// Bazel commands' build event files, and the staging user's home and temporary directory.
	temp     string
	logs     string
	checkout *checkout

	base      string
	selection runner.Selection
	part      []string
	ran       bool

	checks   map[string]runner.Outcome
	details  map[string]string
	targets  []runner.TargetResult
	exits    map[string]int
	commands map[string]bazelRun
	// keys is the key store of the run's test client, and partKeys the keys of the part's bazel
	// test, nil where the test was cut or bazel-cache test-keys failed.
	keys         *keyStore
	partKeys     map[string]testKeys
	reason       string
	reasonDetail string
	// requestedAt is the run's request, from which the history step's bound counts, and stopRun
	// ends the run with the start signal's cause.
	requestedAt time.Time
	stopRun     context.CancelCauseFunc
	// signal is the run's start signal: execute makes it before the history step, and bazel tells
	// it that a Bazel command of the run starts, from which the detection bound counts.
	signal *startSignal
}

func (r *Runner) newPass(rec *record) *pass {
	p := &pass{
		r: r, req: rec.Request, job: "test-" + r.s.Arch, recordRun: recordRun(rec.Request),
		temp: r.archDir("work", rec.Request.Run), logs: r.archDir("logs", rec.Request.Run),
		checkout: &checkout{dir: r.checkoutDir(), mirror: r.mirrorDir(), url: strings.TrimRight(r.s.Origin, "/") + "/" + r.s.Repo + ".git", read: rec.read, path: r.s.Path, user: r.user},
		checks:   map[string]runner.Outcome{}, details: map[string]string{}, targets: []runner.TargetResult{}, exits: map[string]int{}, commands: map[string]bazelRun{},
		requestedAt: rec.Result.RequestedAt,
	}
	if p.recordRun {
		p.checkout.dir, p.checkout.mirror = r.recordCheckoutDir(), r.recordMirrorDir()
	}
	return p
}

// testClient is the client of the run's bazel test commands; toolClient that of its `bazel run`
// tools: a staging's tools have a client of their own, which reads other .bazelrc lines.
func (p *pass) testClient() client {
	if p.recordRun {
		return clientRecord
	}
	return clientStaging
}

func (p *pass) toolClient() client {
	if p.recordRun {
		return clientRecord
	}
	return clientTools
}

// home and tmp are the staging user's HOME and TMPDIR of this run alone, which end with it.
func (p *pass) home() string { return filepath.Join(p.temp, "home") }

func (p *pass) tmp() string { return filepath.Join(p.temp, "tmp") }

// tracking is the run's RUNNER_TRACKING_ID, which every process the run starts inherits, as a
// GitHub runner marks the processes of a job, so the run's end finds each one it left.
func (p *pass) tracking() string { return "merge-bot-runner_" + p.r.id + "_" + p.req.Run }

// end ends every process the run started but the warm Bazel servers the runner recorded, and the
// run's home and temporary directory.
func (p *pass) end() error {
	uid := -1
	if p.r.user.other() {
		uid = p.r.user.uid
	}
	var other string
	var keep []server
	p.r.mu.Lock()
	for _, active := range []*record{p.r.activeStaging, p.r.activeRecord} {
		if active != nil && active.Request.Run != p.req.Run {
			other = "RUNNER_TRACKING_ID=" + (&pass{r: p.r, req: active.Request}).tracking()
		}
	}
	for _, s := range p.r.servers {
		keep = append(keep, s)
	}
	p.r.mu.Unlock()
	return errors.Join(endRun("RUNNER_TRACKING_ID="+p.tracking(), other, keep, uid), os.RemoveAll(p.home()), os.RemoveAll(p.tmp()))
}

// record keeps a check's outcome where the run records it as a script or a step of its own; the
// first outcome of a check stands.
func (p *pass) record(id string, outcome runner.Outcome, detail string) {
	if _, ok := p.checks[id]; ok {
		return
	}
	p.checks[id] = outcome
	if detail != "" {
		p.details[id] = detail
	}
}

// unavailable marks the run as one the runner could not judge; the first reason stands.
func (p *pass) unavailable(reason, detail string) {
	if p.reason == "" {
		p.reason, p.reasonDetail = reason, detail
	}
}

// execute runs each check of the inventory's table that the runner owes, in the table's order,
// and stops where a later check has nothing to run on. A record run of main runs its leg's steps
// and the verdict reader, and owes no graph check, browser row, failed-target file or untouched
// judgment. The history step runs within the detection bound from the run's request; the start
// signal's watch starts after it and counts its bound from the run's first Bazel command.
func (p *pass) execute(ctx context.Context) {
	if err := p.fresh(); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, "the run's working directory: "+err.Error())
		return
	}
	p.signal = newStartSignal()
	if !p.boundedHistory(ctx) || ctx.Err() != nil {
		close(p.signal.done)
		return
	}
	p.watchStart(ctx, p.stopRun)
	if !p.downloader(ctx) || !p.choose(ctx) {
		return
	}
	steps := []func(context.Context){p.ciStep, p.serviceSettings, p.validate, p.service, p.tests, p.evidence, p.judge, p.failedTargets, p.graphChecks, p.browserRows, p.untouched}
	if p.recordRun {
		for _, id := range []string{"failed-targets", "graph-checks", "browser-rows", "untouched"} {
			p.record(id, runner.NotOwed, "a record run of main owes no "+id)
		}
		steps = steps[:7]
	}
	for _, step := range steps {
		if ctx.Err() != nil {
			return
		}
		step(ctx)
	}
}

// fresh makes the run's directory, which the staging user writes into, with its home and
// temporary directory, and the server's log directory of the run, and drops those of the runs
// before it but the one in flight beside it.
func (p *pass) fresh() error {
	keep := map[string]bool{p.req.Run: true}
	p.r.mu.Lock()
	for _, active := range []*record{p.r.activeStaging, p.r.activeRecord} {
		if active != nil {
			keep[active.Request.Run] = true
		}
	}
	p.r.mu.Unlock()
	for _, root := range []string{filepath.Dir(p.temp), filepath.Dir(p.logs)} {
		entries, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !keep[entry.Name()] {
				if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
					return err
				}
			}
		}
	}
	if err := os.MkdirAll(p.logs, 0o700); err != nil {
		return err
	}
	return errors.Join(p.r.user.share(p.temp), p.r.user.own(p.home(), 0o700), p.r.user.own(p.tmp(), 0o700))
}

// env is the environment of the repository's scripts and of Bazel, and no variable of the
// runner's own process: what a GitHub group run's leg gives its steps for the push the run tests
// (.github/scripts/ci-leg.sh's base block, and each pass-through of .bazelrc's test:ci at the value
// that holds on the executors), the run's own home and temporary directory, the one PATH of every
// run with the client its bare bazel runs, and git's admission of the server's repositories. The
// base goes to Bazel's client, never to a test's key. A staging sets REGISTRY_MODE as ci-leg.sh
// sets it for a staging push on the group route, merged-range; a record run as for a push to main.
func (p *pass) env() []string {
	bazel, bare, mode := p.r.wrapper(clientGraph), p.r.wrapper(clientTools), "merged-range"
	if p.recordRun {
		bazel, bare, mode = p.r.wrapper(clientRecord), p.r.wrapper(clientRecord), "head"
	}
	env := []string{
		"PATH=" + p.r.runPath(),
		clientVar + "=" + bare,
		"HOME=" + p.home(),
		"TMPDIR=" + p.tmp(),
		"LANG=C.UTF-8",
		"CI=true",
		"GITHUB_ACTIONS=true",
		"RUNNER_TEMP=" + p.temp,
		"RUNNER_TRACKING_ID=" + p.tracking(),
		"GITHUB_WORKSPACE=" + p.checkout.dir,
		"GITHUB_REPOSITORY=" + p.req.Repo,
		"GITHUB_SHA=" + p.req.SHA,
		"GITHUB_REF=refs/heads/" + p.req.Ref,
		"GITHUB_EVENT_NAME=push",
		"GITHUB_RUN_ID=" + p.req.Run,
		"GITHUB_RUN_ATTEMPT=1",
		"GITHUB_JOB=" + p.job,
		"CI_DAILY_PAIR=false",
		"REGISTRY_MODE=" + mode,
		"REGISTRY_HEAD_SHA=" + p.req.SHA,
		"BAZEL=" + bazel,
		"BAZELISK_HOME=" + p.r.bazeliskHome(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + p.r.gitconfig(),
		"GIT_TERMINAL_PROMPT=0",
	}
	if p.base != "" {
		env = append(env, "LEGION_BASE_SHA="+p.base, "REGISTRY_BASE_SHA="+p.base)
	}
	return env
}

// command runs argv in dir as the staging user, with the run's environment, extra's variables
// over it, its output kept in the server's log of step, and answers its exit status, its standard
// output and the tail of its standard error. A run that ends (cancelled, or past its bound)
// interrupts the command as a step's timeout interrupts it on GitHub: SIGINT, then a kill. A
// command the runner cannot start makes the run unavailable, whatever the caller then records of
// its exit: under the staging user's credential the kernel answers a directory that user cannot
// enter as it answers an unstartable script of the push, and an unavailable run, which the bot's
// GitHub run then judges, never ejects a good push.
func (p *pass) command(ctx context.Context, step, dir string, extra []string, argv ...string) (int, []byte, string) {
	log, err := os.OpenFile(filepath.Join(p.logs, step+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return -1, nil, p.notStarted(step, "the step's log cannot be written: "+err.Error())
	}
	defer log.Close()
	_, _ = fmt.Fprintf(log, "$ %s\n", strings.Join(argv, " "))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, append(p.env(), extra...)
	if !strings.ContainsRune(argv[0], '/') {
		// exec finds a bare name on this process's PATH; the run's command is the one on the
		// run's PATH, the run's bazel first.
		found, err := lookPath(argv[0], p.r.runPath())
		if err != nil {
			return 127, nil, p.notStarted(step, err.Error())
		}
		cmd.Path, cmd.Err = found, nil
	}
	if p.r.user.credential != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: p.r.user.credential}
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) }
	cmd.WaitDelay = time.Minute
	var stdout, stderr bytes.Buffer
	cmd.Stdout = io.MultiWriter(&stdout, log)
	cmd.Stderr = io.MultiWriter(&stderr, log)
	err = children.run(cmd)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stdout.Bytes(), ""
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), stdout.Bytes(), tail(stderr.Bytes())
	case ctx.Err() != nil:
		return -1, stdout.Bytes(), "stopped: " + context.Cause(ctx).Error()
	case cmd.Process == nil:
		return -1, nil, p.notStarted(step, fmt.Sprintf("%s did not start as the staging user: %v", argv[0], err))
	}
	return -1, stdout.Bytes(), err.Error()
}

// notStarted marks the run unavailable where the runner could not start a command of step, and
// answers detail.
func (p *pass) notStarted(step, detail string) string {
	p.unavailable(runner.ReasonRunnerSetup+":"+step, detail)
	return detail
}

// bazelRun is one Bazel command of the run as the verdict reads it: its exit status, its build
// event file and the tail of its standard error.
type bazelRun struct {
	Exit   int
	BEP    string
	Stderr string
}

// bazel runs one Bazel command of step on client c, with a build event file of its own at bep,
// and keeps the command by "<arch>/<step>": its exit status as the run's exit code of that step,
// and what the verdict reads of it. It tells the run's start signal that a Bazel command starts.
// The command runs on the server the runner recorded for c, or starts c cold (takeServer), and a
// server it starts is recorded.
func (p *pass) bazel(ctx context.Context, c client, step, bep string, args ...string) (int, []byte, string) {
	key := p.r.s.Arch + "/" + step
	if err := p.runDir(filepath.Dir(bep)); err != nil {
		p.exits[key], p.commands[key] = -1, bazelRun{Exit: -1, BEP: bep, Stderr: err.Error()}
		return -1, nil, err.Error()
	}
	argv := append([]string{p.r.s.Bazel}, p.r.startup(c)...)
	argv = append(append(argv, args[0], "--build_event_json_file="+bep, "--nobuild_event_json_file_path_conversion"), args[1:]...)
	named, err := p.r.takeServer(c)
	if err != nil {
		detail := "the " + string(c) + " client's server: " + err.Error()
		p.unavailable(runner.ReasonRunnerSetup+":"+step, detail)
		p.exits[key], p.commands[key] = -1, bazelRun{Exit: -1, BEP: bep, Stderr: detail}
		return -1, nil, detail
	}
	p.signal.bazelStarts()
	exit, stdout, detail := p.command(ctx, step, p.checkout.dir, nil, argv...)
	p.r.recordServer(c, named)
	p.exits[key], p.commands[key] = exit, bazelRun{Exit: exit, BEP: bep, Stderr: detail}
	return exit, stdout, detail
}

// runDir makes dir, a directory under the run's directory, and each directory between them, the
// server's, which the staging user's commands write into and cannot replace.
func (p *pass) runDir(dir string) error {
	rel, err := filepath.Rel(p.temp, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%s is not under the run's directory %s", dir, p.temp)
	}
	path := p.temp
	for _, name := range strings.Split(rel, string(filepath.Separator)) {
		path = filepath.Join(path, name)
		if err := p.r.user.share(path); err != nil {
			return err
		}
	}
	return nil
}

// recordPriority puts a record run's actions behind a staging's: Buildbarn gives each invocation
// a share of the free slots scaled by 2 to the power of their priority difference over 100, so a
// record run takes at most 1 in 128 of them while a staging has work queued.
const recordPriority = "--remote_execution_priority=700"

// build are the options of every Bazel command that builds: CI's configuration on the operator's
// executor service, for this host's architecture alone, a record run's at its priority.
func (p *pass) build() []string {
	platform := "//bazel/remote:linux_" + p.r.s.Arch
	options := []string{"--config=ci", "--config=remote", "--platforms=" + platform, "--extra_execution_platforms=" + platform}
	if p.recordRun {
		options = append(options, recordPriority)
	}
	return options
}

// test are the options of every bazel test beside the build options, the same from one run to
// the next, so the warm client keeps its analysis cache: each test on an executor, the measured
// downloads, no runfiles tree, no upload of a local result, no retry that would truncate the build
// events, and no value of the run's own. The base is in the client's environment: a --test_env of
// it would put it into every test's key.
func (p *pass) test() []string {
	return []string{"--strategy=TestRunner=remote", "--remote_download_minimal", "--nobuild_runfile_links", "--noremote_upload_local_results",
		"--experimental_remote_cache_eviction_retries=0", "--nozip_undeclared_test_outputs"}
}

// downloaderScript is setup-bazel's script that writes the ~/.bazelrc of every Bazel command of a
// GitHub job and the downloader config it names (`common --downloader_config=<path>`).
const downloaderScript = ".github/actions/setup-bazel/home-rc.sh"

// downloader makes the Bazel release the tree names ready (prepareBazel), then runs the tree's own
// setup-bazel script before the run's first Bazel command, as each job's setup-bazel step runs it,
// into the run's home, which every Bazel command of the run (and of its scripts) reads as
// ~/.bazelrc: so each rule a GitHub job's downloader config holds (a rewrite, an allow, a block)
// holds the runner's fetches too, from the same source and never a copy. RUNNER_TEMP is one
// directory of the architecture's, so the config's path, and Bazel's options with it, stay the
// same from one run to the next. A script that fails is the tree's failure, as on GitHub: `red:
// downloader`.
func (p *pass) downloader(ctx context.Context) bool {
	if !p.prepareBazel(ctx) {
		return false
	}
	exit, stdout, detail := p.command(ctx, "downloader", p.checkout.dir, []string{"RUNNER_TEMP=" + p.r.downloaderDir()}, "bash", downloaderScript)
	if exit != 0 {
		p.record("downloader", runner.Failed, fmt.Sprintf("%s exited %d: %s", downloaderScript, exit, detail))
		return false
	}
	config := strings.TrimSpace(string(stdout))
	rc, err := p.readRunFile(filepath.Join(p.home(), ".bazelrc"))
	if err != nil || !strings.Contains(string(rc), "--downloader_config="+config) {
		p.record("downloader", runner.Failed, fmt.Sprintf("%s printed %q, which the ~/.bazelrc it wrote does not name: %v", downloaderScript, config, err))
		return false
	}
	p.record("downloader", runner.Passed, config)
	return true
}

// choose runs the selection as the targets job runs it on the group route, and reads this
// architecture's part: every label its classes hold.
func (p *pass) choose(ctx context.Context) bool {
	targets := filepath.Join(p.temp, "ci-targets")
	if err := p.runDir(targets); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, err.Error())
		return false
	}
	executed := filepath.Join(targets, "ci-executed.json")
	exit, stdout, detail := p.bazel(ctx, p.toolClient(), "selection", filepath.Join(p.temp, "selection", "bep.json"), append(append([]string{"run"}, p.build()...),
		"//tools/bazelci/cmd/ci-executed", "--", "--workspace", p.checkout.dir)...)
	if exit != 0 {
		p.record("selection", runner.Failed, fmt.Sprintf("bazel run //tools/bazelci/cmd/ci-executed exited %d: %s", exit, detail))
		return false
	}
	if err := errors.Join(writeRunFile(executed, stdout), writeRunFile(filepath.Join(targets, "base.txt"), []byte(p.base+"\n"))); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, err.Error())
		return false
	}
	exit, _, detail = p.command(ctx, "selection", p.checkout.dir, nil, ".github/scripts/ci-targets/targets.py", "select", "--route", "group", "--execution", executed, "--out", targets)
	if exit != 0 {
		p.record("selection", runner.Failed, fmt.Sprintf("targets.py select --route group exited %d: %s", exit, detail))
		return false
	}
	if err := p.readJSON(filepath.Join(targets, "selection.json"), &p.selection); err != nil {
		p.record("selection", runner.Failed, "targets.py wrote no selection: "+err.Error())
		return false
	}
	p.part = p.own().Requested()[p.r.s.Arch]
	p.record("selection", runner.Passed, fmt.Sprintf("%d labels on %s", len(p.part), p.r.s.Arch))
	return true
}

// own is the selection of this architecture's classes.
func (p *pass) own() runner.Selection { return selectionOn(p.selection, []string{p.r.s.Arch}) }

// ciStep runs the test Docker's canary, as each leg whose selection says docker runs it before
// its part.
func (p *pass) ciStep(ctx context.Context) {
	if slices.Contains(p.own().DockerArches(), p.r.s.Arch) {
		p.testOne(ctx, "ci-step", runner.DockerCanary)
	}
}

// serviceSettings runs the Postgres contract where a host class of this architecture has work.
func (p *pass) serviceSettings(ctx context.Context) {
	if p.own().HostWork() {
		p.testOne(ctx, "service-settings", runner.PostgresContract)
	}
}

// testOne runs one check's test on the run's test client, with the options of its part's bazel
// test and a compact execution log of its own, and keeps its result among the run's targets with
// its key.
func (p *pass) testOne(ctx context.Context, step, label string) {
	bep := filepath.Join(p.temp, step, "bep.json")
	args := append(append(append([]string{"test"}, p.build()...), p.test()...),
		"--execution_log_compact_file="+filepath.Join(filepath.Dir(bep), "execution-log.binpb.zst"), label)
	exit, _, detail := p.bazel(ctx, p.testClient(), step, bep, args...)
	if exit != 0 {
		p.details[step] = fmt.Sprintf("bazel test %s exited %d: %s", label, exit, detail)
	}
	p.keepResults(bep, map[string]bool{runner.CanonicalLabel(label): true}, nil, p.keysOf(ctx, step, filepath.Dir(bep)))
}

// keepResults adds each wanted label's result in a BEP to the run's targets: its summary status,
// cached where no result of it executed, the status of the verdict reader where one is given, and
// its key, through the test client's key store with keys, that invocation's test keys. The BEP is
// read from a copy the server made of it, as a regular file of the run's directory; a BEP it
// cannot so read gives no result.
func (p *pass) keepResults(bep string, wanted map[string]bool, statuses map[string]string, keys map[string]testKeys) {
	var summaries map[string]string
	cached := map[string]bool{}
	if copied, err := p.serverCopy(bep); err != nil {
		slog.Warn("merge bot runner: a run's build events cannot be read", "run", p.req.Run, "path", bep, "error", err)
	} else {
		summaries, _ = runner.ReadSummaries(copied)
		cached = readCached(copied)
	}
	var found []runner.TargetResult
	for label := range wanted {
		status := statuses[label]
		if status == "" {
			for raw, s := range summaries {
				if runner.CanonicalLabel(raw) == label {
					status = s
				}
			}
		}
		if status == "" {
			continue
		}
		found = append(found, runner.TargetResult{Label: label, Arch: p.r.s.Arch, Status: status, Cached: cached[label]})
	}
	p.targets = append(p.targets, p.store().apply(p.req.Run, found, keys)...)
	slices.SortFunc(p.targets, func(a, b runner.TargetResult) int { return strings.Compare(a.Label, b.Label) })
}

// readCached says, for each label with results in a BEP, whether every result came from a cache
// (cachedLocally, or executionInfo.cachedRemotely).
func readCached(path string) map[string]bool {
	cached := map[string]bool{}
	f, err := os.Open(path)
	if err != nil {
		return cached
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		var event struct {
			ID struct {
				TestResult *struct {
					Label string `json:"label"`
				} `json:"testResult"`
			} `json:"id"`
			TestResult *struct {
				CachedLocally bool `json:"cachedLocally"`
				ExecutionInfo struct {
					CachedRemotely bool `json:"cachedRemotely"`
				} `json:"executionInfo"`
			} `json:"testResult"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event.ID.TestResult == nil || event.TestResult == nil {
			continue
		}
		label := runner.CanonicalLabel(event.ID.TestResult.Label)
		hit := event.TestResult.CachedLocally || event.TestResult.ExecutionInfo.CachedRemotely
		if prior, seen := cached[label]; seen {
			hit = hit && prior
		}
		cached[label] = hit
	}
	return cached
}

// validate holds the selection to the push the run tests, and the tree to the rule that the
// repository names no executor.
func (p *pass) validate(context.Context) {
	var faults []string
	if !p.selection.Complete {
		faults = append(faults, "the selection is not complete")
	}
	if p.selection.Route != "group" {
		faults = append(faults, fmt.Sprintf("the selection's route is %q, not group", p.selection.Route))
	}
	if p.selection.HeadSHA != p.req.SHA {
		faults = append(faults, fmt.Sprintf("the selection names head %s, not %s", p.selection.HeadSHA, p.req.SHA))
	}
	if line, err := RemoteExecutorIn(p.checkout.dir); err != nil {
		faults = append(faults, err.Error())
	} else if line != "" {
		faults = append(faults, "the tree's .bazelrc names a remote executor ("+line+"); the operator's file names it, and the repository none")
	}
	if len(faults) > 0 {
		p.record("validate", runner.Failed, strings.Join(faults, "; "))
		return
	}
	p.record("validate", runner.Passed, "")
}

// leaveMain puts main's tree back in the checkout where the run's tree names a remote executor,
// however the run ended: the runner's next start refuses a checkout whose .bazelrc names one, so
// one such staging, which validate makes red, must not stop the runner. A main that names one
// still stops it, as it should.
func (p *pass) leaveMain() {
	if line, err := RemoteExecutorIn(p.checkout.dir); err != nil || line == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := p.checkout.git(ctx, p.checkout.dir, false, nil, "checkout", "--quiet", "--force", "--detach", "refs/remotes/origin/main"); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, "the checkout names a remote executor and could not return to main's tree: "+err.Error())
	}
}

// service holds the operator's file to what puts the executor's machine into each test's key:
// the identities of its tools, of its service images and of its services' settings.
func (p *pass) service(context.Context) {
	data, err := os.ReadFile(p.r.s.Bazelrc)
	if err != nil {
		p.record("service", runner.Failed, "the operator's file cannot be read: "+err.Error())
		return
	}
	set := map[string]bool{}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "test:remote" {
			continue
		}
		for _, option := range fields[1:] {
			name, value, ok := strings.Cut(strings.TrimPrefix(option, "--test_env="), "=")
			if strings.HasPrefix(option, "--test_env=") && ok && value != "" {
				set[name] = true
			}
		}
	}
	var missing []string
	for _, name := range []string{"LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"} {
		if !set[name] {
			missing = append(missing, "test:remote --test_env="+name+"=<identity>")
		}
	}
	if len(missing) > 0 {
		p.record("service", runner.Failed, "the operator's file sets no "+strings.Join(missing, " and no "))
		return
	}
	p.record("service", runner.Passed, "")
}

func (p *pass) partFile() string { return filepath.Join(p.temp, "leg", "part.txt") }

func (p *pass) bep() string { return filepath.Join(p.temp, "leg", "ordinary", "bep.json") }

// tests is the run's one bazel test of this architecture's part, on the executor service, with
// its build events, compact execution log and profile in files of the run's own.
func (p *pass) tests(ctx context.Context) {
	if len(p.part) == 0 {
		p.record("tests", runner.Passed, "the selection holds no test on "+p.r.s.Arch)
		p.record("verdict", runner.Passed, "a validated empty part")
		return
	}
	ordinary := filepath.Dir(p.bep())
	if err := errors.Join(p.runDir(ordinary), writeRunFile(p.partFile(), []byte(strings.Join(p.part, "\n")+"\n"))); err != nil {
		p.unavailable(runner.ReasonRunnerSetup, err.Error())
		return
	}
	if exit, _, detail := p.command(ctx, "evidence", p.checkout.dir, nil, "bash", ".github/scripts/leg-evidence.sh", "ledger", p.job, "1", "ordinary", p.partFile()); exit != 0 {
		p.details["evidence"] = fmt.Sprintf("leg-evidence.sh ledger exited %d: %s", exit, detail)
	}
	args := append(append(append([]string{"test"}, p.build()...), p.test()...),
		"--execution_log_compact_file="+filepath.Join(ordinary, "execution-log.binpb.zst"),
		"--profile="+filepath.Join(ordinary, "profile.json.gz"),
		"--target_pattern_file="+p.partFile())
	if len(p.r.s.ExcludeTags) > 0 {
		excluded := make([]string, len(p.r.s.ExcludeTags))
		for i, tag := range p.r.s.ExcludeTags {
			excluded[i] = "-" + tag
		}
		args = append(args, "--test_tag_filters="+strings.Join(excluded, ","))
	}
	exit, _, detail := p.bazel(ctx, p.testClient(), "tests", p.bep(), args...)
	p.ran = true
	if ctx.Err() != nil {
		p.record("tests", runner.Failed, fmt.Sprintf("bazel test was cut (%s) and exited %d", context.Cause(ctx), exit))
		return
	}
	p.record("tests", runner.Passed, fmt.Sprintf("bazel test ran to its end and exited %d: %s", exit, detail))
	p.partKeys = p.keysOf(ctx, "tests", ordinary)
}

// evidence keeps the test run's evidence as a leg's evidence step does.
func (p *pass) evidence(ctx context.Context) {
	if !p.ran {
		p.record("evidence", runner.Passed, "no test run to keep")
		return
	}
	exit, _, detail := p.command(ctx, "evidence", p.checkout.dir, nil, "bash", ".github/scripts/leg-evidence.sh", p.job, "1", "ordinary")
	if exit != 0 {
		p.record("evidence", runner.Failed, fmt.Sprintf("leg-evidence.sh exited %d: %s", exit, detail))
		return
	}
	p.record("evidence", runner.Passed, "")
}

// nativeReport is the part of bazel-cache verdict's report the runner reads.
type nativeReport struct {
	Outcome  string   `json:"outcome"`
	Complete bool     `json:"complete"`
	Reasons  []string `json:"reasons"`
	Targets  []struct {
		Label    string   `json:"label"`
		Outcome  string   `json:"outcome"`
		Complete bool     `json:"complete"`
		Reasons  []string `json:"reasons"`
		Status   string   `json:"status"`
	} `json:"targets"`
}

// judge runs the leg's verdict reader over the test run's BEP and its requested labels: the
// check passes only on PASS, complete, for the run and for every requested label.
func (p *pass) judge(ctx context.Context) {
	if !p.ran {
		return
	}
	exit, stdout, detail := p.bazel(ctx, p.toolClient(), "verdict", filepath.Join(p.temp, "verdict", "bep.json"), append(append([]string{"run"}, p.build()...),
		"//tools/bazelci/cmd/bazel-cache", "--", "verdict", "--command", "test", "--requested", p.partFile(), p.bep())...)
	if exit != 0 {
		p.record("verdict", runner.Failed, fmt.Sprintf("bazel-cache verdict exited %d: %s", exit, detail))
		return
	}
	if err := writeRunFile(filepath.Join(filepath.Dir(p.bep()), "verdict.json"), stdout); err != nil {
		p.record("verdict", runner.Failed, err.Error())
		return
	}
	var report nativeReport
	if err := json.Unmarshal(stdout, &report); err != nil {
		p.record("verdict", runner.Failed, "bazel-cache verdict printed no report: "+err.Error())
		return
	}
	wanted, statuses := map[string]bool{}, map[string]string{}
	var faults []string
	judged := map[string]bool{}
	for _, t := range report.Targets {
		label := runner.CanonicalLabel(t.Label)
		wanted[label], statuses[label], judged[label] = true, t.Status, t.Outcome == "PASS" && t.Complete
		if !judged[label] {
			faults = append(faults, fmt.Sprintf("%s %s (%s)", label, t.Outcome, strings.Join(t.Reasons, "; ")))
		}
	}
	for _, label := range p.part {
		if !wanted[runner.CanonicalLabel(label)] {
			faults = append(faults, label+" has no judgment")
		}
	}
	p.keepResults(p.bep(), wanted, statuses, p.partKeys)
	if report.Outcome != "PASS" || !report.Complete || len(faults) > 0 {
		faults = append([]string{fmt.Sprintf("the run is %s, complete %t (%s)", report.Outcome, report.Complete, strings.Join(report.Reasons, "; "))}, faults...)
		p.record("verdict", runner.Failed, strings.Join(faults, "; "))
		return
	}
	p.record("verdict", runner.Passed, "")
}

// failedTargets writes the failed-target file of a failed verdict, as a leg's step does after its
// verdict fails.
func (p *pass) failedTargets(ctx context.Context) {
	if !p.ran || p.checks["verdict"] == runner.Passed {
		p.record("failed-targets", runner.NotOwed, "")
		return
	}
	rc := filepath.Join(p.temp, "runtime.bazelrc")
	if err := writeRunFile(rc, nil); err != nil {
		p.record("failed-targets", runner.Failed, err.Error())
		return
	}
	exit, _, detail := p.command(ctx, "failed-targets", p.checkout.dir, nil, "bash", ".github/scripts/leg-failed-targets.sh", p.job, "1", rc)
	if exit != 0 {
		p.record("failed-targets", runner.Failed, fmt.Sprintf("leg-failed-targets.sh exited %d: %s", exit, detail))
		return
	}
	p.record("failed-targets", runner.Passed, "")
}

// graphChecks runs the graph checks where a GitHub group run runs them: test-arm64's leg 1. Only
// the script's own Bazel commands use the graph client, so a command of the runner's starts that
// client's server first, `bazel info release`, and the runner records it: the server the script
// reaches is then one the runner keeps warm, never one the staging's code started. That
// command's own failure is left to the script, whose Bazel meets it as a GitHub leg's does.
func (p *pass) graphChecks(ctx context.Context) {
	if p.r.s.Arch != runner.ArchOf("test-arm64") {
		p.record("graph-checks", runner.NotOwed, "")
		return
	}
	named, err := p.r.takeServer(clientGraph)
	if err != nil {
		p.unavailable(runner.ReasonRunnerSetup+":graph-checks", "the graph client's server: "+err.Error())
		return
	}
	p.command(ctx, "graph-server", p.checkout.dir, nil, append(append([]string{p.r.s.Bazel}, p.r.startup(clientGraph)...), "info", "release")...)
	p.r.recordServer(clientGraph, named)
	exit, _, detail := p.command(ctx, "graph-checks", p.checkout.dir, nil, ".github/scripts/graph-checks.sh", "--execution", filepath.Join(p.temp, "ci-targets", "ci-executed.json"))
	if exit != 0 {
		p.record("graph-checks", runner.Failed, fmt.Sprintf("graph-checks.sh exited %d: %s", exit, detail))
		return
	}
	p.record("graph-checks", runner.Passed, "")
}

// browserRows accounts for every selected browser target's rows, as ci-ok does, over this run's
// evidence, where this architecture runs the browser class's tests.
func (p *pass) browserRows(ctx context.Context) {
	browser := false
	for _, leg := range p.own().Legs["test-browser"] {
		browser = browser || len(leg.Labels) > 0
	}
	if !browser {
		p.record("browser-rows", runner.NotOwed, "")
		return
	}
	records := filepath.Join(p.temp, "browser-rows")
	if err := errors.Join(p.runDir(records), os.Symlink(filepath.Join(p.temp, "leg"), filepath.Join(records, "bazel-bep-test-browser-1"))); err != nil {
		p.record("browser-rows", runner.Missing, err.Error())
		return
	}
	exit, _, detail := p.command(ctx, "browser-rows", p.checkout.dir, nil, "bun", "packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts",
		"--expected", filepath.Join(p.temp, "ci-targets", "browser-expected.json"), "--records", records)
	switch exit {
	case 0:
		p.record("browser-rows", runner.Passed, "")
	case 1:
		p.record("browser-rows", runner.Failed, detail)
	default:
		p.record("browser-rows", runner.Missing, fmt.Sprintf("the browser row reader exited %d: %s", exit, detail))
	}
}

// untouched judges a failed run against the group's change, with merge-bot-check untouched over
// a record of this run, as ci-ok judges its run's failed legs.
func (p *pass) untouched(ctx context.Context) {
	if p.checks["failed-targets"] != runner.Passed {
		p.record("untouched", runner.NotOwed, "")
		return
	}
	targets, err := p.readRunFile(filepath.Join(p.temp, "leg-failed", "failed-targets.json"))
	if err != nil {
		p.record("untouched", runner.Missing, err.Error())
		return
	}
	added, modified, removed, err := p.checkout.changeSince(ctx, p.base, p.req.SHA)
	if err != nil {
		p.record("untouched", runner.Missing, err.Error())
		return
	}
	path := filepath.Join(p.temp, "untouched.json")
	data, err := json.Marshal(p.untouchedRecord(targets, added, modified, removed))
	if err == nil {
		err = writeRunFile(path, data)
	}
	if err != nil {
		p.record("untouched", runner.Missing, err.Error())
		return
	}
	exit, stdout, detail := p.bazel(ctx, p.toolClient(), "untouched", filepath.Join(p.temp, "untouched", "bep.json"), append(append([]string{"run"}, p.build()...), "//packages/envoy/cmd/merge-bot-check", "--", "untouched", "--from-file", path)...)
	switch exit {
	case 0:
		p.record("untouched", runner.Passed, strings.TrimSpace(string(stdout)))
	case 1:
		p.record("untouched", runner.Failed, detail)
	default:
		p.record("untouched", runner.Missing, fmt.Sprintf("merge-bot-check untouched exited %d: %s", exit, detail))
	}
}

// untouchedRecord is the record merge-bot-check untouched reads for this run: its one leg, whose
// steps conclude as this run's checks did, its failed-target file under the leg's check run, a
// job of ci-ok's that the check leaves out as its own, and the change from the base to the commit.
func (p *pass) untouchedRecord(targets []byte, added, modified, removed []string) map[string]any {
	conclusion := func(id string) string {
		switch p.checks[id] {
		case runner.Failed, runner.Missing:
			return "failure"
		case runner.NotOwed, runner.NotNeeded:
			return "skipped"
		}
		return "success"
	}
	var steps []map[string]string
	for _, step := range []struct{ name, id string }{
		{"Check the test Docker's contract", "ci-step"},
		{"Read the service's settings back", "service-settings"},
		{"Validate this leg's selection", "validate"},
		{"Run this leg's ordinary bazel test", "tests"},
		{"Keep the ordinary run's evidence", "evidence"},
		{"Judge this leg", "verdict"},
		{"Check the graph, its inputs, the image triggers and the Go test name lists", "graph-checks"},
	} {
		steps = append(steps, map[string]string{"name": step.name, "status": "completed", "conclusion": conclusion(step.id)})
	}
	return map[string]any{
		"repo": p.req.Repo, "run": 1, "self": 2, "staging": true,
		"jobs": []map[string]any{
			{"name": p.job + " (1)", "status": "completed", "conclusion": "failure", "check_run_url": "runner:check-runs/1", "steps": steps},
			{"name": "ci-ok", "status": "completed", "conclusion": "failure", "check_run_url": "runner:check-runs/2", "steps": []any{}},
		},
		"artifacts":      []string{"bazel-failed-1"},
		"failed_targets": map[string]json.RawMessage{"1": targets},
		"change":         map[string]any{"base": p.base, "head": p.req.SHA, "files": append(append([]string{}, added...), modified...), "added": added, "removed": removed},
	}
}

// readJSON reads the JSON file at path, a file of the run's directory, into v, naming the file in
// a fault of its JSON.
func (p *pass) readJSON(path string, v any) error {
	b, err := p.readRunFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// readRunFile reads path, a file under the run's directory that the staging user can write, only
// as a regular file reached inside that directory: a link at its name is refused, and so is a
// path that leaves the directory, so no file of the server's reaches the run's result.
func (p *pass) readRunFile(path string) ([]byte, error) {
	rel, err := filepath.Rel(p.temp, path)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("%s is not under the run's directory %s", path, p.temp)
	}
	root, err := os.OpenRoot(p.temp)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	named, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !named.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no regular file (%s)", path, named.Mode().Type())
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// The staging user can put a link at the name between the two reads: what was opened must be
	// the regular file the name held.
	if opened, err := f.Stat(); err != nil || !os.SameFile(named, opened) {
		return nil, fmt.Errorf("%s changed while the runner opened it: %v", path, err)
	}
	return io.ReadAll(f)
}

// serverCopy copies path, a file of the run's directory, into the server's log directory of the
// run, for a reader that takes a path, and answers the copy's path.
func (p *pass) serverCopy(path string) (string, error) {
	data, err := p.readRunFile(path)
	if err != nil {
		return "", err
	}
	rel, _ := filepath.Rel(p.temp, path)
	copied := filepath.Join(p.logs, strings.ReplaceAll(rel, string(filepath.Separator), "_"))
	return copied, os.WriteFile(copied, data, 0o600)
}

// lookPath is the first executable file of that name in the directories of path.
func lookPath(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no %s on the run's PATH", name)
}

// RemoteExecutorIn is the first option line of a checkout's .bazelrc, or of a file of the
// checkout it imports, that names a remote executor; "" for none, and for no checkout.
func RemoteExecutorIn(checkout string) (string, error) {
	seen := map[string]bool{}
	var walk func(path string) (string, error)
	walk = func(path string) (string, error) {
		if seen[path] {
			return "", nil
		}
		seen[path] = true
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		for n, line := range strings.Split(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
				continue
			}
			if (fields[0] == "import" || fields[0] == "try-import") && len(fields) == 2 {
				if rel, ok := strings.CutPrefix(fields[1], "%workspace%/"); ok {
					if found, err := walk(filepath.Join(checkout, rel)); found != "" || err != nil {
						return found, err
					}
				}
				continue
			}
			for _, option := range fields[1:] {
				if strings.HasPrefix(option, "--remote_executor") {
					rel, _ := filepath.Rel(checkout, path)
					return fmt.Sprintf("%s line %d", rel, n+1), nil
				}
			}
		}
		return "", nil
	}
	return walk(filepath.Join(checkout, ".bazelrc"))
}

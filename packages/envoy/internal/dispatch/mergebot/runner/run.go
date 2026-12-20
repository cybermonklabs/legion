package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/programfile"
)

// Settings are a runner's settings, which cmd/merge-bot-runner reads from its environment.
type Settings struct {
	// Repo is the repository the runner tests, owner/name.
	Repo string
	// Origin is the server it fetches the repository from, https://github.com.
	Origin string
	// Workdir holds the runner's checkout, Bazel's output base and its records of runs: the
	// runner's volume.
	Workdir string
	// Bazelrc is the operator's file, which names the executor service; the repository holds none.
	Bazelrc string
	// Arch is the architecture of the host and of every test the runner runs, x86_64 or arm64.
	Arch string
	// ExcludeTags are the tags of the tests whose preparation the runner has not taken over.
	ExcludeTags []string
	// RunBound ends a run that has not ended, unavailable: run_bound.
	RunBound time.Duration
	// DetectBound is how long after its request a run whose executor shows no start of its work
	// ends unavailable: executor_stalled.
	DetectBound time.Duration
	// Bazel is the path of the Bazel client (Bazelisk).
	Bazel string
	// Path is the PATH the runner's commands run with, after the directory of its Bazel wrapper.
	Path string
	// BazeliskHome is the directory the image seeded with the pinned Bazel, which the runner's
	// commands read as BAZELISK_HOME: no command of a run downloads a Bazel.
	BazeliskHome string
	// BazelDigest is the SHA-256 of that Bazel, .github/ci-tools.yaml's row for this
	// architecture, which the runner's commands read as BAZELISK_VERIFY_SHA256: a download
	// bazelisk would make after all is held to it, so it fails rather than runs.
	BazelDigest string
	// BazelVersion is that Bazel's version, the one a tree's .bazelversion must name: bazelisk
	// would fetch any other, which BAZELISK_VERIFY_SHA256 refuses.
	BazelVersion string
	// URLKey signs the public archive listener's URLs: at least 32 bytes.
	URLKey []byte
	// PublicURL is the base URL the deployment routes to the public archive listener.
	PublicURL string
	// SpoolLimit is the size of the spool above which the runner refuses new runs, spool_full.
	SpoolLimit int64
	// Events publishes the runner's events; nil keeps them recorded and publishes none.
	Events Publisher
}

// Runner is one architecture's runner. It tests one staging push at a time, in one warm checkout
// with one Bazel server, and keeps each run's record on its volume, so a run it held when its
// process stopped ends unavailable: runner_lost when it starts again.
type Runner struct {
	s       Settings
	now     func() time.Time
	execute func(context.Context, *record)

	mu sync.Mutex
	// runs is each run the volume holds a record of, by its identity.
	runs   map[string]Request
	active *record
	// closed refuses every start once Close has begun.
	closed bool
	// pending is each run whose record holds an event the stream has not stored; wake starts a
	// pass of the publisher, stopPublish ends it, and published closes when it has ended.
	pending     map[string]bool
	wake        chan struct{}
	stopPublish context.CancelFunc
	published   chan struct{}
}

// record is a run as the volume holds it; access never reaches the volume.
type record struct {
	Request Request        `json:"request"`
	Result  Result         `json:"result"`
	Events  []pendingEvent `json:"events,omitempty"`
	access  StageAccess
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

// bazelDigest is the SHA-256 of the Bazel the image seeded, as .github/ci-tools.yaml writes a
// row's digest: 64 lower-case hex digits.
var bazelDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// bazelMetadata is the name of bazelisk's metadata file of a Bazel release for Linux, which holds
// the digest of that version's binary: bazel-<version>-linux-<machine>.
var bazelMetadata = regexp.MustCompile(`^bazel-([0-9A-Za-z.+_-]+)-linux-(x86_64|arm64)$`)

// PinnedBazel is the version and digest of the one Bazel the image seeded in home: the digest is
// the name of the single directory under its downloads/sha256, and the version is the one of the
// single metadata file under downloads/metadata/bazelbuild, which must name that digest. The image
// computes both for the architecture it builds, so nothing but the home has to name them.
func PinnedBazel(home string) (version, digest string, err error) {
	entries, err := os.ReadDir(filepath.Join(home, "downloads", "sha256"))
	if err != nil {
		return "", "", fmt.Errorf("the bazelisk home holds no seeded Bazel: %w", err)
	}
	var digests []string
	for _, entry := range entries {
		if entry.IsDir() && bazelDigest.MatchString(entry.Name()) {
			digests = append(digests, entry.Name())
		}
	}
	if len(digests) != 1 {
		return "", "", fmt.Errorf("the bazelisk home %s holds %d seeded Bazels, want the one the image pinned", home, len(digests))
	}
	metadata := filepath.Join(home, "downloads", "metadata", "bazelbuild")
	if entries, err = os.ReadDir(metadata); err != nil {
		return "", "", fmt.Errorf("the bazelisk home holds no Bazel version: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if bazelMetadata.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	if len(names) != 1 {
		return "", "", fmt.Errorf("the bazelisk home %s names %d Bazel versions, want the one the image pinned", home, len(names))
	}
	named, err := os.ReadFile(filepath.Join(metadata, names[0]))
	if err != nil {
		return "", "", fmt.Errorf("the bazelisk home's Bazel version cannot be read: %w", err)
	}
	if got := strings.TrimSpace(string(named)); got != digests[0] {
		return "", "", fmt.Errorf("the bazelisk home's %s names the Bazel %s, not the seeded %s", names[0], got, digests[0])
	}
	return bazelMetadata.FindStringSubmatch(names[0])[1], digests[0], nil
}

// SeededBazel is where bazelisk finds a Bazel of that digest without downloading one, the layout
// setup-bazel seeds on a GitHub runner and the runner's image seeds in its bazelisk home.
func SeededBazel(home, digest string) string {
	return filepath.Join(home, "downloads", "sha256", digest, "bin", "bazel")
}

// BazelMetadata is bazelisk's metadata file of version on arch in home, which holds the digest
// of that version's binary: bazelisk reads it to find a seeded Bazel of the version a tree names.
func BazelMetadata(home, version, arch string) string {
	return filepath.Join(home, "downloads", "metadata", "bazelbuild", "bazel-"+version+"-linux-"+arch)
}

// checkSeededBazel refuses a start whose seeded Bazel is missing or is not the pinned bytes: the
// runner would otherwise run a Bazel nothing holds to the repository's pin, or bazelisk would
// download one, which BAZELISK_VERIFY_SHA256 then refuses in the middle of a run rather than here.
func checkSeededBazel(home, digest string) error {
	path := SeededBazel(home, digest)
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("the pinned Bazel is not in the bazelisk home: %w", err)
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return fmt.Errorf("the pinned Bazel cannot be read: %w", err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != digest {
		return fmt.Errorf("the Bazel at %s is %s, and this runner's pin is %s", path, got, digest)
	}
	return nil
}

// Open opens the runner of s: it refuses settings it cannot run with, a seeded Bazel that is not
// the pinned bytes, and a checkout whose .bazelrc names a remote executor, and ends each run its
// volume holds as running, since this process did not start it.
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
	case !filepath.IsAbs(s.BazeliskHome) || strings.ContainsRune(s.BazeliskHome, '\''):
		return nil, fmt.Errorf("the bazelisk home %q is not an absolute path without a quote", s.BazeliskHome)
	case !bazelDigest.MatchString(s.BazelDigest):
		return nil, fmt.Errorf("the pinned Bazel's digest %q is not a 64-hex SHA-256", s.BazelDigest)
	case s.BazelVersion == "":
		return nil, errors.New("no version of the pinned Bazel")
	case strings.ContainsRune(s.Bazelrc, '\''):
		return nil, fmt.Errorf("the operator's file %q holds a quote", s.Bazelrc)
	case len(s.URLKey) < 32:
		return nil, errors.New("the archive URL key holds fewer than 32 bytes")
	case s.SpoolLimit <= 0:
		return nil, errors.New("the spool limit is not positive")
	}
	if err := checkSeededBazel(s.BazeliskHome, s.BazelDigest); err != nil {
		return nil, err
	}
	if u, err := url.Parse(s.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || strings.Trim(u.Path, "/") != "" {
		return nil, fmt.Errorf("the public URL %q is no http(s) origin: the public listener serves /a/{digest} at its root", s.PublicURL)
	}
	if f, err := os.Open(s.Bazelrc); err != nil {
		return nil, fmt.Errorf("the operator's file cannot be read: %w", err)
	} else {
		_ = f.Close()
	}
	r := &Runner{s: s, now: time.Now, runs: map[string]Request{}, pending: map[string]bool{}, wake: make(chan struct{}, 1), published: make(chan struct{})}
	r.execute = r.run
	if line, err := RemoteExecutorIn(r.checkoutDir()); err != nil {
		return nil, err
	} else if line != "" {
		return nil, fmt.Errorf("the checkout's .bazelrc names a remote executor (%s): the operator's file names the executor, and the repository none", line)
	}
	for _, dir := range []string{r.recordsDir(), r.spoolDir(), r.archDir("bin"), r.archDir("home"), r.archDir("work")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if err := r.removeLeftovers(); err != nil {
		return nil, err
	}
	wrapper := fmt.Sprintf("#!/bin/sh\nexec '%s' %s \"$@\"\n", s.Bazel, strings.Join(quoteAll(r.startup()), " "))
	if err := programfile.Write(filepath.Join(r.archDir("bin"), "bazel"), os.O_TRUNC, 0o755, strings.NewReader(wrapper)); err != nil {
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
			return nil, err
		}
		if rec.Result.State == StateRunning {
			rec.Result.State, rec.Result.Verdict, rec.Result.Reason, rec.Result.EndedAt = StateFinished, Unavailable, "runner_lost", r.now()
			r.runs[name] = rec.Request
			r.emitLocked(rec, Event{Kind: EventUnavailable, Reason: "runner_lost", Detail: "the runner stopped during the run"})
			slog.Warn("merge bot runner: a run this runner held when it stopped ended unavailable", "run", name, "reason", "runner_lost")
		}
		// A record stays while the stream owes one of its events or the spool holds its archive.
		owed := slices.ContainsFunc(rec.Events, func(p pendingEvent) bool { return !p.Published })
		if !owed && !r.archived(rec) && !rec.Result.EndedAt.IsZero() && r.now().Sub(rec.Result.EndedAt) > recordsKept {
			if err := os.Remove(r.recordPath(name)); err != nil {
				return nil, err
			}
			continue
		}
		r.runs[name] = rec.Request
		if owed {
			r.pending[name] = true
		}
	}
	if s.Events != nil {
		ctx, stop := context.WithCancel(context.Background())
		r.stopPublish = stop
		go r.publishLoop(ctx)
		select {
		case r.wake <- struct{}{}:
		default:
		}
	} else {
		close(r.published)
	}
	return r, nil
}

// archived says the spool still holds the run's archive.
func (r *Runner) archived(rec *record) bool {
	digest, _, _ := strings.Cut(rec.Result.Outputs.Digests[ArchiveName], "/")
	if digest == "" {
		return false
	}
	_, err := os.Stat(r.archivePath(digest))
	return err == nil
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

// archDir is a directory of this architecture's on the volume: its checkout, its Bazel output
// base, the bazel wrapper its scripts run, and each run's working directory.
func (r *Runner) archDir(name string) string { return filepath.Join(r.s.Workdir, r.s.Arch, name) }

func (r *Runner) checkoutDir() string { return r.archDir("checkout") }

// startup are the Bazel startup options of every command of the runner's, and of each command its
// scripts run through the wrapper: one output base on the volume and the operator's file, so every
// command reaches one server, which stays warm from one run to the next.
func (r *Runner) startup() []string {
	return []string{"--output_base=" + r.archDir("output_base"), "--bazelrc=" + r.s.Bazelrc}
}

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

// save writes rec whole under its name, never with its access.
func (r *Runner) save(rec *record) error {
	stored := *rec
	stored.Request.Access = StageAccess{}
	data, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(r.recordsDir(), ".run-*")
	if err != nil {
		return err
	}
	_, err = temp.Write(data)
	err = errors.Join(err, temp.Close())
	if err == nil {
		err = os.Rename(temp.Name(), r.recordPath(rec.Request.Run))
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}

// Start starts the run req names, or answers the run of that name where the runner holds it: a
// repeat of a start whose answer was lost finds the same run. It refuses another request under a
// name it holds, and a new run while one is in flight.
func (r *Runner) Start(req Request) (Result, bool, error) {
	if err := req.check(r.s.Repo); err != nil {
		return Result{}, false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if held, ok := r.runs[req.Run]; ok {
		if !held.same(req) {
			return Result{}, false, &APIError{Status: http.StatusConflict, Code: CodeRunConflict, Message: "this runner holds run " + strconv.Quote(req.Run) + " for another push"}
		}
		result, ok := r.resultLocked(req.Run)
		if !ok {
			return Result{}, false, fmt.Errorf("the record of run %s cannot be read", req.Run)
		}
		return result, false, nil
	}
	if r.closed {
		return Result{}, false, &APIError{Status: http.StatusServiceUnavailable, Code: CodeStopping, Message: "the runner is stopping"}
	}
	if held, err := r.spoolBytes(); err != nil || held > r.s.SpoolLimit {
		detail := fmt.Sprintf("the spool holds %d bytes, above its limit of %d, until the bot acknowledges its archives", held, r.s.SpoolLimit)
		if err != nil {
			detail = "the spool cannot be read: " + err.Error()
		}
		return Result{}, false, &APIError{Status: http.StatusServiceUnavailable, Code: CodeSpoolFull, Message: detail}
	}
	if r.active != nil {
		return Result{}, false, &APIError{Status: http.StatusConflict, Code: CodeInFlight, Message: "run " + strconv.Quote(r.active.Request.Run) + " of staging " + r.active.Request.Staging + " is in flight"}
	}
	rec := &record{Request: req, access: req.Access, done: make(chan struct{})}
	rec.Request.Access = StageAccess{}
	rec.Result = Result{Run: req.Run, Repo: req.Repo, SHA: req.SHA, State: StateRunning, RequestedAt: r.now(),
		ExitCodes: map[string]int{}, ServerRestarted: map[string]bool{}, Checks: []CheckResult{}, Targets: []TargetResult{}, Outputs: Outputs{Digests: map[string]string{}}}
	if err := r.save(rec); err != nil {
		return Result{}, false, err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	rec.cancel = cancel
	r.runs[req.Run], r.active = rec.Request, rec
	go func() {
		defer close(rec.done)
		defer cancel(nil)
		r.execute(ctx, rec)
	}()
	slog.Info("merge bot runner: a run started", "run", req.Run, "staging", req.Staging, "push", req.Push, "sha", req.SHA, "access", req.Access)
	return rec.Result.clone(), true, nil
}

// Result is the run of that name, where the runner holds it.
func (r *Runner) Result(run string) (Result, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.resultLocked(run)
}

func (r *Runner) resultLocked(run string) (Result, bool) {
	if r.active != nil && r.active.Request.Run == run {
		return r.active.Result.clone(), true
	}
	if _, ok := r.runs[run]; !ok {
		return Result{}, false
	}
	rec, err := r.load(run)
	if err != nil {
		slog.Error("merge bot runner: a run's record cannot be read", "run", run, "error", err)
		return Result{}, false
	}
	return rec.Result, true
}

// Cancel stops the run of that name where it is in flight; it ends unavailable: cancelled.
func (r *Runner) Cancel(run string) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil && r.active.Request.Run == run {
		r.active.cancel(errCancelled)
		return r.active.Result.clone(), nil
	}
	result, ok := r.resultLocked(run)
	if !ok {
		return Result{}, &APIError{Status: http.StatusNotFound, Code: CodeUnknownRun, Message: "this runner holds no run " + strconv.Quote(run)}
	}
	return result, nil
}

// healthWait is how long the health waits for each set's probe to show a worker start it.
const healthWait = 20 * time.Second

// Health is the runner's architecture, the tags it leaves out, and the state of a probe of each
// property set its checkout owes, after at most healthWait.
func (r *Runner) Health(ctx context.Context) Health {
	return Health{Arch: r.s.Arch, ExcludeTags: append([]string{}, r.s.ExcludeTags...), Probes: r.healthProbes(ctx, healthWait)}
}

// Close stops the run in flight, which ends unavailable: runner_lost, as a run this runner held
// when its process stopped ends at its next start, refuses every later start, and returns once
// the run has ended, its record is written, and the publisher has had closeDrain to publish the
// events the stream still owes, which a later start publishes otherwise.
func (r *Runner) Close() {
	r.mu.Lock()
	r.closed = true
	active := r.active
	r.mu.Unlock()
	if active != nil {
		active.cancel(errStopped)
		<-active.done
	}
	if r.stopPublish == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), closeDrain)
	defer cancel()
	for r.owes() && ctx.Err() == nil {
		if !r.publishPending(ctx) {
			select {
			case <-ctx.Done():
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	r.stopPublish()
	<-r.published
}

// closeDrain bounds how long Close tries the events the stream still owes.
const closeDrain = 10 * time.Second

func (r *Runner) owes() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending) > 0
}

// wait blocks until the run of that name, started by this process, has ended.
func (r *Runner) wait(run string) {
	r.mu.Lock()
	var done chan struct{}
	if r.active != nil && r.active.Request.Run == run {
		done = r.active.done
	}
	r.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (res Result) clone() Result {
	c := res
	c.ExitCodes = cloneMap(res.ExitCodes)
	c.ServerRestarted = cloneMap(res.ServerRestarted)
	c.Checks = slices.Clone(res.Checks)
	c.Targets = slices.Clone(res.Targets)
	c.Outputs.Digests = cloneMap(res.Outputs.Digests)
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
	before := p.serverPID()
	p.execute(watched)
	// The steps' end ends the watch: a stall it finds later judges no work of the run.
	stopRun(nil)
	after := p.serverPID()
	// A run cut before its verdict step, the reader of its test command's results, still keeps
	// each result its test command wrote: a failure it saw stays recorded.
	if _, judged := p.checks["verdict"]; p.ran && !judged {
		wanted := map[string]bool{}
		for _, label := range p.part {
			wanted[canonicalLabel(label)] = true
		}
		p.keepResults(p.bep(), wanted, nil)
	}
	p.leaveMain()
	// A cut run failed where it was cut: the cut is its reason, not the failure the cut caused.
	var stalled *noExecutor
	if errors.As(context.Cause(watched), &stalled) {
		p.reason, p.reasonDetail = stalled.reason, stalled.detail
	}
	switch context.Cause(watched) {
	case errCancelled:
		p.reason, p.reasonDetail = "cancelled", "the bot cancelled the run"
	case errStopped:
		p.reason, p.reasonDetail = "runner_lost", errStopped.Error()
	case errRunBound:
		p.reason, p.reasonDetail = "run_bound", "the run passed its bound of "+r.s.RunBound.String()
	}
	evidence := RunnerEvidence{Selection: p.selection, Checks: p.checks, Targets: p.targets, ExcludedTags: r.s.ExcludeTags}
	verdict, reason := verdictOf(verdictInput{Arches: []string{r.s.Arch}, Evidence: evidence, ExitCodes: p.exits,
		Elapsed: r.now().Sub(started), Bound: r.s.RunBound, Unavailable: p.reason})
	evidence.Verdict = verdict
	end := p.endEvent(verdict, reason)
	digests, err := p.outputs()
	if err != nil {
		slog.Error("merge bot runner: a run's archive cannot be written", "run", rec.Request.Run, "error", err)
		if verdict != Unavailable {
			p.reasonDetail = "the run's archive cannot be written: " + err.Error()
			verdict, reason = Unavailable, "runner_setup"
			end = Event{Kind: EventUnavailable, Reason: reason, Detail: p.reasonDetail}
		}
	}
	r.finish(rec, func(res *Result) {
		res.Verdict, res.Reason = verdict, reason
		res.ExitCodes = p.exits
		res.ServerRestarted = map[string]bool{r.s.Arch: before == "" || before != after}
		res.Targets = p.targets
		res.Checks = checkResults(evidence.on([]string{r.s.Arch}), p.details)
		if p.reasonDetail != "" {
			res.Checks = append(res.Checks, CheckResult{ID: "runner", Outcome: Missing, Detail: p.reasonDetail})
		}
		if digests != nil {
			res.Outputs.Digests = digests
		}
	}, end)
	slog.Info("merge bot runner: a run ended", "run", rec.Request.Run, "verdict", verdict, "reason", reason, "seconds", r.now().Sub(started).Seconds())
}

// finish records the run's end, as set sets it, with the events it owes, and frees the runner for
// the next run.
func (r *Runner) finish(rec *record, set func(*Result), events ...Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	set(&rec.Result)
	rec.Result.State, rec.Result.EndedAt = StateFinished, r.now()
	for _, e := range events {
		r.emitLocked(rec, e)
	}
	if err := r.save(rec); err != nil {
		slog.Error("merge bot runner: a run's end cannot be recorded", "run", rec.Request.Run, "error", err)
	}
	r.active = nil
}

// checkResults is each check the runner owes, in the table's order, with its outcome on the
// evidence and the detail the run recorded for it.
func checkResults(evidence RunnerEvidence, details map[string]string) []CheckResult {
	var out []CheckResult
	for _, check := range owedChecks() {
		out = append(out, CheckResult{ID: check.ID, Outcome: check.Runner(evidence), Detail: details[check.ID]})
	}
	return out
}

// pass is one run's work: its paths, what it found and each check's outcome.
type pass struct {
	r        *Runner
	req      Request
	job      string
	temp     string
	checkout *checkout

	base      string
	selection Selection
	part      []string
	ran       bool

	checks       map[string]Outcome
	details      map[string]string
	targets      []TargetResult
	exits        map[string]int
	reason       string
	reasonDetail string
	// requestedAt is the run's request, from which the start signal's bound counts, and stopRun
	// ends the run with the start signal's cause.
	requestedAt time.Time
	stopRun     context.CancelCauseFunc
	// rec is the run's record, which its events go to.
	rec *record
}

func (r *Runner) newPass(rec *record) *pass {
	temp := filepath.Join(r.archDir("work"), rec.Request.Run)
	return &pass{
		r: r, req: rec.Request, rec: rec, job: "test-" + r.s.Arch, temp: temp,
		checkout: &checkout{dir: r.checkoutDir(), home: r.archDir("home"), url: strings.TrimRight(r.s.Origin, "/") + "/" + r.s.Repo + ".git", access: rec.access, path: r.s.Path},
		checks:   map[string]Outcome{}, details: map[string]string{}, targets: []TargetResult{}, exits: map[string]int{},
		requestedAt: rec.Result.RequestedAt,
	}
}

// record keeps a check's outcome where the run records it as a script or a step of its own; the
// first outcome of a check stands.
func (p *pass) record(id string, outcome Outcome, detail string) {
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
// and stops where a later check has nothing to run on.
func (p *pass) execute(ctx context.Context) {
	if err := p.fresh(); err != nil {
		p.unavailable("runner_setup", "the run's working directory: "+err.Error())
		return
	}
	if !p.history(ctx) || ctx.Err() != nil || !p.bazelVersion() {
		return
	}
	p.watchStart(ctx, p.stopRun)
	if !p.downloader(ctx) || !p.choose(ctx) {
		return
	}
	p.emitStarted()
	for _, step := range []func(context.Context){p.ciStep, p.serviceSettings, p.validate, p.service, p.tests, p.evidence, p.judge, p.failedTargets, p.graphChecks, p.browserRows, p.untouched} {
		if ctx.Err() != nil {
			return
		}
		step(ctx)
	}
}

// fresh makes the run's working directory, RUNNER_TEMP to the repository's scripts, and drops
// those of the runs before it.
func (p *pass) fresh() error {
	work := filepath.Dir(p.temp)
	entries, err := os.ReadDir(work)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(work, entry.Name())); err != nil {
			return err
		}
	}
	return os.MkdirAll(filepath.Join(p.temp, "logs"), 0o700)
}

// env is the environment of the repository's scripts and of Bazel: what a GitHub group run's leg
// gives its steps for the push the run tests, the runner's own bazel wrapper first on PATH, and
// no variable of the runner's own process.
func (p *pass) env() []string {
	env := []string{
		"PATH=" + p.r.archDir("bin") + ":" + p.r.s.Path,
		"HOME=" + p.r.archDir("home"),
		"LANG=C.UTF-8",
		"CI=true",
		"RUNNER_TEMP=" + p.temp,
		"GITHUB_WORKSPACE=" + p.checkout.dir,
		"GITHUB_REPOSITORY=" + p.req.Repo,
		"GITHUB_SHA=" + p.req.SHA,
		"GITHUB_REF=refs/heads/" + p.req.Ref,
		"GITHUB_EVENT_NAME=push",
		"GITHUB_RUN_ID=" + p.req.Run,
		"GITHUB_RUN_ATTEMPT=1",
		"GITHUB_JOB=" + p.job,
		"CI_DAILY_PAIR=false",
		"BAZEL=" + filepath.Join(p.r.archDir("bin"), "bazel"),
		// Every Bazel of a run is the one the image seeded, and a download bazelisk would make
		// after all is held to the pinned digest, so it fails rather than runs.
		"BAZELISK_HOME=" + p.r.s.BazeliskHome,
		"BAZELISK_VERIFY_SHA256=" + p.r.s.BazelDigest,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}
	if p.base != "" {
		env = append(env, "LEGION_BASE_SHA="+p.base)
	}
	return env
}

// command runs argv in dir with the run's environment, extra's variables over it, its output
// kept in the run's log of step, and answers its exit status, its standard output and the tail of
// its standard error. A run that ends (cancelled, or past its bound) interrupts the command as a
// step's timeout interrupts it on GitHub: SIGINT, then a kill.
func (p *pass) command(ctx context.Context, step, dir string, extra []string, argv ...string) (int, []byte, string) {
	log, err := os.OpenFile(filepath.Join(p.temp, "logs", step+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return -1, nil, "the step's log cannot be written: " + err.Error()
	}
	defer log.Close()
	_, _ = fmt.Fprintf(log, "$ %s\n", strings.Join(argv, " "))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, append(p.env(), extra...)
	if !strings.ContainsRune(argv[0], '/') {
		// exec finds a bare name on this process's PATH; the run's command is the one on the
		// run's PATH, the bazel wrapper first.
		found, err := lookPath(argv[0], p.r.archDir("bin")+":"+p.r.s.Path)
		if err != nil {
			return 127, nil, err.Error()
		}
		cmd.Path, cmd.Err = found, nil
	}
	// Bazel's client and every process it started form one group, which an interrupt reaches
	// whole, as a terminal's interrupt does; WaitDelay bounds a child that ignores it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
	cmd.WaitDelay = time.Minute
	var stdout, stderr bytes.Buffer
	cmd.Stdout = io.MultiWriter(&stdout, log)
	cmd.Stderr = io.MultiWriter(&stderr, log)
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, stdout.Bytes(), ""
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), stdout.Bytes(), tail(stderr.Bytes())
	}
	if ctx.Err() != nil {
		return -1, stdout.Bytes(), "stopped: " + context.Cause(ctx).Error()
	}
	return -1, stdout.Bytes(), err.Error()
}

// bazel runs one Bazel command of step with the runner's startup options, and keeps its exit
// status as the run's exit code of that step.
func (p *pass) bazel(ctx context.Context, step string, args ...string) (int, []byte, string) {
	exit, stdout, detail := p.command(ctx, step, p.checkout.dir, nil, append(append([]string{p.r.s.Bazel}, p.r.startup()...), args...)...)
	p.exits[p.r.s.Arch+"/"+step] = exit
	return exit, stdout, detail
}

// build are the options of every Bazel command that builds: CI's configuration on the operator's
// executor service, for this host's architecture alone.
func (p *pass) build() []string {
	platform := "//bazel/remote:linux_" + p.r.s.Arch
	return []string{"--config=ci", "--config=remote", "--platforms=" + platform, "--extra_execution_platforms=" + platform}
}

// test are the options of every bazel test of the run beside the build options.
func (p *pass) test() []string {
	return []string{"--test_env=LEGION_BASE_SHA=" + p.base, "--nobuild_event_json_file_path_conversion"}
}

// serverPID is the process id of this architecture's Bazel server, "" where none runs.
func (p *pass) serverPID() string {
	data, err := os.ReadFile(filepath.Join(p.r.archDir("output_base"), "server", "server.pid.txt"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// bazelVersion holds the tree to the Bazel the image seeded: bazelisk runs the version the tree's
// .bazelversion names and would fetch any other, which BAZELISK_VERIFY_SHA256 then refuses. A tree
// on another version, a Bazel bump, ends the run unavailable before its first Bazel command, so
// the bump waits for a runner image on that version rather than reading as the staging's failure.
func (p *pass) bazelVersion() bool {
	data, err := os.ReadFile(filepath.Join(p.checkout.dir, ".bazelversion"))
	tree := strings.TrimSpace(string(data))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		p.unavailable("bazel_version", "the tree has no .bazelversion, and this runner's seeded Bazel is "+p.r.s.BazelVersion)
		return false
	case err != nil:
		p.unavailable("runner_setup", "the tree's .bazelversion cannot be read: "+err.Error())
		return false
	case tree != p.r.s.BazelVersion:
		p.unavailable("bazel_version", "the tree's .bazelversion is "+tree+", and this runner's seeded Bazel is "+p.r.s.BazelVersion)
		return false
	}
	return true
}

// downloaderScript is setup-bazel's script that writes the ~/.bazelrc of every Bazel command of a
// GitHub job and the downloader config it names (`common --downloader_config=<path>`).
const downloaderScript = ".github/actions/setup-bazel/home-rc.sh"

// downloader runs the tree's own setup-bazel script before the run's first Bazel command, as
// each job's setup-bazel step runs it, into this architecture's home on the volume, which every
// Bazel command of the run (and of its scripts) reads as ~/.bazelrc: so each rule a GitHub job's
// downloader config holds (a rewrite, an allow, a block) holds the runner's fetches too, from the
// same source and never a copy. RUNNER_TEMP is that home, so the config's path, and Bazel's
// options with it, stay the same from one run to the next. A script that fails is the tree's
// failure, as on GitHub: `red: downloader`.
func (p *pass) downloader(ctx context.Context) bool {
	home := p.r.archDir("home")
	exit, stdout, detail := p.command(ctx, "downloader", p.checkout.dir, []string{"RUNNER_TEMP=" + home}, "bash", downloaderScript)
	if exit != 0 {
		p.record("downloader", Failed, fmt.Sprintf("%s exited %d: %s", downloaderScript, exit, detail))
		return false
	}
	config := strings.TrimSpace(string(stdout))
	rc, err := os.ReadFile(filepath.Join(home, ".bazelrc"))
	if err != nil || !strings.Contains(string(rc), "--downloader_config="+config) {
		p.record("downloader", Failed, fmt.Sprintf("%s printed %q, which the ~/.bazelrc it wrote does not name: %v", downloaderScript, config, err))
		return false
	}
	p.record("downloader", Passed, config)
	return true
}

// choose runs the selection as the targets job runs it on the group route, and reads this
// architecture's part: every label its classes hold.
func (p *pass) choose(ctx context.Context) bool {
	targets := filepath.Join(p.temp, "ci-targets")
	if err := os.MkdirAll(targets, 0o700); err != nil {
		p.unavailable("runner_setup", err.Error())
		return false
	}
	executed := filepath.Join(targets, "ci-executed.json")
	exit, stdout, detail := p.bazel(ctx, "selection", append(append([]string{"run"}, p.build()...),
		"--build_event_json_file="+filepath.Join(p.temp, "selection", "bep.json"), "--nobuild_event_json_file_path_conversion",
		"//tools/bazelci/cmd/ci-executed", "--", "--workspace", p.checkout.dir)...)
	if exit != 0 {
		p.record("selection", Failed, fmt.Sprintf("bazel run //tools/bazelci/cmd/ci-executed exited %d: %s", exit, detail))
		return false
	}
	if err := errors.Join(os.WriteFile(executed, stdout, 0o600), os.WriteFile(filepath.Join(targets, "base.txt"), []byte(p.base+"\n"), 0o600)); err != nil {
		p.unavailable("runner_setup", err.Error())
		return false
	}
	exit, _, detail = p.command(ctx, "selection", p.checkout.dir, nil, ".github/scripts/ci-targets/targets.py", "select", "--route", "group", "--execution", executed, "--out", targets)
	if exit != 0 {
		p.record("selection", Failed, fmt.Sprintf("targets.py select --route group exited %d: %s", exit, detail))
		return false
	}
	if err := readJSON(filepath.Join(targets, "selection.json"), &p.selection); err != nil {
		p.record("selection", Failed, "targets.py wrote no selection: "+err.Error())
		return false
	}
	p.part = p.selection.on([]string{p.r.s.Arch}).Requested()[p.r.s.Arch]
	p.record("selection", Passed, fmt.Sprintf("%d labels on %s", len(p.part), p.r.s.Arch))
	return true
}

// own is the selection of this architecture's classes.
func (p *pass) own() Selection { return p.selection.on([]string{p.r.s.Arch}) }

// ciStep runs the test Docker's canary, as each leg whose selection says docker runs it before
// its part.
func (p *pass) ciStep(ctx context.Context) {
	if slices.Contains(p.own().dockerArches(), p.r.s.Arch) {
		p.testOne(ctx, "ci-step", DockerCanary)
	}
}

// serviceSettings runs the Postgres contract where a host class of this architecture has work.
func (p *pass) serviceSettings(ctx context.Context) {
	if p.own().hostWork() {
		p.testOne(ctx, "service-settings", PostgresContract)
	}
}

// testOne runs one check's test and keeps its result among the run's targets.
func (p *pass) testOne(ctx context.Context, step, label string) {
	bep := filepath.Join(p.temp, step, "bep.json")
	if err := os.MkdirAll(filepath.Dir(bep), 0o700); err != nil {
		p.details[step] = err.Error()
		return
	}
	args := append(append(append([]string{"test"}, p.build()...), p.test()...), "--build_event_json_file="+bep, label)
	exit, _, detail := p.bazel(ctx, step, args...)
	if exit != 0 {
		p.details[step] = fmt.Sprintf("bazel test %s exited %d: %s", label, exit, detail)
	}
	p.keepResults(bep, map[string]bool{canonicalLabel(label): true}, nil)
}

// keepResults adds each wanted label's result in a BEP to the run's targets: its summary status,
// cached where no result of it executed, and the status of the verdict reader where one is given.
func (p *pass) keepResults(bep string, wanted map[string]bool, statuses map[string]string) {
	summaries, _ := readSummaries(bep)
	cached := readCached(bep)
	for label := range wanted {
		status := statuses[label]
		if status == "" {
			for raw, s := range summaries {
				if canonicalLabel(raw) == label {
					status = s
				}
			}
		}
		if status == "" {
			continue
		}
		p.targets = append(p.targets, TargetResult{Label: label, Arch: p.r.s.Arch, Status: status, Cached: cached[label]})
	}
	slices.SortFunc(p.targets, func(a, b TargetResult) int { return strings.Compare(a.Label, b.Label) })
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
		label := canonicalLabel(event.ID.TestResult.Label)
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
		p.record("validate", Failed, strings.Join(faults, "; "))
		return
	}
	p.record("validate", Passed, "")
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
	if _, err := p.checkout.git(ctx, true, "checkout", "--quiet", "--force", "--detach", "refs/remotes/origin/main"); err != nil {
		p.unavailable("runner_setup", "the checkout names a remote executor and could not return to main's tree: "+err.Error())
	}
}

// service holds the operator's file to what puts the executor's machine into each test's key:
// the identities of its tools and of its service images.
func (p *pass) service(context.Context) {
	data, err := os.ReadFile(p.r.s.Bazelrc)
	if err != nil {
		p.record("service", Failed, "the operator's file cannot be read: "+err.Error())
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
	for _, name := range []string{"LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES"} {
		if !set[name] {
			missing = append(missing, "test:remote --test_env="+name+"=<identity>")
		}
	}
	if len(missing) > 0 {
		p.record("service", Failed, "the operator's file sets no "+strings.Join(missing, " and no "))
		return
	}
	p.record("service", Passed, "")
}

func (p *pass) partFile() string { return filepath.Join(p.temp, "leg", "part.txt") }

func (p *pass) bep() string { return filepath.Join(p.temp, "leg", "ordinary", "bep.json") }

// tests is the run's one bazel test of this architecture's part, on the executor service.
func (p *pass) tests(ctx context.Context) {
	if len(p.part) == 0 {
		p.record("tests", Passed, "the selection holds no test on "+p.r.s.Arch)
		p.record("verdict", Passed, "a validated empty part")
		return
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(p.bep()), 0o700), os.WriteFile(p.partFile(), []byte(strings.Join(p.part, "\n")+"\n"), 0o600)); err != nil {
		p.unavailable("runner_setup", err.Error())
		return
	}
	// The part's Go tests, by the query ci-leg.sh's prepare uses, so the evidence step converts
	// their executed results to test2json events as a leg's does. A failed query fails the
	// preparation, as it fails a leg's prepare step.
	exit, goTests, detail := p.command(ctx, "prepare", p.checkout.dir, nil, "bash", ".github/scripts/go-tests.sh", p.partFile(), filepath.Join(p.temp, "go-tests.query"))
	if exit == 0 {
		if err := os.WriteFile(filepath.Join(p.temp, "leg", "go-tests"), goTests, 0o600); err != nil {
			p.unavailable("runner_setup", err.Error())
			return
		}
	} else {
		p.record("prepare", Failed, fmt.Sprintf("go-tests.sh exited %d: %s", exit, detail))
		return
	}
	if exit, _, detail := p.command(ctx, "evidence", p.checkout.dir, nil, "bash", ".github/scripts/leg-evidence.sh", "ledger", p.job, "1", "ordinary", p.partFile()); exit != 0 {
		p.details["evidence"] = fmt.Sprintf("leg-evidence.sh ledger exited %d: %s", exit, detail)
	}
	args := append(append(append([]string{"test"}, p.build()...), p.test()...),
		"--experimental_remote_cache_eviction_retries=0",
		"--build_event_json_file="+p.bep(),
		"--nozip_undeclared_test_outputs",
		// Each test's test.xml and test.log reach the volume, a cached test's too, for the run's
		// archive; every other output stays in the cache.
		`--remote_download_regex=.*/testlogs/.*/test\.(xml|log)$`,
		"--execution_log_compact_file="+filepath.Join(p.temp, "leg", "ordinary", "exec.log.zst"),
		"--target_pattern_file="+p.partFile())
	if len(p.r.s.ExcludeTags) > 0 {
		excluded := make([]string, len(p.r.s.ExcludeTags))
		for i, tag := range p.r.s.ExcludeTags {
			excluded[i] = "-" + tag
		}
		args = append(args, "--test_tag_filters="+strings.Join(excluded, ","))
	}
	exit, _, detail = p.bazel(ctx, "tests", args...)
	p.ran = true
	if ctx.Err() != nil {
		p.record("tests", Failed, fmt.Sprintf("bazel test was cut (%s) and exited %d", context.Cause(ctx), exit))
		return
	}
	p.record("tests", Passed, fmt.Sprintf("bazel test ran to its end and exited %d: %s", exit, detail))
}

// evidence keeps the test run's evidence as a leg's evidence step does.
func (p *pass) evidence(ctx context.Context) {
	if !p.ran {
		p.record("evidence", Passed, "no test run to keep")
		return
	}
	exit, _, detail := p.command(ctx, "evidence", p.checkout.dir, nil, "bash", ".github/scripts/leg-evidence.sh", p.job, "1", "ordinary")
	if exit != 0 {
		p.record("evidence", Failed, fmt.Sprintf("leg-evidence.sh exited %d: %s", exit, detail))
		return
	}
	p.record("evidence", Passed, "")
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
	exit, stdout, detail := p.bazel(ctx, "verdict", append(append([]string{"run"}, p.build()...),
		"//tools/bazelci/cmd/bazel-cache", "--", "verdict", "--command", "test", "--requested", p.partFile(), p.bep())...)
	if exit != 0 {
		p.record("verdict", Failed, fmt.Sprintf("bazel-cache verdict exited %d: %s", exit, detail))
		return
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(p.bep()), "verdict.json"), stdout, 0o600); err != nil {
		p.record("verdict", Failed, err.Error())
		return
	}
	var report nativeReport
	if err := json.Unmarshal(stdout, &report); err != nil {
		p.record("verdict", Failed, "bazel-cache verdict printed no report: "+err.Error())
		return
	}
	wanted, statuses := map[string]bool{}, map[string]string{}
	var faults []string
	judged := map[string]bool{}
	for _, t := range report.Targets {
		label := canonicalLabel(t.Label)
		wanted[label], statuses[label], judged[label] = true, t.Status, t.Outcome == "PASS" && t.Complete
		if !judged[label] {
			faults = append(faults, fmt.Sprintf("%s %s (%s)", label, t.Outcome, strings.Join(t.Reasons, "; ")))
		}
	}
	for _, label := range p.part {
		if !wanted[canonicalLabel(label)] {
			faults = append(faults, label+" has no judgment")
		}
	}
	p.keepResults(p.bep(), wanted, statuses)
	p.readKeys(ctx)
	if report.Outcome != "PASS" || !report.Complete || len(faults) > 0 {
		faults = append([]string{fmt.Sprintf("the run is %s, complete %t (%s)", report.Outcome, report.Complete, strings.Join(report.Reasons, "; "))}, faults...)
		p.record("verdict", Failed, strings.Join(faults, "; "))
		return
	}
	p.record("verdict", Passed, "")
}

// failedTargets writes the failed-target file of a failed verdict, as a leg's step does after its
// verdict fails.
func (p *pass) failedTargets(ctx context.Context) {
	if !p.ran || p.checks["verdict"] == Passed {
		p.record("failed-targets", NotOwed, "")
		return
	}
	rc := filepath.Join(p.temp, "runtime.bazelrc")
	if err := os.WriteFile(rc, nil, 0o400); err != nil {
		p.record("failed-targets", Failed, err.Error())
		return
	}
	exit, _, detail := p.command(ctx, "failed-targets", p.checkout.dir, nil, "bash", ".github/scripts/leg-failed-targets.sh", p.job, "1", rc)
	if exit != 0 {
		p.record("failed-targets", Failed, fmt.Sprintf("leg-failed-targets.sh exited %d: %s", exit, detail))
		return
	}
	p.record("failed-targets", Passed, "")
}

// graphChecks runs the graph checks where a GitHub group run runs them: test-arm64's leg 1.
func (p *pass) graphChecks(ctx context.Context) {
	if p.r.s.Arch != ArchOf("test-arm64") {
		p.record("graph-checks", NotOwed, "")
		return
	}
	exit, _, detail := p.command(ctx, "graph-checks", p.checkout.dir, nil, ".github/scripts/graph-checks.sh", "--execution", filepath.Join(p.temp, "ci-targets", "ci-executed.json"))
	if exit != 0 {
		p.record("graph-checks", Failed, fmt.Sprintf("graph-checks.sh exited %d: %s", exit, detail))
		return
	}
	p.record("graph-checks", Passed, "")
}

// browserRows accounts for every selected browser target's rows, as ci-ok does, over this run's
// evidence, where this architecture runs the browser class's tests.
func (p *pass) browserRows(ctx context.Context) {
	browser := false
	for _, leg := range p.own().Legs["test-browser"] {
		browser = browser || len(leg.Labels) > 0
	}
	if !browser {
		p.record("browser-rows", NotOwed, "")
		return
	}
	records := filepath.Join(p.temp, "browser-rows")
	if err := errors.Join(os.MkdirAll(records, 0o700), os.Symlink(filepath.Join(p.temp, "leg"), filepath.Join(records, "bazel-bep-test-browser-1"))); err != nil {
		p.record("browser-rows", Missing, err.Error())
		return
	}
	exit, _, detail := p.command(ctx, "browser-rows", p.checkout.dir, nil, "bun", "packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts",
		"--expected", filepath.Join(p.temp, "ci-targets", "browser-expected.json"), "--records", records)
	switch exit {
	case 0:
		p.record("browser-rows", Passed, "")
	case 1:
		p.record("browser-rows", Failed, detail)
	default:
		p.record("browser-rows", Missing, fmt.Sprintf("the browser row reader exited %d: %s", exit, detail))
	}
}

// untouched judges a failed run against the group's change, with merge-bot-check untouched over
// a record of this run, as ci-ok judges its run's failed legs.
func (p *pass) untouched(ctx context.Context) {
	if p.checks["failed-targets"] != Passed {
		p.record("untouched", NotOwed, "")
		return
	}
	targets, err := os.ReadFile(filepath.Join(p.temp, "leg-failed", "failed-targets.json"))
	if err != nil {
		p.record("untouched", Missing, err.Error())
		return
	}
	added, modified, removed, err := p.checkout.changeSince(ctx, p.base, p.req.SHA)
	if err != nil {
		p.record("untouched", Missing, err.Error())
		return
	}
	path := filepath.Join(p.temp, "untouched.json")
	data, err := json.Marshal(p.untouchedRecord(targets, added, modified, removed))
	if err == nil {
		err = os.WriteFile(path, data, 0o600)
	}
	if err != nil {
		p.record("untouched", Missing, err.Error())
		return
	}
	exit, stdout, detail := p.bazel(ctx, "untouched", append(append([]string{"run"}, p.build()...), "//packages/envoy/cmd/merge-bot-check", "--", "untouched", "--from-file", path)...)
	switch exit {
	case 0:
		p.record("untouched", Passed, strings.TrimSpace(string(stdout)))
	case 1:
		p.record("untouched", Failed, detail)
	default:
		p.record("untouched", Missing, fmt.Sprintf("merge-bot-check untouched exited %d: %s", exit, detail))
	}
}

// untouchedRecord is the record merge-bot-check untouched reads for this run: its one leg, whose
// steps conclude as this run's checks did, its failed-target file under the leg's check run, a
// job of ci-ok's that the check leaves out as its own, and the change from the base to the commit.
func (p *pass) untouchedRecord(targets []byte, added, modified, removed []string) map[string]any {
	conclusion := func(id string) string {
		switch p.checks[id] {
		case Failed, Missing:
			return "failure"
		case NotOwed, NotNeeded:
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

package runnerserver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/programfile"
)

// client is one of an architecture's warm Bazel clients. Each has an output base of its own, so a
// command on one neither waits behind a command on another nor changes the options it reads: a
// Bazel server runs one command at a time, and a change of options discards its analysis cache.
type client string

const (
	// clientStaging runs a staging's bazel test and its checks' tests, and nothing else.
	clientStaging client = "staging"
	// clientRecord runs a record run of main, its tools too, beside a staging.
	clientRecord client = "record"
	// clientTools runs a staging's `bazel run` tools, which read other .bazelrc lines than bazel
	// test, and each bare `bazel` of a staging's scripts.
	clientTools client = "tools"
	// clientGraph runs the graph checks' Bazel commands (graph-checks.sh's ${BAZEL:-bazel}) with no
	// operator file, as a GitHub leg runs them.
	clientGraph client = "graph"
)

var clients = []client{clientStaging, clientRecord, clientTools, clientGraph}

// clients are the clients p's run uses: a record run its own, a staging the other three, so a
// run never touches the server of the run beside it.
func (p *pass) clients() []client {
	if p.recordRun {
		return []client{clientRecord}
	}
	return []client{clientStaging, clientTools, clientGraph}
}

// startup are c's startup options: an output base of its own and the architecture's one output
// user root, under which Bazel keeps an install base of each release, the operator's file but for
// the graph checks, the runner's own file with the fixed repository cache, and no idle limit, so
// its server stays warm between runs.
func (r *Runner) startup(c client) []string {
	options := []string{
		"--output_base=" + r.archDir("ob", string(c)),
		"--output_user_root=" + r.outputUserRoot(),
	}
	if c != clientGraph {
		options = append(options, "--bazelrc="+r.s.Bazelrc)
	}
	return append(options, "--bazelrc="+r.runnerBazelrc(), "--max_idle_secs=0")
}

// outputUserRoot is the clients' output user root, the staging user's, since Bazel's client
// refuses one its user does not own; the install directory in it is the server's.
func (r *Runner) outputUserRoot() string { return r.archDir("bazel", "output_user_root") }

// installDir holds the install base of each Bazel release the clients run, each with its lock file.
func (r *Runner) installDir() string { return filepath.Join(r.outputUserRoot(), "install") }

// bazeliskHome is the BAZELISK_HOME of every Bazel command, the server's: the releases it
// downloaded.
func (r *Runner) bazeliskHome() string { return r.archDir("bazel", "bazelisk") }

// runnerBazelrc is the runner's own file of options: the repository cache at one path on the
// volume, read after ~/.bazelrc, whose cache setup-bazel's home-rc.sh puts under /tmp.
func (r *Runner) runnerBazelrc() string { return r.archDir("bin", "runner.bazelrc") }

// wrapper is the bazel command of c that the run's scripts run.
func (r *Runner) wrapper(c client) string { return r.archDir("bin", "bazel-"+string(c)) }

// clientVar names, in a run's environment, the wrapper that the bazel of pathDir runs.
const clientVar = "MERGE_BOT_RUNNER_CLIENT_BAZEL"

// pathDir is the directory first on every run's PATH, whose bazel runs the client clientVar
// names: the tools client for a staging's scripts, the record client for a record run's. One
// directory keeps the PATH of a staging and of a record run one string, and with it the key of
// each test, into which .bazelrc's --test_env=PATH puts it.
func (r *Runner) pathDir() string { return r.archDir("bin", "path") }

// runPath is the PATH of every run's commands.
func (r *Runner) runPath() string { return r.pathDir() + ":" + r.s.Path }

// writeClients writes the runner's file, each client's wrapper and the bazel of pathDir. The
// staging user reads them and writes none of them.
func (r *Runner) writeClients() error {
	if err := os.MkdirAll(r.pathDir(), 0o755); err != nil {
		return err
	}
	rc := "common --repository_cache=" + r.archDir("bazel", "repository_cache") + "\n"
	if err := os.WriteFile(r.runnerBazelrc(), []byte(rc), 0o644); err != nil {
		return err
	}
	for _, c := range clients {
		if err := r.writeWrapper(r.wrapper(c), c); err != nil {
			return err
		}
	}
	bare := "#!/bin/sh\nexec \"${" + clientVar + ":?names no Bazel client}\" \"$@\"\n"
	return programfile.Write(filepath.Join(r.pathDir(), "bazel"), os.O_TRUNC, 0o755, strings.NewReader(bare))
}

func (r *Runner) writeWrapper(path string, c client) error {
	wrapper := fmt.Sprintf("#!/bin/sh\nexec '%s' %s \"$@\"\n", r.s.Bazel, strings.Join(quoteAll(r.startup(c)), " "))
	return programfile.Write(path, os.O_TRUNC, 0o755, strings.NewReader(wrapper))
}

// serverPID is the process id of c's Bazel server, "" where none runs or its pid file, in the
// staging user's output base, is no regular file.
func (r *Runner) serverPID(c client) string {
	data, err := readRegular(r.serverPIDFile(c), 64)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// serverPIDFile is the pid file of c's Bazel server, in the staging user's output base.
func (r *Runner) serverPIDFile(c client) string {
	return filepath.Join(r.archDir("ob", string(c)), "server", "server.pid.txt")
}

// takeServer readies c for a Bazel command of the runner's own. Where c's pid file names the
// server the runner recorded for c, still running since its recorded start, the command runs on
// it. Anything else, a pid file that names another process or a recorded server gone or replaced,
// ends both processes and the record, so the command starts c cold: Bazel's client takes the
// process its output base's files name, and the staging's code writes those files and can start
// a process of its own there, which the runner never adopts.
//
// It answers the process the pid file named, which recordServer never takes for the command's
// server: endServer leaves a process that is not the staging user's, or, where the staging user
// is the server's own, one that does not run on c's output base when it reads it, and a process
// the staging's code started can exec the server's own executable after that read.
func (r *Runner) takeServer(c client) (server, error) {
	pid, ok := pidIn(r.serverPIDFile(c))
	r.mu.Lock()
	recorded, held := r.servers[c]
	r.mu.Unlock()
	if held && ok && pid == recorded.pid && recorded.alive() {
		return recorded, nil
	}
	uid := -1
	if r.user.other() {
		uid = r.user.uid
	}
	ob := r.archDir("ob", string(c))
	var named server
	var err error
	if ok {
		named = processOf(pid)
		err = endServer(pid, ob, uid)
	}
	if held && recorded.alive() {
		err = errors.Join(err, endServer(recorded.pid, ob, uid))
	}
	r.mu.Lock()
	delete(r.servers, c)
	r.mu.Unlock()
	return named, err
}

// recordServer records the server of c after a Bazel command of the runner's own, where it
// records none and c's pid file names a server other than named, the process it named before the
// command (takeServer): the server the command started.
func (r *Runner) recordServer(c client, named server) {
	r.mu.Lock()
	_, held := r.servers[c]
	r.mu.Unlock()
	if held {
		return
	}
	s, ok := serverOf(r.serverPIDFile(c), r.archDir("ob", string(c)), r.outputUserRoot())
	if !ok || s == named {
		return
	}
	r.mu.Lock()
	r.servers[c] = s
	r.mu.Unlock()
}

// readRegular reads at most limit bytes of path, a file the staging user may have replaced, only as
// a regular file: never through a link at its name, and never from a FIFO, whose read would hold
// the server.
func readRegular(path string, limit int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no regular file (%s)", path, info.Mode().Type())
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

// releaseVersion is a Bazel release as .bazelversion names one: digits and dots, and an optional
// release candidate. A fork's owner/version, a path and `latest` name none.
var releaseVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*(rc[0-9]+)?$`)

// prepareBazel makes the Bazel release the checkout's .bazelversion names ready before the run's
// first Bazel command, as the server and running none of the staging's code: the runner's Bazelisk
// downloads it into the server's BAZELISK_HOME and extracts its install base, reading no rc file,
// in an empty directory that is also its home, so no .bazeliskrc of the staging's reaches it.
// Bazel's client extracts only under an output user root its user owns, so the preparation
// extracts under one of the server's and moves the install base into the clients' install
// directory. The staging user writes neither, so it cannot replace the Bazel or the JDK that a
// later run executes. A .bazelversion that names no release gets no preparation: the staging's
// own Bazelisk cannot download into the server's BAZELISK_HOME, and the run ends
// bazel_not_started. A preparation that fails is the runner's: runner_setup:bazel_prepare.
func (p *pass) prepareBazel(ctx context.Context) bool {
	version := readBazelVersion(p.checkout.dir)
	if !releaseVersion.MatchString(version) {
		return true
	}
	ready, err := p.r.installed(version)
	if err == nil && !ready {
		err = p.extract(ctx, version)
		if err == nil {
			err = p.r.install(filepath.Join(p.prepareDir(), "root"))
		}
		if err == nil {
			ready, err = p.r.installed(version)
		}
		if err == nil && !ready {
			err = errors.New("the preparation left no install base of it")
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			p.unavailable(runner.ReasonRunnerSetup+":bazel_prepare", "Bazel "+version+": "+err.Error())
		}
		return false
	}
	return true
}

// readBazelVersion is the first line of the checkout's .bazelversion, as Bazelisk reads it, and ""
// where there is none or the staging's code put no regular file at that name.
func readBazelVersion(checkout string) string {
	data, err := readRegular(filepath.Join(checkout, ".bazelversion"), 256)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return line
}

// prepareDir is the server's directory of the pass's preparations: their home, output user root
// and output base. A staging and a record run, which prepare at once, have one each.
func (p *pass) prepareDir() string { return p.r.archDir("bazel", "prepare", string(p.testClient())) }

// extract runs the runner's Bazelisk on version in the pass's preparation directory, as the
// server: it downloads the release and extracts its install base there.
func (p *pass) extract(ctx context.Context, version string) error {
	dir := p.prepareDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(p.logs, "bazel-prepare.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.CommandContext(ctx, p.r.s.Bazel, "--ignore_all_rc_files", "--output_user_root="+filepath.Join(dir, "root"), "--output_base="+filepath.Join(dir, "ob"), "--batch", "version")
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + p.r.s.Path, "HOME=" + home, "BAZELISK_HOME=" + p.r.bazeliskHome(), "USE_BAZEL_VERSION=" + version, "RUNNER_TRACKING_ID=" + p.tracking()}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGINT) }
	cmd.WaitDelay = time.Minute
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = log, io.MultiWriter(&stderr, log)
	if err := children.run(cmd); err != nil {
		return fmt.Errorf("Bazelisk %w: %s", err, tail(stderr.Bytes()))
	}
	return nil
}

// installed says whether the clients' install directory holds the install base of version, by
// the label Bazel extracts with it, and gives each install base there its lock file.
func (r *Runner) installed(version string) (bool, error) {
	r.prepare.Lock()
	defer r.prepare.Unlock()
	if err := r.ownInstall(); err != nil {
		return false, err
	}
	entries, err := os.ReadDir(r.installDir())
	if err != nil {
		return false, err
	}
	found := false
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if err := r.lockFile(entry.Name()); err != nil {
			return false, err
		}
		label, err := os.ReadFile(filepath.Join(r.installDir(), entry.Name(), "build-label.txt"))
		found = found || err == nil && string(label) == version
	}
	return found, nil
}

// install moves each whole install base that a preparation extracted under root, one whose
// install_base_key names its directory, into the clients' install directory, where it is not there
// yet, and drops what else the preparation left there.
func (r *Runner) install(root string) error {
	r.prepare.Lock()
	defer r.prepare.Unlock()
	if err := r.ownInstall(); err != nil {
		return err
	}
	extracted := filepath.Join(root, "install")
	entries, err := os.ReadDir(extracted)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if key, err := os.ReadFile(filepath.Join(extracted, entry.Name(), "install_base_key")); err != nil || string(key) != entry.Name() {
			continue
		}
		target := filepath.Join(r.installDir(), entry.Name())
		_, err := os.Lstat(target)
		if errors.Is(err, fs.ErrNotExist) {
			err = os.Rename(filepath.Join(extracted, entry.Name()), target)
		}
		if err != nil {
			return err
		}
	}
	return os.RemoveAll(extracted)
}

// ownInstall makes the clients' install directory the server's. The staging user owns the output
// user root it is in, so it can rename the directory and put one of its own in its place: such a
// directory goes, with every install base in it, and an empty one of the server's takes its place.
func (r *Runner) ownInstall() error {
	path := r.installDir()
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()):
		slog.Warn("merge bot runner: the clients' install directory is not the server's, and goes", "path", path)
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return r.user.dir(path, os.Getuid(), 0o755)
}

// lockFile gives the install base key the lock file that Bazel's client opens and its server opens
// for writing, as the staging user's: Bazel's client cannot make it in the server's install
// directory.
func (r *Runner) lockFile(key string) error {
	f, err := os.OpenFile(filepath.Join(r.installDir(), key+".lock"), os.O_RDONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if r.user.other() {
		return f.Chown(r.user.uid, r.user.gid)
	}
	return nil
}

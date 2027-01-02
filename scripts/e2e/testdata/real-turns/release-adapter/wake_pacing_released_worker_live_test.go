//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const wakeReleasedLauncherEnv = "LEGION_E2E_WAKE_RELEASED_LAUNCHER"
const wakeReleasedRehearsalEnv = "LEGION_E2E_WAKE_IMAGE_REHEARSAL"
const wakeReleasedOMP = "/opt/omp/bin/omp"

type wakeReleasedProcess struct {
	Container string    `json:"container"`
	InitPID   int       `json:"init_pid"`
	PID       int       `json:"pid"`
	Ticks     uint64    `json:"start_ticks"`
	StartedAt time.Time `json:"started_at"`
	DockerAt  time.Time `json:"docker_started_at"`
	Image     string    `json:"image"`
	Revision  string    `json:"revision"`
	ImageID   string    `json:"image_id"`
	Shim      string    `json:"shim"`
	OMP       string    `json:"omp"`
}

type wakeReleasedWorker struct {
	wakeReleasedProcess
	launcher, dir, profile string
}

func (worker *wakeReleasedWorker) signal(sig syscall.Signal) error {
	name := "TERM"
	if sig == syscall.SIGKILL {
		name = "KILL"
	}
	ctx, cancel := context.WithTimeout(context.Background(), localStopGrace)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", worker.launcher, "signal", worker.dir, name)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("signal container %s: %w: %s", worker.Container, err, out)
	}
	return nil
}

func (r *localRuntime) startReleasedWakeWorker(ctx context.Context, spec runtime.SpawnSpec, window, workDir, stateHome, logPath string,
	logFile *os.File, argv, env []string, files []runtime.SecretFile) (*localPane, error) {
	if runtime.Of(spec.Backend) != runtime.BackendOmp || spec.TaskScope {
		return nil, fmt.Errorf("released wake worker %s must use the legacy Oh My Pi plug-in and shim", spec.Claim)
	}
	if stateHome == "" {
		return nil, fmt.Errorf("released wake worker %s requires per-claim fixture state", spec.Claim)
	}
	dir, err := os.MkdirTemp(stateHome, "image-")
	if err != nil {
		return nil, err
	}
	worker := &wakeReleasedWorker{launcher: r.wakeReleasedLauncher, dir: dir, profile: shimwire.EnvValue(env, "OMP_PROFILE")}
	environment := map[string]string{}
	for _, pair := range env {
		name, value, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, fmt.Errorf("invalid released worker environment variable")
		}
		environment[name] = value
	}
	launcherEnv := []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	for _, name := range []string{"LEGION_E2E_WAKE_CURRENT_IMAGE", wakeReleasedRehearsalEnv} {
		launcherEnv = append(launcherEnv, name+"="+os.Getenv(name))
	}
	var readOnly []string
	for _, file := range files {
		readOnly = append(readOnly, file.Path)
	}
	if r.dispatchTokenFile != "" {
		readOnly = append(readOnly, r.dispatchTokenFile)
	}
	for _, overlay := range strings.Split(environment["PI_CONFIG_FILES"], ":") {
		if overlay != "" {
			readOnly = append(readOnly, overlay)
		}
	}
	stream, isUnix := strings.CutPrefix(r.stream, "unix://")
	if !isUnix || !filepath.IsAbs(stream) {
		return nil, fmt.Errorf("released wake worker requires the fixture's Unix relay, got %q", r.stream)
	}
	readOnly = append(readOnly, stream, argv[len(argv)-1])
	if spec.ResumeSessionFile != "" && !strings.HasPrefix(spec.ResumeSessionFile, filepath.Join(stateHome, "image-home")+string(filepath.Separator)) {
		return nil, fmt.Errorf("released wake worker tried to resume outside its fixture home: %s", spec.ResumeSessionFile)
	}
	readWrite := []string{stateHome, workDir, environment["TMPDIR"]}
	urls := append(slices.Clone(r.wakeReleasedModelURLs[worker.profile]), r.daemonURL, r.envoyURL, r.dispatchURL)
	urls = append(urls, r.natsURLs...)
	plan, err := json.Marshal(map[string]any{
		"name": fmt.Sprintf("legion-wake-release-%d-%s", os.Getpid(), filepath.Base(dir)), "argv": argv, "environment": environment,
		"role_home": filepath.Join(stateHome, "image-home"), "work_dir": workDir, "urls": urls,
		"read_only": readOnly, "read_write": readWrite,
	})
	if err != nil {
		return nil, err
	}
	planPath := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(planPath, plan, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.Command("python3", worker.launcher, "launch", worker.dir, planPath)
	cmd.Env, cmd.Stdout, cmd.Stderr = launcherEnv, logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	called := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	identity := filepath.Join(dir, "identity.json")
	for {
		select {
		case err := <-done:
			return nil, fmt.Errorf("released worker %s exited before identity: %v, see %s", spec.Claim, err, logPath)
		case <-ready.Done():
			_ = cmd.Process.Signal(syscall.SIGTERM)
			return nil, fmt.Errorf("released worker %s has no process identity: %w, see %s", spec.Claim, ready.Err(), logPath)
		case <-ticker.C:
			body, err := os.ReadFile(identity)
			if os.IsNotExist(err) {
				continue
			}
			if err == nil {
				err = json.Unmarshal(body, &worker.wakeReleasedProcess)
			}
			ticks, running, tickErr := startTicks(worker.PID)
			if err != nil || tickErr != nil || !running || ticks != worker.Ticks || worker.PID == cmd.Process.Pid || worker.PID == worker.InitPID ||
				worker.StartedAt.Before(called) || worker.DockerAt.IsZero() || worker.OMP != wakeReleasedOMP {
				_ = cmd.Process.Signal(syscall.SIGTERM)
				return nil, fmt.Errorf("invalid Docker process identity for %s: %+v: %v %v, see %s", spec.Claim, worker.wakeReleasedProcess, err, tickErr, logPath)
			}
			pid := strconv.Itoa(worker.PID)
			pane := &localPane{
				spec: spec, cmd: cmd, pid: worker.PID, log: logPath, startCallAt: called, startedAt: worker.StartedAt,
				releasedWake: worker, done: make(chan struct{}),
				locator: runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: spec.Claim,
					Incarnation: pid + ":" + strconv.FormatUint(ticks, 10), Tmux: &runtime.TmuxLocator{Window: window, Pane: "%" + pid}},
			}
			go func() {
				if err := <-done; err != nil {
					fmt.Fprintf(logFile, "released worker launcher exited: %v\n", err)
				}
				logFile.Close()
				close(pane.done)
				r.report(runtime.Observation{Locator: pane.locator, Kind: runtime.Gone, At: time.Now(), Detail: "the released worker container ended; log is " + logPath})
			}()
			return pane, nil
		}
	}
}

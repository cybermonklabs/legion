package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/testnats/cmd/natsimage/helper"
)

// serverOf is the nats-server binary of release that LEGION_TEST_NATS_SERVER_<release, dots as
// underscores> names, "" where it is unset: an absolute path, or a path in the test's runfiles
// under RUNFILES_DIR, else TEST_SRCDIR, as Bazel sets them. A start of such a release runs that
// binary as a process rather than a container, for a machine with no Docker, such as the build
// Job of scripts/e2e/daemon-go-job.sh. The release tarball .github/ci-tools.yaml pins for 2.15.4
// holds the same nats-server bytes as the image that release's start otherwise runs.
func serverOf(release string) (string, error) {
	name := "LEGION_TEST_NATS_SERVER_" + strings.ReplaceAll(release, ".", "_")
	binary := os.Getenv(name)
	if binary == "" || filepath.IsAbs(binary) {
		return binary, nil
	}
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	if root == "" {
		return "", fmt.Errorf("%s names %s in the test's runfiles, but neither RUNFILES_DIR nor TEST_SRCDIR is set", name, binary)
	}
	return filepath.Join(root, filepath.FromSlash(binary)), nil
}

// processReadyTimeout bounds the wait for nats-server to publish its listeners.
const processReadyTimeout = time.Minute

// processStopTimeout is how long a stop waits for the server to end after SIGTERM before it kills
// it, as `docker stop` waits for a container.
const processStopTimeout = 10 * time.Second

// serverProcess is a nats-server that startProcess runs, and the directory that holds its
// configuration and JetStream store.
type serverProcess struct {
	cmd    *exec.Cmd
	dir    string
	exited chan struct{}
}

// startProcess runs binary, a nats-server of args' release, as startRelease runs its image: with
// JetStream, its debug and protocol trace, its monitoring endpoint and args' configuration, on
// loopback ports the server picks, its log written to log. It reads both listeners from the NATS
// ports file rather than parsing log lines.
func startProcess(ctx context.Context, binary string, args helper.StartArgs, log *os.File) (helper.StartReply, func() error, error) {
	if log == nil {
		return helper.StartReply{}, nil, fmt.Errorf("nats-server %s as a process needs a log file", args.Release)
	}
	dir, err := os.MkdirTemp("", "natsimage-")
	if err != nil {
		return helper.StartReply{}, nil, fmt.Errorf("make the directory of nats-server %s: %w", args.Release, err)
	}
	flags := []string{"-DV", "-js", "-a", "127.0.0.1", "-p", "-1", "-m", "-1", "-sd", filepath.Join(dir, "jetstream"), "-ports_file_dir", dir}
	if args.Config != "" {
		config := filepath.Join(dir, "nats.conf")
		if err := os.WriteFile(config, []byte(args.Config), 0o644); err != nil {
			return helper.StartReply{}, nil, errors.Join(fmt.Errorf("write the configuration of nats-server %s: %w", args.Release, err), os.RemoveAll(dir))
		}
		flags = append(flags, "-config", config)
	}
	p := &serverProcess{cmd: exec.Command(binary, flags...), dir: dir, exited: make(chan struct{})}
	p.cmd.Stdout = log
	p.cmd.Stderr = log
	if err := p.cmd.Start(); err != nil {
		return helper.StartReply{}, nil, errors.Join(fmt.Errorf("start nats-server %s (%s): %w", args.Release, binary, err), os.RemoveAll(dir))
	}
	go func() {
		_ = p.cmd.Wait()
		close(p.exited)
	}()
	reply, err := p.ready(ctx, args.Log)
	if err != nil {
		return helper.StartReply{}, nil, errors.Join(fmt.Errorf("start nats-server %s (%s): %w", args.Release, binary, err), p.stop())
	}
	return reply, p.stop, nil
}

// ready waits for the ports file nats-server writes after resolving its listeners.
func (p *serverProcess) ready(ctx context.Context, logPath string) (helper.StartReply, error) {
	portFile := filepath.Join(p.dir, fmt.Sprintf("%s_%d.ports", filepath.Base(p.cmd.Args[0]), p.cmd.Process.Pid))
	ctx, cancel := context.WithTimeout(ctx, processReadyTimeout)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		data, err := os.ReadFile(portFile)
		if err == nil {
			var ports struct {
				NATS       []string `json:"nats"`
				Monitoring []string `json:"monitoring"`
			}
			if err = json.Unmarshal(data, &ports); err == nil {
				if len(ports.NATS) > 0 && ports.NATS[0] != "" && len(ports.Monitoring) > 0 && ports.Monitoring[0] != "" {
					return helper.StartReply{
						Container: fmt.Sprintf("nats-server-%d", p.cmd.Process.Pid),
						URL:       ports.NATS[0],
						Monitor:   ports.Monitoring[0],
					}, nil
				}
				err = errors.New("ports file names no client or monitoring URL")
			}
		}
		select {
		case <-p.exited:
			return helper.StartReply{}, processStartupError(logPath, fmt.Errorf("it exited (%v) before it was ready", p.cmd.ProcessState))
		case <-ctx.Done():
			return helper.StartReply{}, processStartupError(logPath, fmt.Errorf("its ports file is not ready: %v: %w", err, ctx.Err()))
		case <-tick.C:
		}
	}
}

func processStartupError(logPath string, err error) error {
	log, _ := os.ReadFile(logPath)
	if len(log) > 0 {
		return fmt.Errorf("%w:\n%s", err, log)
	}
	return err
}

// stop ends the server as `docker stop` ends a container, SIGTERM and then SIGKILL, and removes
// its directory. A server that already exited is only removed.
func (p *serverProcess) stop() error {
	select {
	case <-p.exited:
	default:
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return fmt.Errorf("signal nats-server %d: %w", p.cmd.Process.Pid, err)
		}
		select {
		case <-p.exited:
		case <-time.After(processStopTimeout):
			if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				return fmt.Errorf("kill nats-server %d: %w", p.cmd.Process.Pid, err)
			}
			<-p.exited
		}
	}
	return os.RemoveAll(p.dir)
}

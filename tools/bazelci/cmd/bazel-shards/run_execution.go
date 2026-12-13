package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// This is the existing child's one-second termination grace, not an extension of the push bound.
const childGrace = time.Second

func executionContext(follow bool) (context.Context, context.CancelFunc) {
	if follow {
		return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	}
	return context.WithCancel(context.Background())
}

func executeGroup(ctx context.Context, p *shardPlan, e entry, g group, digest, root, dir, recoveryDir, bazel, reader string, environment []string, local, follow bool, stdout, stderr io.Writer) (int, error) {
	if g.GraphAudit != nil && !follow {
		return statusIncomplete, fmt.Errorf("graph execution requires the native failure follower")
	}
	if g.GraphAudit != nil && g.GraphAudit.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(g.GraphAudit.TimeoutSeconds)*time.Second)
		defer cancel()
	}
	environment = withoutGraphBinding(environment)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return statusIncomplete, err
	}
	records := filepath.Join(dir, "records")
	if g.GraphAudit != nil {
		if err := os.Mkdir(records, 0o700); err != nil {
			return statusIncomplete, err
		}
	}
	labels := filepath.Join(dir, "targets.txt")
	if err := os.WriteFile(labels, []byte(strings.Join(g.Labels, "\n")+"\n"), 0o644); err != nil {
		return statusIncomplete, err
	}
	attempt := ""
	if p.Event != "" {
		attempt = os.Getenv("GITHUB_RUN_ATTEMPT")
	}
	identity, err := json.Marshal(invocationIdentity{Head: p.Head, RunID: p.RunID, PlanRunAttempt: p.Attempt,
		Attempt: attempt, PlanSHA256: digest, Workflow: normalizeWorkflow(e.Workflow), Entry: e.Entry, Configuration: g.Configuration})
	if err != nil {
		return statusIncomplete, err
	}
	if err := os.WriteFile(filepath.Join(dir, "invocation.json"), identity, 0o644); err != nil {
		return statusIncomplete, err
	}
	// All native evidence belongs to this invocation. Reset before creating the final BEP inode.
	for _, name := range []string{"bep.json", "execution-log.binpb.zst", "profile.json.gz", "verdict.json", "native-failures"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return statusIncomplete, err
		}
	}
	command := groupCommand(g, root, labels, dir)
	if local {
		command = append(command, "--keep_going", "--profile="+filepath.Join(dir, "profile.json.gz"))
	}
	if err := os.WriteFile(filepath.Join(dir, "argv"), []byte(strings.Join(command, "\x00")+"\x00"), 0o644); err != nil {
		return statusIncomplete, err
	}
	if g.GraphAudit != nil {
		launcher, err := exec.LookPath(bazel)
		if err != nil {
			return statusIncomplete, err
		}
		bazel, err = filepath.Abs(launcher)
		if err != nil {
			return statusIncomplete, err
		}
		preparation := slices.DeleteFunc(slices.Clone(environment), func(value string) bool { return strings.HasPrefix(value, "BAZEL=") })
		preparation = append(preparation, "BAZEL="+bazel)
		if err := graphPhase(ctx, root, dir, "prepare", preparation, stdout, stderr, "prepare", g.GraphAudit.Checker, filepath.Join(records, g.GraphAudit.Checker), p.Head); err != nil {
			return statusIncomplete, err
		}
	}
	producer := exec.Command(bazel, command...)
	producer.Dir, producer.Env = root, environment
	if g.GraphAudit != nil {
		producer.Env = append(slices.Clone(environment), "GRAPH_AUDIT_RECORDS="+records, "GRAPH_AUDIT_HEAD="+p.Head)
	}
	producer.Stdout, producer.Stderr = stdout, stderr
	fmt.Fprintf(stdout, "bazel-shards: %s: %s %s\n", g.Configuration, bazel, strings.Join(command, " "))
	bepPath := filepath.Join(dir, "bep.json")
	var state int
	if follow {
		state, err = followGroup(ctx, producer, reader, g, bepPath, labels, dir, recoveryDir, stderr)
	} else {
		producerErr := producer.Run()
		state, err = nativeResult(reader, g, bepPath, labels, dir)
		if state != 1 && producerErr != nil {
			state, err = statusIncomplete, errors.Join(err, fmt.Errorf("Bazel exited without a confirmed failed check: %w", producerErr))
		}
	}
	if g.GraphAudit != nil {
		verifyErr := graphPhase(ctx, root, dir, "verify", environment, stdout, stderr, "verify", p.Head)
		err = errors.Join(err, verifyErr)
		if state != 1 && (verifyErr != nil || ctx.Err() != nil) {
			state = statusIncomplete
			err = errors.Join(err, ctx.Err())
		}
	}
	// Native FAIL outranks a missing profile/log or a failed verdict write.
	if local && state != 1 {
		for _, name := range []string{"bep.json", "execution-log.binpb.zst", "profile.json.gz"} {
			info, statErr := os.Stat(filepath.Join(dir, name))
			if statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				state, err = statusIncomplete, errors.Join(err, fmt.Errorf("no native %s", name))
			}
		}
	}
	return state, err
}

func followGroup(ctx context.Context, producer *exec.Cmd, reader string, g group, path, labels, dir, recoveryDir string, stderr io.Writer) (int, error) {
	inode, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return statusIncomplete, err
	}
	defer inode.Close()
	control, completion, err := os.Pipe()
	if err != nil {
		return statusIncomplete, err
	}
	defer control.Close()
	defer completion.Close()
	marker := filepath.Join(dir, "native-failures")
	follower := exec.Command(reader, "verdict", "--command", g.Command, "--requested", labels, "--follow", "--failure-marker", marker, path)
	if recoveryDir != dir {
		// Link the fresh invocation's native sink into the push step's existing recovery point
		// before the producer starts. A preceding invocation's nonempty record stays intact.
		sink, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return statusIncomplete, err
		}
		if err := sink.Close(); err != nil {
			return statusIncomplete, err
		}
		recovery := filepath.Join(recoveryDir, "native-failures")
		info, err := os.Lstat(recovery)
		if err != nil && !os.IsNotExist(err) {
			return statusIncomplete, err
		}
		if err == nil && !info.Mode().IsRegular() {
			return statusIncomplete, fmt.Errorf("native recovery marker is not a regular file")
		}
		if os.IsNotExist(err) || info.Size() == 0 {
			if err == nil {
				if err := os.Remove(recovery); err != nil {
					return statusIncomplete, err
				}
			}
			if err := os.Link(marker, recovery); err != nil {
				return statusIncomplete, err
			}
		}
	}
	var raw bytes.Buffer
	follower.Stdin, follower.Stdout, follower.Stderr = control, &raw, stderr
	follower.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	follower.WaitDelay = childGrace
	if err := follower.Start(); err != nil {
		return statusIncomplete, fmt.Errorf("native follower start: %w", err)
	}
	followerDone := make(chan error, 1)
	go func() { followerDone <- follower.Wait() }()
	// The runner retains the original inode as well as the follower's own inode/watch checks.
	// Starting the follower precedes the producer. Only reaping the producer closes its control.
	producer.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	producer.WaitDelay = childGrace
	producerErr := ctx.Err()
	if producerErr == nil {
		producerErr = producer.Start()
	}
	if producerErr == nil {
		producerErr = waitProducer(ctx, producer)
	}
	completion.Close()
	var evidenceErr error
	if g.GraphAudit != nil {
		evidenceErr = phaseExit(dir, "native", producer)
	}
	followerErr := waitFollower(ctx, follower, followerDone)
	var exited *exec.ExitError
	if errors.As(followerErr, &exited) && exited.ExitCode() == 3 {
		// Direct owner status: this follower confirmed a failure it could not publish.
		return 1, errors.Join(fmt.Errorf("native reader confirmed a failure but could not record it (exit 3)"), evidenceErr)
	}
	body, markerErr := os.ReadFile(marker)
	if len(body) > 0 && markerErr == nil {
		// These are the existing follower's native records, not an interpretation of child status.
		_, reportErr := nativeReportResult(raw.Bytes(), g, path, dir)
		return 1, errors.Join(reportErr, followerErr, evidenceErr)
	}
	if followerErr != nil {
		// Preserve partial JSON too, but a reader setup/usage/start failure establishes no verdict.
		writeErr := os.WriteFile(filepath.Join(dir, "verdict.json"), raw.Bytes(), 0o644)
		return statusIncomplete, errors.Join(fmt.Errorf("native verdict reader: %w", followerErr), writeErr, evidenceErr)
	}
	state, reportErr := nativeReportResult(raw.Bytes(), g, path, dir)
	if state == 1 {
		return state, errors.Join(reportErr, evidenceErr)
	}
	original, statErr := inode.Stat()
	current, currentErr := os.Stat(path)
	if statErr != nil || currentErr != nil || !os.SameFile(original, current) {
		return statusIncomplete, errors.Join(reportErr, fmt.Errorf("BEP path no longer names the producer's original inode"))
	}
	if producerErr != nil || ctx.Err() != nil || evidenceErr != nil {
		return statusIncomplete, errors.Join(reportErr, fmt.Errorf("Bazel ended without a confirmed failed check: %v", producerErr), ctx.Err(), evidenceErr)
	}
	return state, reportErr
}

func waitProducer(ctx context.Context, command *exec.Cmd) error {
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGTERM)
	}
	timer := time.NewTimer(childGrace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		return <-done
	}
}

func waitFollower(ctx context.Context, command *exec.Cmd, done <-chan error) error {
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// EOF has already followed the producer's reap. Give the reader its existing grace to
		// drain and retain its exit status, especially unrecordable-native-failure status 3.
	}
	timer := time.NewTimer(childGrace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		return <-done
	}
}

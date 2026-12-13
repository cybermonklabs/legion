package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

func withoutGraphBinding(environment []string) []string {
	bound := func(value string) bool {
		return strings.HasPrefix(value, "GRAPH_AUDIT_RECORDS=") || strings.HasPrefix(value, "GRAPH_AUDIT_HEAD=")
	}
	if !slices.ContainsFunc(environment, bound) {
		return environment
	}
	return slices.DeleteFunc(slices.Clone(environment), bound)
}

func phaseExit(dir, phase string, command *exec.Cmd) error {
	status := "NOT_STARTED"
	if command.ProcessState != nil {
		code := command.ProcessState.ExitCode()
		if wait, ok := command.ProcessState.Sys().(syscall.WaitStatus); ok && wait.Signaled() {
			code = 128 + int(wait.Signal())
		}
		status = strconv.Itoa(code)
	}
	return os.WriteFile(filepath.Join(dir, phase+".exit"), []byte(status+"\n"), 0o644)
}

func graphPhase(ctx context.Context, root, dir, phase string, environment []string, stdout, stderr io.Writer, args ...string) error {
	command := exec.Command("bash", append([]string{filepath.Join(root, "bazel/graph-records.sh")}, args...)...)
	command.Dir, command.Env = root, environment
	if err := ctx.Err(); err != nil {
		return errors.Join(err, phaseExit(dir, phase, command))
	}
	log, err := os.OpenFile(filepath.Join(dir, phase+".log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.Join(err, phaseExit(dir, phase, command))
	}
	command.Stdout, command.Stderr = io.MultiWriter(stdout, log), io.MultiWriter(stderr, log)
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.WaitDelay = childGrace
	err = command.Start()
	if err == nil {
		err = waitProducer(ctx, command)
	}
	err = errors.Join(err, ctx.Err(), phaseExit(dir, phase, command), log.Close())
	if err != nil {
		return fmt.Errorf("graph %s incomplete: %w", phase, err)
	}
	return nil
}

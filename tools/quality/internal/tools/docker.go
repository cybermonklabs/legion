package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/tools/quality/internal/run"
)

const dockerCleanupWait = 5 * time.Second

func adapterCommand(ctx context.Context, work run.Work, dir string, docker bool, name string, args ...string) (output, error) {
	if docker {
		return dockerRun(ctx, work, dir, args...)
	}
	return command(ctx, work, dir, nil, name, args...)
}

func dockerRun(ctx context.Context, work run.Work, dir string, args ...string) (output, error) {
	return dockerRunNamed(ctx, work, dir, "quality-"+strings.ToLower(rand.Text()), dockerCleanupWait, args...)
}

func dockerRunNamed(ctx context.Context, work run.Work, dir, name string, cleanupWait time.Duration, args ...string) (output, error) {
	execDocker := func(ctx context.Context, dir string, env []string, name string, args ...string) (output, error) {
		step := work
		if args[0] == "rm" {
			step.Step = "docker-cleanup"
		}
		return command(ctx, step, dir, env, name, args...)
	}
	return dockerRunWithCommand(ctx, execDocker, dir, name, cleanupWait, args...)
}

type runCommand func(context.Context, string, []string, string, ...string) (output, error)

func dockerRunWithCommand(ctx context.Context, run runCommand, dir, name string, cleanupWait time.Duration, args ...string) (output, error) {
	cancelledAt := make(chan time.Time, 1)
	stopObservation := context.AfterFunc(ctx, func() { cancelledAt <- time.Now() })
	defer stopObservation()
	out, err := run(ctx, dir, nil, "docker", append([]string{"run", "--rm", "--name", name}, args...)...)
	if ctxErr := ctx.Err(); ctxErr == nil || !errors.Is(err, ctxErr) {
		return out, err
	}
	cleanupErr := removeContainer(ctx, run, dir, name, (<-cancelledAt).Add(cleanupWait))
	if cleanupErr != nil {
		log.Printf("quality: Docker cancellation cleanup: %v", cleanupErr)
	}
	return out, errors.Join(err, cleanupErr)
}

func removeContainer(ctx context.Context, run runCommand, dir, name string, deadline time.Time) error {
	cleanupCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	out, err := run(cleanupCtx, dir, nil, "docker", "rm", "-f", "-v", name)
	if err != nil {
		return fmt.Errorf("remove container %s: %w", name, err)
	}
	if out.Exit != 0 {
		return fmt.Errorf("remove container %s exited %d: %s", name, out.Exit, lastLines(out.Stderr, 20))
	}
	return nil
}

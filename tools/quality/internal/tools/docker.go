package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// dockerCleanupWait spans cancellation observation, original-client cleanup and daemon removal.
// Removal uses only the time left after command returns. Its own 3s session cleanup and 1s pipe
// wait bring the configured waits to 9s, below run's 10s allowance, not proof of daemon completion.
const dockerCleanupWait = 5 * time.Second

// adapterCommand runs an adapter's command in dir: with docker, args are the options, image and
// command of one owned container (dockerRun); otherwise the program name on PATH runs with args.
func adapterCommand(ctx context.Context, dir string, docker bool, name string, args ...string) (output, error) {
	if docker {
		return dockerRun(ctx, dir, args...)
	}
	return command(ctx, dir, nil, name, args...)
}

// dockerRun runs one --rm container with options, image and command in args, under a random name
// of its own, unique to the call.
func dockerRun(ctx context.Context, dir string, args ...string) (output, error) {
	return dockerRunNamed(ctx, dir, "quality-"+strings.ToLower(rand.Text()), dockerCleanupWait, args...)
}

// dockerRunNamed is dockerRun with the container named name, which no other container may hold,
// and a cancellation cleanup that ends cleanupWait after the cancellation is observed: the original
// command's client cleanup and then the removal by that name share that one deadline.
// The limit: a create the daemon handles after the removal request leaves a created container
// that never started.
func dockerRunNamed(ctx context.Context, dir, name string, cleanupWait time.Duration, args ...string) (output, error) {
	return dockerRunWithCommand(ctx, command, dir, name, cleanupWait, args...)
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
	// The callback only records time: removal must not race a live client's create/start.
	// Reuse the cancellation-anchored deadline rather than granting a fresh removal budget.
	cleanupErr := removeContainer(ctx, run, dir, name, (<-cancelledAt).Add(cleanupWait))
	if cleanupErr != nil {
		log.Printf("quality: Docker cancellation cleanup: %v", cleanupErr)
	}
	return out, errors.Join(err, cleanupErr)
}

// removeContainer removes the container named name and its anonymous volumes before deadline.
// docker rm -f exits 0 for a container that is not there, so --rm's own removal and a container
// never created are no error.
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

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

// dockerCleanupWait bounds the removal request, before the command helper's session and pipe
// cleanup. Even if both Docker clients need all those bounds, cancellation takes at most
// 3s + 1s + 1s + 3s + 1s = 9s, below run's 10s abandonment allowance.
const dockerCleanupWait = time.Second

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
	return dockerRunNamed(ctx, dir, "quality-"+strings.ToLower(rand.Text()), args...)
}

// dockerRunNamed is dockerRun with the container named name, which no other container may hold,
// so the name alone is the container's identity: cancellation removes it by that name even after
// session cleanup has killed the Docker client. The limit: a create the daemon handles after that
// removal request leaves a created container that never started.
func dockerRunNamed(ctx context.Context, dir, name string, args ...string) (output, error) {
	out, err := command(ctx, dir, nil, "docker", append([]string{"run", "--rm", "--name", name}, args...)...)
	if ctx.Err() == nil {
		return out, err
	}
	cleanupErr := removeContainer(ctx, dir, name)
	if cleanupErr != nil {
		// The report deliberately replaces cancellation errors with its context's cause.
		log.Printf("quality: Docker cancellation cleanup: %v", cleanupErr)
	}
	return output{}, errors.Join(ctx.Err(), err, cleanupErr)
}

// removeContainer removes the container named name and its anonymous volumes, within
// dockerCleanupWait. docker rm -f exits 0 for a container that is not there, so --rm's own removal
// and a container never created are no error.
func removeContainer(ctx context.Context, dir, name string) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dockerCleanupWait)
	defer cancel()
	out, err := command(cleanupCtx, dir, nil, "docker", "rm", "-f", "-v", name)
	if err != nil {
		return fmt.Errorf("remove container %s: %w", name, err)
	}
	if out.Exit != 0 {
		return fmt.Errorf("remove container %s exited %d: %s", name, out.Exit, lastLines(out.Stderr, 20))
	}
	return nil
}

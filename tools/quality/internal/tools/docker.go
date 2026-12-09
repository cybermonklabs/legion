package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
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

// dockerRunNamed is dockerRun with the container named name, which no other container may hold.
// Docker writes the full ID to cidfile once it has created the container and before it starts it,
// so cancellation can remove precisely that container even after session cleanup has killed the
// Docker client. No ID means no container was started: the CLI makes cidfile empty before the pull
// and the create, and a client killed then leaves it so, or leaves none. The daemon can still
// create the container after the client died, and cancellation then removes it by name.
func dockerRunNamed(ctx context.Context, dir, name string, args ...string) (output, error) {
	temp, err := os.MkdirTemp("", "quality-container-*")
	if err != nil {
		return output{}, err
	}
	defer func() {
		if err := os.RemoveAll(temp); err != nil {
			log.Printf("quality: remove container ID directory %s: %v", temp, err)
		}
	}()
	cidfile := filepath.Join(temp, "id")
	out, err := command(ctx, dir, nil, "docker", append([]string{"run", "--rm", "--cidfile", cidfile, "--name", name}, args...)...)
	if ctx.Err() == nil {
		return out, err
	}
	cleanupErr := removeContainer(ctx, dir, cidfile, name)
	if cleanupErr != nil {
		// The report deliberately replaces cancellation errors with its context's cause.
		log.Printf("quality: Docker cancellation cleanup: %v", cleanupErr)
	}
	return output{}, errors.Join(ctx.Err(), err, cleanupErr)
}

// removeContainer removes the container of a cancelled dockerRunNamed: the one cidfile names, or,
// where cidfile is missing or empty, the one named name, if the daemon created it. docker rm -f
// exits 0 for a container that is not there, so --rm's own removal and a container never created
// are no error.
func removeContainer(ctx context.Context, dir, cidfile, name string) error {
	data, err := os.ReadFile(cidfile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read container ID: %w", err)
	}
	target := name
	if id := strings.TrimSpace(string(data)); id != "" {
		if decoded, err := hex.DecodeString(id); err != nil || len(decoded) != 32 {
			return fmt.Errorf("invalid container ID in %s", cidfile)
		}
		target = id
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dockerCleanupWait)
	defer cancel()
	out, err := command(cleanupCtx, dir, nil, "docker", "rm", "-f", "-v", target)
	if err != nil {
		return fmt.Errorf("remove container %s: %w", target, err)
	}
	if out.Exit != 0 {
		return fmt.Errorf("remove container %s exited %d: %s", target, out.Exit, lastLines(out.Stderr, 20))
	}
	return nil
}

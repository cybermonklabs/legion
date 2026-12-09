package tools

import (
	"context"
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

// dockerRun runs one --rm container with options, image and command in args. Docker writes its
// full ID to cidfile before starting it, so cancellation can remove precisely that container
// even after session cleanup has killed the Docker client. No ID means no container was started.
func dockerRun(ctx context.Context, dir string, args ...string) (output, error) {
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
	out, err := command(ctx, dir, nil, "docker", append([]string{"run", "--rm", "--cidfile", cidfile}, args...)...)
	if ctx.Err() == nil {
		return out, err
	}
	cleanupErr := removeContainer(ctx, dir, cidfile)
	if cleanupErr != nil {
		// The report deliberately replaces cancellation errors with its context's cause.
		log.Printf("quality: Docker cancellation cleanup: %v", cleanupErr)
	}
	return output{}, errors.Join(ctx.Err(), err, cleanupErr)
}

func removeContainer(ctx context.Context, dir, cidfile string) error {
	data, err := os.ReadFile(cidfile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read container ID: %w", err)
	}
	id := strings.TrimSpace(string(data))
	if decoded, err := hex.DecodeString(id); err != nil || len(decoded) != 32 {
		return fmt.Errorf("invalid container ID in %s", cidfile)
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dockerCleanupWait)
	defer cancel()
	out, err := command(cleanupCtx, dir, nil, "docker", "rm", "-f", "-v", id)
	if err != nil {
		return fmt.Errorf("remove container %s: %w", id, err)
	}
	// --rm may have removed it after the original client died and before this request.
	if out.Exit != 0 && !strings.Contains(string(out.Stderr), "No such container: "+id) {
		return fmt.Errorf("remove container %s exited %d: %s", id, out.Exit, lastLines(out.Stderr, 20))
	}
	return nil
}

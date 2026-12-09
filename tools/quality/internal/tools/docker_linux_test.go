//go:build linux

package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// This case is deliberately independent of QUALITY_REQUIRE_TOOLS. The existing text-checks
// Bazel route runs it on GitHub Actions; its tools_test target needs no-sandbox/requires-network.
// Real Docker proof runs only there, not in local pods or external compilation Jobs.
func TestDockerCancellationRemovesOnlyItsOwnedContainer(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("real Docker cancellation proof runs only on GitHub Actions")
	}
	if !onPath("docker") {
		t.Fatal("GitHub Actions must provide Docker for the owned-container cancellation proof")
	}
	root := t.TempDir()
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	info, err := command(ctx, root, nil, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil || info.Exit != 0 || strings.TrimSpace(string(info.Stdout)) == "" {
		t.Fatalf("Docker daemon is unavailable on the required CI surface: %+v, %v", info, err)
	}
	pull, err := command(ctx, root, nil, "docker", "pull", ShellCheckImage)
	if err != nil || pull.Exit != 0 {
		t.Fatalf("pull the pinned cancellation fixture image: %+v, %v", pull, err)
	}
	target := startDockerContainer(t, ctx, root)
	sibling := startDockerContainer(t, ctx, root)
	targetID := waitDockerContainer(t, ctx, root, target.name)
	siblingID := waitDockerContainer(t, ctx, root, sibling.name)
	if targetID == siblingID {
		t.Fatal("fixture containers have the same ID")
	}
	t.Logf("owned target %s; sibling %s", targetID, siblingID)
	started := time.Now()
	target.cancel()
	target.wait(t)
	returned := time.Since(started)
	if returned >= 10*time.Second {
		t.Fatalf("Docker cancellation took %v, outside the 10s abandonment allowance", returned)
	}
	requireDockerContainerRemoved(t, ctx, root, targetID)
	if got := waitDockerContainer(t, ctx, root, sibling.name); got != siblingID {
		t.Fatalf("cancelling the target changed its sibling: ID %s, want %s", got, siblingID)
	}
	t.Logf("target command returned after %v; exact container absent after %v; sibling still running", returned, time.Since(started))
	sibling.cancel()
	sibling.wait(t)
	requireDockerContainerRemoved(t, ctx, root, siblingID)
}

type dockerContainer struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func startDockerContainer(t *testing.T, parent context.Context, root string) *dockerContainer {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	c := &dockerContainer{name: "quality-cancel-" + strings.ToLower(rand.Text()), cancel: cancel, done: make(chan struct{})}
	t.Cleanup(func() {
		cancel()
		c.wait(t)
		// Exact owned name only, including a failure before readiness could record its ID.
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		out, err := command(cleanup, root, nil, "docker", "rm", "-f", "-v", c.name)
		if err != nil || (out.Exit != 0 && !strings.Contains(string(out.Stderr), "No such container: "+c.name)) {
			t.Errorf("fixture removal of %s: %+v, %v", c.name, out, err)
		}
	})
	go func() {
		_, c.err = dockerRun(ctx, root, "--name", c.name, "--cpus", "0.25", "--memory", "64m", "--entrypoint", "sh", ShellCheckImage,
			"-c", "echo quality-container-ready; exec sleep 300")
		close(c.done)
	}()
	return c
}

func (c *dockerContainer) wait(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
		if !errors.Is(c.err, context.Canceled) {
			t.Errorf("container command %s = %v, want context.Canceled", c.name, c.err)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("container command %s did not finish cancellation within 10s", c.name)
	}
}

func waitDockerContainer(t *testing.T, parent context.Context, root, name string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	var last output
	for ctx.Err() == nil {
		out, err := command(ctx, root, nil, "docker", "inspect", "--format", "{{.Id}} {{.State.Running}}", name)
		last = out
		if err == nil && out.Exit == 0 {
			fields := strings.Fields(string(out.Stdout))
			if len(fields) == 2 && len(fields[0]) == 64 && fields[1] == "true" {
				logs, err := command(ctx, root, nil, "docker", "logs", fields[0])
				if err == nil && logs.Exit == 0 && strings.Contains(string(logs.Stdout), "quality-container-ready") {
					return fields[0]
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatalf("owned container %s did not become ready: %+v, %v", name, last, ctx.Err())
	return ""
}

func requireDockerContainerRemoved(t *testing.T, parent context.Context, root, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	out, err := command(ctx, root, nil, "docker", "inspect", id)
	if err != nil || out.Exit == 0 || !(strings.Contains(string(out.Stderr), "No such object: "+id) || strings.Contains(string(out.Stderr), "No such container: "+id)) {
		t.Fatalf("owned container %s was not removed: %+v, %v", id, out, err)
	}
}

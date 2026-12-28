//go:build linux

package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

func TestDockerCancellationRemovesOnlyItsOwnedContainer(t *testing.T) {
	image := dockerTestImage(t)
	root := t.TempDir()
	ctx, report := dockerContexts(t)
	target := startDockerContainer(t, ctx, report, root, image)
	sibling := startDockerContainer(t, ctx, report, root, image)
	targetID := waitDockerContainer(t, ctx, root, target.name)
	siblingID := waitDockerContainer(t, ctx, root, sibling.name)
	if targetID == siblingID {
		t.Fatal("fixture containers have the same ID")
	}
	t.Logf("owned target %s; sibling %s", targetID, siblingID)
	started := time.Now()
	target.cancel()
	target.wait(t, ctx)
	returned := time.Since(started)
	if returned >= 10*time.Second {
		t.Fatalf("Docker cancellation took %v, outside the 10s abandonment allowance", returned)
	}
	requireDockerContainerRemoved(t, ctx, report, root, targetID)
	if got := waitDockerContainer(t, ctx, root, sibling.name); got != siblingID {
		t.Fatalf("cancelling the target changed its sibling: ID %s, want %s", got, siblingID)
	}
	t.Logf("target command returned after %v; exact container absent after %v; sibling still running", returned, time.Since(started))
	sibling.cancel()
	sibling.wait(t, ctx)
	requireDockerContainerRemoved(t, ctx, report, root, siblingID)
}

// dockerContexts returns where this test stops waiting on Docker, and where the calls that report
// its failure and remove its fixtures stop. The first ends at go test's alarm less a quarter of the
// time left at the case's start, at most 30 s; the second ends halfway into that quarter, so a
// Docker that stops answering still gets each of those calls' own line before the alarm. A loaded
// machine can make Docker as slow as it likes; only the test's own end gives up on it. With no
// alarm, the first is the case's own context and the second has no end.
func dockerContexts(t *testing.T) (wait, report context.Context) {
	t.Helper()
	wait, report = t.Context(), context.Background()
	if deadline, ok := t.Deadline(); ok {
		reserve := min(30*time.Second, time.Until(deadline)/4)
		var cancelWait, cancelReport context.CancelFunc
		wait, cancelWait = context.WithDeadline(wait, deadline.Add(-reserve))
		report, cancelReport = context.WithDeadline(report, deadline.Add(-reserve/2))
		t.Cleanup(cancelReport)
		t.Cleanup(cancelWait)
	}
	return wait, report
}

type dockerContainer struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func startDockerContainer(t *testing.T, parent, report context.Context, root, image string) *dockerContainer {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	c := &dockerContainer{name: "quality-cancel-" + strings.ToLower(rand.Text()), cancel: cancel, done: make(chan struct{})}
	t.Cleanup(func() {
		cancel()
		c.wait(t, report)
		out, err := command(report, run.Work{Step: "test"}, root, nil, "docker", "rm", "-f", "-v", c.name)
		if err != nil || out.Exit != 0 {
			t.Errorf("fixture removal of %s: %+v, %v", c.name, out, err)
		}
	})
	go func() {
		_, c.err = dockerRunNamed(ctx, run.Work{Step: "test"}, root, c.name, dockerCleanupWait, "--pull=never", "--network=none", "--cpus", "0.25", "--memory", "64m", "--entrypoint", "sh", image,
			"-c", "echo quality-container-ready; exec sleep 300")
		close(c.done)
	}()
	return c
}

func (c *dockerContainer) wait(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case <-c.done:
		if !errors.Is(c.err, context.Canceled) {
			t.Errorf("container command %s = %v, want context.Canceled", c.name, c.err)
		}
	case <-ctx.Done():
		t.Errorf("container command %s did not finish cancellation before the test stopped waiting: %v", c.name, ctx.Err())
	}
}

func waitDockerContainer(t *testing.T, ctx context.Context, root, name string) string {
	t.Helper()
	var last output
	for ctx.Err() == nil {
		out, err := command(ctx, run.Work{Step: "test"}, root, nil, "docker", "inspect", "--format", "{{.Id}} {{.State.Running}}", name)
		last = out
		if err == nil && out.Exit == 0 {
			fields := strings.Fields(string(out.Stdout))
			if len(fields) == 2 && len(fields[0]) == 64 && fields[1] == "true" {
				logs, err := command(ctx, run.Work{Step: "test"}, root, nil, "docker", "logs", fields[0])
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

func requireDockerContainerRemoved(t *testing.T, ctx, report context.Context, root, id string) {
	t.Helper()
	var (
		last    output
		lastErr error
	)
	for ctx.Err() == nil {
		out, err := command(ctx, run.Work{Step: "test"}, root, nil, "docker", "inspect", id)
		if dockerInspectReportsContainerAbsent(out, err, id) {
			return
		}
		if ctx.Err() == nil {
			last, lastErr = out, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(25 * time.Millisecond):
		}
	}
	state, stateErr := command(report, run.Work{Step: "test"}, root, nil, "docker", "inspect", "--format", "{{.State.Status}}", id)
	t.Fatalf("owned container %s was not removed before the test stopped waiting (%v): Docker then read its state as %q (stderr %q, %v); the last inspect that finished before that: %+v, %v",
		id, ctx.Err(), strings.TrimSpace(string(state.Stdout)), strings.TrimSpace(string(state.Stderr)), stateErr, last, lastErr)
}

func dockerInspectReportsContainerAbsent(out output, err error, id string) bool {
	if err != nil || out.Exit == 0 {
		return false
	}
	for line := range strings.Lines(string(out.Stderr)) {
		line = strings.TrimSpace(line)
		if len(line) < len(id) || !strings.EqualFold(line[len(line)-len(id):], id) {
			continue
		}
		diagnostic := line[:len(line)-len(id)]
		for _, prefix := range [...]string{"Error: ", "Error response from daemon: "} {
			if len(diagnostic) > len(prefix) && strings.EqualFold(diagnostic[:len(prefix)], prefix) {
				diagnostic = diagnostic[len(prefix):]
				break
			}
		}
		if strings.EqualFold(diagnostic, "No such object: ") || strings.EqualFold(diagnostic, "No such container: ") {
			return true
		}
	}
	return false
}

func TestDockerInspectReportsContainerAbsent(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, tc := range []struct {
		name string
		out  output
		err  error
		want bool
	}{
		{
			name: "capitalized object not found",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "\n")},
			want: true,
		},
		{
			name: "capitalized container not found",
			out:  output{Exit: 1, Stderr: []byte("No such container: " + id + "\n")},
			want: true,
		},
		{
			name: "lower-case error-prefixed object not found",
			out:  output{Exit: 1, Stderr: []byte("error: no such object: " + id + "\n")},
			want: true,
		},
		{
			name: "error-prefixed object not found",
			out:  output{Exit: 1, Stderr: []byte("Error: No such object: " + id + "\n")},
			want: true,
		},
		{
			name: "daemon-prefixed object not found",
			out:  output{Exit: 1, Stderr: []byte("Error response from daemon: No such object: " + id + "\n")},
			want: true,
		},
		{
			name: "daemon-prefixed container not found",
			out:  output{Exit: 1, Stderr: []byte("Error response from daemon: No such container: " + id + "\n")},
			want: true,
		},
		{
			name: "mixed-case container not found",
			out:  output{Exit: 1, Stderr: []byte("ErRoR: nO sUcH cOnTaInEr: " + strings.ToUpper(id) + "\n")},
			want: true,
		},
		{
			name: "not found among diagnostic lines",
			out:  output{Exit: 1, Stderr: []byte("warning: inspect diagnostic follows\nNo such object: " + id + " \r\n")},
			want: true,
		},
		{
			name: "unrelated inspect failure",
			out:  output{Exit: 1, Stderr: []byte("permission denied while trying to connect to the Docker daemon socket\n")},
		},
		{
			name: "unrelated text before not-found diagnostic",
			out:  output{Exit: 1, Stderr: []byte("permission denied while opening No such object: " + id + "\n")},
		},
		{
			name: "successful inspect",
			out:  output{Stdout: []byte(`[{"Id":"` + id + `","State":{"Status":"running","Running":true}}]`)},
		},
		{
			name: "successful inspect of removing container",
			out:  output{Stdout: []byte(`[{"Id":"` + id + `","State":{"Status":"removing","Running":false}}]`)},
		},
		{
			name: "successful inspect with not-found stderr",
			out:  output{Stderr: []byte("No such object: " + id + "\n")},
		},
		{
			name: "another container ID",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id[:len(id)-1] + "0\n")},
		},
		{
			name: "partial container ID",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id[:12] + "\n")},
		},
		{
			name: "container ID with extra suffix",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "0\n")},
		},
		{
			name: "container ID with extra prefix",
			out:  output{Exit: 1, Stderr: []byte("No such object: 0" + id + "\n")},
		},
		{
			name: "not-found text only on stdout",
			out:  output{Exit: 1, Stdout: []byte("No such object: " + id + "\n")},
		},
		{
			name: "command error with not-found stderr",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "\n")},
			err:  errors.New("inspect could not start"),
		},
		{
			name: "deadline error with not-found stderr",
			out:  output{Exit: 1, Stderr: []byte("No such object: " + id + "\n")},
			err:  context.DeadlineExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dockerInspectReportsContainerAbsent(tc.out, tc.err, id); got != tc.want {
				t.Fatalf("inspect absence = %t, want %t: %+v, %v", got, tc.want, tc.out, tc.err)
			}
		})
	}
}

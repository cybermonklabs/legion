//go:build unix

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// The exact -test.run selector keeps a helper copy from running any other test, even without
// TestMain. It never starts another copy and all blocking roles have a parent-owned connection.
func TestDockerCommandHelper(t *testing.T) {
	if os.Getenv("QUALITY_DOCKER_HELPER") != "1" {
		return
	}
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		t.Fatal("Docker helper has no argument separator")
	}
	args := os.Args[separator+1:]
	if len(args) == 0 {
		t.Fatal("Docker helper has no command")
	}
	for _, file := range []*os.File{os.Stdout, os.Stderr} {
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			t.Fatal("Docker helper did not get regular-file captures")
		}
	}
	mode := os.Getenv("QUALITY_DOCKER_MODE")
	switch args[0] {
	case "run":
		ownedName(t, args)
		if !slices.Contains(args, "--rm") {
			t.Fatalf("Docker run has no ownership protocol: %q", args)
		}
		if mode == "exit" {
			fmt.Fprintln(os.Stdout, "out")
			fmt.Fprintln(os.Stderr, "err")
			os.Exit(3)
		}
		if mode == "lint" && slices.Contains(args, "--version") {
			if slices.Contains(args, ShellCheckImage) {
				fmt.Fprintln(os.Stdout, "version: "+shellcheckVersion)
			} else {
				fmt.Fprintln(os.Stdout, "sqruff "+SqruffVersion)
			}
			os.Exit(0)
		}
	default:
		t.Fatalf("unexpected Docker command: %q", args)
	}
	conn, err := net.DialTimeout("tcp", os.Getenv("QUALITY_DOCKER_READY"), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(args); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, conn)
}

type fakeDocker struct {
	listener *net.TCPListener
	conns    []net.Conn
	removal  string
}

// The shell answers rm directly so these process integration cases do not start a second Go binary.
const fakeDockerWrapper = `#!/bin/sh
if [ "$1" = rm ]; then
	printf '%s\0' "$@" >"$QUALITY_DOCKER_REMOVAL"
	exit 0
fi
exec "$QUALITY_DOCKER_BINARY" -test.run=^TestDockerCommandHelper$ -- "$@"
`

func newFakeDocker(t *testing.T, mode string) *fakeDocker {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	f := &fakeDocker{
		listener: listener,
		removal:  filepath.Join(state, "removal-args"),
	}
	t.Cleanup(f.close)
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "docker"), []byte(fakeDockerWrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_DOCKER_BINARY", exe)
	t.Setenv("QUALITY_DOCKER_HELPER", "1")
	t.Setenv("QUALITY_DOCKER_MODE", mode)
	t.Setenv("QUALITY_DOCKER_REMOVAL", f.removal)
	t.Setenv("QUALITY_DOCKER_READY", listener.Addr().String())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return f
}

// Close the listener and every accepted connection, releasing any blocked helper.
func (f *fakeDocker) close() {
	_ = f.listener.Close()
	for _, conn := range f.conns {
		_ = conn.Close()
	}
}

// wait accepts the fake docker run's connection and reads its command with no deadline, since the
// connection comes from a start of this Go test binary, which load can stretch past any fixed
// bound. It fails the row if its Docker call returns (done) before the connection comes: no
// connection follows then.
func (f *fakeDocker) wait(t *testing.T, done <-chan error) []string {
	t.Helper()
	type accepted struct {
		conn net.Conn
		err  error
	}
	// The accept runs beside the wait for done; close ends a leftover one with the listener.
	result := make(chan accepted, 1)
	go func() {
		conn, err := f.listener.Accept()
		result <- accepted{conn, err}
	}()
	var conn net.Conn
	select {
	case a := <-result:
		if a.err != nil {
			t.Fatalf("wait for Docker run: %v", a.err)
		}
		conn = a.conn
	case err := <-done:
		t.Fatalf("the Docker call returned (%v) before its run connected", err)
	}
	f.conns = append(f.conns, conn)
	var args []string
	if err := json.NewDecoder(conn).Decode(&args); err != nil {
		t.Fatal(err)
	}
	if len(args) == 0 || args[0] != "run" {
		t.Fatalf("ready command = %q, want run", args)
	}
	return args
}

// ownedName is the --name a Docker run was given: the one identity its cancellation removes.
func ownedName(t *testing.T, args []string) string {
	t.Helper()
	i := slices.Index(args, "--name")
	if i < 0 || i+1 == len(args) {
		t.Fatalf("Docker run has no owned name: %q", args)
	}
	return args[i+1]
}

func (f *fakeDocker) requireExactRemoval(t *testing.T, name string) {
	t.Helper()
	data, err := os.ReadFile(f.removal)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	if want := []string{"rm", "-f", "-v", name}; !reflect.DeepEqual(args, want) {
		t.Fatalf("removal = %q, want only the owned container: %q", args, want)
	}
}

func TestDockerCommandPreservesOrdinaryExitAndRegularCaptures(t *testing.T) {
	f := newFakeDocker(t, "exit")
	out, err := dockerRun(context.Background(), t.TempDir(), "test-image")
	if err != nil || out.Exit != 3 || string(out.Stdout) != "out\n" || string(out.Stderr) != "err\n" {
		t.Fatalf("Docker result = %+v, %v; want ordinary exit 3 and complete regular-file output", out, err)
	}
	if _, err := os.Stat(f.removal); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary exit ran cancellation cleanup: %v", err)
	}
}

func startDockerCall(t *testing.T, call func(context.Context) error) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- call(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		// Join before t.Setenv restores PATH, so even a failed test's removal uses its fake CLI.
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("Docker fixture call did not finish cancellation")
		}
	})
	return cancel, done
}

const fakeDockerOwner = "quality-cleanup-fixture"
const fakeDockerClientCleanup = 2 * time.Second

func startDockerCleanup(t *testing.T, remove func(context.Context) (output, error)) (context.CancelFunc, <-chan error) {
	t.Helper()
	previous := dockerCommand
	t.Cleanup(func() { dockerCommand = previous })
	runStarted := make(chan struct{})
	dockerCommand = func(ctx context.Context, _ string, _ []string, program string, args ...string) (output, error) {
		if program != "docker" || len(args) == 0 {
			return output{}, fmt.Errorf("unexpected command %q %q", program, args)
		}
		switch args[0] {
		case "run":
			if !slices.Equal(args, []string{"run", "--rm", "--name", fakeDockerOwner, "test-image"}) {
				return output{}, fmt.Errorf("unexpected run args %q", args)
			}
			close(runStarted)
			<-ctx.Done()
			time.Sleep(fakeDockerClientCleanup)
			return output{}, ctx.Err()
		case "rm":
			if !slices.Equal(args, []string{"rm", "-f", "-v", fakeDockerOwner}) {
				return output{}, fmt.Errorf("unexpected removal args %q", args)
			}
			return remove(ctx)
		default:
			return output{}, fmt.Errorf("unexpected Docker operation %q", args[0])
		}
	}
	cancel, done := startDockerCall(t, func(ctx context.Context) error {
		_, err := dockerRunNamed(ctx, ".", fakeDockerOwner, dockerCleanupWait, "test-image")
		return err
	})
	synctest.Wait()
	select {
	case <-runStarted:
	default:
		t.Fatal("Docker command never started")
	}
	return cancel, done
}

func TestDockerCancellationWaitsForRemovalAcknowledgement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		var logs bytes.Buffer
		previous := log.Writer()
		log.SetOutput(&logs)
		t.Cleanup(func() { log.SetOutput(previous) })
		cancel, done := startDockerCleanup(t, func(ctx context.Context) (output, error) {
			close(started)
			select {
			case <-release:
				return output{}, nil
			case <-ctx.Done():
				return output{}, ctx.Err()
			}
		})
		cancel()
		// Let the client finish its simulated cleanup and hold rm open for another second.
		time.Sleep(fakeDockerClientCleanup + time.Second)
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Error("removal did not start after the Docker client stopped")
		}
		select {
		case err := <-done:
			close(release)
			t.Fatalf("Docker returned before removal acknowledged completion: %v", err)
		default:
		}
		close(release)
		if err := <-done; !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
			strings.Contains(err.Error(), "remove container "+fakeDockerOwner) {
			t.Fatalf("Docker cancellation = %v, want cancellation without a removal failure", err)
		}
		if strings.Contains(logs.String(), "Docker cancellation cleanup") {
			t.Fatalf("cleanup diagnostic = %q, want none after successful removal", logs.String())
		}
	})
}

func TestDockerCommandCancellationBoundsFailedRemoval(t *testing.T) {
	for _, mode := range []string{"remove-fails", "remove-stalls"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs bytes.Buffer
				previous := log.Writer()
				log.SetOutput(&logs)
				t.Cleanup(func() { log.SetOutput(previous) })
				cancel, done := startDockerCleanup(t, func(ctx context.Context) (output, error) {
					if mode == "remove-fails" {
						return output{Exit: 1, Stderr: []byte("removal refused\n")}, nil
					}
					select {
					case <-ctx.Done():
						return output{}, ctx.Err()
					case <-time.After(2 * dockerCleanupWait):
						t.Error("stalled removal did not get the cleanup deadline")
						return output{}, errors.New("fixture stopped waiting for cancellation")
					}
				})
				cancelled := time.Now()
				cancel()
				err := <-done
				want := "removal refused"
				when := cancelled.Add(fakeDockerClientCleanup)
				if mode == "remove-stalls" {
					want = context.DeadlineExceeded.Error()
					when = cancelled.Add(dockerCleanupWait)
				}
				if now := time.Now(); !now.Equal(when) {
					t.Errorf("Docker returned at %v, want %v on the fake clock", now, when)
				}
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "remove container "+fakeDockerOwner) ||
					!strings.Contains(err.Error(), want) {
					t.Fatalf("Docker cancellation = %v, want cancellation and removal failure %q", err, want)
				}
				if !strings.Contains(logs.String(), "Docker cancellation cleanup") || !strings.Contains(logs.String(), want) {
					t.Fatalf("cleanup diagnostic = %q, want the failed removal reason %q", logs.String(), want)
				}
			})
		})
	}
}

// Each call runs its container under a name of its own, and its cancellation removes that name
// alone.
func TestDockerCancellationRemovesEachCallsOwnedName(t *testing.T) {
	f := newFakeDocker(t, "block")
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	names := map[string]bool{}
	for range 2 {
		dir := t.TempDir()
		cancel, done := startDockerCall(t, func(ctx context.Context) error {
			_, err := dockerRun(ctx, dir, "test-image")
			return err
		})
		name := ownedName(t, f.wait(t, done))
		if !strings.HasPrefix(name, "quality-") || names[name] {
			t.Fatalf("container name %q, want a quality- name of this call alone (earlier: %v)", name, names)
		}
		names[name] = true
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Docker cancellation = %v, want context.Canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Docker cancellation exceeded run's 10s abandonment allowance")
		}
		f.requireExactRemoval(t, name)
	}
	if strings.Contains(logs.String(), "Docker cancellation cleanup") {
		t.Fatalf("cleanup diagnostic = %q, want none for a removal that succeeded", logs.String())
	}
}

func TestDockerAdaptersCancelTheirOwnedContainers(t *testing.T) {
	for _, adapter := range []string{"shellcheck version", "shellcheck lint", "sqruff version", "sqruff lint"} {
		t.Run(adapter, func(t *testing.T) {
			stage := "version"
			if strings.HasSuffix(adapter, "lint") {
				stage = "lint"
			}
			f := newFakeDocker(t, stage)
			root := t.TempDir()
			config := filepath.Join(root, ".sqruff")
			if err := os.WriteFile(config, []byte("[sqruff]\ndialect = postgres\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cancel, done := startDockerCall(t, func(ctx context.Context) error {
				var err error
				switch adapter {
				case "shellcheck version":
					_, err = shellcheckVersionAt(ctx, root, true)
				case "shellcheck lint":
					_, err = shellcheckRun(ctx, root, true, []string{"a.sh"}, "style")
				default:
					env := run.Env{
						ConfigSource: func(string) (string, bool, error) {
							return config, false, nil
						},
					}
					_, err = NewSqruff().Run(ctx, env, run.Side{Root: root, Files: []string{"a.sql"}}, run.Plan{})
				}
				return err
			})
			args := f.wait(t, done)
			name := ownedName(t, args)
			if version := slices.Contains(args, "--version"); version != (stage == "version") {
				t.Fatalf("blocked command = %q, want the adapter's %s path", args, stage)
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("adapter cancellation = %v, want context.Canceled", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("adapter did not finish owned-container cancellation")
			}
			f.requireExactRemoval(t, name)
		})
	}
}

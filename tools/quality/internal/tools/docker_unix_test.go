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
	case "rm":
		data, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(os.Getenv("QUALITY_DOCKER_REMOVAL"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if mode == "remove-fails" {
			fmt.Fprintln(os.Stderr, "removal refused")
			os.Exit(1)
		}
		if mode != "remove-stalls" && mode != "remove-cooperates" {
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
	if args[0] == "rm" && mode == "remove-cooperates" {
		var release string
		if err := json.NewDecoder(conn).Decode(&release); err != nil {
			t.Fatalf("removal was not released: %v", err)
		}
		if release != "complete-removal" {
			t.Fatalf("removal release = %q, want complete-removal", release)
		}
		// Only this explicit release completes removal; EOF during fixture teardown does not.
		if err := json.NewEncoder(conn).Encode([]string{"removed", args[len(args)-1]}); err != nil {
			t.Fatal(err)
		}
		os.Exit(0)
	}
	_, _ = io.Copy(io.Discard, conn)
}

type fakeDocker struct {
	listener *net.TCPListener
	conns    []net.Conn
	removal  string
}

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
	f := &fakeDocker{listener: listener, removal: filepath.Join(t.TempDir(), "removed.json")}
	t.Cleanup(func() {
		_ = listener.Close()
		for _, conn := range f.conns {
			_ = conn.Close()
		}
	})
	bin := t.TempDir()
	// The adapter starts this wrapper with the test's own environment, so it drops Bazel's
	// test-runner variables before it starts the test binary (testexec.SelfUnset).
	wrapper := "#!/bin/sh\n" + testexec.SelfUnset() + "exec \"$QUALITY_DOCKER_BINARY\" -test.run=^TestDockerCommandHelper$ -- \"$@\"\n"
	if err := testexec.WriteFile(filepath.Join(bin, "docker"), []byte(wrapper), 0o755); err != nil {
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

func (f *fakeDocker) wait(t *testing.T, phase string) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	if err := f.listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	conn, err := f.listener.Accept()
	if err != nil {
		t.Fatalf("wait for Docker %s: %v", phase, err)
	}
	f.conns = append(f.conns, conn)
	if err := conn.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.NewDecoder(conn).Decode(&args); err != nil {
		t.Fatal(err)
	}
	if len(args) == 0 || args[0] != phase {
		t.Fatalf("ready command = %q, want %s", args, phase)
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
	var args []string
	if err := json.Unmarshal(data, &args); err != nil {
		t.Fatal(err)
	}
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

func TestDockerCancellationWaitsForRemovalAcknowledgement(t *testing.T) {
	f := newFakeDocker(t, "remove-cooperates")
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	dir := t.TempDir()
	cancel, done := startDockerCall(t, func(ctx context.Context) error {
		_, err := dockerRun(ctx, dir, "test-image")
		return err
	})
	name := ownedName(t, f.wait(t, "run"))
	cancelled := time.Now()
	cancel()
	if got, want := f.wait(t, "rm"), []string{"rm", "-f", "-v", name}; !reflect.DeepEqual(got, want) {
		t.Fatalf("removal = %q, want only the owned container: %q", got, want)
	}
	conn := f.conns[len(f.conns)-1]
	// Hold removal after the rm acknowledgement so process startup is not part of the hold.
	// The hold crosses the one-second removal boundary while leaving room inside the
	// observation-anchored deadline.
	const removalHold = 2 * time.Second
	phase := time.NewTimer(removalHold)
	defer phase.Stop()
	select {
	case err := <-done:
		t.Fatalf("finite removal returned before its completion release: %v", err)
	case <-phase.C:
	}
	if err := conn.SetDeadline(cancelled.Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(conn).Encode("complete-removal"); err != nil {
		t.Fatalf("finite removal could not be released after the %v hold: %v", removalHold, err)
	}
	var completed []string
	if err := json.NewDecoder(conn).Decode(&completed); err != nil {
		t.Fatalf("finite removal did not acknowledge completion after release: %v", err)
	}
	if want := []string{"removed", name}; !reflect.DeepEqual(completed, want) {
		t.Fatalf("removal completion = %q, want %q", completed, want)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Docker cancellation = %v, want context.Canceled", err)
		}
		if errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "remove container "+name) {
			t.Fatalf("acknowledged finite removal returned a cleanup failure: %v", err)
		}
	case <-time.After(10*time.Second - time.Since(cancelled)):
		t.Fatal("acknowledged finite removal exceeded run's 10s abandonment allowance")
	}
	f.requireExactRemoval(t, name)
	if strings.Contains(logs.String(), "Docker cancellation cleanup") {
		t.Fatalf("cleanup diagnostic = %q, want none after acknowledged finite removal", logs.String())
	}
}

func TestDockerCommandCancellationBoundsFailedRemoval(t *testing.T) {
	for _, mode := range []string{"remove-fails", "remove-stalls"} {
		t.Run(mode, func(t *testing.T) {
			f := newFakeDocker(t, mode)
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(previous) })
			dir := t.TempDir()
			cancel, done := startDockerCall(t, func(ctx context.Context) error {
				_, err := dockerRun(ctx, dir, "test-image")
				return err
			})
			name := ownedName(t, f.wait(t, "run"))
			cancelled := time.Now()
			cancel()
			if mode == "remove-stalls" {
				f.wait(t, "rm")
			}
			want := "removal refused"
			if mode == "remove-stalls" {
				want = context.DeadlineExceeded.Error()
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Docker cancellation = %v, want context.Canceled", err)
				}
				if !strings.Contains(err.Error(), "remove container "+name) || !strings.Contains(err.Error(), want) {
					t.Fatalf("Docker cancellation = %v, want the joined removal failure %q", err, want)
				}
			case <-time.After(10*time.Second - time.Since(cancelled)):
				t.Fatal("Docker cancellation exceeded run's 10s abandonment allowance")
			}
			f.requireExactRemoval(t, name)
			if !strings.Contains(logs.String(), "Docker cancellation cleanup") || !strings.Contains(logs.String(), want) {
				t.Fatalf("cleanup diagnostic = %q, want the failed removal reason %q", logs.String(), want)
			}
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
		name := ownedName(t, f.wait(t, "run"))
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
			args := f.wait(t, "run")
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

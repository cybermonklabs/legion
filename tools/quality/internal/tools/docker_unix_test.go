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
	"syscall"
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
		if mode != "remove-cooperates" {
			t.Fatalf("Docker rm in mode %q reached the Go helper", mode)
		}
		record := strings.Join(args, "\x00") + "\x00"
		if err := os.WriteFile(os.Getenv("QUALITY_DOCKER_REMOVAL"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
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
	if args[0] == "rm" {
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
	listener    *net.TCPListener
	conns       []net.Conn
	removal     string
	hold, stall string
}

// fakeDockerWrapper answers every rm but the cooperating one in /bin/sh builtins: the product gives
// an rm dockerCleanupWait from the cancellation, and an exec of this Go test binary can take longer
// than that on a loaded machine, so an rm that waited for one would end at the product's deadline
// whatever the rm was meant to do. The cooperating rm keeps the Go helper, whose connection
// releases it, and its row gives its rm a minute.
const fakeDockerWrapper = `#!/bin/sh
if [ "$1" = rm ] && [ "$QUALITY_DOCKER_MODE" != remove-cooperates ]; then
	printf '%s\0' "$@" >"$QUALITY_DOCKER_REMOVAL"
	case $QUALITY_DOCKER_MODE in
	remove-fails)
		echo 'removal refused' >&2
		exit 1
		;;
	remove-stalls)
		exec 3>"$QUALITY_DOCKER_RM_HOLD"
		exec 4<"$QUALITY_DOCKER_RM_STALL"
		;;
	esac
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
		hold:     filepath.Join(state, "rm-hold"),
		stall:    filepath.Join(state, "rm-stall"),
	}
	for _, fifo := range []string{f.hold, f.stall} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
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
	t.Setenv("QUALITY_DOCKER_RM_HOLD", f.hold)
	t.Setenv("QUALITY_DOCKER_RM_STALL", f.stall)
	t.Setenv("QUALITY_DOCKER_READY", listener.Addr().String())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return f
}

// close ends the fixture's listener and every connection it accepted, so a helper blocked on one
// of them ends too, and opens each FIFO to write, so a blocked stalled rm or watcher ends.
func (f *fakeDocker) close() {
	_ = f.listener.Close()
	for _, conn := range f.conns {
		_ = conn.Close()
	}
	for _, fifo := range []string{f.stall, f.hold} {
		// O_NONBLOCK: with no reader waiting the open fails at once, and there is nothing to end.
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
		}
	}
}

// watchStalledRemoval opens hold to read, which returns once the stalled rm opens it to write:
// started closes then. It reads to the end of hold, which comes when the rm ends and its write end
// closes: ended receives that time.
func (f *fakeDocker) watchStalledRemoval(t *testing.T) (started <-chan struct{}, ended <-chan time.Time) {
	t.Helper()
	start := make(chan struct{})
	end := make(chan time.Time, 1)
	go func() {
		r, err := os.Open(f.hold)
		if err != nil {
			t.Errorf("open %s: %v", f.hold, err)
			return
		}
		defer r.Close()
		close(start)
		_, _ = io.Copy(io.Discard, r)
		end <- time.Now()
	}()
	return start, end
}

// wait is waitUntil with no deadline, since the connection comes from a start of this Go test
// binary, which load can stretch past any fixed bound.
func (f *fakeDocker) wait(t *testing.T, phase string, done <-chan error) []string {
	t.Helper()
	return f.waitUntil(t, phase, time.Time{}, done)
}

// waitUntil accepts the fixture's next connection and reads its command by deadline (none for the
// zero time), and fails the row if its Docker call returns (done) before the connection comes: no
// connection follows then.
func (f *fakeDocker) waitUntil(t *testing.T, phase string, deadline time.Time, done <-chan error) []string {
	t.Helper()
	if err := f.listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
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
			t.Fatalf("wait for Docker %s: %v", phase, a.err)
		}
		conn = a.conn
	case err := <-done:
		t.Fatalf("the Docker call returned (%v) before its %s connected", err, phase)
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

func TestDockerCancellationWaitsForRemovalAcknowledgement(t *testing.T) {
	f := newFakeDocker(t, "remove-cooperates")
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	dir := t.TempDir()
	// The removal's deadline counts from the cancellation, and the original client's cleanup and the
	// rm process's start, which load stretches, come out of it before the hold below begins. So this
	// row gives the removal a minute rather than dockerCleanupWait, and every bound of the row ends
	// where that minute does: only the release ends the removal. The stalled-removal row of
	// TestDockerCommandCancellationBoundsFailedRemoval holds the product's budget from below, and
	// the check below holds that budget above the hold.
	const removalWait = time.Minute
	// The hold crosses the one-second removal limit #9000 removed, so the product's budget must
	// exceed it.
	const removalHold = 2 * time.Second
	if dockerCleanupWait <= removalHold {
		t.Fatalf("dockerCleanupWait is %v, not more than the %v removal this row holds", dockerCleanupWait, removalHold)
	}
	cancel, done := startDockerCall(t, func(ctx context.Context) error {
		_, err := dockerRunNamed(ctx, dir, "quality-acknowledged-removal", removalWait, "test-image")
		return err
	})
	// A row that fails while the removal is held must not leave the call blocked on its
	// connection for the whole minute: close the fixture before startDockerCall joins the call.
	t.Cleanup(f.close)
	name := ownedName(t, f.wait(t, "run", done))
	cancelled := time.Now()
	cancel()
	removalEnds := cancelled.Add(removalWait)
	if got, want := f.waitUntil(t, "rm", removalEnds, done), []string{"rm", "-f", "-v", name}; !reflect.DeepEqual(got, want) {
		t.Fatalf("removal = %q, want only the owned container: %q", got, want)
	}
	conn := f.conns[len(f.conns)-1]
	// Hold removal after the rm acknowledgement so process startup is not part of the hold.
	phase := time.NewTimer(removalHold)
	defer phase.Stop()
	select {
	case err := <-done:
		t.Fatalf("finite removal returned before its completion release: %v", err)
	case <-phase.C:
	}
	if err := conn.SetDeadline(removalEnds); err != nil {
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
	case <-time.After(time.Until(removalEnds)):
		t.Fatalf("acknowledged finite removal did not return within its %v removal wait", removalWait)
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
			name := ownedName(t, f.wait(t, "run", done))
			var rmStarted <-chan struct{}
			var rmEnded <-chan time.Time
			if mode == "remove-stalls" {
				rmStarted, rmEnded = f.watchStalledRemoval(t)
			}
			cancelled := time.Now()
			cancel()
			if rmStarted != nil {
				select {
				case <-rmStarted:
				case <-time.After(10 * time.Second):
					t.Fatal("the stalled rm did not open its hold FIFO")
				}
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
			// The product kills the stalled rm dockerCleanupWait after it observed the
			// cancellation, which is after `cancelled`, so the rm cannot end sooner and load only
			// makes it later; a product path that does not pass dockerCleanupWait ends it before
			// then. The call has returned, so the rm is gone.
			if rmEnded != nil {
				select {
				case at := <-rmEnded:
					if lived := at.Sub(cancelled); lived < dockerCleanupWait {
						t.Fatalf("stalled rm ended %v after the cancellation, before the %v budget", lived, dockerCleanupWait)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("stalled rm did not end after the call returned")
				}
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
		name := ownedName(t, f.wait(t, "run", done))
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
			args := f.wait(t, "run", done)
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

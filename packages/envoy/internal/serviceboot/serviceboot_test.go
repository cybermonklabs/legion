package serviceboot

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestParsePortRefusesOutsideOneTo65535(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value string
		want  uint16
	}{
		{"0", 0}, {"65536", 0}, {"-1", 0}, {"", 0}, {"http", 0}, {" 80", 0},
		{"1", 1}, {"65535", 65535},
	} {
		t.Run(fmt.Sprintf("port_%q", row.value), func(t *testing.T) {
			const name = "ENVOY_INTAKE_LISTEN"
			got, err := ParsePort(name, row.value)
			if row.want == 0 {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("ParsePort(%q, %q) = %d, %v; want an error naming the setting", name, row.value, got, err)
				}
			} else if err != nil || got != row.want {
				t.Fatalf("ParsePort(%q, %q) = %d, %v; want %d, nil", name, row.value, got, err, row.want)
			}
		})
	}
}

func TestRunDrainsUnderAFreshContextWithinItsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"successful drain", "failed drain", "a drain that never returns"} {
		t.Run(row, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const limit = 5 * time.Second
				type key struct{}
				parent, cancel := context.WithCancel(context.WithValue(context.Background(), key{}, "kept"))
				defer cancel()
				entered := make(chan context.Context, 1)
				release := make(chan struct{})
				defer close(release)
				wantErr := errors.New("drain failed")
				result := make(chan error, 1)
				go func() {
					result <- Run(parent, limit, func(ctx context.Context) error {
						entered <- ctx
						if row == "a drain that never returns" {
							<-release // Deliberately ignores ctx.Done().
						}
						if row == "failed drain" {
							return wantErr
						}
						return nil
					})
				}()
				synctest.Wait()
				select {
				case <-entered:
					t.Fatal("drain ran before parent cancellation")
				default:
				}
				started := time.Now()
				cancel()
				ctx := <-entered
				// A completed drain cancels its context on return, so read freshness in
				// the held row, before Run has returned or its deadline has passed.
				if row == "a drain that never returns" && ctx.Err() != nil {
					t.Fatalf("the drain inherited cancellation: %v", ctx.Err())
				}
				if ctx.Value(key{}) != "kept" {
					t.Error("the fresh context lost the parent's values")
				}
				if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(started.Add(limit)) {
					t.Errorf("drain deadline = %s, %t; want %s", deadline, ok, started.Add(limit))
				}
				err := <-result
				switch row {
				case "successful drain":
					if err != nil {
						t.Fatalf("successful drain: %v", err)
					}
				case "failed drain":
					if !errors.Is(err, wantErr) {
						t.Fatalf("drain error = %v; want %v", err, wantErr)
					}
				default:
					if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != limit {
						t.Fatalf("nonreturning drain: error %v after %s; want deadline exceeded after %s", err, time.Since(started), limit)
					}
				}
			})
		})
	}
}

// startedHere is the id of the one goroutine that fn has started from the calling goroutine, read
// from the "created by" line of its trace, which names the starting function and goroutine.
func startedHere(t *testing.T, fn any) uint64 {
	t.Helper()
	var ids []uint64
	for _, trace := range goroutinetest.StartedBy(fn, goroutinetest.ID()) {
		// The trace opens with "goroutine <id> [<state>]:".
		id, err := strconv.ParseUint(strings.Fields(trace)[1], 10, 64)
		if err != nil {
			t.Fatalf("read the goroutine id of %q: %v", trace, err)
		}
		ids = append(ids, id)
	}
	if len(ids) != 1 {
		t.Fatalf("found %d goroutines the helper started here, want 1", len(ids))
	}
	return ids[0]
}

func TestFromStopEndsAtParentStopOrCleanup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		nilStop bool
		end     func(cancelParent context.CancelFunc, stop chan struct{}, cleanup context.CancelFunc)
	}{
		{name: "parent cancelled", end: func(cancelParent context.CancelFunc, _ chan struct{}, _ context.CancelFunc) { cancelParent() }},
		{name: "stop closed", end: func(_ context.CancelFunc, stop chan struct{}, _ context.CancelFunc) { close(stop) }},
		{name: "cleanup run", end: func(_ context.CancelFunc, _ chan struct{}, cleanup context.CancelFunc) { cleanup() }},
		{name: "nil stop then cleanup", nilStop: true, end: func(_ context.CancelFunc, _ chan struct{}, cleanup context.CancelFunc) { cleanup() }},
		{name: "cleanup twice", end: func(_ context.CancelFunc, _ chan struct{}, cleanup context.CancelFunc) { cleanup(); cleanup() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				parent, cancelParent := context.WithCancel(context.Background())
				defer cancelParent()
				var stop chan struct{}
				if !row.nilStop {
					stop = make(chan struct{})
				}
				ctx, cleanup := FromStop(parent, stop)
				helper := startedHere(t, FromStop)
				if ctx.Err() != nil || !goroutinetest.Live(helper) {
					t.Fatalf("before the row's end: context error %v, goroutine live %t; want no error and a live goroutine", ctx.Err(), goroutinetest.Live(helper))
				}
				row.end(cancelParent, stop, cleanup)
				synctest.Wait()
				if goroutinetest.Live(helper) {
					t.Fatalf("after %s, FromStop's goroutine is still live", row.name)
				}
				cleanup()
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Fatalf("after %s, context error = %v; want %v", row.name, ctx.Err(), context.Canceled)
				}
			})
		})
	}
	t.Run("cleanup waits for a stopped helper", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			parent, cancelParent := context.WithCancel(context.Background())
			defer cancelParent()
			release := make(chan struct{})
			releaseHelper := sync.OnceFunc(func() { close(release) })
			held := &heldAfterFuncStop{
				Context: parent,
				entered: make(chan uint64, 1),
				release: release,
			}
			stop := make(chan struct{})
			ctx, cleanup := FromStop(held, stop)
			defer cleanup()
			defer releaseHelper()
			helper := startedHere(t, FromStop)
			close(stop)
			synctest.Wait()
			select {
			case id := <-held.entered:
				if id != helper {
					t.Fatalf("parent's AfterFunc stop ran on goroutine %d, want FromStop's helper %d", id, helper)
				}
			default:
				t.Fatal("FromStop's helper did not reach the parent's AfterFunc stop")
			}
			if !errors.Is(ctx.Err(), context.Canceled) || !goroutinetest.Live(helper) {
				t.Fatalf("while the helper's exit is held: context error %v, goroutine live %t; want cancellation and a live helper", ctx.Err(), goroutinetest.Live(helper))
			}
			returned := make(chan struct{})
			go func() {
				cleanup()
				close(returned)
			}()
			synctest.Wait()
			select {
			case <-returned:
				t.Error("cleanup returned while FromStop's helper was still held")
			default:
			}
			releaseHelper()
			synctest.Wait()
			select {
			case <-returned:
			default:
				t.Error("cleanup did not return after FromStop's helper was released")
			}
			if goroutinetest.Live(helper) {
				t.Fatal("FromStop's helper is still live after its release and cleanup")
			}
		})
	})
}

type heldAfterFuncStop struct {
	context.Context
	entered chan uint64
	release <-chan struct{}
}

// Hiding the embedded parent's private cancellation value makes WithCancel use AfterFunc.
func (c *heldAfterFuncStop) Value(any) any { return nil }

func (c *heldAfterFuncStop) AfterFunc(f func()) func() bool {
	stop := context.AfterFunc(c.Context, f)
	return func() bool {
		stopped := stop()
		c.entered <- goroutinetest.ID()
		<-c.release
		return stopped
	}
}

// The named child test cannot start another copy even if other test files are excluded.
const signalChild = "LEGION_SERVICEBOOT_SIGNAL_CHILD"

// TestServiceBootSignalChild is the program a signal row starts as a copy of this test binary, in
// the mode signalChild names. It prints "armed" once SignalContext is installed, and then a line
// for each step the row waits on.
func TestServiceBootSignalChild(t *testing.T) {
	// Not parallel: this process's SignalContext owns SIGINT and SIGTERM.
	mode := os.Getenv(signalChild)
	if mode == "" {
		t.Skip("subprocess helper")
	}
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	ctx, stop := SignalContext(parent)
	defer stop()
	helper := startedHere(t, SignalContext)
	fmt.Println("armed")
	switch mode {
	case "boot":
		<-ctx.Done()
		fmt.Println("boot cancelled")
		// Boot work that ignores cancellation must still end on the second signal.
		<-make(chan struct{})
	case "before drain":
		<-ctx.Done()
		fmt.Println("cancelled")
		// The program has seen the cancellation and waits on a step before its drain.
		<-make(chan struct{})
	case "drain":
		_ = Run(ctx, time.Hour, func(context.Context) error {
			fmt.Println("draining")
			// A drain that never returns must still end on the second signal.
			<-make(chan struct{})
			return nil
		})
		t.Fatal("a second signal did not end the child")
	case "parent cancelled", "cleanup called":
		if mode == "parent cancelled" {
			cancelParent()
			testwait.Eventually(t, "SignalContext's goroutine to return after its parent ended", func() bool { return !goroutinetest.Live(helper) })
		} else {
			stop()
			if goroutinetest.Live(helper) {
				t.Fatal("SignalContext's goroutine is still live after its cleanup returned")
			}
			stop()
		}
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("after %s, context error = %v; want %v", mode, ctx.Err(), context.Canceled)
		}
		fmt.Println("released")
		<-make(chan struct{})
	default:
		t.Fatalf("no signal child mode %q", mode)
	}
}

// signalProcess is a copy of this test binary that runs test with signalChild set to a mode: the
// lines it prints, its exit once the copy has been reaped, and what it wrote to stderr.
type signalProcess struct {
	process *os.Process
	lines   <-chan string
	waited  chan error
	stderr  *strings.Builder
}

// startSignalChild starts the copy that runs test in mode. It is killed and reaped when t ends.
func startSignalChild(t *testing.T, test, mode string) *signalProcess {
	t.Helper()
	child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^"+test+"$", "-test.count=1")
	// Under Bazel, rules_go's test main catches SIGTERM itself (RegisterTimeoutHandler) when
	// TEST_TIMEOUT is set, and the child would never see the signal its SignalContext is tested with.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TEST_TIMEOUT=") {
			child.Env = append(child.Env, kv)
		}
	}
	child.Env = append(child.Env, signalChild+"="+mode)
	pipe, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	child.Stderr = &stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 8)
	waited := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(pipe)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
		waited <- child.Wait()
	}()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		testwait.Returns(t, "the signal child to be reaped", func() { <-waited })
	})
	return &signalProcess{process: child.Process, lines: lines, waited: waited, stderr: &stderr}
}

// requireLine fails t unless the child's next line is want; what names the step that prints it. A
// child that printed another line is killed, so the failure can print the rest of its output, a
// failing child's own report among it.
func (p *signalProcess) requireLine(t *testing.T, what, want string) {
	t.Helper()
	if line := testwait.Receive(t, what, p.lines); line != want {
		_ = p.process.Kill()
		printed := []string{line}
		for rest := range p.lines {
			printed = append(printed, rest)
		}
		t.Fatalf("the child printed %q, want %q first (%s)", printed, want, what)
	}
}

// signal sends the child sig, and returns when it was sent.
func (p *signalProcess) signal(t *testing.T, sig syscall.Signal) time.Time {
	t.Helper()
	sent := time.Now()
	if err := p.process.Signal(sig); err != nil {
		t.Fatalf("send the child %v: %v", sig, err)
	}
	return sent
}

// exit waits for the child to be reaped and returns its wait status.
func (p *signalProcess) exit(t *testing.T, what string) (syscall.WaitStatus, error) {
	t.Helper()
	err := testwait.Receive(t, what, p.waited)
	p.waited <- err // The cleanup also reaps a child already reaped.
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return 0, err
	}
	return exit.Sys().(syscall.WaitStatus), err
}

// requireEndedBy fails t unless sig, sent at sent, ended the child by its default action within a
// second.
func (p *signalProcess) requireEndedBy(t *testing.T, sig syscall.Signal, sent time.Time) {
	t.Helper()
	status, err := p.exit(t, fmt.Sprintf("%v to end the child", sig))
	if took := time.Since(sent); !status.Signaled() || status.Signal() != sig || took > time.Second {
		t.Fatalf("after %v the child ended with %v after %s; want it ended by %v within 1s; stderr: %s", sig, err, took, sig, p.stderr)
	}
}

// Each row sends a first signal in a state of the program and waits for the program to see the
// cancellation and go on running; a second signal then ends the process by that signal's own
// action at once, whatever the program was doing with the cancellation.
func TestASecondSignalEndsTheProcessAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, mode, cancelled string
		first, second         syscall.Signal
	}{
		{"booting, SIGTERM then SIGINT", "boot", "boot cancelled", syscall.SIGTERM, syscall.SIGINT},
		{"booting, SIGINT then SIGTERM", "boot", "boot cancelled", syscall.SIGINT, syscall.SIGTERM},
		{"booting, SIGTERM twice", "boot", "boot cancelled", syscall.SIGTERM, syscall.SIGTERM},
		{"cancelled, drain not started", "before drain", "cancelled", syscall.SIGTERM, syscall.SIGINT},
		{"draining", "drain", "draining", syscall.SIGTERM, syscall.SIGINT},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			child := startSignalChild(t, "TestServiceBootSignalChild", row.mode)
			child.requireLine(t, "the signal handler to be armed", "armed")
			child.signal(t, row.first)
			child.requireLine(t, fmt.Sprintf("the program to see %v's cancellation and go on", row.first), row.cancelled)
			child.requireEndedBy(t, row.second, child.signal(t, row.second))
		})
	}
}

// Each row releases SignalContext by its parent's cancellation or by its cleanup, which ends its
// context and its goroutine, as the child checks before it prints "released". The registration
// went with them: a SIGTERM then ends the child by its default action.
func TestSignalContextReleasesOnParentCancellationAndCleanup(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"parent cancelled", "cleanup called"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			child := startSignalChild(t, "TestServiceBootSignalChild", mode)
			child.requireLine(t, "the signal handler to be armed", "armed")
			child.requireLine(t, "SignalContext to be released by "+mode, "released")
			child.requireEndedBy(t, syscall.SIGTERM, child.signal(t, syscall.SIGTERM))
		})
	}
}

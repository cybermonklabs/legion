package serviceboot

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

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

func TestParseDurationRefusesAMalformedValueOrOneBelowItsMinimumByName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value   string
		minimum time.Duration
		refused bool
		want    time.Duration
	}{
		{value: "5", refused: true},
		{value: "abc", refused: true},
		{value: "", refused: true},
		{value: "-1s", refused: true},
		{value: "999ms", minimum: time.Second, refused: true},
		{value: "1s", minimum: time.Second, want: time.Second},
		{value: "1m30s", minimum: time.Second, want: 90 * time.Second},
		{value: "250ms", want: 250 * time.Millisecond},
		{value: "0s", want: 0},
	} {
		t.Run(fmt.Sprintf("duration_%q_at_least_%s", row.value, row.minimum), func(t *testing.T) {
			const name = "ENVOY_CATCHUP_DRAIN_LIMIT"
			got, err := ParseDuration(name, row.value, row.minimum)
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), fmt.Sprintf("%q", row.value)) {
					t.Fatalf("ParseDuration(%q, %q, %s) = %s, %v; want an error naming the setting and the value", name, row.value, row.minimum, got, err)
				}
			} else if err != nil || got != row.want {
				t.Fatalf("ParseDuration(%q, %q, %s) = %s, %v; want %s, nil", name, row.value, row.minimum, got, err, row.want)
			}
		})
	}
}

// Each row ends the context one way and then calls the cleanup twice. The bubble fails the row if
// a goroutine FromStop started is still blocked when the row returns, so every row also proves the
// helper ended: by the stop channel, by the parent, or by the cleanup alone.
func TestFromStopCancelsWhenTheStopChannelCloses(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"stop closes", "parent ends", "cleanup called"} {
		t.Run(row, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				parent, cancelParent := context.WithCancel(context.Background())
				defer cancelParent()
				stop := make(chan struct{})
				ctx, cleanup := FromStop(parent, stop)
				synctest.Wait()
				if ctx.Err() != nil {
					t.Fatalf("the context ended before stop closed, the parent ended or the cleanup ran: %v", ctx.Err())
				}
				switch row {
				case "stop closes":
					close(stop)
				case "parent ends":
					cancelParent()
				default:
					cleanup()
				}
				synctest.Wait()
				if !errors.Is(ctx.Err(), context.Canceled) {
					t.Fatalf("after %s, context error = %v; want %v", row, ctx.Err(), context.Canceled)
				}
				cleanup()
				cleanup()
			})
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

// The named child test cannot start another copy even if other test files are excluded.
const signalChild = "LEGION_SERVICEBOOT_SIGNAL_CHILD"

//nolint:paralleltest // this process's SignalContext owns SIGINT and SIGTERM.
func TestServiceBootSignalChild(t *testing.T) {
	mode := os.Getenv(signalChild)
	if mode == "" {
		t.Skip("subprocess helper")
	}
	ctx, stop := SignalContext(context.Background())
	defer stop()
	fmt.Println("armed")
	if mode == "boot" {
		<-ctx.Done()
		fmt.Println("boot cancelled")
		// Boot work that ignores cancellation must still end on the second signal.
		<-make(chan struct{})
	}
	_ = Run(ctx, time.Hour, func(context.Context) error {
		fmt.Println("draining")
		<-make(chan struct{})
		return nil
	})
	t.Fatal("a second signal did not terminate the child")
}

func TestASecondSignalEndsTheProcessAtOnce(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"boot", "drain"} {
		t.Run(mode, func(t *testing.T) {
			child := exec.CommandContext(testwait.Context(t), os.Args[0], "-test.run=^TestServiceBootSignalChild$", "-test.count=1")
			child.Env = append(os.Environ(), signalChild+"="+mode)
			pipe, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr strings.Builder
			child.Stderr = &stderr
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			lines := make(chan string, 4)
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
			if line := testwait.Receive(t, "the signal handler to be armed", lines); line != "armed" {
				t.Fatalf("child said %q before its handler was armed", line)
			}
			if err := child.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			want := "draining"
			if mode == "boot" {
				want = "boot cancelled"
			}
			if line := testwait.Receive(t, "the first signal to cancel boot or start draining", lines); line != want {
				t.Fatalf("child said %q, want %q", line, want)
			}
			started := time.Now()
			if err := child.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			err = testwait.Receive(t, "the second signal to terminate the child", waited)
			waited <- err // Cleanup also joins an already reaped child.
			if err == nil || time.Since(started) > time.Second {
				t.Fatalf("second signal: exit %v after %s; want a nonzero exit within 1s; stderr: %s", err, time.Since(started), &stderr)
			}
		})
	}
}

//nolint:paralleltest // this process's SignalContext owns SIGINT and SIGTERM.
func TestSignalContextReleasesOnParentCancellationAndCleanup(t *testing.T) {
	for _, byParent := range []bool{false, true} {
		parent, cancel := context.WithCancel(context.Background())
		ctx, stop := SignalContext(parent)
		if byParent {
			cancel()
		}
		stop()
		stop()
		cancel()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("after parent=%t and cleanup, context error = %v", byParent, ctx.Err())
		}
	}
}

package serviceboot

import (
	"bufio"
	"context"
	"errors"
	"flag"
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
							<-release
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

const signalChild = "LEGION_SERVICEBOOT_SIGNAL_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(signalChild) == "" {
		testwait.SkipChildTests("TestServiceBootSignalChild")
		const skipFlag = "test.skip"
		if err := flag.Set(skipFlag, "^TestParsePortRefusesOutsideOneTo65535$|"+flag.Lookup(skipFlag).Value.String()); err != nil {
			panic(err)
		}
	}
	os.Exit(testwait.Run(m))
}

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
			if err := child.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			err = testwait.Receive(t, "the second signal to terminate the child", waited)
			waited <- err
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("second signal: exit %v, want termination by SIGINT; stderr: %s", err, &stderr)
			}
			status, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
				t.Fatalf("second signal: wait status %v, want termination by SIGINT; stderr: %s", exit.Sys(), &stderr)
			}
		})
	}
}

//nolint:paralleltest // this process's SignalContext owns SIGINT and SIGTERM.
func TestSignalContextReleasesOnParentCancellationAndCleanup(t *testing.T) {
	for _, row := range []struct {
		name     string
		byParent bool
	}{{"parent cancellation", true}, {"cleanup", false}} {
		t.Run(row.name, func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, stop := SignalContext(parent)
			defer stop()
			if row.byParent {
				cancel()
			} else {
				stop()
			}
			if err := ctx.Err(); !errors.Is(err, context.Canceled) {
				t.Fatalf("context error = %v, want canceled", err)
			}
		})
	}
}

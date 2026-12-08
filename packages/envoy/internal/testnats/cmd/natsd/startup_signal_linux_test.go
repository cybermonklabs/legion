//go:build linux && !android

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNatsdStopsWhileJetStreamRecoveryIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		signal os.Signal
	}{
		{"TERM", syscall.SIGTERM},
		{"INT", syscall.SIGINT},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := t.TempDir()
			fifo := filepath.Join(store, "jetstream", "$G", "streams", "BLOCK", "meta.inf")
			require.NoError(t, os.MkdirAll(filepath.Dir(fifo), 0o700), "make the held recovery store")
			require.NoError(t, unix.Mkfifo(fifo, 0o600), "plant the recovery FIFO at %s", fifo)

			output := &logtest.Buffer{}
			cmd := exec.Command(natsdCopy(t))
			cmd.Env = append(os.Environ(), natsdArgsEnv+"="+strings.Join([]string{"-p", "-1", "-store_dir", store}, "\n"))
			cmd.Stdout, cmd.Stderr = output, output
			require.NoError(t, cmd.Start(), "start natsd with the held recovery store")

			var writer *os.File
			var host string
			var waitErr error
			exited := make(chan struct{})
			t.Cleanup(func() {
				// Release recovery before terminating or joining this exact child.
				if writer != nil {
					if err := writer.Close(); err != nil {
						t.Errorf("close the held recovery writer: %v", err)
					}
				}
				select {
				case <-exited:
				default:
					_ = cmd.Process.Kill()
				}
				<-exited
				if host != "" {
					if err := testport.Release(testport.ClaimDir(), host, cmd.Process.Pid); err != nil {
						t.Errorf("release natsd's claim on %s after reaping it: %v", host, err)
					}
				}
				if t.Failed() {
					t.Logf("natsd output:\n%s", output.String())
				}
			})
			// This goroutine alone owns Wait, including when a barrier fails.
			go func() {
				waitErr = cmd.Wait()
				close(exited)
			}()

			// A nonblocking writer opens only with a reader; keeping it open withholds EOF.
			testwait.Until(t, "native JetStream recovery to open BLOCK/meta.inf for reading", func() (error, bool) {
				fd, err := unix.Open(fifo, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				if errors.Is(err, unix.ENXIO) {
					select {
					case <-exited:
						t.Fatalf("natsd exited before opening the recovery FIFO (%v):\n%s", waitErr, output.String())
					default:
					}
					return err, false
				}
				require.NoError(t, err, "open the recovery FIFO writer at %s", fifo)
				writer = os.NewFile(uintptr(fd), fifo)
				return nil, true
			})
			host = natsdOwnedHost(t, cmd.Process.Pid)

			require.NoError(t, cmd.Process.Signal(row.signal), "send %s while JetStream recovery is held", row.name)
			testwait.Receive(t, fmt.Sprintf("natsd to exit on %s while JetStream recovery stays held", row.name), exited)
			require.NoError(t, waitErr, "natsd must exit 0 on %s while JetStream recovery stays held", row.name)
			_, err := os.Stat(filepath.Join(testport.ClaimDir(), host))
			require.ErrorIs(t, err, os.ErrNotExist, "natsd left its own claim on %s while recovery stayed held", host)
		})
	}
}

func natsdOwnedHost(t *testing.T, pid int) string {
	t.Helper()
	dir := testport.ClaimDir()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err, "read natsd's claims directory")
	want := strconv.Itoa(pid) + "\n"
	host := ""
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil || string(raw) != want {
			continue
		}
		require.Empty(t, host, "natsd PID %d owns claims on both %s and %s", pid, host, entry.Name())
		host = entry.Name()
	}
	require.NotEmpty(t, host, "no complete claim record names natsd PID %d", pid)
	return host
}

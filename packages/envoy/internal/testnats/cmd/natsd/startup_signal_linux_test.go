//go:build linux && !android

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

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

			child := startNatsdChild(t, "start natsd with the held recovery store", "-p", "-1", "-store_dir", store)
			cmd, output, exited := child.cmd, child.output, child.exited

			var writer *os.File
			t.Cleanup(func() {
				// Release recovery before terminating or joining this exact child.
				if writer != nil {
					if err := writer.Close(); err != nil {
						t.Errorf("close the held recovery writer: %v", err)
					}
				}
			})

			// A nonblocking writer opens only with a reader; keeping it open withholds EOF.
			testwait.Until(t, "native JetStream recovery to open BLOCK/meta.inf for reading", func() (error, bool) {
				fd, err := unix.Open(fifo, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
				if errors.Is(err, unix.ENXIO) {
					select {
					case <-exited:
						t.Fatalf("natsd exited before opening the recovery FIFO (%v):\n%s", child.waitErr, output.String())
					default:
					}
					return err, false
				}
				require.NoError(t, err, "open the recovery FIFO writer at %s", fifo)
				writer = os.NewFile(uintptr(fd), fifo)
				return nil, true
			})
			host := natsdOwnedHost(t, cmd.Process.Pid)
			child.host = host

			require.NoError(t, cmd.Process.Signal(row.signal), "send %s while JetStream recovery is held", row.name)
			testwait.Receive(t, fmt.Sprintf("natsd to exit on %s while JetStream recovery stays held", row.name), exited)
			require.NoError(t, child.waitErr, "natsd must exit 0 on %s while JetStream recovery stays held", row.name)
			_, err := os.Stat(filepath.Join(testport.ClaimDir(), host))
			require.ErrorIs(t, err, os.ErrNotExist, "natsd left its own claim on %s while recovery stayed held", host)
		})
	}
}

package envoyload

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// fineTimer sleeps its goroutine on a timerfd of its own: the kernel ends the sleep on its
// high-resolution timer, and Go's netpoller wakes the goroutine on the descriptor's readiness, so a
// sleep shorter than Go's millisecond timer ends on time and holds no thread while it lasts.
type fineTimer struct {
	fd   int
	file *os.File
}

func newFineTimer() (*fineTimer, error) {
	fd, err := unix.TimerfdCreate(unix.CLOCK_MONOTONIC, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("delay proxy: timerfd: %w", err)
	}
	return &fineTimer{fd: fd, file: os.NewFile(uintptr(fd), "timerfd")}, nil
}

// sleep returns once d, which is above 0, has passed, or at once where the timer cannot be set.
func (t *fineTimer) sleep(d time.Duration) {
	spec := unix.ItimerSpec{Value: unix.NsecToTimespec(int64(d))}
	if unix.TimerfdSettime(t.fd, 0, &spec, nil) != nil {
		return
	}
	var expirations [8]byte
	_, _ = t.file.Read(expirations[:])
}

func (t *fineTimer) close() { _ = t.file.Close() }

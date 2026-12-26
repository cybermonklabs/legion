package testopen

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"testing"
)

type Watcher struct {
	fd    int
	paths map[int32]string
	lost  error
}

func Watch(t testing.TB, paths ...string) *Watcher {
	t.Helper()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	w := &Watcher{fd: fd, paths: map[int32]string{}}
	for _, path := range paths {
		wd, err := syscall.InotifyAddWatch(fd, path, syscall.IN_OPEN|syscall.IN_MOVE_SELF)
		if err != nil {
			t.Fatalf("watch %s for opens: %v", path, err)
		}
		w.paths[int32(wd)] = path
	}
	return w
}

func (w *Watcher) Opened() (bool, error) {
	buf := make([]byte, 64*(syscall.SizeofInotifyEvent+255+1))
	opened := false
	for {
		n, err := syscall.Read(w.fd, buf)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EAGAIN):
			return opened, w.lost
		case err != nil:
			return opened, fmt.Errorf("read the inotify events: %w", err)
		case n == 0:
			return opened, w.lost
		}
		for off := 0; off+syscall.SizeofInotifyEvent <= n; {
			wd := int32(binary.NativeEndian.Uint32(buf[off:]))
			mask := binary.NativeEndian.Uint32(buf[off+4:])
			nameLen := int(binary.NativeEndian.Uint32(buf[off+12:]))
			off += syscall.SizeofInotifyEvent + nameLen
			switch {
			case mask&syscall.IN_Q_OVERFLOW != 0:
				w.lost = errors.New("the inotify queue overflowed and dropped events, so an open may have gone unseen")
			case mask&syscall.IN_MOVE_SELF != 0 && w.lost == nil:
				w.lost = fmt.Errorf("the watch of %s went with the file when it was moved, so an open of whatever stands at the path now goes unseen", w.paths[wd])
			case mask&(syscall.IN_IGNORED|syscall.IN_UNMOUNT) != 0 && w.lost == nil:
				w.lost = fmt.Errorf("the watch of %s ended: the path was removed or replaced, or its file system unmounted, so a later open of it goes unseen", w.paths[wd])
			case mask&syscall.IN_OPEN != 0 && nameLen == 0:
				opened = true
			}
		}
	}
}

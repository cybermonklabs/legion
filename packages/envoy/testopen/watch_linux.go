package testopen

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"testing"
)

// Watcher holds an inotify watch of IN_OPEN and IN_MOVE_SELF on the file each path Watch was given
// named.
type Watcher struct {
	fd    int
	paths map[int32]string
	// lost is why Opened can no longer answer for a watched path, once an event said so; every
	// later answer of Opened carries it.
	lost error
}

// Watch watches the file each of paths names for opens until t ends. Each path must exist when the
// watch begins.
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

// Opened answers whether any watched file was opened since the watch began or since Opened last
// answered true. An open of a directory entry does not count as an open of the directory itself.
// A watch follows the file each path named when it began, so an open of that file through
// another of its names counts. Its error says Opened can no longer answer for
// the path, where false would otherwise read as no open there: the file was moved (IN_MOVE_SELF),
// so the watch still sees that file's opens but no longer the path's; its last name went with
// nothing holding it open (IN_IGNORED) or its file system was unmounted (IN_UNMOUNT), so the watch
// ended; or the kernel's event queue overflowed and dropped events (IN_Q_OVERFLOW). Once it has
// said so, every later answer carries the error.
//
// A path that comes to name another file with none of those events goes unseen with no error: the
// path unlinked while another name or an open descriptor still holds the file, a parent directory
// renamed, a symlink on the path pointed elsewhere, or a mount over it. So a caller keeps a control
// that opens each watched path by name after the code under test ran, and fails where Opened does
// not answer that open.
func (w *Watcher) Opened() (bool, error) {
	// Room for many events: each is SizeofInotifyEvent bytes and a name of at most 255 bytes and its
	// NUL (NAME_MAX), which an event on a watched path itself, rather than on an entry of a watched
	// directory, does not carry.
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

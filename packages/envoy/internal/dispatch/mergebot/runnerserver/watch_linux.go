package runnerserver

import (
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// buildEventWatch follows a run's working directory, and each directory made below it, with
// inotify. Each event that can grow a build event file (a write to, or the making of, a bep.json,
// a new directory, or a lost queue of notices) sends one notice on its channel, which holds at most
// one: the reader reads every file's new bytes on each notice.
type buildEventWatch struct {
	f    *os.File
	fd   int
	mu   sync.Mutex
	dirs map[int32]string
}

// watchBuildEvents watches dir and each directory below it.
func watchBuildEvents(dir string) (io.Closer, <-chan struct{}, error) {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil, nil, err
	}
	// A non-blocking descriptor makes the file pollable, so Close ends the reader's Read.
	w := &buildEventWatch{f: os.NewFile(uintptr(fd), "inotify"), fd: fd, dirs: map[int32]string{}}
	if err := w.add(dir); err != nil {
		_ = w.f.Close()
		return nil, nil, err
	}
	grew := make(chan struct{}, 1)
	go w.read(grew)
	return w.f, grew, nil
}

const watchMask = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_MODIFY | unix.IN_CLOSE_WRITE | unix.IN_ONLYDIR

// add watches dir and each directory below it; a directory gone before its watch is no fault.
func (w *buildEventWatch) add(dir string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == dir {
				return err
			}
			return nil
		}
		if !entry.IsDir() {
			return nil
		}
		wd, err := unix.InotifyAddWatch(w.fd, path, watchMask)
		if err != nil {
			if path != dir && (errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR)) {
				return nil
			}
			return err
		}
		w.mu.Lock()
		w.dirs[int32(wd)] = path
		w.mu.Unlock()
		return nil
	})
}

// read sends a notice for each batch of events that can grow a build event file, until the watch
// is closed.
func (w *buildEventWatch) read(grew chan<- struct{}) {
	buf := make([]byte, 64<<10)
	for {
		n, err := w.f.Read(buf)
		if err != nil {
			return
		}
		notice := false
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			wd := int32(binary.NativeEndian.Uint32(buf[off:]))
			mask := binary.NativeEndian.Uint32(buf[off+4:])
			length := int(binary.NativeEndian.Uint32(buf[off+12:]))
			name := strings.TrimRight(string(buf[off+unix.SizeofInotifyEvent:off+unix.SizeofInotifyEvent+length]), "\x00")
			off += unix.SizeofInotifyEvent + length
			switch {
			case mask&unix.IN_Q_OVERFLOW != 0:
				notice = true
			case mask&unix.IN_ISDIR != 0 && mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0:
				w.mu.Lock()
				parent := w.dirs[wd]
				w.mu.Unlock()
				// A directory made before its watch may already hold a file.
				_ = w.add(filepath.Join(parent, name))
				notice = true
			case name == "bep.json":
				notice = true
			}
		}
		if notice {
			select {
			case grew <- struct{}{}:
			default:
			}
		}
	}
}

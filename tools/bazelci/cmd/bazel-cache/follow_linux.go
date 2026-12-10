//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func followNativeVerdict(ctx context.Context, control io.Reader, stdout io.Writer, requested, path, marker, command string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	labels, err := readNativeRequested(requested)
	if err != nil {
		return fmt.Errorf("requested labels: %w", err)
	}
	// Never truncate a marker. An existing empty file permits mktemp; a nonempty
	// regular file is not fresh and must not carry evidence between invocations.
	sink, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	defer sink.Close()
	info, err := sink.Stat()
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() && info.Size() != 0 {
		return fmt.Errorf("failure marker %q is not empty; use a fresh invocation-local file", marker)
	}
	f, err := openNativeFollower(ctx, path, control)
	if err != nil {
		return err
	}
	defer f.Close()
	bepInfo, err := f.file.Stat()
	if err != nil {
		return err
	}
	if os.SameFile(info, bepInfo) {
		return errors.New("failure marker and BEP must be separate files")
	}
	// One file read for each 64 KiB of BEP, where bufio's default would read 4 KiB at a time.
	return readNativeFollow(ctx, bufio.NewReaderSize(f, 64<<10), labels, command, sink, stdout, sink.Close)
}

// nativeFollower reads only one inode. Its inotify fd is nonblocking and registered
// with Go's poller by os.NewFile. Drains use RawConn.Control (never a blocking read);
// waits use os.File.Read, woken by notifications or an EOF/cancellation deadline.
// The parent-directory watch exists because a rename over the BEP name need not
// notify the replaced inode (under gVisor nothing reached a watch on it); only
// directory-entry events naming the BEP are checked. Losing either watch is an
// error even if the BEP path still names the original inode.
type nativeFollower struct {
	ctx        context.Context
	file       *os.File
	path       string
	name       string
	fileWatch  int32
	dirWatch   int32
	notify     *os.File
	readNotify func([]byte) (int, error)
	producer   *nativeProducerCompletion
	stopCancel func() bool
	cancelDone chan struct{}
	offset     int64
	buffer     [16 * 1024]byte
	// waiting is a test barrier at a genuine temporary EOF, not a clock or poll.
	waiting func(int64)
}

func openNativeFollower(ctx context.Context, path string, control io.Reader) (*nativeFollower, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := &nativeFollower{ctx: ctx, file: file, path: path, name: filepath.Base(path)}
	fail := func(err error) (*nativeFollower, error) {
		f.Close()
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() {
		return fail(fmt.Errorf("--follow requires a regular BEP file: %q", path))
	}
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return fail(fmt.Errorf("watch BEP: %w", err))
	}
	f.notify = os.NewFile(uintptr(fd), "BEP notifications")
	fileWatch, err := syscall.InotifyAddWatch(fd, path, syscall.IN_MODIFY|syscall.IN_ATTRIB|syscall.IN_MOVE_SELF|syscall.IN_DELETE_SELF)
	if err != nil {
		return fail(fmt.Errorf("watch BEP: %w", err))
	}
	f.fileWatch = int32(fileWatch)
	dirWatch, err := syscall.InotifyAddWatch(fd, filepath.Dir(path), syscall.IN_CREATE|syscall.IN_DELETE|syscall.IN_MOVED_FROM|syscall.IN_MOVED_TO|syscall.IN_MOVE_SELF|syscall.IN_DELETE_SELF|syscall.IN_ONLYDIR)
	if err != nil {
		return fail(fmt.Errorf("watch BEP directory: %w", err))
	}
	f.dirWatch = int32(dirWatch)
	// A path replacement during open/watch setup must not bind data and watches to
	// different inodes. No file data has been read yet.
	if err := f.checkFile(); err != nil {
		return fail(err)
	}
	raw, err := f.notify.SyscallConn()
	if err != nil {
		return fail(err)
	}
	f.readNotify = func(buf []byte) (n int, err error) {
		controlErr := raw.Control(func(fd uintptr) { n, err = syscall.Read(int(fd), buf) })
		if controlErr != nil {
			return 0, controlErr
		}
		return n, err
	}
	// Verify pollable deadlines during startup, rather than hang if unavailable.
	if err := f.notify.SetReadDeadline(time.Time{}); err != nil {
		return fail(fmt.Errorf("watch BEP deadlines: %w", err))
	}
	wake := func() { _ = f.notify.SetReadDeadline(time.Unix(1, 0)) }
	f.producer, err = watchNativeProducer(control, wake)
	if err != nil {
		return fail(err)
	}
	f.cancelDone = make(chan struct{})
	f.stopCancel = context.AfterFunc(ctx, func() {
		defer close(f.cancelDone)
		wake()
	})
	return f, nil
}

func (f *nativeFollower) Close() error {
	if f.stopCancel != nil && !f.stopCancel() {
		<-f.cancelDone
	}
	if f.producer != nil {
		f.producer.Close()
	}
	if f.notify != nil {
		f.notify.Close()
	}
	if f.file != nil {
		return f.file.Close()
	}
	return nil
}

func (f *nativeFollower) checkFile() error {
	info, err := f.file.Stat()
	if err != nil {
		return err
	}
	if info.Sys().(*syscall.Stat_t).Nlink == 0 {
		return errors.New("BEP file was unlinked")
	}
	if info.Size() < f.offset {
		return fmt.Errorf("BEP file shrank below read offset %d (size %d)", f.offset, info.Size())
	}
	current, err := os.Stat(f.path)
	if err != nil {
		return fmt.Errorf("BEP path no longer names the followed file: %w", err)
	}
	if !os.SameFile(info, current) {
		return errors.New("BEP path was replaced with another inode")
	}
	return nil
}

func (f *nativeFollower) notifications(data []byte) error {
	for len(data) >= syscall.SizeofInotifyEvent {
		wd := int32(binary.NativeEndian.Uint32(data[0:4]))
		mask := binary.NativeEndian.Uint32(data[4:8])
		size := syscall.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(data[12:16]))
		if size < syscall.SizeofInotifyEvent || size > len(data) {
			return errors.New("incomplete BEP notification")
		}
		switch {
		case mask&syscall.IN_Q_OVERFLOW != 0:
			return errors.New("BEP notification queue overflow")
		case wd == f.dirWatch:
			if mask&(syscall.IN_MOVE_SELF|syscall.IN_DELETE_SELF|syscall.IN_IGNORED|syscall.IN_UNMOUNT) != 0 {
				return errors.New("BEP directory moved, deleted, or lost its watch")
			}
			name := data[syscall.SizeofInotifyEvent:size]
			if i := bytes.IndexByte(name, 0); i >= 0 {
				name = name[:i]
			}
			if string(name) == f.name {
				if err := f.checkFile(); err != nil {
					return err
				}
			}
		case mask&(syscall.IN_MOVE_SELF|syscall.IN_DELETE_SELF|syscall.IN_IGNORED|syscall.IN_UNMOUNT) != 0:
			return errors.New("BEP file moved, deleted, or lost its watch")
		case mask&(syscall.IN_MODIFY|syscall.IN_ATTRIB) != 0:
			if err := f.checkFile(); err != nil {
				return err
			}
		}
		data = data[size:]
	}
	if len(data) != 0 {
		return errors.New("incomplete BEP notification header")
	}
	return nil
}

func (f *nativeFollower) drainNotifications() error {
	for {
		if err := f.ctx.Err(); err != nil {
			return err
		}
		n, err := f.readNotify(f.buffer[:])
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if errors.Is(err, syscall.EAGAIN) {
			return nil
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return errors.New("BEP notification stream closed")
		}
		if err := f.notifications(f.buffer[:n]); err != nil {
			return err
		}
	}
}

func (f *nativeFollower) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if err := f.ctx.Err(); err != nil {
			return 0, err
		}
		// Sample completion BEFORE reading. Completion arriving during a temporary
		// EOF requires another read, so its concurrently appended final chunk is kept.
		complete := false
		select {
		case <-f.producer.done:
			if f.producer.err != nil {
				return 0, f.producer.err
			}
			complete = true
		default:
		}
		if err := f.drainNotifications(); err != nil {
			return 0, err
		}
		if err := f.checkFile(); err != nil {
			return 0, err
		}
		if err := f.ctx.Err(); err != nil {
			return 0, err
		}
		n, err := f.file.Read(p)
		f.offset += int64(n)
		if n != 0 && !complete && errors.Is(err, io.EOF) {
			err = nil // only explicit producer completion can expose EOF
		}
		if n != 0 || !errors.Is(err, io.EOF) || complete {
			return n, err
		}
		if f.waiting != nil {
			f.waiting(f.offset)
		}
		// An append between the EOF read and this wait remains queued in inotify.
		n, err = f.notify.Read(f.buffer[:])
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				continue // stdin EOF or cancellation; recheck both before reading.
			}
			if errors.Is(err, io.EOF) {
				return 0, errors.New("BEP notification stream closed")
			}
			return 0, err
		}
		if err := f.notifications(f.buffer[:n]); err != nil {
			return 0, err
		}
	}
}

// The control fd has a separate, interruptible readiness wait. Duplicating it never
// changes the caller's blocking mode or closes shared process stdin. A private pipe's
// HUP stops epoll_wait and Close joins the goroutine, even when stdin remains open.
type nativeProducerCompletion struct {
	done     chan struct{}
	joined   chan struct{}
	stopping chan struct{}
	stop     *os.File
	err      error // published by closing done
}

func watchNativeProducer(input io.Reader, wake func()) (*nativeProducerCompletion, error) {
	file, ok := input.(*os.File)
	if !ok {
		return nil, errors.New("--follow requires file-backed control stdin (a pipe, terminal, or file)")
	}
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	fd := -1
	var dupErr error
	if err := raw.Control(func(original uintptr) {
		dup, _, errno := syscall.Syscall(syscall.SYS_FCNTL, original, syscall.F_DUPFD_CLOEXEC, 0)
		if errno != 0 {
			dupErr = errno
		} else {
			fd = int(dup)
		}
	}); err != nil {
		return nil, err
	}
	if dupErr != nil {
		return nil, dupErr
	}
	epfd, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	stopRead, stopWrite, err := os.Pipe()
	if err != nil {
		syscall.Close(epfd)
		syscall.Close(fd)
		return nil, err
	}
	cleanup := func() {
		stopRead.Close()
		syscall.Close(epfd)
		syscall.Close(fd)
	}
	fail := func(err error) (*nativeProducerCompletion, error) {
		cleanup()
		stopWrite.Close()
		return nil, err
	}
	stopFD := int(stopRead.Fd())
	err = syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, stopFD, &syscall.EpollEvent{Events: syscall.EPOLLIN | syscall.EPOLLHUP | syscall.EPOLLERR, Fd: int32(stopFD)})
	if err != nil {
		return fail(err)
	}
	err = syscall.EpollCtl(epfd, syscall.EPOLL_CTL_ADD, fd, &syscall.EpollEvent{Events: syscall.EPOLLIN | syscall.EPOLLHUP | syscall.EPOLLERR, Fd: int32(fd)})
	// Regular files and always-ready devices such as /dev/null cannot join epoll.
	// Their reads do not wait for a producer; EOF can be consumed directly.
	direct := errors.Is(err, syscall.EPERM)
	if err != nil && !direct {
		return fail(err)
	}
	if direct {
		info, statErr := file.Stat()
		null, nullErr := os.Stat("/dev/null")
		if statErr != nil || (!info.Mode().IsRegular() && (nullErr != nil || !os.SameFile(info, null))) {
			return fail(errors.New("--follow control stdin must support readiness notifications, be a regular file, or be /dev/null"))
		}
	}
	c := &nativeProducerCompletion{
		done: make(chan struct{}), joined: make(chan struct{}),
		stopping: make(chan struct{}), stop: stopWrite,
	}
	go func() {
		defer close(c.joined)
		defer cleanup()
		defer func() {
			close(c.done)
			wake()
		}()
		var events [2]syscall.EpollEvent
		var buf [4096]byte
		for {
			select {
			case <-c.stopping:
				return
			default:
			}
			if !direct {
				n, err := syscall.EpollWait(epfd, events[:], -1)
				if errors.Is(err, syscall.EINTR) {
					continue
				}
				if err != nil {
					c.err = fmt.Errorf("control stdin wait: %w", err)
					return
				}
				for _, event := range events[:n] {
					if int(event.Fd) == stopFD {
						return
					}
				}
			}
			n, err := syscall.Read(fd, buf[:])
			if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
				continue
			}
			if err != nil {
				c.err = fmt.Errorf("control stdin: %w", err)
				return
			}
			if n == 0 {
				return
			}
		}
	}()
	return c, nil
}

func (c *nativeProducerCompletion) Close() {
	close(c.stopping)
	c.stop.Close()
	<-c.joined
}

//go:build unix

package tlstimeout

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func (r *Recorder) RecordContext(ctx context.Context, host string, event Event) {
	r.recordContext(ctx, host, event, context.WithTimeout)
}

func (r *Recorder) recordContext(ctx context.Context, host string, event Event, withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)) {
	defer func() { _ = recover() }()
	if r == nil || r.Stderr == nil || !clientWord(r.Client) {
		return
	}
	at := r.now()
	if !r.claim(at) {
		return
	}
	seen := observed{self: selfCPU(), cgroup: readCgroup(r.cgroupRoot()), bound: r.bound(), at: at}
	if r.ChildCPU != nil {
		user, sys, ok := r.ChildCPU()
		seen.child = &cpuFigures{user: user, sys: sys, ok: ok}
	}
	if plainHost(host) {
		started := time.Now()
		var wg sync.WaitGroup
		wg.Go(func() {
			ctx, cancel := withTimeout(ctx, seen.bound)
			defer cancel()
			seen.goProbe = probeGo(ctx, host, started)
		})
		if r.Start != nil {
			wg.Go(func() {
				ctx, cancel := withTimeout(ctx, seen.bound+curlMargin)
				defer cancel()
				seen.curl = probeCurl(ctx, r.Start, r.curl(), host, seen.bound)
			})
		}
		wg.Wait()
	} else {
		seen.goProbe.said = "the host is no plain host, so nothing probed it"
	}
	_, _ = io.WriteString(r.Stderr, recordLine(r.Client, printedHost(host), event, seen))
}

func (r *Recorder) claim(now time.Time) bool {
	dir := r.stampDir()
	uid := os.Getuid()
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !ownedBy(info, uid) {
		return false
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return false
		}
	}
	path := filepath.Join(dir, r.Client)
	stamp, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	made := err == nil
	if errors.Is(err, fs.ErrExist) {
		stamp, err = os.OpenFile(path, os.O_RDWR|unix.O_NOFOLLOW, 0)
	}
	if err != nil {
		return false
	}
	defer stamp.Close()
	opened, err := stamp.Stat()
	if err != nil || !opened.Mode().IsRegular() || !ownedBy(opened, uid) {
		return false
	}
	if found, err := os.Lstat(path); err != nil || !found.Mode().IsRegular() || !os.SameFile(opened, found) {
		return false
	}
	if err := stamp.Chmod(0o600); err != nil {
		return false
	}
	fd := int(stamp.Fd())
	if !made {
		if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return false
		}
		defer func() { _ = unix.Flock(fd, unix.LOCK_UN) }()
		held, err := stamp.Stat()
		if err != nil {
			return false
		}
		if since := now.Sub(held.ModTime()); since < defaultEvery && since > -defaultEvery {
			return false
		}
	}
	stampAt := unix.NsecToTimeval(now.UnixNano())
	return unix.Futimes(fd, []unix.Timeval{stampAt, stampAt}) == nil
}

func ownedBy(info fs.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}

func selfCPU() cpuFigures {
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &usage); err != nil {
		return cpuFigures{}
	}
	return cpuFigures{user: time.Duration(usage.Utime.Nano()), sys: time.Duration(usage.Stime.Nano()), ok: true}
}

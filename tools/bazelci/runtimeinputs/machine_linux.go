//go:build linux

package runtimeinputs

import (
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// machine returns the kernel's machine name: what uname -m prints and Python's
// platform.machine() returns, such as x86_64 or aarch64.
func machine() (string, error) {
	var name syscall.Utsname
	if err := syscall.Uname(&name); err != nil {
		return "", err
	}
	value := make([]byte, 0, len(name.Machine))
	for _, c := range name.Machine {
		if c == 0 {
			break
		}
		value = append(value, byte(c))
	}
	return string(value), nil
}

// bootTime returns when the kernel booted, to the second, as /proc/stat's btime line gives it.
func bootTime() (time.Time, error) {
	stat, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	for line := range strings.SplitSeq(string(stat), "\n") {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			seconds, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				return time.Time{}, err
			}
			return time.Unix(seconds, 0), nil
		}
	}
	return time.Time{}, nil
}

// changeTime returns when a file's inode last changed: its bytes, its links or its mode. Only the
// kernel sets it, to its own clock.
func changeTime(info fs.FileInfo) time.Time {
	stat := info.Sys().(*syscall.Stat_t)
	return time.Unix(stat.Ctim.Unix())
}

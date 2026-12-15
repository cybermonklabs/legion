//go:build !linux

package runtimeinputs

import (
	"io/fs"
	"time"
)

// machine reads the system's machine name where the Linux uname syscall is not available.
func machine() (string, error) {
	return output("uname", "-m")
}

// bootTime is not known off Linux, so no file counts as the image's and every file is read.
func bootTime() (time.Time, error) {
	return time.Time{}, nil
}

// changeTime is unused off Linux, where bootTime is zero.
func changeTime(info fs.FileInfo) time.Time {
	return info.ModTime()
}

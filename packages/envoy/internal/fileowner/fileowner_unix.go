//go:build unix

package fileowner

import (
	"os"
	"syscall"
)

func Of(info os.FileInfo) (uid int, ok bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

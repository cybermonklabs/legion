//go:build intake_harness && unix

package harness

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Adopt orphaned broker children so cleanup can wait for the exact child PID,
// even when an interrupted shell did not run its EXIT trap.
func enableChildReaping() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

func reapChild(pid int) { _, _ = syscall.Wait4(pid, nil, syscall.WNOHANG, nil) }

func readProcess(pid int) (processRow, bool) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return processRow{}, false
	}
	end := bytes.LastIndexByte(data, ')')
	start := bytes.IndexByte(data, '(')
	if start < 0 || end < start {
		return processRow{}, false
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		return processRow{}, false
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return processRow{}, false
	}
	return processRow{parent: parent, started: fields[19], state: fields[0], command: string(data[start+1 : end])}, true
}

func processTable() (map[int]processRow, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	rows := make(map[int]processRow)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if row, ok := readProcess(pid); ok {
			rows[pid] = row
		}
	}
	return rows, nil
}

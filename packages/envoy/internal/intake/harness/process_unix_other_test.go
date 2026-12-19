//go:build intake_harness && unix && !linux

package harness

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// These Unix kernels leave orphan adoption to init. The shell normally waits
// for its children; Wait4 also reaps any child still parented to this process.
func enableChildReaping() error { return nil }
func reapChild(pid int)         { _, _ = syscall.Wait4(pid, nil, syscall.WNOHANG, nil) }

func processTable() (map[int]processRow, error) {
	data, err := exec.Command("ps", "-axo", "pid=,ppid=,stat=,lstart=,comm=").Output()
	if err != nil {
		return nil, err
	}
	rows := map[int]processRow{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 9 {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		rows[pid] = processRow{parent: parent, state: fields[2], started: strings.Join(fields[3:8], " "), command: strings.Join(fields[8:], " ")}
	}
	return rows, nil
}

func readProcess(pid int) (processRow, bool) {
	rows, err := processTable()
	row, ok := rows[pid]
	return row, err == nil && ok
}

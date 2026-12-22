//go:build linux

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// userHz is the unit of the times /proc/<pid>/stat holds: USER_HZ, which is 100 on every Linux
// ABI (proc(5)).
const userHz = 100

// cpuSpent is the CPU time used so far by the Postgres server whose postmaster is postmaster and
// by this process. The server's is the postmaster's own time, the time of the children it has
// reaped (cutime, cstime, which a backend's time joins when it exits), and the time of each child
// still running. A child reaped while one reading walks the processes is missed or counted twice
// in that reading: one backend's time, which the bound's margin covers.
func cpuSpent(postmaster int) (time.Duration, error) {
	own, err := statFields(postmaster)
	if err != nil {
		return 0, fmt.Errorf("read the server's postmaster %d: %w", postmaster, err)
	}
	ticks, err := sumFields(own, 14, 15, 16, 17)
	if err != nil {
		return 0, fmt.Errorf("read the server's postmaster %d: %w", postmaster, err)
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, fmt.Errorf("list the processes: %w", err)
	}
	parent := strconv.Itoa(postmaster)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == postmaster {
			continue
		}
		fields, err := statFields(pid)
		if errors.Is(err, fs.ErrNotExist) {
			continue // it exited, and its time is in the postmaster's cutime and cstime
		}
		if err != nil {
			return 0, fmt.Errorf("read process %d: %w", pid, err)
		}
		if field(fields, 4) != parent {
			continue
		}
		child, err := sumFields(fields, 14, 15)
		if err != nil {
			return 0, fmt.Errorf("read the server's process %d: %w", pid, err)
		}
		ticks += child
	}
	var self syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &self); err != nil {
		return 0, fmt.Errorf("read this process's CPU time: %w", err)
	}
	spent := time.Duration(ticks) * time.Second / userHz
	spent += time.Duration(self.Utime.Nano()) + time.Duration(self.Stime.Nano())
	return spent, nil
}

// parentOf is the parent process of pid: a backend's is its server's postmaster.
func parentOf(pid int) (int, error) {
	fields, err := statFields(pid)
	if err != nil {
		return 0, fmt.Errorf("read the server's backend process %d: %w", pid, err)
	}
	parent, err := strconv.Atoi(field(fields, 4))
	if err != nil {
		return 0, fmt.Errorf("read the parent of the server's backend process %d: %w", pid, err)
	}
	return parent, nil
}

// statFields are the fields of /proc/<pid>/stat after the command name, which may itself hold
// spaces and parentheses, so they start after its last `)`: the first is field 3, the state.
func statFields(pid int) ([]string, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil, err
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return nil, fmt.Errorf("/proc/%d/stat holds no command name", pid)
	}
	return strings.Fields(string(data[end+1:])), nil
}

// field is field number n of proc(5)'s /proc/<pid>/stat, "" where fields holds none.
func field(fields []string, n int) string {
	if n-3 < 0 || n-3 >= len(fields) {
		return ""
	}
	return fields[n-3]
}

// sumFields is the sum of the numeric fields numbered numbers.
func sumFields(fields []string, numbers ...int) (int64, error) {
	var sum int64
	for _, n := range numbers {
		value, err := strconv.ParseInt(field(fields, n), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("field %d of its stat is no number: %w", n, err)
		}
		sum += value
	}
	return sum, nil
}

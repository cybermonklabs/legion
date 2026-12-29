// Package procchildren finds the children of a process in /proc.
package procchildren

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Of returns the pids of the processes whose parent is pid.
// It reads the lists in /proc/<pid>/task/<tid>/children where the kernel keeps them (CONFIG_PROC_CHILDREN),
// and the PPid line of each /proc/<n>/status where it does not.
func Of(pid int) ([]int, error) {
	return Read(pid, os.ReadFile, Names)
}

// Read is Of over the caller's reads of /proc: readFile returns a file's bytes, and readDirNames the names in a directory.
func Read(pid int, readFile func(path string) ([]byte, error), readDirNames func(dir string) ([]string, error)) ([]int, error) {
	threads, err := readDirNames(fmt.Sprintf("/proc/%d/task", pid))
	if err != nil {
		return nil, err
	}
	var children []int
	listed := false
	for _, thread := range threads {
		list, err := readFile(fmt.Sprintf("/proc/%d/task/%s/children", pid, thread))
		if ended(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		listed = true
		for _, word := range strings.Fields(string(list)) {
			child, err := strconv.Atoi(word)
			if err != nil || child <= 0 {
				return nil, fmt.Errorf("the children of process %d hold %q, which is no pid", pid, word)
			}
			children = append(children, child)
		}
	}
	if listed {
		return children, nil
	}
	return byParent(pid, readFile, readDirNames)
}

// Names returns the names in the directory dir.
func Names(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names, nil
}

func byParent(pid int, readFile func(path string) ([]byte, error), readDirNames func(dir string) ([]string, error)) ([]int, error) {
	names, err := readDirNames("/proc")
	if err != nil {
		return nil, err
	}
	var children []int
	seen := make(map[int]bool, len(names))
	for _, name := range names {
		process, err := strconv.Atoi(name)
		if err != nil || seen[process] {
			continue
		}
		seen[process] = true
		status, err := readFile(fmt.Sprintf("/proc/%d/status", process))
		if ended(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		parent, err := parentOf(string(status))
		if err != nil {
			return nil, fmt.Errorf("process %d: %w", process, err)
		}
		if parent == pid {
			children = append(children, process)
		}
	}
	return children, nil
}

func ended(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func parentOf(status string) (int, error) {
	for line := range strings.SplitSeq(status, "\n") {
		rest, ok := strings.CutPrefix(line, "PPid:")
		if !ok {
			continue
		}
		parent, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return 0, fmt.Errorf("the PPid line of /proc/<pid>/status holds %q, which is no pid", strings.TrimSpace(rest))
		}
		return parent, nil
	}
	return 0, errors.New("/proc/<pid>/status holds no PPid line")
}

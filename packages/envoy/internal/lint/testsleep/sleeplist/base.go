package main

import (
	"bufio"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

// baseSleeps answers each of files, paths of commit, with the count of real-clock sleeps it holds
// there, reading them from the git repository at root in one git cat-file --batch.
func baseSleeps(root, commit string, files []string) (map[string]int, error) {
	counts := map[string]int{}
	if len(files) == 0 {
		return counts, nil
	}
	var names strings.Builder
	for _, file := range files {
		fmt.Fprintf(&names, "%s:%s\n", commit, file)
	}
	cmd := exec.Command("git", "-C", root, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(names.String())
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("git cat-file of %s: %w", commit, err)
	}
	read := bufio.NewReader(out)
	for _, file := range files {
		header, err := read.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file of %s:%s: %w", commit, file, err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("%s holds no file %s (git cat-file: %s)", commit, file, strings.TrimSpace(header))
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("git cat-file of %s:%s: %w", commit, file, err)
		}
		content := make([]byte, size+1)
		if _, err := io.ReadFull(read, content); err != nil {
			return nil, fmt.Errorf("git cat-file of %s:%s: %w", commit, file, err)
		}
		found, err := testsleep.SleepsIn(file, content[:size])
		if err != nil {
			return nil, fmt.Errorf("%s at %s: %w", file, commit, err)
		}
		counts[file] = len(found)
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("git cat-file of %s: %w", commit, err)
	}
	return counts, nil
}

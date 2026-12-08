package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// processRow brackets exec.Start/Wait, not ShellCheck's internal parser. Linux
// wait4 reports the child's peak resident set in KiB, not the wrapper's heap.
type processRow struct {
	Argv       []string `json:"argv"`
	Path       string   `json:"path,omitempty"`
	PID        int      `json:"pid,omitempty"`
	StartNS    int64    `json:"start_unix_ns"`
	EndNS      int64    `json:"end_unix_ns,omitempty"`
	ElapsedNS  int64    `json:"elapsed_ns,omitempty"`
	UserNS     int64    `json:"user_cpu_ns,omitempty"`
	SystemNS   int64    `json:"system_cpu_ns,omitempty"`
	PeakRSSKiB int64    `json:"peak_rss_kib,omitempty"`
	Exit       *int     `json:"exit,omitempty"`
	Signal     string   `json:"signal,omitempty"`
	Error      string   `json:"error,omitempty"`
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func finishRow(row *processRow, cmd *exec.Cmd, begin time.Time, err error) int {
	row.EndNS = time.Now().UnixNano()
	row.ElapsedNS = time.Since(begin).Nanoseconds()
	status := 0
	if err != nil {
		row.Error = err.Error()
		status = 127
	}
	if state := cmd.ProcessState; state != nil {
		status = state.ExitCode()
		row.UserNS = state.UserTime().Nanoseconds()
		row.SystemNS = state.SystemTime().Nanoseconds()
		usage := state.SysUsage().(*syscall.Rusage)
		row.PeakRSSKiB = usage.Maxrss
		if wait := state.Sys().(syscall.WaitStatus); wait.Signaled() {
			row.Signal = wait.Signal().String()
			status = 128 + int(wait.Signal())
		}
	}
	row.Exit = &status
	return status
}

// wrap records a start before launch and an independent end after wait. A killed
// wrapper therefore leaves a censored start, rather than a fabricated zero row.
func wrap(args []string, stdout, stderr io.Writer) int {
	native, rows := os.Getenv("SHELL_PROFILE_NATIVE"), os.Getenv("SHELL_PROFILE_ROWS")
	if native == "" || rows == "" {
		fmt.Fprintln(stderr, "shell-profile: wrapper needs SHELL_PROFILE_NATIVE and SHELL_PROFILE_ROWS")
		return 125
	}
	f, err := os.CreateTemp(rows, "call-*")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 125
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		fmt.Fprintln(stderr, err)
		return 125
	}
	if err := os.Remove(name); err != nil {
		fmt.Fprintln(stderr, err)
		return 125
	}
	row := processRow{Argv: append([]string{native}, args...)}
	// --version is retained as a control call, never counted as a file.
	if len(args) >= 2 && args[len(args)-2] == "--" {
		row.Path = args[len(args)-1]
	}
	begin := time.Now()
	row.StartNS = begin.UnixNano()
	if err := writeJSON(name+".start.json", row); err != nil {
		fmt.Fprintln(stderr, err)
		return 125
	}
	cmd := exec.Command(native, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	err = cmd.Start()
	if err == nil {
		row.PID = cmd.Process.Pid
		err = cmd.Wait()
	}
	status := finishRow(&row, cmd, begin, err)
	if err := writeJSON(name+".end.json", row); err != nil {
		// The child's status remains the wrapper's status. The missing end and
		// this diagnostic independently make the recording incomplete.
		fmt.Fprintln(stderr, "shell-profile: recording child result:", err)
	}
	return status
}

func output(args ...string) ([]byte, error) {
	cmd := exec.Command(args[0], args[1:]...)
	data, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("%q: %w: %s", args, err, exit.Stderr)
		}
		return nil, fmt.Errorf("%q: %w", args, err)
	}
	return data, nil
}

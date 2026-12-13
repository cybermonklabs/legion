package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type measurement struct {
	cwd            string
	env            []string
	digests        map[string]string
	buffer         []byte
	zshShare       string
	localeArchive  string
	procSys        string
	dockerInfoJSON []byte
}

func newMeasurement() (*measurement, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	return &measurement{
		cwd: cwd, env: os.Environ(), digests: make(map[string]string),
		zshShare:      "/usr/share/zsh",
		localeArchive: "/usr/lib/locale/locale-archive",
		procSys:       "/proc/sys",
	}, nil
}

func (m *measurement) getenv(name string) string {
	for i := len(m.env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(m.env[i], name+"="); ok {
			return value
		}
	}
	return ""
}

// absolute resolves relative entries against the original working directory,
// once, as hostTool does. The selected path is retained until reading its bytes.
func (m *measurement) absolute(path string) string {
	if !filepath.IsAbs(path) {
		return filepath.Join(m.cwd, path)
	}
	return filepath.Clean(path)
}

func executableFile(path string) bool {
	if err := syscall.Access(path, 1); err != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// resolve matches packages/test-fixtures/src/host-tools.ts, including calling
// the actual binary a mise shim points to, rather than a different mise on PATH.
func (m *measurement) resolve(ctx context.Context, name string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		return m.programAt(ctx, m.absolute(name), filepath.Base(name))
	}
	for _, dir := range filepath.SplitList(m.getenv("PATH")) {
		if dir == "" {
			continue
		}
		program, err := m.programAt(ctx, m.absolute(filepath.Join(dir, name)), name)
		if err != nil || program != "" {
			return program, err
		}
	}
	return "", nil
}

func (m *measurement) programAt(ctx context.Context, candidate, name string) (string, error) {
	if !executableFile(candidate) {
		return "", nil
	}
	target, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", err
	}
	if filepath.Base(target) != "mise" {
		return candidate, nil
	}
	output, err := m.run(ctx, target, "which", name)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil || len(bytes.TrimSpace(output)) == 0 {
		return "", nil
	}
	answer := m.absolute(strings.TrimSpace(string(output)))
	if !executableFile(answer) {
		return "", nil
	}
	return answer, nil
}

func (m *measurement) run(ctx context.Context, program string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = m.cwd, m.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		// Daemon stderr and configuration may contain private addresses or tokens.
		return nil, fmt.Errorf("%s failed: %w", filepath.Base(program), err)
	}
	return output, nil
}

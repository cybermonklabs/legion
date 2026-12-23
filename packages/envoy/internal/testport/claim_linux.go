//go:build linux && !android

package testport

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

const claimDraws = 64

// ClaimFrom is Claim with each address drawn from draw rather than LoopbackIP, so a test can
// choose the address a claim meets: one a live process holds, or one that is not up.
func ClaimFrom(dir string, owner int, draw func() net.IP) (string, error) {
	if err := ownClaimDir(dir); err != nil {
		return "", err
	}
	sweep(dir)
	held := ""
	for range claimDraws {
		host := draw().String()
		listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			return "", fmt.Errorf("loopback address %s is not up: %w", host, err)
		}
		listener.Close()
		claimed, err := claim(filepath.Join(dir, host), owner)
		if err != nil {
			return "", err
		}
		if claimed {
			return host, nil
		}
		held = host
	}
	return "", fmt.Errorf("no loopback address claimed in %d draws: a live process held each one drawn, the last %s", claimDraws, held)
}

func ownClaimDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the loopback claims directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("read the loopback claims directory: %w", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm() != 0o700 {
		owner := "an unknown user"
		if ok {
			owner = "uid " + strconv.FormatUint(uint64(stat.Uid), 10)
		}
		return fmt.Errorf("the loopback claims directory %s is %s with mode %04o, owned by %s; a claim needs a directory of uid %d with mode 0700: remove %s",
			dir, kindOf(info), uint32(info.Mode().Perm()), owner, os.Getuid(), dir)
	}
	return nil
}

func kindOf(info fs.FileInfo) string {
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return "a symbolic link"
	case info.IsDir():
		return "a directory"
	default:
		return "a file"
	}
}

func lockClaimDir(dir string) (*os.File, error) {
	directory, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open the loopback claims directory for locking: %w", err)
	}
	for {
		err := syscall.Flock(int(directory.Fd()), syscall.LOCK_EX)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			directory.Close()
			return nil, fmt.Errorf("lock the loopback claims directory: %w", err)
		}
		return directory, nil
	}
}

func sweep(dir string) {
	directory, err := lockClaimDir(dir)
	if err != nil {
		return
	}
	defer directory.Close()

	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.Type().IsRegular() && !holderRuns(path) {
			_ = os.Remove(path)
		}
	}
}

func claim(path string, owner int) (bool, error) {
	directory, err := lockClaimDir(filepath.Dir(path))
	if err != nil {
		return false, err
	}
	defer directory.Close()

	for {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, err = file.WriteString(strconv.Itoa(owner) + "\n")
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				writeErr := fmt.Errorf("write the claim %s: %w", path, err)
				if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
					return false, errors.Join(writeErr, fmt.Errorf("remove the incomplete claim %s: %w", path, removeErr))
				}
				return false, writeErr
			}
			return true, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return false, fmt.Errorf("claim %s: %w", path, err)
		}
		if holderRuns(path) {
			return false, nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("remove the stale claim %s: %w", path, err)
		}
	}
}

func readClaimPID(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	if len(raw) < 2 || raw[len(raw)-1] != '\n' || raw[0] < '1' || raw[0] > '9' {
		return 0, nil
	}
	var pid int64
	for _, digit := range raw[:len(raw)-1] {
		if digit < '0' || digit > '9' {
			return 0, nil
		}
		pid = pid*10 + int64(digit-'0')
		if pid > 1<<31-1 {
			return 0, nil
		}
	}
	return int(pid), nil
}

func holderRuns(path string) bool {
	pid, err := readClaimPID(path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	if pid == 0 {
		return false
	}
	err = syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Release removes owner's claim on host, and leaves a claim another process holds.
func Release(dir, host string, owner int) error {
	directory, err := lockClaimDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer directory.Close()

	path := filepath.Join(dir, host)
	pid, err := readClaimPID(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if pid == 0 || pid != owner {
		return nil
	}
	return os.Remove(path)
}

//go:build unix

package testport

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// claimDraws is how many addresses Claim draws before it gives up: an address a live process
// holds is drawn again, and with 16,516,096 to draw from, this many held in a row means the draw
// is broken (one that gives the same address every time), not that the machine is full.
const claimDraws = 64

// ClaimFrom is Claim with each address drawn from draw rather than LoopbackIP, so a test can
// choose the address a claim meets: one a live process holds, or one that is not up.
func ClaimFrom(dir string, owner int, draw func() net.IP) (string, error) {
	if runtime.GOOS != "linux" {
		return "127.0.0.1", nil
	}
	if err := ownClaimDir(dir); err != nil {
		return "", err
	}
	unlock, err := lockClaims(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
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

// claimLockName is a persistent control file, not an address. Never unlink it: a new inode
// would let two processes hold different locks on the same registry.
const claimLockName = ".lock"

// claimStep, where set by a process-barrier test, observes a blocked lock attempt, a stale
// claim checked before unlink, a claim created before PID publication, or an owner checked
// before release. All but "lock-wait" run under the registry's exclusive lock.
var claimStep func(step, path string)

func atClaimStep(step, path string) {
	if claimStep != nil {
		claimStep(step, path)
	}
}

// ownClaimDir makes dir, a directory only this user may enter, when it is missing, and refuses it
// unless it is one: a directory, not a link to one, owned by this user, with mode 0700. ClaimDir
// is a fixed path in the shared /tmp, so another user can make it first: with mode 0755 to refuse
// every claim, or 0777 to remove claims or plant them.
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

// kindOf names what a file is, for ownClaimDir's refusal.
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

// sweep removes every claim in dir whose process no longer runs, under the registry lock.
// An entry it cannot read or remove is left for a later sweep or direct allocation.
func sweep(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.Name() != claimLockName && entry.Type().IsRegular() && !holderRuns(path) {
			atClaimStep("sweep-stale", path)
			_ = os.Remove(path)
		}
	}
}

// claim creates path holding owner's id, under the registry lock, and reports whether it now
// holds it: false when a live process holds it. A dead or interrupted claim is removed and taken.
func claim(path string, owner int) (bool, error) {
	for {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			atClaimStep("publish", path)
			_, err = file.WriteString(strconv.Itoa(owner) + "\n")
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				_ = os.Remove(path)
				return false, fmt.Errorf("write the claim %s: %w", path, err)
			}
			return true, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return false, fmt.Errorf("claim %s: %w", path, err)
		}
		if holderRuns(path) {
			return false, nil
		}
		atClaimStep("claim-stale", path)
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("remove the stale claim %s: %w", path, err)
		}
	}
}

// holderRuns reports whether a complete claim names a running process. Its caller holds the
// registry lock, so an empty or partly written file belongs to an interrupted publisher.
func holderRuns(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	if !strings.HasSuffix(string(raw), "\n") {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return false
	}
	// Signal 0 checks the process without signalling it: no error, or EPERM for another user's
	// process, means it runs.
	err = syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Release removes owner's claim on host, and leaves a claim another process holds.
func Release(dir, host string, owner int) error {
	unlock, err := lockClaims(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(dir, host)
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(raw)) != strconv.Itoa(owner) {
		return nil
	}
	atClaimStep("release", path)
	return os.Remove(path)
}

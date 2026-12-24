package testtmp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func maxSocketPath(goos string) int {
	if goos == "linux" {
		return 107
	}
	return 103
}

var MaxSocketPath = maxSocketPath(runtime.GOOS)

const prefix = "lg"

const fallbackBase = "/tmp"

func Dir(t testing.TB, longest string) string {
	t.Helper()
	placed, err := Place(longest)
	if placed.Fallback != "" {
		t.Log(placed.Fallback)
	}
	if err != nil {
		t.Fatal(err)
	}
	dir := placed.Dir
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func Socket(t testing.TB, name string) string {
	t.Helper()
	return filepath.Join(Dir(t, name), name)
}

type Placement struct {
	Dir      string
	Fallback string
}

func Place(longest string) (Placement, error) {
	return place(os.TempDir(), fallbackBase, longest)
}

func place(first, fallback, longest string) (Placement, error) {
	dir, size, err := attempt(first, longest)
	if err == nil && size <= MaxSocketPath {
		return Placement{Dir: dir}, nil
	}
	var placed Placement
	if err == nil {
		if removeErr := reject(dir, longest); removeErr != nil {
			return Placement{}, removeErr
		}
		placed.Fallback = fmt.Sprintf("testtmp: %q under %s is %d bytes, past the %d a unix socket path holds; falling back to %s",
			longest, first, size, MaxSocketPath, fallback)
	} else {
		placed.Fallback = fmt.Sprintf("testtmp: %s holds no directory of this test's own (%v); falling back to %s",
			first, err, fallback)
	}
	fallbackDir, fallbackSize, fallbackErr := attempt(fallback, longest)
	if fallbackErr == nil && fallbackSize <= MaxSocketPath {
		placed.Dir = fallbackDir
		return placed, nil
	}
	failure := fmt.Errorf("testtmp: no base leaves room for %q within the %d bytes a unix socket path holds: %s; %s",
		longest, MaxSocketPath, outcome(first, size, err), outcome(fallback, fallbackSize, fallbackErr))
	if fallbackErr == nil {
		if removeErr := reject(fallbackDir, longest); removeErr != nil {
			failure = errors.Join(failure, removeErr)
		}
	}
	return placed, failure
}

func Without(t testing.TB, longest, chars string) string {
	t.Helper()
	return WithoutAccepting(t, longest, chars, nil)
}

func WithoutAccepting(t testing.TB, longest, chars string, accept func(dir string) error) string {
	t.Helper()
	bases, noted := []string{os.TempDir()}, []string(nil)
	if ancestor := cleanAncestor(os.TempDir(), chars); ancestor != "" {
		bases = append(bases, ancestor)
	}
	if scratch, err := moduleScratch(); err == nil {
		bases = append(bases, scratch)
	} else {
		noted = append(noted, "the module's .cache/testtmp is unknown ("+err.Error()+")")
	}
	return without(t, longest, chars, accept, noted, append(bases, fallbackBase)...)
}

func cleanAncestor(dir, chars string) string {
	if !strings.ContainsAny(dir, chars) {
		return ""
	}
	for parent := filepath.Dir(dir); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		if !strings.ContainsAny(parent, chars) {
			return parent
		}
	}
	return ""
}

func without(t testing.TB, longest, chars string, accept func(string) error, noted []string, bases ...string) string {
	t.Helper()
	limit := maxSocketPath(runtime.GOOS)
	answers := noted
	for _, base := range bases {
		if strings.ContainsAny(base, chars) {
			answers = append(answers, fmt.Sprintf("%s holds one of %q", base, chars))
			continue
		}
		if err := os.MkdirAll(base, 0o700); err != nil {
			answers = append(answers, outcome(base, 0, err))
			continue
		}
		dir, size, err := attempt(base, longest)
		if err != nil || (longest != "" && size > limit) {
			if err == nil {
				_ = os.RemoveAll(dir)
			}
			answers = append(answers, outcome(base, size, err))
			continue
		}
		if accept != nil {
			if err := accept(dir); err != nil {
				_ = os.RemoveAll(dir)
				answers = append(answers, fmt.Sprintf("%s made a directory that will not do (%v)", base, err))
				continue
			}
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		return dir
	}
	t.Fatalf("testtmp: no base gives a directory whose path holds none of %q with room for %q within the %d bytes a unix socket path holds: %s",
		chars, longest, limit, strings.Join(answers, "; "))
	return ""
}

func moduleScratch() (string, error) {
	start, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, ".cache", "testtmp"), nil
		}
		if filepath.Dir(dir) == dir {
			return "", fmt.Errorf("no go.mod above %s", start)
		}
	}
}

func attempt(base, longest string) (string, int, error) {
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return "", 0, err
	}
	return dir, len(filepath.Join(dir, longest)), nil
}

func reject(dir, longest string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("testtmp: remove %s, too long for %q: %w", dir, longest, err)
	}
	return nil
}

func outcome(base string, size int, err error) string {
	if err != nil {
		return fmt.Sprintf("%s made no directory (%v)", base, err)
	}
	return fmt.Sprintf("%s made one leaving a path of %d bytes", base, size)
}

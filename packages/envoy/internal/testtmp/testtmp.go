// Package testtmp is a temporary directory for a test that binds a unix socket under it, short
// enough that the socket's path fits what the system holds. It is an ordinary package rather than a
// _test.go file because a command is package main and can import no other package's test helpers,
// the reason packages/envoy/internal/cmdtest gives for itself; the tests of cmd/cipher and
// cmd/cipher-helper bind sockets too.
//
// The daemon module keeps a copy of this file at packages/daemon/internal/testtmp/testtmp.go. Both
// copies hold Dir, Socket, MaxSocketPath, Without, WithoutAccepting and their helpers
// (maxSocketPath, prefix, fallbackBase, attempt, outcome, cleanAncestor, without and
// moduleScratch). The two are copies, not one package imported twice, because Go's internal rule
// reads a path prefix: nothing outside packages/envoy may import
// github.com/sjawhar/envoy/internal/..., and nothing outside packages/daemon may import
// github.com/sjawhar/legion/daemon/internal/..., so neither module can reach the other's copy.
// Change one copy and change the other, except the per-module paragraphs in Dir's, Without's and
// WithoutAccepting's comments, which each module writes for itself.
//
// Without and WithoutAccepting give a directory whose path holds none of the characters a test's
// tool cannot take in a path, for a machine whose TMPDIR holds one.
package testtmp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// maxSocketPath is the longest unix socket path this helper holds a test to on goos. A unix
// socket path must fit its sockaddr_un's sun_path less the terminating zero, or Go answers
// `invalid argument` at bind, listen or dial (SockaddrUnix.sockaddr in the syscall package's
// syscall_linux.go and syscall_bsd.go), and a tmux server socket `Filename too long`
// (docs/testing/unix-sockets-in-go-tests.md). Linux's sun_path holds 108 bytes (UNIX_PATH_MAX in the kernel's
// include/uapi/linux/un.h), so linux gets 107; macOS's holds 104 (xnu's bsd/sys/un.h), so macOS
// gets 103. Any other system also gets 103: a cap that is safe wherever sun_path holds at least
// 104 bytes, not that system's measured maximum. Dir asks for runtime.GOOS's.
func maxSocketPath(goos string) int {
	if goos == "linux" {
		return 107
	}
	return 103
}

// MaxSocketPath is maxSocketPath of the system running this, for a test elsewhere in the module
// that holds a path of its own to the limit Dir holds its directories to.
var MaxSocketPath = maxSocketPath(runtime.GOOS)

// prefix names every directory this package makes. It is two bytes because each byte it spends is
// one the caller's own path under the directory cannot have, and nothing has to recognise the
// directory later: the helper removes it itself when the test ends.
const prefix = "lg"

// fallbackBase is the shortest base a Linux machine has, where Dir makes its directory when the
// machine's own temporary directory is too long for the caller's path or holds no directory at
// all.
const fallbackBase = "/tmp"

// Dir is a fresh directory of the test's own, removed when the test ends, with room under it for
// longest: the longest path the test or the code under test makes inside it, written relative to
// the directory, such as "g9/.s.PGSQL.5432". A test that binds a unix socket under a temporary
// directory takes it from here rather than from t.TempDir(), whose path spells the whole of the
// test's name under TMPDIR and so passes the socket bound on a machine whose temporary directory
// is itself long (docs/testing/the-fixtures-a-test-takes-rather-than-copies.md).
//
// Dir measures the directory it made rather than predicting one, so a caller gets one of four
// answers:
//
//   - a TMPDIR that fits and takes a directory gives a directory under TMPDIR;
//   - a TMPDIR that fits but takes none, being unwritable, gives one under /tmp;
//   - a TMPDIR too long for longest gives one under /tmp;
//   - neither base usable fails the test here, naming both bases and what each answered, where
//     code that predicted its base instead returns a path that fails later at bind with
//     `invalid argument`.
//
// One kind of site keeps a directory of its own on purpose and does not come here: the
// once-per-binary directories a package's TestMain owns, the sign-in secret directory of
// packages/envoy/internal/cipher/config/config_test.go, the overlay directory of the exec rows'
// hooked agent-secrets build in packages/envoy/cmd/cipher/exec_wait_test.go, the certificate
// directory of packages/envoy/infra/seed/main_test.go, the counted build directory of
// packages/envoy/internal/dispatch/pmdoc/heavy_bodies_test.go and the untouched initdb data
// directory of packages/envoy/internal/cipher/store/storetest/main_test.go. They bind no socket,
// so they need no byte budget, and no *testing.T outlives them, so they keep os.MkdirTemp("", …)
// and a removal of their own. The daemon copy of this file names that module's sites.
func Dir(t testing.TB, longest string) string {
	t.Helper()
	limit := maxSocketPath(runtime.GOOS)
	base := os.TempDir()
	dir, size, err := attempt(t, base, longest)
	if err == nil && size <= limit {
		return dir
	}
	if err != nil {
		t.Logf("testtmp: %s holds no directory of this test's own (%v); falling back to %s", base, err, fallbackBase)
	} else {
		_ = os.RemoveAll(dir)
		t.Logf("testtmp: %q under %s is %d bytes, past the %d a unix socket path holds; falling back to %s",
			longest, base, size, limit, fallbackBase)
	}
	fallbackDir, fallbackSize, fallbackErr := attempt(t, fallbackBase, longest)
	if fallbackErr != nil || fallbackSize > limit {
		t.Fatalf("testtmp: no base leaves room for %q within the %d bytes a unix socket path holds: %s; %s",
			longest, limit, outcome(base, size, err), outcome(fallbackBase, fallbackSize, fallbackErr))
	}
	return fallbackDir
}

// Socket is the path of a socket named name in a directory of the test's own, for a caller that
// wants the socket path rather than the directory holding it: Dir of room for name, with name
// under it.
func Socket(t testing.TB, name string) string {
	t.Helper()
	return filepath.Join(Dir(t, name), name)
}

// Without is Dir for a test whose tool also cannot take some characters in a path: a fresh
// directory of the test's own, removed when the test ends, whose path holds none of chars and has
// room for longest as Dir measures it ("" for a test that binds no socket there). vm-sample splits
// its -ssh command on spaces, so loadtest's vm-sample tests put their stand-in ssh in one; the
// agent-secrets-helper install rig of cmd/cipher-helper takes one through WithoutAccepting, since
// install refuses to write a unit whose ExecStart or Environment= line would need escaping, a space
// or a quote among them. The directory is made under the first base that holds none of chars,
// takes a directory and fits longest: os.TempDir(); then, when TMPDIR holds one of chars, its
// closest ancestor below the root that holds none of chars, which is most often on its filesystem;
// then the module's own .cache/testtmp, which .gitignore leaves out; then /tmp. With none, the test
// fails here, naming what each base answered; it never skips.
func Without(t testing.TB, longest, chars string) string {
	t.Helper()
	return WithoutAccepting(t, longest, chars, nil)
}

// WithoutAccepting is Without whose directory must also pass accept, which gets the directory it
// made and answers why that directory will not do, or nil. The install rig of cmd/cipher-helper
// answers there that a directory whose resolved path holds one of chars will not do, since install
// writes the resolved path into its unit; a base whose directory fails accept is passed over for
// the next like any other.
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

// cleanAncestor is the closest directory above dir, below the root, whose path holds none of
// chars; "" when dir holds none itself, or when only the root would.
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

// without is WithoutAccepting over the bases it is given, in order, after the answers already
// noted.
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
		dir, size, err := attempt(t, base, longest)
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
		return dir
	}
	t.Fatalf("testtmp: no base gives a directory whose path holds none of %q with room for %q within the %d bytes a unix socket path holds: %s",
		chars, longest, limit, strings.Join(answers, "; "))
	return ""
}

// moduleScratch is .cache/testtmp under the module the test runs in: the closest directory above
// the test's working directory, its package directory, that holds a go.mod.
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

// attempt makes a fresh directory under base, removed when the test ends, and answers it with the
// length of longest's path under it. A base that holds no such directory gives the error instead.
func attempt(t testing.TB, base, longest string) (string, int, error) {
	t.Helper()
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return "", 0, err
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir, len(filepath.Join(dir, longest)), nil
}

// outcome is what a base answered, for the failure a person reads: the length of the caller's path
// under the directory it made, or why it made none.
func outcome(base string, size int, err error) string {
	if err != nil {
		return fmt.Sprintf("%s made no directory (%v)", base, err)
	}
	return fmt.Sprintf("%s made one leaving a path of %d bytes", base, size)
}

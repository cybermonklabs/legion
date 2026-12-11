// Package testtmp is a temporary directory for a test or a test binary that binds a unix socket
// under it, short enough that the socket's path fits what the system holds. It is an ordinary
// package rather than a _test.go file because a command is package main and can import no other
// package's test helpers, the reason packages/envoy/internal/cmdtest gives for itself; the tests
// of cmd/cipher and cmd/cipher-helper bind sockets too.
//
// The daemon module keeps a copy of Dir, Place, Socket and MaxSocketPath, and of what they are
// built on (maxSocketPath, prefix, fallbackBase, Placement, place, attempt, reject and outcome), at
// packages/daemon/internal/testtmp/testtmp.go. The two are copies, not one package imported twice,
// because Go's internal rule reads a path prefix: nothing outside packages/envoy may import
// github.com/sjawhar/envoy/internal/..., and nothing outside packages/daemon may import
// github.com/sjawhar/legion/daemon/internal/..., so neither module can reach the other's copy.
// Change that shared implementation in both copies, except the paragraph of Dir's comment naming
// the sites that keep a directory of their own, which each module writes for itself.
//
// Without, WithoutAccepting and their character-selection helpers (cleanAncestor, without and
// moduleScratch) exist only in this copy. They give a directory whose path omits characters a
// test's tool cannot take, even when TMPDIR holds one. Only this module's tests call them, so the
// daemon copy omits them.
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

// maxSocketPath is the longest unix socket path this helper holds a test to on goos. A unix
// socket path must fit its sockaddr_un's sun_path less the terminating zero, or Go answers
// `invalid argument` at bind, listen or dial (SockaddrUnix.sockaddr in the syscall package's
// syscall_linux.go and syscall_bsd.go), and a tmux server socket `Filename too long`
// (docs/testing.md). Linux's sun_path holds 108 bytes (UNIX_PATH_MAX in the kernel's
// include/uapi/linux/un.h), so linux gets 107; macOS's holds 104 (xnu's bsd/sys/un.h), so macOS
// gets 103. Any other system also gets 103: a cap that is safe wherever sun_path holds at least
// 104 bytes, not that system's measured maximum. Place, and Dir through it, holds a path to
// runtime.GOOS's, as MaxSocketPath.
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
// directory later: Dir removes its directory itself when the test ends, and Place's caller removes
// the one Place answered.
const prefix = "lg"

// fallbackBase is the shortest base a Linux machine has, where Place, and Dir through it, makes
// its directory when the machine's own temporary directory is too long for the caller's path or
// holds no directory at all.
const fallbackBase = "/tmp"

// Dir is a fresh directory of the test's own, removed when the test ends, with room under it for
// longest: the longest path the test or the code under test makes inside it, written relative to
// the directory, such as "g9/.s.PGSQL.5432". A test that binds a unix socket under a temporary
// directory takes it from here rather than from t.TempDir(), whose path spells the whole of the
// test's name under TMPDIR and so passes the socket bound on a machine whose temporary directory
// is itself long (docs/testing.md).
//
// Dir takes the directory from Place, logs the line saying it fell back to /tmp when it did, and
// removes the directory when the test ends. Place measures the directory it made rather than
// predicting one, so a caller gets one of four answers:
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
// packages/envoy/internal/dispatch/pmdoc/counted_work_test.go and the untouched initdb data
// directory of packages/envoy/internal/cipher/store/storetest/main_test.go. They bind no socket,
// so they need no byte budget, and no *testing.T outlives them, so they keep os.MkdirTemp("", …)
// and a removal of their own. The failover drill's broker server of
// packages/envoy/cmd/dispatch/proof_failover_test.go keeps a once-per-binary directory that does
// bind a socket, so it takes that directory from Place and its TestMain removes it. The daemon
// copy of this file names that module's sites.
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

// Socket is the path of a socket named name in a directory of the test's own, for a caller that
// wants the socket path rather than the directory holding it: Dir of room for name, with name
// under it.
func Socket(t testing.TB, name string) string {
	t.Helper()
	return filepath.Join(Dir(t, name), name)
}

// Placement is a directory Place made, with room under it for the caller's path, and why it stands
// where it does.
type Placement struct {
	// Dir is the directory made, which the caller of Place owns and removes.
	Dir string
	// Fallback is the line saying why Place went past the machine's temporary directory to /tmp:
	// that one made no directory, or made one too long for the caller's path. It is empty when Dir
	// is under the machine's temporary directory, and Place answers it beside an error from /tmp
	// too.
	Fallback string
}

// Place is a fresh directory with room under it for longest, as Dir is, for a caller with no
// *testing.T that lives as long as the directory, such as the once-per-binary directory a
// TestMain removes once the tests have ended. The caller owns the directory and removes it, and
// logs Fallback when it is not empty: Place logs nothing. It makes the directory under
// os.TempDir() and measures longest's path under it, falling back to /tmp where that path is past
// MaxSocketPath or os.TempDir() makes no directory. Each directory it made and does not answer is
// removed before it returns. Neither base usable is an error naming both bases and what each
// answered.
func Place(longest string) (Placement, error) {
	return place(os.TempDir(), fallbackBase, longest)
}

// place is Place with its two bases named, so this package's tests can name bases of their own:
// a directory under first, or under fallback where first makes none or one too long for longest.
// It answers Fallback whenever it fell back, beside an error from fallback too, so that Dir logs
// the line before it fails the test.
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

// Without is Dir for a test whose tool also cannot take some characters in a path: a fresh
// directory of the test's own, removed when the test ends, whose path holds none of chars and has
// room for longest as Dir measures it ("" for a test that binds no socket there). vm-sample splits
// its -ssh command on spaces, so loadtest's vm-sample tests put their stand-in ssh in one; the
// agent-secrets-helper install rig of cmd/cipher-helper takes one through WithoutAccepting, since
// install refuses to write a unit whose ExecStart or Environment= line would need escaping, a space
// or a quote among them. The directory is made under the first base that holds none of chars,
// takes a directory and fits longest: os.TempDir(); then its closest ancestor below the root that
// holds none of chars, which is most often on its filesystem; then the module's own
// .cache/testtmp, which .gitignore leaves out; then /tmp. With none, the test fails here, naming
// what each base answered; it never skips.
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

// attempt makes a fresh directory under base, for its caller to keep or remove, and answers it
// with the length of longest's path under it. A base that holds no such directory gives the error
// instead.
func attempt(base, longest string) (string, int, error) {
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return "", 0, err
	}
	return dir, len(filepath.Join(dir, longest)), nil
}

// reject removes dir, a directory attempt made that leaves longest's path past MaxSocketPath.
func reject(dir, longest string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("testtmp: remove %s, too long for %q: %w", dir, longest, err)
	}
	return nil
}

// outcome is what a base answered, for the failure a person reads: the length of the caller's path
// under the directory it made, or why it made none.
func outcome(base string, size int, err error) string {
	if err != nil {
		return fmt.Sprintf("%s made no directory (%v)", base, err)
	}
	return fmt.Sprintf("%s made one leaving a path of %d bytes", base, size)
}

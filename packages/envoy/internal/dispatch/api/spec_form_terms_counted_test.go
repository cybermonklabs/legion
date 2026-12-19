package api

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

// Each child runs in isolation. Subtract the setup-only profile from the profile
// for setup plus a walk of the same input. For the database row, both children
// open the same populated clone; neither runs migrations or seeds another server.
const (
	countedWalkEnv      = "DISPATCH_COUNTED_WALK"
	countedWalkSizeEnv  = "DISPATCH_COUNTED_WALK_SIZE"
	countedWalkJudgeEnv = "DISPATCH_COUNTED_WALK_JUDGE"
	countedWalkDBEnv    = "DISPATCH_COUNTED_WALK_DB"
	countedWalkRootsEnv = "DISPATCH_COUNTED_WALK_ROOTS"
	countedWalkRootEnv  = "DISPATCH_COUNTED_WALK_ROOT"
)

// twoDocumentsWalk selects the read over the parent's two approved documents.
const twoDocumentsWalk = "the read of the list of two documents that define the same terms"

// countedWalkMark begins the line a counted run writes once it has run: the walk, its n, whether
// it walked, and what the walk found, or "built" for a run that walked nothing. A run that writes
// no such line ran nothing, and its count is refused rather than read as a run that executed
// nothing.
const countedWalkMark = "dispatch counted walk: "

// countedWalkLine is the line TestCountedWorkOfOneWalkOfTheList writes after countedWalkMark.
func countedWalkLine(walk string, n int, walking, answer string) string {
	return fmt.Sprintf("%s|%d|%s: %s", walk, n, walking, answer)
}

// Count the API and the standard-library helpers that can do a scan or sort on
// its behalf. Counting only the API would treat slices.Contains as one step,
// regardless of how many elements it examines. The specform tests separately
// count document parsing so that its cost does not hide a repeated list walk.
var countedWalkPackages = []string{"github.com/sjawhar/envoy/internal/dispatch/api", "slices", "sort", "maps"}

// countedWalkBuild is this process's one counted test binary (countedWalkBinary): the first test
// that counts builds it, into a directory of the process's own that TestMain removes once every
// test has ended (removeCountedWalkBuild), and each test that counts runs its walks in it.
var countedWalkBuild struct {
	once   sync.Once
	dir    string
	binary string
	failed string // why the build failed, which fails each test that asks for the binary
}

// countedWalkBinary is the path of this process's counted test binary: this package's test binary
// with coverage counters in countedWalkPackages, built by `go test -c` with -covermode=atomic, the
// one mode a GOFLAGS of -race, which reaches this build, allows. The build reads the environment
// and none of the flags this build was given (-race, -tags), so in a run with -race on the command
// line it is a plain build. It reads the packages it counts from their files on disk, through no
// -overlay (pmdoc's heavy_bodies_test.go found that a coverage build applies none to the packages
// it puts counters in), so a planted walk is made in the tree. Vet is off: the build is for its
// binary alone.
func countedWalkBinary(t *testing.T) string {
	t.Helper()
	build := &countedWalkBuild
	build.once.Do(func() {
		dir, err := os.MkdirTemp("", "dispatch-counted-walk-")
		if err != nil {
			build.failed = fmt.Sprintf("make the directory of the counted test binary: %v", err)
			return
		}
		build.dir = dir
		binary := filepath.Join(dir, "api.test")
		err = countedWalkGo(testwait.Context(t), "test", "-c", "-o", binary, "-vet=off",
			"-covermode=atomic", "-coverpkg="+strings.Join(countedWalkPackages, ","), ".")
		if err != nil {
			build.failed = fmt.Sprintf("the build of the counted test binary: %v", err)
			return
		}
		build.binary = binary
	})
	if build.failed != "" {
		t.Fatal(build.failed)
	}
	return build.binary
}

// removeCountedWalkBuild removes the directory of this process's counted test binary, where a test
// built one. TestMain calls it once every test has ended.
func removeCountedWalkBuild() {
	if countedWalkBuild.dir != "" {
		_ = os.RemoveAll(countedWalkBuild.dir)
	}
}

// countedWalkGo runs go with args under ctx in this package's directory of the checkout
// (testcheckout.Find): under go test the test's own directory, and under Bazel the checkout's,
// since the runfiles directory holds no module for `go test -c .`. A run that ctx ends fails with
// ctx's error.
func countedWalkGo(ctx context.Context, args ...string) error {
	dir, err := testcheckout.Find()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	_, err = testgo.Output(cmd)
	if ctx.Err() != nil {
		return fmt.Errorf("gave up at the shared wait's margin before the test binary's deadline (testwait.Context): %w; command error: %v", ctx.Err(), err)
	}
	return err
}

// countedWalkOutput runs binary, the counted child, with args, and env added to the test's own,
// under ctx, in the directory countedWalkGo runs go in, and returns what it wrote on both streams.
// A run that ctx ends fails with ctx's error. The counted child starts no process, so no other
// process holds this output open.
func countedWalkOutput(ctx context.Context, env []string, binary string, args ...string) (string, error) {
	dir, err := testcheckout.Find()
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("gave up at the shared wait's margin before the test binary's deadline (testwait.Context): %w; command error: %v", ctx.Err(), err)
	}
	return string(out), err
}

// countedWalkCommand runs binary, the counted child, with args, and env added to the test's own,
// and returns what it wrote. A run that does not end before the shared wait's end
// (testwait.Context), or that ends with an error, fails t with what it wrote.
func countedWalkCommand(t *testing.T, what string, env []string, binary string, args ...string) string {
	t.Helper()
	out, err := countedWalkOutput(testwait.Context(t), env, binary, args...)
	if err != nil {
		t.Fatalf("%s: %v; its output:\n%s", what, err, out)
	}
	return out
}

// countedWalk counts walk at n in the counted test binary, binary: the run that builds its input
// and walks it, less the run that only builds it. want is what this build's own walk of the same
// input found, which the counted build's must be.
func countedWalk(t *testing.T, binary, walk string, n, want int, fixture ...string) uint64 {
	t.Helper()
	built := countedWalkRun(t, binary, walk, n, false, "built", fixture)
	walked := countedWalkRun(t, binary, walk, n, true, strconv.Itoa(want), fixture)
	if walked < built {
		t.Fatalf("the counted run that walked %q at %d units executed %d statements, fewer than the %d of the run that only built its input",
			walk, n, walked, built)
	}
	return walked - built
}

// countedWalkRun runs walk at n in the counted test binary, binary, walking it when walking is set
// and only building its input otherwise, and reads the statements the run counted from the
// coverage profile it writes. It fails t unless the run wrote countedWalkMark with want, what its
// walk found.
func countedWalkRun(t *testing.T, binary, walk string, n int, walking bool, want string, fixture []string) uint64 {
	t.Helper()
	profile := filepath.Join(t.TempDir(), "profile.out")
	what := fmt.Sprintf("the counted run of %q at %d units", walk, n)
	judge := "0"
	if walking {
		judge = "1"
	} else {
		what += ", building its input alone"
	}
	env := append([]string{countedWalkEnv + "=" + walk, countedWalkSizeEnv + "=" + strconv.Itoa(n), countedWalkJudgeEnv + "=" + judge}, fixture...)
	out := countedWalkCommand(t, what, env, binary, "-test.run=^TestCountedWorkOfOneWalkOfTheList$", "-test.count=1", "-test.coverprofile="+profile)
	line := countedWalkMark + countedWalkLine(walk, n, judge, want)
	matched := false
	for s := range strings.SplitSeq(out, "\n") {
		if s == line {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("%s did not write %q: it ran nothing, or a counter changed what it reads, so its count is of another path:\n%s",
			what, line, out)
	}
	statements, err := profileStatements(profile)
	if err != nil {
		t.Fatal(err)
	}
	return statements
}

// profileStatements is the statements a coverage profile counts: each block's statements times the
// times it ran.
func profileStatements(path string) (uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	var total uint64
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return 0, fmt.Errorf("%s: a line of a block, its statements and its count wanted, got %q", path, line)
		}
		statements, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		total += statements * count
	}
	return total, lines.Err()
}

// TestCountedWorkOfOneWalkOfTheList is the run of the counted build that countedWalk counts: it
// builds the input of the walk countedWalkEnv names at the n countedWalkSizeEnv names, walks it
// when countedWalkJudgeEnv is "1", and writes countedWalkMark with what the walk found. With no walk
// named it skips, as it does in every run of the package's tests but the counted build's
// (database-skips.sh's EXPECTED_SKIPS names it).
func TestCountedWorkOfOneWalkOfTheList(t *testing.T) {
	t.Parallel()
	name := os.Getenv(countedWalkEnv)
	if name == "" {
		t.Skipf("%s is unset: the walks of the list of terms run this test in their counted test binary", countedWalkEnv)
	}
	n, err := strconv.Atoi(os.Getenv(countedWalkSizeEnv))
	if err != nil || n < 1 {
		t.Fatalf("%s = %q, want an n", countedWalkSizeEnv, os.Getenv(countedWalkSizeEnv))
	}
	var walk func() int
	if name == twoDocumentsWalk {
		db, err := store.Open(t.Context(), os.Getenv(countedWalkDBEnv))
		if err != nil {
			t.Fatalf("open the parent's test database: %v", err)
		}
		testcleanup.Add(t, db.Pool.Close)
		roots := strings.Split(os.Getenv(countedWalkRootsEnv), ",")
		root := os.Getenv(countedWalkRootEnv)
		if root == "" || !slices.Contains(roots, root) {
			t.Fatalf("counted root %q is missing from the test fixture", root)
		}
		walk = func() int { return readTwoDocumentList(t, db, roots, root) }
	} else {
		walks := termListWalks()
		index := slices.IndexFunc(walks, func(row termListWalk) bool { return row.name == name })
		if index < 0 {
			t.Fatalf("%s = %q names no walk of termListWalks", countedWalkEnv, name)
		}
		walk = walks[index].walk(t, n)
	}
	judge := os.Getenv(countedWalkJudgeEnv)
	answer := "built"
	if judge == "1" {
		answer = strconv.Itoa(walk())
	}
	fmt.Println(countedWalkMark + countedWalkLine(name, n, judge, answer))
}

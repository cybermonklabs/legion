package api

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
// api_counted_test_binary's coverpkg in BUILD.bazel names the same packages, and countedWalkRun
// refuses a profile that counts any other set.
var countedWalkPackages = []string{"github.com/sjawhar/envoy/internal/dispatch/api", "slices", "sort", "maps"}

// countedWalkBinaryEnv names, under Bazel, the runfiles path of the counted test binary the target
// declares: :api_counted_test_binary in its data and its $(rlocationpath) here.
const countedWalkBinaryEnv = "DISPATCH_COUNTED_WALK_BINARY"

// countedWalkBuild is this process's one counted test binary (countedWalkBinary): under go test,
// the first test that counts builds it, into a directory of the process's own that TestMain removes
// once every test has ended (removeCountedWalkBuild), and each test that counts runs its walks in
// it.
var countedWalkBuild struct {
	once   sync.Once
	dir    string
	binary string
	failed string // why the build failed, which fails each test that asks for the binary
}

// countedWalkBinary is the path of this process's counted test binary: this package's test binary
// with coverage counters in countedWalkPackages, as `go test -c` builds it with -covermode=atomic.
//
// Under Bazel it is the binary the target declares (countedWalkBinaryEnv), which a build action
// made (bazel/go/cover_test_binary.bzl), and the test builds none: a target that names none, or
// whose data lacks it, fails.
//
// Under go test it is built here, with -covermode=atomic, the one mode a GOFLAGS of -race, which
// reaches this build, allows. The build reads the environment and none of the flags this build was
// given (-race, -tags), so in a run with -race on the command line it is a plain build. It reads
// the packages it counts from their files on disk, through no -overlay (pmdoc's
// heavy_bodies_test.go found that a coverage build applies none to the packages it puts counters
// in), so a planted walk is made in the tree. Vet is off: the build is for its binary alone.
func countedWalkBinary(t *testing.T) string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		path := os.Getenv(countedWalkBinaryEnv)
		if path == "" {
			t.Fatalf("under Bazel this test runs the counted test binary its target declares, and %s names none: "+
				"put :api_counted_test_binary in the target's data and its $(rlocationpath) in %s",
				countedWalkBinaryEnv, countedWalkBinaryEnv)
		}
		binary := filepath.Join(srcdir, filepath.FromSlash(path))
		if _, err := os.Stat(binary); err != nil {
			t.Fatalf("the counted test binary %s names is not in this target's runfiles, so its data does not hold it: %v",
				countedWalkBinaryEnv, err)
		}
		return binary
	}
	build := &countedWalkBuild
	build.once.Do(func() {
		dir, err := os.MkdirTemp("", "dispatch-counted-walk-")
		if err != nil {
			build.failed = fmt.Sprintf("make the directory of the counted test binary: %v", err)
			return
		}
		build.dir = dir
		binary := filepath.Join(dir, "api.test")
		out, err := countedWalkOutput(testwait.Context(t), nil, "go", "test", "-c", "-o", binary, "-vet=off",
			"-covermode=atomic", "-coverpkg="+strings.Join(countedWalkPackages, ","), ".")
		if err != nil {
			build.failed = fmt.Sprintf("the build of the counted test binary: %v; its output:\n%s", err, out)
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

// countedWalkOutput runs name with args, and env added to the test's own, under ctx, in the test's
// working directory: under go test the package's directory, where `go test -c .` builds, and under
// Bazel its directory of the runfiles, which hold the files the target declares. It returns what
// the run wrote and why it failed. A run that ctx ends fails with ctx's error.
func countedWalkOutput(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("gave up at the shared wait's margin before the test binary's deadline (testwait.Context): %w", ctx.Err())
	}
	return string(out), err
}

// countedWalkCommand runs name with args, and env added to the test's own, and returns what it
// wrote. A run that does not end before the shared wait's end (testwait.Context), or that ends with
// an error, fails t with what it wrote.
func countedWalkCommand(t *testing.T, what string, env []string, name string, args ...string) string {
	t.Helper()
	out, err := countedWalkOutput(testwait.Context(t), env, name, args...)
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
	statements, packages, err := profileStatements(profile)
	if err != nil {
		t.Fatal(err)
	}
	if counted := slices.Sorted(slices.Values(countedWalkPackages)); !slices.Equal(packages, counted) {
		t.Fatalf("%s wrote a profile that counts the packages %v, want %v: countedWalkPackages, and under Bazel api_counted_test_binary's coverpkg",
			what, packages, counted)
	}
	return statements
}

// profileStatements is the statements a coverage profile counts, each block's statements times the
// times it ran, and the packages whose blocks it names, each once and sorted.
func profileStatements(profile string) (uint64, []string, error) {
	file, err := os.Open(profile)
	if err != nil {
		return 0, nil, err
	}
	defer file.Close()
	var total uint64
	var packages []string
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.Contains(fields[0], ":") {
			return 0, nil, fmt.Errorf("%s: a line of a block, its statements and its count wanted, got %q", profile, line)
		}
		block := fields[0][:strings.LastIndex(fields[0], ":")]
		if pkg := pathpkg.Dir(block); !slices.Contains(packages, pkg) {
			packages = append(packages, pkg)
		}
		statements, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, nil, fmt.Errorf("%s: %q: %w", profile, line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil {
			return 0, nil, fmt.Errorf("%s: %q: %w", profile, line, err)
		}
		total += statements * count
	}
	slices.Sort(packages)
	return total, packages, lines.Err()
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

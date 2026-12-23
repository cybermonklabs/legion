package api

import (
	"bufio"
	"context"
	"fmt"
	"maps"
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
	"github.com/sjawhar/envoy/testexec"
)

const (
	countedWalkEnv      = "DISPATCH_COUNTED_WALK"
	countedWalkSizeEnv  = "DISPATCH_COUNTED_WALK_SIZE"
	countedWalkJudgeEnv = "DISPATCH_COUNTED_WALK_JUDGE"
	countedWalkDBEnv    = "DISPATCH_COUNTED_WALK_DB"
	countedWalkRootsEnv = "DISPATCH_COUNTED_WALK_ROOTS"
	countedWalkRootEnv  = "DISPATCH_COUNTED_WALK_ROOT"
)

const twoDocumentsWalk = "the read of the list of two documents that define the same terms"

const countedWalkMark = "dispatch counted walk: "

func countedWalkLine(walk string, n int, walking, answer string) string {
	return fmt.Sprintf("%s|%d|%s: %s", walk, n, walking, answer)
}

var countedWalkPackages = []string{"github.com/sjawhar/envoy/internal/dispatch/api", "slices", "sort", "maps"}

const countedWalkBinaryEnv = "DISPATCH_COUNTED_WALK_BINARY"

var countedWalkBuild struct {
	once   sync.Once
	dir    string
	binary string
	failed string
}

func countedWalkBinary(t *testing.T) string {
	t.Helper()
	build := &countedWalkBuild
	build.once.Do(func() {
		if root := os.Getenv("TEST_SRCDIR"); root != "" {
			build.binary, build.failed = countedWalkRunfile(root, os.Getenv(countedWalkBinaryEnv))
			return
		}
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

func countedWalkRunfile(root, relative string) (binary, failed string) {
	if relative == "" {
		return "", fmt.Sprintf("%s is unset: under Bazel the counted test binary is the runfile it names (api_counted_walk_binary, which api_norace_counted_test declares), never a build in the test", countedWalkBinaryEnv)
	}
	binary = filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Stat(binary)
	if err != nil {
		return "", fmt.Sprintf("the counted test binary %s names: %v", countedWalkBinaryEnv, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Sprintf("the counted test binary %s names, %s, is no executable file", countedWalkBinaryEnv, binary)
	}
	return binary, ""
}

func removeCountedWalkBuild() {
	if countedWalkBuild.dir != "" {
		_ = os.RemoveAll(countedWalkBuild.dir)
	}
}

func TestCountedWalkRunfile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const relative = "_main/counted.test"
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, failed := countedWalkRunfile(root, relative); got != path || failed != "" {
		t.Fatalf("countedWalkRunfile: got %q, %q; want %q and no error", got, failed, path)
	}
	for _, invalid := range []string{"", "_main/missing.test", "_main"} {
		if got, failed := countedWalkRunfile(root, invalid); got != "" || failed == "" {
			t.Errorf("countedWalkRunfile(%q): got %q, %q; want no binary and an error", invalid, got, failed)
		}
	}
}

func countedWalkOutput(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("gave up at the shared wait's margin before the test binary's deadline (testwait.Context): %w", ctx.Err())
	}
	return string(out), err
}

func countedWalkCommand(t *testing.T, what string, env []string, name string, args ...string) string {
	t.Helper()
	out, err := countedWalkOutput(testwait.Context(t), env, name, args...)
	if err != nil {
		t.Fatalf("%s: %v; its output:\n%s", what, err, out)
	}
	return out
}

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
	if want := slices.Sorted(slices.Values(countedWalkPackages)); !slices.Equal(packages, want) {
		t.Fatalf("%s counted the packages %v, want %v (countedWalkPackages): the counted binary's -coverpkg, api_counted_walk_binary's coverpkg under Bazel, and that list differ",
			what, packages, want)
	}
	return statements
}

func profileStatements(path string) (uint64, []string, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, nil, err
	}
	defer file.Close()
	var total uint64
	packages := map[string]bool{}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return 0, nil, fmt.Errorf("%s: a line of a block, its statements and its count wanted, got %q", path, line)
		}
		source, _, _ := strings.Cut(fields[0], ":")
		slash := strings.LastIndexByte(source, '/')
		if slash < 1 {
			return 0, nil, fmt.Errorf("%s: %q names no file of a package", path, line)
		}
		packages[source[:slash]] = true
		statements, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return 0, nil, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil {
			return 0, nil, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		total += statements * count
	}
	return total, slices.Sorted(maps.Keys(packages)), lines.Err()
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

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
	"github.com/sjawhar/envoy/testgo"
)

// Each child runs in isolation. Subtract the setup-only profile from the profile
// for setup plus a walk of the same input. For a row that reads the database, both children
// open the same populated clone; neither runs migrations or seeds another server.
const (
	countedWalkEnv      = "DISPATCH_COUNTED_WALK"
	countedWalkSizeEnv  = "DISPATCH_COUNTED_WALK_SIZE"
	countedWalkJudgeEnv = "DISPATCH_COUNTED_WALK_JUDGE"
	countedWalkDBEnv    = "DISPATCH_COUNTED_WALK_DB"
	countedWalkRootsEnv = "DISPATCH_COUNTED_WALK_ROOTS"
	countedWalkRootEnv  = "DISPATCH_COUNTED_WALK_ROOT"
	// countedJudgmentArtifactEnv names the artifact the parent judged, which the counted run of
	// levelTwoJudgmentWalk judges again.
	countedJudgmentArtifactEnv = "DISPATCH_COUNTED_JUDGMENT_ARTIFACT"
)

// twoDocumentsWalk selects the read over the parent's two approved documents.
const twoDocumentsWalk = "the read of the list of two documents that define the same terms"

// levelTwoJudgmentWalk selects one judgment of a settled document in the parent's database
// (judgeLevelTwo), whose artifact countedJudgmentArtifactEnv names.
const levelTwoJudgmentWalk = "the judgment of a level two sized document"

// countedWalkMark begins the line a counted run writes once it has run: the walk, its n, whether
// it walked, and what the walk found, or "built" for a run that walked nothing. A run that writes
// no such line ran nothing, and its count is refused rather than read as a run that executed
// nothing.
const countedWalkMark = "dispatch counted walk: "

// countedWalkLine is the line TestCountedWorkOfOneWalkOfTheList writes after countedWalkMark.
func countedWalkLine(walk string, n int, walking, answer string) string {
	return fmt.Sprintf("%s|%d|%s: %s", walk, n, walking, answer)
}

// Count the API, the text package it reads documents through, and the standard-library helpers
// that can do a scan, a sort or a match on their behalf.
// Counting only the API would treat slices.Contains or strings.Index as one step, regardless of
// how much it examines. An assembly routine under strings (IndexByte, the byte compares) holds no
// statement and counts as the one statement that calls it, so a scan repeated per text still
// counts once a call. bytes is left out: every counted run is this package's test binary, which
// links nats-server (TestMain, testnats.Main), and nats-server's server/pse, from its init, runs
// bytes.Fields over /proc/<pid>/stat once a second for as long as the process lives (periodic),
// so a run's statements of bytes grow with its wall time and not with its walk. A call from a
// counted package into bytes counts as the one statement that makes it. The specform tests
// separately count document parsing so that its cost does not hide a repeated list walk.
// Under Bazel the coverpkg of api_counted_walk_binary (BUILD.bazel's COUNTED_WALK_PACKAGES) names
// these packages, and countedWalkRun fails a run whose profile counts another set.
var countedWalkPackages = []string{
	"github.com/sjawhar/envoy/internal/dispatch/api",
	"github.com/sjawhar/envoy/internal/dispatch/text",
	"slices", "sort", "maps", "strings", "regexp",
}

// countedWalkBinaryEnv names the counted test binary under Bazel: api_counted_walk_binary, the
// runfile api_norace_counted_test declares, which one action builds (bazel/go/coverage_binary.bzl)
// and Bazel keeps until one of its inputs changes.
const countedWalkBinaryEnv = "DISPATCH_COUNTED_WALK_BINARY"

// countedWalkBuild is this process's one counted test binary (countedWalkBinary): the runfile
// countedWalkBinaryEnv names under Bazel, or, under go test, the build the first test that counts
// makes into a directory of the process's own that TestMain removes once every test has ended
// (removeCountedWalkBuild). Each test that counts runs in it (BUILD.bazel's NORACE_COUNTED lists
// them).
var countedWalkBuild struct {
	once   sync.Once
	dir    string
	binary string
	failed string // why there is no binary, which fails each test that asks for it
}

// countedWalkBinary is the path of this process's counted test binary: this package's test binary
// with coverage counters in countedWalkPackages, built by `go test -c` with -covermode=atomic.
// Under Bazel it is the runfile countedWalkBinaryEnv names, and a run that names none fails: a
// build in the test compiled the whole test binary from nothing inside the test's deadline (the
// declared go's build cache is the test's own), and ran past it in run 50632657562. Under go test
// the first test that counts builds it here, with -covermode=atomic, the one mode a GOFLAGS of
// -race, which reaches this build, allows. That build reads the environment and none of the flags
// this build was given (-race, -tags), so in a run with -race on the command line it is a plain
// build. It reads the packages it counts from their files on disk, through no -overlay (pmdoc's
// heavy_bodies_test.go found that a coverage build applies none to the packages it puts counters
// in), so a planted walk is made in the tree. Vet is off: the build is for its binary alone.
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

// countedWalkRunfile is the counted test binary that relative, countedWalkBinaryEnv's value, names
// under root, a Bazel test's TEST_SRCDIR, or why it names none: unset, missing, or no executable
// regular file.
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

// removeCountedWalkBuild removes the directory of this process's counted test binary, where a test
// built one. TestMain calls it once every test has ended.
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

// countedWalkGo runs go with args under ctx in the test's working directory, the package's
// directory under go test, where `go test -c .` builds the counted test binary. A run that ctx
// ends fails with ctx's error.
func countedWalkGo(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	out, err := testgo.Output(cmd)
	if ctx.Err() != nil {
		// go can exit 0 as the deadline passes.
		if err == nil {
			err = fmt.Errorf("%s exited 0; its standard output:\n%s", cmd, out)
		}
		return fmt.Errorf("gave up at the shared wait's margin before the test binary's deadline (testwait.Context): %w\n%v", ctx.Err(), err)
	}
	return err
}

// countedWalkCommand runs binary, the counted child, with args, and env added to the test's own,
// in the test's working directory: under go test the package's directory, and under Bazel the
// directory the test's own walks run in. It returns what the child wrote on both streams. A run
// that does not end before the shared wait's end (testwait.Context), or that ends with an error,
// fails t with what it wrote. The counted child starts no process, so no other process holds this
// output open.
func countedWalkCommand(t *testing.T, what string, env []string, binary string, args ...string) string {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("%s: gave up at the shared wait's margin before the test binary's deadline (testwait.Context): %v; command error: %v; its output:\n%s",
			what, ctx.Err(), err, out)
	}
	if err != nil {
		t.Fatalf("%s: %v; its output:\n%s", what, err, out)
	}
	return string(out)
}

// countedWork is what a counted run executed: the statements of each package of
// countedWalkPackages (the directory of the block's file in the coverage profile: an import path
// for this module, the package's own path for the standard library), and the block that ran most
// often, with its count.
type countedWork struct {
	packages     map[string]uint64
	busiest      uint64
	busiestBlock string
}

// countedWrap is where a block's coverage counter wraps: cmd/cover keeps each count in 32 bits,
// so a block that runs countedWrap times or more reads as the remainder.
const countedWrap = 1 << 32

// total is the statements of every package of work.
func (work countedWork) total() uint64 {
	var total uint64
	for _, statements := range work.packages {
		total += statements
	}
	return total
}

// less is the work of the run that walked, work, less that of the run that only built its input,
// built, package by package. A package the walking run executed less of than the building one did
// is one the walk added nothing to, and counts none. The busiest block stays the walking run's:
// its counter also holds the runs of the block while the input was built, so that count is the
// one that can wrap.
func (work countedWork) less(built countedWork) countedWork {
	walked := countedWork{packages: map[string]uint64{}, busiest: work.busiest, busiestBlock: work.busiestBlock}
	for pkg, statements := range work.packages {
		if before := built.packages[pkg]; statements > before {
			walked.packages[pkg] = statements - before
		}
	}
	return walked
}

// countedWalk counts walk at n in the counted test binary, binary: the run that builds its input
// and walks it, less the run that only builds it, by package. want is what this build's own walk of
// the same input found, as the counted run writes it, which the counted build's must be.
func countedWalk(t *testing.T, binary, walk string, n int, want string, fixture ...string) countedWork {
	t.Helper()
	built := countedWalkRun(t, binary, walk, n, false, "built", fixture)
	walked := countedWalkRun(t, binary, walk, n, true, want, fixture)
	if walked.total() <= built.total() {
		t.Fatalf("the counted run that walked %q at %d units executed %d statements, no more than the %d of the run that only built its input",
			walk, n, walked.total(), built.total())
	}
	return walked.less(built)
}

// packageNoise is the least work, in statements, a package must do at the smaller size for
// requireLinearCount to judge it by itself: below it, what a run counts in the package is not the
// walk's. A counted run counts every goroutine of its process, so the counts of two runs of the
// same input differ by the work of the process beside the walk. In the counted packages that is a
// few hundred statements, and a minute more of a run's life adds about as many: over four runs of
// each child of the walks of termListWalks, slices differed by up to 320 statements, sort by up
// to 86 and every other counted package by at most 1; and a child that only built its input and
// then slept 60 s counted about 300 statements of slices more than one that did not sleep, up to
// 141 of sort, and not one more of the others; bytes is not counted (countedWalkPackages). Work
// for each pair of a row's units passes packageNoise at every row's smaller size: the fewest units
// a row has at it is 250, 31,125 pairs.
const packageNoise = 10_000

// minCountedWork is the least total a row must count at its smaller size: five times packageNoise,
// so that the process's noise in the counted packages, which the subtraction of the run that only
// builds its input does not cancel, cannot move a linear row's growth past levelTwoWorkGrowth
// (that needs noise of twice the smaller total) or its walking run below its building one.
const minCountedWork = 5 * packageNoise

// requireLinearCount fails t when the counted work of what, at the larger of two sizes, grows
// levelTwoWorkGrowth times or more over its work at the smaller, in total and in each counted
// package that does packageNoise statements or more at the smaller size. Each such package is
// judged by itself so that a quadratic in one package fails however much linear work the others
// do: regexp holds nearly all of a judgment's statements, and beside it a pair loop of the API
// grows the total by less than the bound. A package below packageNoise at the smaller size is
// judged in the total alone. A total under minCountedWork at the smaller size fails, since its
// growth could be the process's noise and a counter that sees nothing of the work passes any
// growth. So does a run whose busiest block at the smaller size, times the square of the ratio of
// the sizes, reaches countedWrap: if that block runs once for each pair of units, its counter wraps
// at the larger size, and the remainder can read as any growth, also one above the smaller count
// and under the bound. And so does a larger total below the smaller, which is a counter that
// wrapped.
func requireLinearCount(t *testing.T, what string, sizes []int, counts []countedWork) {
	t.Helper()
	small, large := counts[0].total(), counts[1].total()
	if small < minCountedWork {
		t.Fatalf("%s of %d units counted %d statements, under minCountedWork (%d, five times packageNoise): too little to tell the walk's growth from the process's noise; give the row a larger n",
			what, sizes[0], small, minCountedWork)
	}
	if scale := float64(sizes[1]) / float64(sizes[0]); float64(counts[0].busiest)*scale*scale >= countedWrap {
		t.Fatalf("%s of %d units ran the block %s %d times, and %.0f times that, the growth of a walk for each pair at %d units, reaches 2^32, where its counter wraps: the count at %d units can be a remainder, so their growth says nothing",
			what, sizes[0], counts[0].busiestBlock, counts[0].busiest, scale*scale, sizes[1], sizes[1])
	}
	if large < small {
		t.Fatalf("%s of %d units counted %d statements and of %d counted %d, fewer: a counter that wrapped, so their growth says nothing",
			what, sizes[0], small, sizes[1], large)
	}
	t.Logf("%s: the busiest block ran %d times at %d units (%s) and %d times at %d units (%s)",
		what, counts[0].busiest, sizes[0], counts[0].busiestBlock, counts[1].busiest, sizes[1], counts[1].busiestBlock)
	requireGrowth(t, what, sizes, small, large)
	for _, pkg := range slices.Sorted(maps.Keys(counts[0].packages)) {
		if small := counts[0].packages[pkg]; small >= packageNoise {
			requireGrowth(t, what+" in "+pkg, sizes, small, counts[1].packages[pkg])
		} else {
			t.Logf("%s in %s: %d statements at %d units, under packageNoise, so judged in the total alone", what, pkg, small, sizes[0])
		}
	}
}

// requireGrowth fails t when the statements of what at the larger size, large, reach
// levelTwoWorkGrowth times those at the smaller, small.
func requireGrowth(t *testing.T, what string, sizes []int, small, large uint64) {
	t.Helper()
	grows := float64(large) / float64(small)
	t.Logf("%s: %d units: %d statements; %d units: %d statements; %.3f times", what, sizes[0], small, sizes[1], large, grows)
	if grows >= levelTwoWorkGrowth {
		t.Errorf("the work of %s grew %.3f times, from %d statements for %d units to %d for %d, want less than %d times",
			what, grows, small, sizes[0], large, sizes[1], levelTwoWorkGrowth)
	}
}

// countedWalkRun runs walk at n in the counted test binary, binary, walking it when walking is set
// and only building its input otherwise, and reads the statements the run counted from the
// coverage profile it writes. It fails t unless the run wrote countedWalkMark with want, what its
// walk found.
func countedWalkRun(t *testing.T, binary, walk string, n int, walking bool, want string, fixture []string) countedWork {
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
	work, err := profileStatements(profile)
	if err != nil {
		t.Fatal(err)
	}
	if packages, want := slices.Sorted(maps.Keys(work.packages)), slices.Sorted(slices.Values(countedWalkPackages)); !slices.Equal(packages, want) {
		t.Fatalf("%s counted the packages %v, want %v (countedWalkPackages): the counted binary's -coverpkg, api_counted_walk_binary's coverpkg under Bazel, and that list differ",
			what, packages, want)
	}
	return work
}

// profileStatements is what a coverage profile counts: the statements of each package, each
// block's statements times the times it ran, and the block that ran most often, with its count.
// Every package that holds a block has an entry, one whose blocks never ran too, so countedWalkRun
// can compare the profile's packages with countedWalkPackages.
func profileStatements(path string) (countedWork, error) {
	file, err := os.Open(path)
	if err != nil {
		return countedWork{}, err
	}
	defer file.Close()
	work := countedWork{packages: map[string]uint64{}}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return countedWork{}, fmt.Errorf("%s: a line of a block, its statements and its count wanted, got %q", path, line)
		}
		block, _, found := strings.Cut(fields[0], ":")
		if !found {
			return countedWork{}, fmt.Errorf("%s: a block's file and position wanted, got %q", path, fields[0])
		}
		slash := strings.LastIndexByte(block, '/')
		if slash < 1 {
			return countedWork{}, fmt.Errorf("%s: %q names no file of a package", path, line)
		}
		statements, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return countedWork{}, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil {
			return countedWork{}, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		work.packages[block[:slash]] += statements * count
		if count > work.busiest {
			work.busiest, work.busiestBlock = count, fields[0]
		}
	}
	return work, lines.Err()
}

// TestCountedWorkOfOneWalkOfTheList is the run of the counted build that countedWalk counts: it
// builds the input of the walk countedWalkEnv names at the n countedWalkSizeEnv names, walks it
// when countedWalkJudgeEnv is "1", and writes countedWalkMark with what the walk found. With no walk
// named it skips, as it does in every run of the package's tests but the counted build's
// (database-skips.sh's EXPECTED_SKIPS names it). The run that only builds is the one countedWalk
// subtracts, so what the two count apart is the walk's, and the work of the process beside it
// (packageNoise).
func TestCountedWorkOfOneWalkOfTheList(t *testing.T) {
	t.Parallel()
	name := os.Getenv(countedWalkEnv)
	if name == "" {
		t.Skipf("%s is unset: countedWalk runs this test in the counted test binary", countedWalkEnv)
	}
	n, err := strconv.Atoi(os.Getenv(countedWalkSizeEnv))
	if err != nil || n < 1 {
		t.Fatalf("%s = %q, want an n", countedWalkSizeEnv, os.Getenv(countedWalkSizeEnv))
	}
	var walk func() string
	switch name {
	case levelTwoJudgmentWalk:
		db, roots := countedWalkDatabase(t)
		artifact := os.Getenv(countedJudgmentArtifactEnv)
		if artifact == "" {
			t.Fatalf("%s is unset, want the artifact the parent judged", countedJudgmentArtifactEnv)
		}
		walk = func() string { return judgeLevelTwo(t, db.Pool, roots, artifact).String() }
	case twoDocumentsWalk:
		db, roots := countedWalkDatabase(t)
		root := os.Getenv(countedWalkRootEnv)
		if !slices.Contains(roots, root) {
			t.Fatalf("counted root %q is missing from the test fixture", root)
		}
		walk = func() string { return strconv.Itoa(readTwoDocumentList(t, db, roots, root)) }
	default:
		walks := termListWalks()
		index := slices.IndexFunc(walks, func(row termListWalk) bool { return row.name == name })
		if index < 0 {
			t.Fatalf("%s = %q names no walk of termListWalks", countedWalkEnv, name)
		}
		read := walks[index].walk(t, n)
		walk = func() string { return strconv.Itoa(read()) }
	}
	judge := os.Getenv(countedWalkJudgeEnv)
	answer := "built"
	if judge == "1" {
		answer = walk()
	}
	fmt.Println(countedWalkMark + countedWalkLine(name, n, judge, answer))
}

// countedWalkDatabase opens the parent's test database, which countedWalkDBEnv names, for the test,
// and reads the parent's roots from countedWalkRootsEnv: the input of a counted walk that reads the
// database.
func countedWalkDatabase(t *testing.T) (*store.Store, []string) {
	t.Helper()
	db, err := store.Open(t.Context(), os.Getenv(countedWalkDBEnv))
	if err != nil {
		t.Fatalf("open the parent's test database: %v", err)
	}
	testcleanup.Add(t, db.Pool.Close)
	roots, err := parseSpecRoots(os.Getenv(countedWalkRootsEnv))
	if err != nil || len(roots) == 0 {
		t.Fatalf("%s = %q, want the parent's roots: %v", countedWalkRootsEnv, os.Getenv(countedWalkRootsEnv), err)
	}
	return db, roots
}

// countedWalkDatabaseFixture is the fixture of a counted run that reads db, the parent's test
// database, under roots, as countedWalkDatabase reads it.
func countedWalkDatabaseFixture(db *store.Store, roots []string) []string {
	return []string{countedWalkDBEnv + "=" + db.Pool.Config().ConnString(), countedWalkRootsEnv + "=" + strings.Join(roots, ",")}
}

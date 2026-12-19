package api

import (
	"bufio"
	"context"
	"fmt"
	"maps"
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
	"github.com/sjawhar/envoy/testcheckout"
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
// that can do a scan, a sort or a match on their behalf: slices, sort, maps, strings and regexp.
// Counting only the API would treat slices.Contains or strings.Index as one step, regardless of
// how much it examines. An assembly routine under strings (IndexByte, the byte compares) holds no
// statement and counts as the one statement that calls it, so a scan repeated per text still
// counts once a call. bytes is left out: every counted run is this package's test binary, which
// links nats-server (TestMain, testnats.Main), and nats-server's server/pse, from its init, runs
// bytes.Fields over /proc/<pid>/stat once a second for as long as the process lives (periodic),
// so a run's statements of bytes grow with its wall time and not with its walk. A call from a
// counted package into bytes counts as the one statement that makes it. The specform tests
// separately count document parsing so that its cost does not hide a repeated list walk.
var countedWalkPackages = []string{
	"github.com/sjawhar/envoy/internal/dispatch/api",
	"github.com/sjawhar/envoy/internal/dispatch/text",
	"slices", "sort", "maps", "strings", "regexp",
}

// countedWalkBuild is this process's one counted test binary (countedWalkBinary): the first test
// that counts builds it, into a directory of the process's own that TestMain removes once every
// test has ended (removeCountedWalkBuild), and each test that counts runs in it (BUILD.bazel's
// NORACE_COUNTED lists them).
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
// in the directory countedWalkGo runs go in, and returns what it wrote on both streams. A run that
// does not end before the shared wait's end (testwait.Context), or that ends with an error, fails t
// with what it wrote. The counted child starts no process, so no other process holds this output
// open.
func countedWalkCommand(t *testing.T, what string, env []string, binary string, args ...string) string {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = testcheckout.Dir(t)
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

// countedWork is the statements a counted run executed, by the package of countedWalkPackages that
// holds them (the directory of the block's file in the coverage profile: an import path for this
// module, the package's own path for the standard library).
type countedWork map[string]uint64

// total is the statements of every package of work.
func (work countedWork) total() uint64 {
	var total uint64
	for _, statements := range work {
		total += statements
	}
	return total
}

// less is the work of the run that walked, work, less that of the run that only built its input,
// built, package by package. A package the walking run executed less of than the building one did
// is one the walk added nothing to, and counts none.
func (work countedWork) less(built countedWork) countedWork {
	walked := countedWork{}
	for pkg, statements := range work {
		if before := built[pkg]; statements > before {
			walked[pkg] = statements - before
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
// growth, and so does a larger total below the smaller, which is a counter that wrapped.
func requireLinearCount(t *testing.T, what string, sizes []int, counts []countedWork) {
	t.Helper()
	small, large := counts[0].total(), counts[1].total()
	if small < minCountedWork {
		t.Fatalf("%s of %d units counted %d statements, under minCountedWork (%d, five times packageNoise): too little to tell the walk's growth from the process's noise; give the row a larger n",
			what, sizes[0], small, minCountedWork)
	}
	if large < small {
		t.Fatalf("%s of %d units counted %d statements and of %d counted %d, fewer: a counter that wrapped, so their growth says nothing",
			what, sizes[0], small, sizes[1], large)
	}
	requireGrowth(t, what, sizes, small, large)
	for _, pkg := range slices.Sorted(maps.Keys(counts[0])) {
		if small := counts[0][pkg]; small >= packageNoise {
			requireGrowth(t, what+" in "+pkg, sizes, small, counts[1][pkg])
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
	return work
}

// profileStatements is the statements a coverage profile counts, by package: each block's
// statements times the times it ran.
func profileStatements(path string) (countedWork, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	work := countedWork{}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s: a line of a block, its statements and its count wanted, got %q", path, line)
		}
		block, _, found := strings.Cut(fields[0], ":")
		if !found {
			return nil, fmt.Errorf("%s: a block's file and position wanted, got %q", path, fields[0])
		}
		statements, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		work[pathpkg.Dir(block)] += statements * count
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
		t.Skipf("%s is unset: countedWalkBinary's walks run this test in their counted test binary", countedWalkEnv)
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

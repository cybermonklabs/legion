package specform

import (
	"bufio"
	"fmt"
	"hash/fnv"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/countedtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The work table (work_test.go) counts the work of a judgment with Go's coverage counters, as
// pmdoc's heavy-bodies rows count a parse's (pmdoc/heavy_bodies_test.go): countedBinary is this
// package's tests built once for the table with a counter in each basic block of every package this
// one imports outside the standard library, and in this one (countedPackages), and a row runs its
// judgment in that binary as a child process (TestCountedWorkOfOneJudgment), selected by the
// environment countedRun sets. The child runs twice at each size: once to build the judgment's
// input alone, and once to build it and judge it. The work of the judgment is the statements of
// each block times the times it ran, summed over the coverage profile the second run writes, less
// the same sum over the first's, so the start of the binary and the building of the input are
// never the judgment's work. Each run writes its profile, and the counter files the profile is
// made from, in directories of its own, so the rows, which run at once, and the runs of one row
// share no file and count nothing of another run. A run that judged answers what it found
// (findingsAnswer), and the row fails unless that is what this build's own judgment of the same
// text found: a counter that changed what a package reads would count another path.

// The environment TestCountedWorkOfOneJudgment reads: the row of the work table, the n of its text,
// and whether to judge the text ("1") or only build it ("0").
const (
	countedRowEnv   = "SPECFORM_COUNTED_ROW"
	countedSizeEnv  = "SPECFORM_COUNTED_SIZE"
	countedJudgeEnv = "SPECFORM_COUNTED_JUDGE"
)

// countedMark begins the line a counted run writes once it has run: the row, the n, whether it
// judged, and what its judgment answered (findingsAnswer), or "built" for a run that judged
// nothing. A run that writes no such line ran nothing, and the row is refused rather than read as
// a run that executed nothing.
const countedMark = "specform counted run: "

// countedBinaryEnv names, under Bazel, the runfiles path of the counted test binary the target
// declares: :specform_counted_test_binary in its data and its $(rlocationpath) here.
const countedBinaryEnv = "SPECFORM_COUNTED_TEST_BINARY"

// steImportPath is the package whose walks the work table counts, which every set of counted
// packages and every profile of a counted run must name.
const steImportPath = "github.com/sjawhar/envoy/internal/dispatch/specform/ste"

// countedBuild is the counted test binary, the packages its counters count, and those each of its
// profiles names (countedtest.Inventory).
type countedBuild struct {
	binary    string
	packages  map[string]bool
	inventory map[string]bool
}

// countedWrap is the count at which a block's counter wraps: the coverage counters are 32 bits wide
// (cmd/cover), and no build widens them, so a block run countedWrap times or more reads as the
// remainder.
const countedWrap = 1 << 32

// countedJudgment is the count of one judgment at one n: the statements it ran in countedPackages,
// less those of the run that only built its input, and the block that ran most often in the run
// that judged, with its count.
type countedJudgment struct {
	statements   uint64
	busiest      uint64
	busiestBlock string
}

// countedBinary is this package's test binary with coverage counters in countedPackages, and those
// packages.
//
// Under Bazel it is the binary the target declares (countedBinaryEnv, countedtest.Declared), which
// a build action made (bazel/go/cover_test_binary.bzl), whose packages are exactly the ones its
// build lists from this package's imports (countedtest.CountedImports), and the test builds none.
//
// Under go test it is built here, into t's temporary directory: `go test -c` with -covermode=atomic,
// the one mode a GOFLAGS of -race, which reaches this build, allows. The build reads the environment
// and none of the flags this build was given (-race, -tags), and it reads the packages it counts
// from their files on disk, through no -overlay (pmdoc's heavy_bodies_test.go found that a coverage
// build applies none to the packages it puts counters in), so a change of the code under test, such
// as a planted walk, is made in the tree.
func countedBinary(t *testing.T) countedBuild {
	t.Helper()
	if binary, declared, err := countedtest.Declared(countedBinaryEnv); declared {
		if err != nil {
			t.Fatal(err)
		}
		listed, err := countedtest.CountedImports(binary)
		if err != nil {
			t.Fatal(err)
		}
		return withInventory(t, countedBuild{binary: binary, packages: checkedPackages(t, "specform_counted_test_binary's list", slices.Collect(maps.Keys(listed)))})
	}
	packages := countedPackages(t)
	binary := filepath.Join(t.TempDir(), "specform.test")
	countedCommand(t, "the build of the counted test binary", nil, "go", "test", "-c", "-o", binary,
		"-covermode=atomic", "-coverpkg="+strings.Join(slices.Sorted(maps.Keys(packages)), ","), ".")
	return withInventory(t, countedBuild{binary: binary, packages: packages})
}

// withInventory is counted with the packages its binary's run of no test names, failing t on one of
// those the binary does not count.
func withInventory(t *testing.T, counted countedBuild) countedBuild {
	t.Helper()
	inventory, err := countedtest.Inventory(counted.binary, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range slices.Sorted(maps.Keys(inventory)) {
		if !counted.packages[pkg] {
			t.Fatalf("the counted test binary's run of no test names %s, which is not one of the %d packages it counts", pkg, len(counted.packages))
		}
	}
	counted.inventory = inventory
	return counted
}

// countedPackages are the packages whose statements the work table counts: this one and every
// package outside the standard library that it imports, directly or through another (go list
// -deps): ste, the reader (pmdoc), goldmark with its extensions, the server's reference grammar
// (text), golang.org/x/text and the rest.
func countedPackages(t *testing.T) map[string]bool {
	t.Helper()
	listed := countedCommand(t, "go list of the packages this one imports", nil, "go", "list", "-deps",
		"-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	var packages []string
	for _, line := range strings.Split(listed, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			packages = append(packages, line)
		}
	}
	return checkedPackages(t, "go list -deps", packages)
}

// checkedPackages is packages, which source named, as a set, failing t unless it holds ste, whose
// walks the work table counts.
func checkedPackages(t *testing.T, source string, packages []string) map[string]bool {
	t.Helper()
	if !slices.Contains(packages, steImportPath) {
		t.Fatalf("%s named %q, without ste, whose walks the work table counts", source, packages)
	}
	set := make(map[string]bool, len(packages))
	for _, pkg := range packages {
		set[pkg] = true
	}
	return set
}

// countedCommand runs name with args, and env added to the test's own, in the test's working
// directory (under go test the package's, where go builds it), and returns what it wrote.
// A run that does not end before the shared wait's end (testwait.Context), or that ends with an
// error, fails t with what it wrote. At the shared wait's end the context kills the run, and
// CombinedOutput returns once its output closes: the go command's own steps write to pipes of the
// go command, and the counted build starts no process, so no other process holds that output
// open, and nothing bounds the wait for it but the run's end.
func countedCommand(t *testing.T, what string, env []string, name string, args ...string) string {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("testwait: %s: gave up waiting for %s at the shared wait's margin before the test binary's deadline; its output:\n%s",
			t.Name(), what, out)
	}
	if err != nil {
		t.Fatalf("%s: %v; its output:\n%s", what, err, out)
	}
	return string(out)
}

// countedWork counts row's judgment at n in the counted test binary, counted: the run that builds
// its input and judges it, less the run that only builds it. want is what this build's own
// judgment of that text answered (findingsAnswer), which the counted build's must be.
func countedWork(t *testing.T, counted countedBuild, row string, n int, want string) countedJudgment {
	t.Helper()
	built := countedRun(t, counted, row, n, false, "built")
	judged := countedRun(t, counted, row, n, true, want)
	if judged.statements < built.statements {
		t.Fatalf("the counted run that judged %d units executed %d statements, fewer than the %d of the run that only built them",
			n, judged.statements, built.statements)
	}
	judged.statements -= built.statements
	return judged
}

// countedRun runs row's judgment at n in the counted test binary, counted, judging its text when
// judge is set and only building it otherwise, and reads the statements the run counted and its
// busiest block from the coverage profile the run writes. It fails t unless the run wrote
// countedMark with want, what its judgment answered, and unless the profile names exactly the
// packages of the binary's inventory (profileCounts). The run writes its profile, and the raw
// counter files it makes the profile from (-test.gocoverdir), in directories made for it here
// (t.TempDir): the binary makes its profile from every counter file of its build in its counter
// directory, so a run that shared one with another run, of its own row or of a row that runs at the
// same time, would count that run's statements as its own.
func countedRun(t *testing.T, counted countedBuild, row string, n int, judge bool, want string) countedJudgment {
	t.Helper()
	profile := filepath.Join(t.TempDir(), "profile.out")
	what := fmt.Sprintf("the counted run of %d units", n)
	judging := "0"
	if judge {
		judging = "1"
	} else {
		what += ", building them alone"
	}
	out := countedCommand(t, what, []string{countedRowEnv + "=" + row, countedSizeEnv + "=" + strconv.Itoa(n),
		countedJudgeEnv + "=" + judging}, counted.binary, "-test.run=^TestCountedWorkOfOneJudgment$", "-test.count=1",
		"-test.coverprofile="+profile, "-test.gocoverdir="+t.TempDir())
	if line := countedMark + countedLine(row, n, judging, want); !strings.Contains(out, line) {
		t.Fatalf("%s did not write %q: it ran nothing, or a counter changed what it reads, so its count is of another path:\n%s",
			what, line, out)
	}
	run, err := profileCounts(profile, counted.inventory)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// countedLine is the line TestCountedWorkOfOneJudgment writes after countedMark.
func countedLine(row string, n int, judging, answer string) string {
	return fmt.Sprintf("%s|%d|%s: %s", row, n, judging, answer)
}

// findingsAnswer is what a judgment answered, as a counted run writes it and as this build compares
// it: how many findings, and a digest of every field of each, in their order.
func findingsAnswer(found []Finding) string {
	digest := fnv.New64a()
	for _, finding := range found {
		fmt.Fprintf(digest, "%q %q %q %q %q %q\n", finding.Node, finding.Kind, finding.Where, finding.Rule, finding.Detail, finding.Excerpt)
	}
	return fmt.Sprintf("%d findings, digest %016x", len(found), digest.Sum64())
}

// profileCounts is what a coverage profile counts: each block's statements times the times it ran,
// summed, and the block that ran most often, with its count. It refuses a profile of another mode
// than the counted build's atomic, and one that does not name exactly the packages of inventory
// (countedtest.Inventory: those every profile of the binary names): such a profile counts something
// else.
func profileCounts(profile string, inventory map[string]bool) (countedJudgment, error) {
	file, err := os.Open(profile)
	if err != nil {
		return countedJudgment{}, err
	}
	defer file.Close()
	var counted countedJudgment
	named := make(map[string]bool, len(inventory))
	lines := bufio.NewScanner(file)
	if !lines.Scan() || lines.Text() != "mode: atomic" {
		return countedJudgment{}, fmt.Errorf("%s: the first line is %q, want mode: atomic, the counted build's mode", profile, lines.Text())
	}
	for lines.Scan() {
		line := lines.Text()
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.Contains(fields[0], ":") {
			return countedJudgment{}, fmt.Errorf("%s: a line of a block, its statements and its count wanted, got %q", profile, line)
		}
		pkg := path.Dir(fields[0][:strings.LastIndex(fields[0], ":")])
		if !inventory[pkg] {
			return countedJudgment{}, fmt.Errorf("%s counts %s, which this binary's run of no test does not, so it is another build's profile", profile, pkg)
		}
		named[pkg] = true
		stmts, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return countedJudgment{}, fmt.Errorf("%s: %q: %w", profile, line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil {
			return countedJudgment{}, fmt.Errorf("%s: %q: %w", profile, line, err)
		}
		counted.statements += stmts * count
		if count > counted.busiest {
			counted.busiest, counted.busiestBlock = count, fields[0]
		}
	}
	if err := lines.Err(); err != nil {
		return countedJudgment{}, err
	}
	for _, pkg := range slices.Sorted(maps.Keys(inventory)) {
		if !named[pkg] {
			return countedJudgment{}, fmt.Errorf("%s names no block of %s, which this binary's run of no test names, so it counts another set", profile, pkg)
		}
	}
	return counted, nil
}

func TestACountedProfileThatLacksACountedPackageIsRefused(t *testing.T) {
	t.Parallel()
	inventory := map[string]bool{
		"github.com/sjawhar/envoy/internal/dispatch/specform": true,
		steImportPath:                     true,
		"github.com/yuin/goldmark/parser": true,
	}
	whole := []string{
		"mode: atomic",
		"github.com/sjawhar/envoy/internal/dispatch/specform/judge.go:1.1,2.2 3 4",
		steImportPath + "/walk.go:3.1,4.2 2 7",
		"github.com/yuin/goldmark/parser/parser.go:5.1,6.2 1 0",
	}
	write := func(lines []string) string {
		profile := filepath.Join(t.TempDir(), "cover.out")
		if err := os.WriteFile(profile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return profile
	}
	counted, err := profileCounts(write(whole), inventory)
	if err != nil || counted.statements != 3*4+2*7 || counted.busiest != 7 {
		t.Errorf("a profile naming every package of the inventory: %d statements, busiest %d, %v; want %d, 7 and no error", counted.statements, counted.busiest, err, 3*4+2*7)
	}
	_, err = profileCounts(write(whole[:3]), inventory)
	if want := "names no block of github.com/yuin/goldmark/parser"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a profile without goldmark/parser's block: %v, want a refusal that %s", err, want)
	}
}

// TestCountedWorkOfOneJudgment is the run of the counted build that the work table counts: it
// builds the text of the row countedRowEnv names at the n countedSizeEnv names, judges it when
// countedJudgeEnv is "1", and writes countedMark with what it answered. With no row named it
// skips.
func TestCountedWorkOfOneJudgment(t *testing.T) {
	name := os.Getenv(countedRowEnv)
	if name == "" {
		t.Skipf("%s is unset: the work table runs this test in its counted test binary", countedRowEnv)
	}
	rows := workTable()
	index := slices.IndexFunc(rows, func(row workRow) bool { return row.name == name })
	if index < 0 {
		t.Fatalf("%s = %q names no row of the work table", countedRowEnv, name)
	}
	n, err := strconv.Atoi(os.Getenv(countedSizeEnv))
	if err != nil || n < 1 {
		t.Fatalf("%s = %q, want an n", countedSizeEnv, os.Getenv(countedSizeEnv))
	}
	judging := os.Getenv(countedJudgeEnv)
	judgment := rows[index].judge(t, n)
	answer := "built"
	if judging == "1" {
		answer = findingsAnswer(judgment())
	}
	fmt.Println(countedMark + countedLine(name, n, judging, answer))
}

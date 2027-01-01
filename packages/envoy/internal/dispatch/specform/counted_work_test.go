package specform

import (
	"bufio"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"github.com/cybermonklabs/legion/packages/envoy/testgo"
)

// The work table (work_test.go) counts the work of a judgment with Go's coverage counters, as
// pmdoc's heavy-bodies rows count a parse's (pmdoc/heavy_bodies_test.go): countedBinary builds
// this package's tests once for the table with a counter in each basic block of every package this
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

// countedBinary builds this package's test binary with coverage counters in countedPackages into
// t's temporary directory and returns its path: `go test -c` with -covermode=atomic, the one mode
// a GOFLAGS of -race, which reaches this build, allows. The build reads the environment and, of the
// flags this build was given, only -tags (testcheckout.Tags), and it reads the packages it counts
// from their files on disk, through no -overlay (pmdoc's heavy_bodies_test.go found that a coverage
// build applies none to the packages it puts counters in), so a change of the code under test, such
// as a planted walk, is made in the tree.
func countedBinary(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		rel := os.Getenv("SPECFORM_COUNTED_BINARY")
		if rel == "" {
			t.Fatal("SPECFORM_COUNTED_BINARY is unset; run specform_counted_test with the declared binary")
		}
		return filepath.Join(root, filepath.FromSlash(rel))
	}
	binary := filepath.Join(t.TempDir(), "specform.test")
	countedGo(t, "the build of the counted test binary", "test", "-c", "-tags", testcheckout.Tags, "-o", binary,
		"-covermode=atomic", "-coverpkg="+strings.Join(countedPackages(t), ","), ".")
	return binary
}

// countedPackages are the packages whose statements the work table counts: this one and every
// package outside the standard library that it imports, directly or through another (go list
// -deps): ste, the reader (pmdoc), goldmark with its extensions, the server's reference grammar
// (text), golang.org/x/text and the rest.
func countedPackages(t *testing.T) []string {
	t.Helper()
	listed := countedGo(t, "go list of the packages this one imports", "list", "-tags", testcheckout.Tags, "-deps",
		"-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	var packages []string
	for _, line := range strings.Split(listed, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			packages = append(packages, line)
		}
	}
	if !slices.Contains(packages, "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform/ste") {
		t.Fatalf("go list -deps named %q, without ste, whose walks the work table counts", packages)
	}
	return packages
}

// countedGo runs go with args in the checkout (testcheckout) and returns its standard output alone,
// so download diagnostics never become -coverpkg patterns. A run that does not end before the
// shared wait's end (testwait.Context), or that ends with an error, fails t with what go wrote.
func countedGo(t *testing.T, what string, args ...string) string {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = testcheckout.Dir(t)
	out, ended, err := testgo.OutputWithin(ctx, cmd)
	if ended {
		t.Fatalf("testwait: %s: gave up waiting for %s at the shared wait's margin before the test binary's deadline: %v",
			t.Name(), what, err)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return string(out)
}

// countedCommand runs binary, a counted child, with args and env added to the test's own, and
// returns what it wrote on both streams. A run that does not end before the shared wait's end
// (testwait.Context), or that ends with an error, fails t with what it wrote. The counted child
// starts no process, so no other process holds this output open.
func countedCommand(t *testing.T, what string, env []string, binary string, args ...string) string {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("testwait: %s: gave up waiting for %s at the shared wait's margin before the test binary's deadline: %v; its output:\n%s",
			t.Name(), what, err, out)
	}
	if err != nil {
		t.Fatalf("%s: %v; its output:\n%s", what, err, out)
	}
	return string(out)
}

// countedWork counts row's judgment at n in the counted test binary, binary: the run that builds
// its input and judges it, less the run that only builds it. want is what this build's own
// judgment of that text answered (findingsAnswer), which the counted build's must be.
func countedWork(t *testing.T, binary, row string, n int, want string) countedJudgment {
	t.Helper()
	built := countedRun(t, binary, row, n, false, "built")
	judged := countedRun(t, binary, row, n, true, want)
	if judged.statements < built.statements {
		t.Fatalf("the counted run that judged %d units executed %d statements, fewer than the %d of the run that only built them",
			n, judged.statements, built.statements)
	}
	judged.statements -= built.statements
	return judged
}

// countedRun runs row's judgment at n in the counted test binary, binary, judging its text when
// judge is set and only building it otherwise, and reads the statements the run counted and its
// busiest block from the coverage profile the run writes. It fails t unless the run wrote
// countedMark with want, what its judgment answered. The run writes its profile, and the raw
// counter files it makes the profile from (-test.gocoverdir), in directories made for it here
// (t.TempDir): the binary makes its profile from every counter file of its build in its counter
// directory, so a run that shared one with another run, of its own row or of a row that runs at
// the same time, would count that run's statements as its own.
func countedRun(t *testing.T, binary, row string, n int, judge bool, want string) countedJudgment {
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
		countedJudgeEnv + "=" + judging}, binary, "-test.run=^TestCountedWorkOfOneJudgment$", "-test.count=1",
		"-test.coverprofile="+profile, "-test.gocoverdir="+t.TempDir())
	if line := countedMark + countedLine(row, n, judging, want); !strings.Contains(out, line) {
		t.Fatalf("%s did not write %q: it ran nothing, or a counter changed what it reads, so its count is of another path:\n%s",
			what, line, out)
	}
	run, err := profileCounts(profile)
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
// summed, and the block that ran most often, with its count.
func profileCounts(path string) (countedJudgment, error) {
	file, err := os.Open(path)
	if err != nil {
		return countedJudgment{}, err
	}
	defer file.Close()
	var counted countedJudgment
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		line := lines.Text()
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return countedJudgment{}, fmt.Errorf("%s: a line of a block, its statements and its count wanted, got %q", path, line)
		}
		stmts, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return countedJudgment{}, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		count, err := strconv.ParseUint(fields[2], 10, 64)
		if err != nil {
			return countedJudgment{}, fmt.Errorf("%s: %q: %w", path, line, err)
		}
		counted.statements += stmts * count
		if count > counted.busiest {
			counted.busiest, counted.busiestBlock = count, fields[0]
		}
	}
	return counted, lines.Err()
}

func TestMain(m *testing.M) {
	if os.Getenv(countedRowEnv) == "" {
		testwait.SkipChildTests("TestCountedWorkOfOneJudgment")
	}
	os.Exit(testwait.Run(m))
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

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

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

// Separate runs subtract process startup and input construction from the judgment's work.
// Comparing findings with the uninstrumented build keeps the counters on the same path.

const (
	countedRowEnv   = "SPECFORM_COUNTED_ROW"
	countedSizeEnv  = "SPECFORM_COUNTED_SIZE"
	countedJudgeEnv = "SPECFORM_COUNTED_JUDGE"
)

const countedMark = "specform counted run: "

// Coverage counters are 32 bits; their remainders cannot prove a work bound after a wrap.
const countedWrap = 1 << 32

type countedJudgment struct {
	statements   uint64
	busiest      uint64
	busiestBlock string
}

func countedBinary(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		rel := os.Getenv("SPECFORM_COUNTED_BINARY")
		if rel == "" {
			t.Fatal("SPECFORM_COUNTED_BINARY is unset; run a specform_counted_*_test target with the declared binary")
		}
		return filepath.Join(root, filepath.FromSlash(rel))
	}
	binary := filepath.Join(t.TempDir(), "specform.test")
	countedGo(t, "the build of the counted test binary", "test", "-c", "-o", binary,
		"-covermode=atomic", "-coverpkg="+strings.Join(countedPackages(t), ","), ".")
	return binary
}

func countedPackages(t *testing.T) []string {
	t.Helper()
	listed := countedGo(t, "go list of the packages this one imports", "list", "-deps",
		"-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".")
	var packages []string
	for _, line := range strings.Split(listed, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			packages = append(packages, line)
		}
	}
	if !slices.Contains(packages, "github.com/sjawhar/envoy/internal/dispatch/specform/ste") {
		t.Fatalf("go list -deps named %q, without ste, whose walks the work table counts", packages)
	}
	return packages
}

func countedGo(t *testing.T, what string, args ...string) string {
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = testcheckout.Dir(t)
	out, err := testgo.Output(cmd)
	if ctx.Err() != nil {
		if err == nil {
			err = fmt.Errorf("%s exited 0; its standard output:\n%s", cmd, out)
		}
		t.Fatalf("testwait: %s: gave up waiting for %s at the shared wait's margin before the test binary's deadline: %v",
			t.Name(), what, err)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return string(out)
}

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

// Each child needs its own counter directory: testing includes every counter file of the build
// when it writes a profile, so a shared directory would add the work of other runs.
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

func countedLine(row string, n int, judging, answer string) string {
	return fmt.Sprintf("%s|%d|%s: %s", row, n, judging, answer)
}

func findingsAnswer(found []Finding) string {
	digest := fnv.New64a()
	for _, finding := range found {
		fmt.Fprintf(digest, "%q %q %q %q %q %q\n", finding.Node, finding.Kind, finding.Where, finding.Rule, finding.Detail, finding.Excerpt)
	}
	return fmt.Sprintf("%d findings, digest %016x", len(found), digest.Sum64())
}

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

func TestCountedWorkOfOneJudgment(t *testing.T) {
	name := os.Getenv(countedRowEnv)
	if name == "" {
		t.Skipf("%s is unset: the work table runs this test in its counted test binary", countedRowEnv)
	}
	var selected *workRow
	for _, rows := range workTable() {
		for index := range rows {
			if rows[index].name == name {
				if selected != nil {
					t.Fatalf("%s = %q names more than one row of the work table", countedRowEnv, name)
				}
				selected = &rows[index]
			}
		}
	}
	if selected == nil {
		t.Fatalf("%s = %q names no row of the work table", countedRowEnv, name)
	}
	n, err := strconv.Atoi(os.Getenv(countedSizeEnv))
	if err != nil || n < 1 {
		t.Fatalf("%s = %q, want an n", countedSizeEnv, os.Getenv(countedSizeEnv))
	}
	judging := os.Getenv(countedJudgeEnv)
	judgment := selected.judge(t, n)
	answer := "built"
	if judging == "1" {
		answer = findingsAnswer(judgment())
	}
	fmt.Println(countedMark + countedLine(name, n, judging, answer))
}

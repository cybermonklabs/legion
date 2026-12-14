package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countingQueryer is q with a count of the statements a judgment sends through it, each statement
// of a batch among them.
type countingQueryer struct {
	q          queryer
	statements int
}

func (c *countingQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.statements++
	return c.q.QueryRow(ctx, sql, args...)
}

func (c *countingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	return c.q.Query(ctx, sql, args...)
}

func (c *countingQueryer) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	c.statements += batch.Len()
	return c.q.SendBatch(ctx, batch)
}

// levelTwoWorkGrowth is how many times the work of a judgment may grow when its document grows
// four times: work in proportion to the statements grows about four times, and work for each pair
// of texts about sixteen.
const levelTwoWorkGrowth = 6

// A document of the size of level two, 301 statements that all break the form, and the same
// document with every statement clean, is judged in work in proportion to its statements. The
// judgment (specFormOf) of a document of four times as many statements sends as many statements to
// the database, so it reads the database once for the document and not once for each text, and
// its work grows less than levelTwoWorkGrowth times, so it does no work for each pair of texts.
// Coverage counters count the API, the form and its non-standard-library dependencies, and the
// standard-library scan and sort helpers. Each child opens the parent's settled database without
// a document service or background workers. The setup-only count is subtracted from the count
// of setup plus one judgment; no clock decides the result. The SQL count bounds database work.
// Both sizes stand under the root before either is judged. The race build counts no work, as the
// walks of the list of terms do (raceEnabled): the plain run that api_norace_test makes of it does.
// Through the request route, the broken document of 301 statements is refused, and the clean one
// opens.
func TestALevelTwoSizedDocumentIsJudgedInWorkInProportionToItsStatements(t *testing.T) {
	t.Parallel()
	var binary string
	if !raceEnabled {
		binary = countedJudgmentBinary(t)
	}
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	served := tree.deps.SpecForm
	if !slices.Equal(served.roots, []string{tree.root}) ||
		!reflect.DeepEqual(served.origins, text.ServerOrigins(testServerURL, nil, nil)) {
		t.Fatalf("the counted fixture must use root %q and only origin %q", tree.root, testServerURL)
	}
	const scale = 4
	sizes := []int{301, scale * 301}
	for _, test := range []struct {
		name, body string
		broken     bool
	}{
		{name: "broken", body: formFaults[0].broken, broken: true},
		{name: "clean", body: "Dispatch shows the person each question."},
	} {
		t.Run(test.name, func(t *testing.T) {
			issues := map[int]formIssue{}
			for _, count := range sizes {
				var spec strings.Builder
				spec.WriteString("# Level two\n")
				for index := 1; index <= count; index++ {
					fmt.Fprintf(&spec, "\n:::requirement{#statement-%d}\n%s\n:::\n", index, test.body)
				}
				issues[count] = createFormIssue(t, tree.handler, tree.root, fmt.Sprintf("Level two sized, %d statements: %s", count, test.name), spec.String())
				awaitSettled(t, tree.database, issues[count].PrimaryArtifactID)
			}
			statements := map[int]int{}
			findings := map[int]int{}
			for _, count := range sizes {
				documents := []model.AskApprovalDocument{{ArtifactID: issues[count].PrimaryArtifactID, Name: "spec.md", Version: 1}}
				counter := &countingQueryer{q: tree.database.Pool}
				result, err := served.specFormOf(context.Background(), counter, documents, specform.ActRequest)
				if err != nil {
					t.Fatalf("judge %d statements: %v", count, err)
				}
				findings[count] = len(result.refusing())
				if want := map[bool]int{true: count, false: 0}[test.broken]; findings[count] != want {
					t.Fatalf("the judgment of %d statements has %d findings, want %d", count, findings[count], want)
				}
				statements[count] = counter.statements
			}
			small, large := sizes[0], sizes[1]
			if statements[small] == 0 {
				t.Fatal("the judgment sent no statement to the database, so this test counts nothing")
			}
			if statements[large] != statements[small] {
				t.Errorf("the judgment sent %d statements for %d statements and %d for %d, want the same count",
					statements[large], large, statements[small], small)
			}
			if raceEnabled {
				t.Logf("the judgment sent %d statements at both sizes; the race build counts no work, the plain run does", statements[small])
			} else {
				work := map[int]uint64{}
				for _, count := range sizes {
					fixture := []string{
						countedWalkDBEnv + "=" + tree.database.Pool.Config().ConnString(),
						countedWalkRootsEnv + "=" + strings.Join(served.roots, ","),
						countedJudgmentOriginsEnv + "=" + served.origins.Canonical(),
						countedJudgmentArtifactEnv + "=" + issues[count].PrimaryArtifactID,
						countedJudgmentVersionEnv + "=1",
						countedJudgmentNameEnv + "=spec.md",
					}
					want := fmt.Sprintf("findings=%d statements=%d", findings[count], statements[count])
					work[count] = countedJudgmentWork(t, binary, count, want, fixture)
				}
				smallWork, largeWork := work[small], work[large]
				grows := float64(largeWork) / float64(smallWork)
				t.Logf("small=%d statements: work=%d SQL=%d; large=%d statements: work=%d SQL=%d; ratio=%.3f",
					small, smallWork, statements[small], large, largeWork, statements[large], grows)
				if grows >= levelTwoWorkGrowth {
					t.Errorf("the work of the judgment grew %.3f times, from %d for %d statements to %d for %d, want less than %d times",
						grows, smallWork, small, largeWork, large, levelTwoWorkGrowth)
				}
			}
			want := map[bool]int{true: http.StatusConflict, false: http.StatusCreated}[test.broken]
			if response := requestFormApproval(t, tree.handler, issues[small].PrimaryArtifactID, nil); response.Code != want {
				t.Fatalf("request of %d statements: status=%d, want %d", small, response.Code, want)
			}
		})
	}
}

// A judgment under a root reads the latest approved version of each other covered document under
// that root, for the names of the system that those versions define, in one statement to the
// database: a judgment under a root of 4 approved documents sends as many statements as one under
// a root of 1, and so does one under 7. Each approved document defines one component, and the
// judgment reads the name of each.
func TestAJudgmentReadsTheApprovedDocumentsUnderItsRootInOneStatement(t *testing.T) {
	t.Parallel()
	tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1"})
	served := tree.deps.SpecForm
	approved := 0
	approve := func(count int) {
		for ; approved < count; approved++ {
			spec := fmt.Sprintf("# Components\n\n## Part %d (component `part-%d`)\n\nThe server keeps each issue and each document.\n", approved, approved)
			issue := createFormIssue(t, tree.handler, tree.root, fmt.Sprintf("Approved %d", approved), spec)
			awaitSettled(t, tree.database, issue.PrimaryArtifactID)
			if response := reviewFormDocument(t, tree.handler, issue.PrimaryArtifactID, "approved", ""); response.Code != http.StatusCreated {
				t.Fatalf("approve document %d: status=%d body=%s", approved, response.Code, response.Body.String())
			}
		}
	}
	judged := createFormIssue(t, tree.handler, tree.root, "The judged document",
		"# Spec\n\n:::requirement{#judged}\nDispatch shows the person each question.\n:::\n")
	awaitSettled(t, tree.database, judged.PrimaryArtifactID)
	documents := []model.AskApprovalDocument{{ArtifactID: judged.PrimaryArtifactID, Name: "spec.md", Version: 1}}
	sent := map[int]int{}
	for _, count := range []int{1, 4, 7} {
		approve(count)
		read, err := served.approvedSpecTexts(context.Background(), tree.database.Pool, tree.root)
		if err != nil {
			t.Fatalf("read the approved documents under a root of %d: %v", count, err)
		}
		if names := read.systemNames(map[string]bool{judged.PrimaryArtifactID: true}); len(names) != count {
			t.Fatalf("under a root of %d approved documents the judgment read the names %q, want %d", count, names, count)
		}
		counter := &countingQueryer{q: tree.database.Pool}
		if _, err := served.specFormOf(context.Background(), counter, documents, specform.ActRequest); err != nil {
			t.Fatalf("judge under a root of %d approved documents: %v", count, err)
		}
		sent[count] = counter.statements
	}
	t.Logf("statements sent for 1, 4 and 7 approved documents: %v", sent)
	if sent[4] != sent[1] || sent[7] != sent[1] {
		t.Errorf("the judgment sent %v statements for 1, 4 and 7 approved documents under its root, want one count for all three", sent)
	}
}

// countedJudgmentBuild is separate from the list-walk build: judging must also count parsing,
// STE and goldmark, without adding their work to the list-walk controls.
var countedJudgmentBuild struct {
	once   sync.Once
	dir    string
	binary string
	failed string
}

func countedJudgmentBinary(t *testing.T) string {
	t.Helper()
	build := &countedJudgmentBuild
	build.once.Do(func() {
		packages, err := countedJudgmentPackages(testwait.Context(t))
		if err != nil {
			build.failed = err.Error()
			return
		}
		dir, err := os.MkdirTemp("", "dispatch-counted-judgment-")
		if err != nil {
			build.failed = fmt.Sprintf("make the directory of the counted judgment binary: %v", err)
			return
		}
		build.dir = dir
		binary := filepath.Join(dir, "api.test")
		out, err := countedWalkOutput(testwait.Context(t), []string{"CGO_ENABLED=0"}, "go",
			"test", "-c", "-race=false", "-vet=off", "-cover", "-covermode=atomic",
			"-coverpkg="+strings.Join(packages, ","), "-o", binary, ".")
		if err != nil {
			build.failed = fmt.Sprintf("build the counted judgment binary: %v; its output:\n%s", err, out)
			return
		}
		build.binary = binary
	})
	if build.failed != "" {
		t.Fatal(build.failed)
	}
	return build.binary
}

// Resolve the form's dependency graph from the module root. Driver counters would count
// connection-pool goroutines rather than the judgment; SQL statements are counted separately.
func countedJudgmentPackages(ctx context.Context) ([]string, error) {
	listed, err := countedWalkOutput(ctx, []string{"CGO_ENABLED=0"}, "go", "-C", "../../..",
		"list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./internal/dispatch/specform")
	if err != nil {
		return nil, fmt.Errorf("list the judgment's counted packages: %w; its output:\n%s", err, listed)
	}
	packages := slices.Clone(countedWalkPackages)
	for line := range strings.SplitSeq(listed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "github.com/jackc/pgx") || strings.HasPrefix(line, "github.com/jackc/puddle") {
			continue
		}
		if !slices.Contains(packages, line) {
			packages = append(packages, line)
		}
	}
	for _, required := range []string{
		"github.com/sjawhar/envoy/internal/dispatch/specform",
		"github.com/sjawhar/envoy/internal/dispatch/specform/ste",
		"github.com/yuin/goldmark",
	} {
		if !slices.Contains(packages, required) {
			return nil, fmt.Errorf("go list -deps omitted %s from the judgment's counted packages: %q", required, packages)
		}
	}
	return packages, nil
}

func removeCountedJudgmentBuild() {
	if countedJudgmentBuild.dir != "" {
		_ = os.RemoveAll(countedJudgmentBuild.dir)
	}
}

func countedJudgmentWork(t *testing.T, binary string, n int, want string, fixture []string) uint64 {
	t.Helper()
	built := countedJudgmentRun(t, binary, n, false, "built", fixture)
	walked := countedJudgmentRun(t, binary, n, true, want, fixture)
	work, err := judgmentWorkDifference(built, walked)
	if err != nil {
		t.Fatalf("the counted judgment of %d statements: %v", n, err)
	}
	return work
}

func judgmentWorkDifference(built, walked uint64) (uint64, error) {
	if built == 0 || walked <= built {
		return 0, fmt.Errorf("judgment work must be positive: built=%d walked=%d, want walked > built > 0", built, walked)
	}
	return walked - built, nil
}

func countedJudgmentRun(t *testing.T, binary string, n int, walking bool, want string, fixture []string) uint64 {
	t.Helper()
	dir := t.TempDir()
	judge := "0"
	if walking {
		judge = "1"
	}
	env := append([]string{
		countedWalkEnv + "=" + levelTwoJudgmentWalk,
		countedWalkSizeEnv + "=" + strconv.Itoa(n),
		countedWalkJudgeEnv + "=" + judge,
		"GOCOVERDIR=" + dir,
	}, fixture...)
	what := fmt.Sprintf("the counted judgment of %d statements (judge=%s)", n, judge)
	// Test binaries flush through -test.gocoverdir, not the runtime's GOCOVERDIR exit hook.
	// Do not request a text profile here: readJudgmentCoverDir checks the raw files first.
	out := countedWalkCommand(t, what, env, binary, "-test.run=^TestCountedWorkOfOneWalkOfTheList$",
		"-test.count=1", "-test.gocoverdir="+dir)
	wantLine := countedWalkMark + countedWalkLine(levelTwoJudgmentWalk, n, judge, want)
	matched := false
	for line := range strings.SplitSeq(out, "\n") {
		if line == wantLine {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("%s did not write %q: it ran nothing or judged another path:\n%s", what, wantLine, out)
	}
	total, busiest, err := readJudgmentCoverDir(dir)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	t.Logf("%s: total=%d busiest=%d", what, total, busiest)
	return total
}

// Stay below half of the 32-bit counter range, as the form's counted-work wrap guard does.
const countedJudgmentBlockLimit = 1 << 31

func checkJudgmentCoverDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	meta, counters := 0, 0
	for _, entry := range entries {
		name := entry.Name()
		isMeta, isCounter := strings.HasPrefix(name, "covmeta."), strings.HasPrefix(name, "covcounters.")
		if !isMeta && !isCounter {
			continue
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s: coverage entry %q is not a regular file", dir, name)
		}
		if isMeta {
			meta++
		} else {
			counters++
		}
	}
	if meta != 1 || counters != 1 {
		return fmt.Errorf("%s: want exactly one covmeta.* and one covcounters.* file, got %d metadata and %d counter files", dir, meta, counters)
	}
	return nil
}

func readJudgmentCoverDir(dir string) (total uint64, busiest uint64, err error) {
	if err := checkJudgmentCoverDir(dir); err != nil {
		return 0, 0, err
	}
	profile, err := os.CreateTemp("", "dispatch-judgment-profile-")
	if err != nil {
		return 0, 0, err
	}
	defer os.Remove(profile.Name())
	if err := profile.Close(); err != nil {
		return 0, 0, err
	}
	cmd := exec.Command("go", "tool", "covdata", "textfmt", "-i="+dir, "-o="+profile.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		return 0, 0, fmt.Errorf("convert judgment coverage in %s: %w; its output:\n%s", dir, err, out)
	}
	file, err := os.Open(profile.Name())
	if err != nil {
		return 0, 0, err
	}
	defer file.Close()
	return parseJudgmentCoverProfile(file)
}

var judgmentCoverBlockPattern = regexp.MustCompile(`^.+:[1-9][0-9]*\.[1-9][0-9]*,[1-9][0-9]*\.[1-9][0-9]*$`)

func parseJudgmentCoverProfile(r io.Reader) (total uint64, busiest uint64, err error) {
	lines := bufio.NewScanner(r)
	if !lines.Scan() {
		if err := lines.Err(); err != nil {
			return 0, 0, fmt.Errorf("read judgment coverage header: %w", err)
		}
		return 0, 0, fmt.Errorf("judgment coverage is missing the mode: atomic header")
	}
	if header := lines.Text(); header != "mode: atomic" {
		return 0, 0, fmt.Errorf("judgment coverage needs mode: atomic, got %q", header)
	}
	lineNumber := 1
	for lines.Scan() {
		lineNumber++
		line := lines.Text()
		fields := strings.Fields(line)
		if len(fields) != 3 || !judgmentCoverBlockPattern.MatchString(fields[0]) {
			return 0, 0, fmt.Errorf("judgment coverage line %d is malformed: %q", lineNumber, line)
		}
		statements, stmtErr := strconv.ParseUint(fields[1], 10, 64)
		count, countErr := strconv.ParseUint(fields[2], 10, 64)
		if stmtErr != nil || countErr != nil || fields[1][0] == '+' || fields[2][0] == '+' {
			return 0, 0, fmt.Errorf("judgment coverage line %d has invalid statements or count: %q", lineNumber, line)
		}
		if count >= countedJudgmentBlockLimit {
			return 0, 0, fmt.Errorf("judgment coverage block %s ran %d times, at or above the wrap guard %d", fields[0], count, countedJudgmentBlockLimit)
		}
		if count != 0 && statements > (^uint64(0)-total)/count {
			return 0, 0, fmt.Errorf("judgment coverage total overflows at line %d: %q", lineNumber, line)
		}
		total += statements * count
		busiest = max(busiest, count)
	}
	if err := lines.Err(); err != nil {
		return 0, 0, fmt.Errorf("read judgment coverage blocks: %w", err)
	}
	if total == 0 {
		return 0, 0, fmt.Errorf("judgment coverage counts zero statements")
	}
	return total, busiest, nil
}

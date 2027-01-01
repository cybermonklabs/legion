package pmdoc

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	countedModeEnv  = "PMDOC_COUNTED_MODE"
	countedRowEnv   = "PMDOC_COUNTED_ROW"
	countedShapeEnv = "PMDOC_COUNTED_SHAPE"
	countedOpEnv    = "PMDOC_COUNTED_OP"
	countedSizeEnv  = "PMDOC_COUNTED_SIZE"
)

const (
	countedBinaryEnv  = "PMDOC_COUNTED_BINARY"
	countedModulesEnv = "PMDOC_COUNTED_MODULES"
)

const countedMark = "pmdoc counted run: "

type countedShape struct {
	countedLeaf
	shape, operation string
	sizes            [2]int
	prepare          func(t *testing.T, size int) (units, characters int, run func() countedResult)
	prepareWalks     func(t *testing.T, size int) (units, characters int, run func() countedResult)
	stepsFull        int
}

type countedResult struct {
	tree     *Node
	text     string
	rendered bool
	blocks   int
}

func (r countedResult) outcome(t *testing.T) string {
	switch {
	case r.tree != nil:
		return countedTreeDigest(t, r.tree)
	case r.rendered:
		return fmt.Sprintf("%d bytes rendered; sha256 %x", len(r.text), sha256.Sum256([]byte(r.text)))
	case r.blocks != 0:
		return fmt.Sprintf("wrote %d blocks", r.blocks)
	default:
		return r.text
	}
}

var countedMintedBlockID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func countedTreeDigest(t *testing.T, tree *Node) string {
	t.Helper()
	digest := sha256.New()
	encode := json.NewEncoder(digest)
	ids := make(map[string]int)
	var walk func(*Node)
	walk = func(node *Node) {
		if node == nil {
			if err := encode.Encode(nil); err != nil {
				t.Fatal(err)
			}
			return
		}
		attrs := node.Attrs
		number := 0
		if id := attrs.BlockID.value; attrs.BlockID.state == attrHeld && countedMintedBlockID.MatchString(id) {
			var seen bool
			number, seen = ids[id]
			if !seen {
				number = len(ids) + 1
				ids[id] = number
			}
			attrs.BlockID = Attr[string]{}
		}
		if err := encode.Encode([6]any{node.Type, node.Text, fmt.Sprintf("%#v", attrs), fmt.Sprintf("%#v", node.Marks), len(node.Children), number}); err != nil {
			t.Fatal(err)
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(tree)
	return fmt.Sprintf("tree; sha256 %x", digest.Sum(nil))
}

var countedRows = map[string]func() []countedShape{
	"TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText":                           delimiterAndOpenerShapes,
	"TestRenderIsLinearOnRunsFootnoteLabelsAndLineFeeds":                                 runsAndLabelsShapes,
	"TestParseIsLinearInATableOfEscapedPipes":                                            escapedPipeTableShapes,
	"TestParseIsLinearInFootnoteReferences":                                              footnoteReferenceShapes,
	"TestParseIsLinearInLinkTitlesAndFootnoteLabels":                                     linkTitleShapes,
	"TestBareURLShapesParseAndRenderLinearly":                                            bareURLShapes,
	"TestUnclosedRawHTMLShapesParseAndRenderLinearly":                                    unclosedRawHTMLShapes,
	"TestDisplayBodyIsLinearInItsComments":                                               displayBodyCommentShapes,
	"TestBalanceCutMarkdownAndHeadlineTagsAreLinearInUnclosedComments":                   unclosedCommentCutShapes,
	"TestUpdateIsLinearInTheBlockCount":                                                  updateShapes,
	"TestSearchSnippetIsLinearInItsSource":                                               searchSnippetShapes,
	"TestHeavyBodiesAtTheBlockCapAreStoredOrRefusedWithinTheirStepsAndBytesPerCharacter": heavyBodyCapShapes,
	"TestHeavyBodiesAtTheBlockCapParseInWorkProportionalToTheirLength":                   heavyBodyParseShapes,
	"TestHeavyBodiesAtTheBodyCapParseAndEncodeInWorkProportionalToTheirLength":           heavyBodyWriteShapes,
	"TestParseForWriteRefusesDeeplyNestedBareDirectivesQuickly":                          nestedDirectiveShapes,
	"TestParseRefusesAMebibyteOfQuotesInBoundedTime":                                     quoteRefusalShapes,
	"TestRenderWritesATextUnderManyMarksInNLogNWork":                                     manyMarksShapes,
}

type countedStages struct {
	Parse, Render, Update, Scan, Std, Moved, Compared, Cleared, MapSteps, MapHashed, Spawned uint64
	StdStatements                                                                            uint64
}

func readCountedStages() countedStages {
	work := countedBuiltinRead()
	parsed, rendered, updated, scanned := countedOwnWork()
	return countedStages{Parse: parsed, Render: rendered, Update: updated, Scan: scanned,
		Std: work[stdSearch], Moved: work[stdMoved], Compared: work[stdCompared], Cleared: work[stdCleared],
		MapSteps: work[stdMapSteps], MapHashed: work[stdMapHashed], Spawned: work[stdSpawned]}
}

type countedMeasurement struct {
	Size, Units, Characters int
	Bytes                   uint64
	Stages                  countedStages
	Outcome                 string
	StdSources              map[string]countedStdSource `json:",omitempty"`
	Checks                  map[string]stdCheckResult   `json:",omitempty"`
	NativeFamilies          map[string][]string         `json:",omitempty"`
	Buffers                 []countedBufferResult       `json:",omitempty"`
}

var countedBuild struct {
	buildOnce, noneOnce sync.Once
	dir, binary         string
	modules             map[string]string
	buildErr            error
	none                countedStatementRun
	noneErr             error
}

var pmdocProfile = flag.String("pmdoc-profile", "", "record cpu or scheduler measurements")

func startPmdocProfile(mode string) (func() error, error) {
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return nil, fmt.Errorf("missing Bazel profile output directory")
	}
	var begin func(io.Writer) error
	var stop func()
	var name string
	switch mode {
	case "cpu":
		begin, stop, name = pprof.StartCPUProfile, pprof.StopCPUProfile, "pmdoc-reopened-cpu.pprof"
	case "scheduler":
		begin, stop, name = trace.Start, trace.Stop, "pmdoc-reopened-scheduler.trace"
	default:
		return nil, fmt.Errorf("unknown pmdoc profile %q", mode)
	}
	out, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(err) {
		return func() error { return nil }, nil
	}
	if err != nil {
		return nil, err
	}
	if err := begin(out); err != nil {
		_ = out.Close()
		return nil, err
	}
	return func() error {
		stop()
		return out.Close()
	}, nil
}

func TestMain(m *testing.M) {
	_, noDiffBase := os.LookupEnv("PMDOC_DIFF_NO_BASE")
	var children []string
	if !noDiffBase && os.Getenv("PMDOC_DIFF_BASE") == "" {
		children = append(children, "TestDifferentialCompare")
	}
	if os.Getenv("PMDOC_DIFF_OUT") == "" {
		children = append(children, "TestDifferentialDump")
	}
	if os.Getenv(countedModeEnv) == "" {
		children = append(children, "TestHeavyBodiesCountedHelper")
	}
	if len(children) > 0 {
		testwait.SkipChildTests(children...)
	}
	if !flag.Parsed() {
		flag.Parse()
	}
	var finish func() error
	if mode := *pmdocProfile; mode != "" {
		var err error
		finish, err = startPmdocProfile(mode)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	code := testwait.Run(m)
	if finish != nil {
		if err := finish(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	if countedBuild.dir != "" {
		if err := os.RemoveAll(countedBuild.dir); err != nil {
			fmt.Fprintf(os.Stderr, "remove the counted build: %v\n", err)
			code = 1
		}
	}
	os.Exit(code)
}

func countedCommand(t *testing.T, what string, env []string, binary string, args ...string) ([]byte, error) {
	t.Helper()
	ctx := testwait.Context(t)
	scratch := t.TempDir()
	stdout, err := os.Create(filepath.Join(scratch, "stdout"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer stdout.Close()
	stderr, err := os.Create(filepath.Join(scratch, "stderr"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	defer stderr.Close()
	cmd := exec.CommandContext(ctx, binary, args...)
	if len(env) != 0 {
		cmd.Env = append(cmd.Environ(), env...)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	runErr := cmd.Run()
	out, err := os.ReadFile(stdout.Name())
	if err != nil {
		return nil, fmt.Errorf("%s: read the command's standard output: %w", what, err)
	}
	diagnostics, err := os.ReadFile(stderr.Name())
	if err != nil {
		return nil, fmt.Errorf("%s: read the command's standard error: %w", what, err)
	}
	if len(diagnostics) != 0 {
		_, _ = os.Stderr.Write(diagnostics)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("testwait: %s: gave up waiting for %s at the test's deadline: %w\n%s%s", t.Name(), what, ctx.Err(), out, diagnostics)
	}
	if runErr != nil {
		return nil, fmt.Errorf("%s: %w\n%s%s", what, runErr, out, diagnostics)
	}
	return out, nil
}

func buildCounted(t *testing.T) error {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") != "" {
		binary, modules := os.Getenv(countedBinaryEnv), os.Getenv(countedModulesEnv)
		if binary == "" || modules == "" {
			return fmt.Errorf("the counted Bazel target must declare both %s and %s", countedBinaryEnv, countedModulesEnv)
		}
		listed, err := os.ReadFile(testcheckout.Runfile(modules))
		if err != nil {
			return fmt.Errorf("read the counted module map: %w", err)
		}
		countedBuild.binary = testcheckout.Runfile(binary)
		if _, countedBuild.modules, err = countedPackages(listed); err != nil {
			return err
		}
		return countedStdLive(t, countedBuild.binary)
	}
	listed, err := countedCommand(t, "list the packages to count", nil, "go", "list", "-tags", "testhooks", "-race=false", "-deps",
		"-f", "{{if not .Standard}}{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}{{end}}", ".")
	if err != nil {
		return err
	}
	packages, modules, err := countedPackages(listed)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "pmdoc-counted-")
	if err != nil {
		return err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	countedBuild.dir = dir
	countedBuild.binary = filepath.Join(dir, "pmdoc.test")
	toolchain, err := countedStdToolchain(t, dir)
	if err != nil {
		return err
	}
	if _, err := countedCommand(t, "build the counted pmdoc test binary", toolchain.env, toolchain.binary, "test", "-c", "-tags", "testhooks", "-race=false",
		"-overlay="+toolchain.overlay, "-cover", "-covermode=count", "-coverpkg="+strings.Join(slices.Concat(packages, countedStdPackages), ","),
		"-o", countedBuild.binary, "."); err != nil {
		return err
	}
	countedBuild.modules = modules
	return countedStdLive(t, countedBuild.binary)
}

func countedPackages(listed []byte) ([]string, map[string]string, error) {
	var packages []string
	modules := make(map[string]string)
	for _, line := range strings.Split(string(listed), "\n") {
		if line == "" {
			continue
		}
		pkg, module, ok := strings.Cut(line, " ")
		if !ok || pkg == "" || module == "" || strings.ContainsAny(module, " \t") {
			return nil, nil, fmt.Errorf("go list did not name a package and its module in %q", line)
		}
		packages = append(packages, pkg)
		modules[pkg] = module
	}
	if len(packages) < 2 {
		return nil, nil, fmt.Errorf("go list named %d packages to count, want pmdoc and its non-standard dependencies", len(packages))
	}
	if _, ok := modules["github.com/yuin/goldmark/extension"]; !ok {
		return nil, nil, fmt.Errorf("go list did not name github.com/yuin/goldmark/extension among the counted packages")
	}
	return packages, modules, nil
}

func readCountedProfile(profile, what string) (countedProfile, error) {
	file, err := os.Open(profile)
	if err != nil {
		return countedProfile{}, fmt.Errorf("read %s: %w", what, err)
	}
	defer file.Close()
	result, err := parseCountedProfile(file, countedBuild.modules)
	if err != nil {
		return countedProfile{}, fmt.Errorf("read %s: %w", what, err)
	}
	return result, nil
}

func runCountedChild(t *testing.T, binary, what, profile string, env ...string) (countedMeasurement, error) {
	t.Helper()
	t.Logf("starting %s", what)
	args := []string{"-test.run=^TestHeavyBodiesCountedHelper$", "-test.v", "-test.count=1", "-test.timeout=0"}
	if profile != "" {
		args = append(args, "-test.coverprofile="+profile)
	}
	godebug := "asyncpreemptoff=1"
	if inherited := os.Getenv("GODEBUG"); inherited != "" {
		godebug = inherited + "," + godebug
	}
	output, err := countedCommand(t, what, append(env[:len(env):len(env)], "GODEBUG="+godebug), binary, args...)
	if err != nil {
		return countedMeasurement{}, err
	}
	out := string(output)
	var result countedMeasurement
	found := false
	for _, line := range strings.Split(out, "\n") {
		if encoded, ok := strings.CutPrefix(line, countedMark); ok {
			if found {
				return countedMeasurement{}, fmt.Errorf("%s reported two measurements:\n%s", what, out)
			}
			if err := json.Unmarshal([]byte(encoded), &result); err != nil {
				return countedMeasurement{}, fmt.Errorf("%s reported an invalid measurement %q: %w", what, encoded, err)
			}
			found = true
		}
	}
	if !found {
		return countedMeasurement{}, fmt.Errorf("%s wrote no %q line:\n%s", what, countedMark, out)
	}
	return result, nil
}

func runProfiledCountedChild(t *testing.T, what string, env ...string) (countedMeasurement, countedProfile, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "profile.txt")
	measured, err := runCountedChild(t, countedBuild.binary, what, file, env...)
	if err != nil {
		return countedMeasurement{}, countedProfile{}, err
	}
	profile, err := readCountedProfile(file, what)
	return measured, profile, err
}

func readCountedNone(t *testing.T) (countedStatementRun, error) {
	t.Helper()
	_, profile, err := runProfiledCountedChild(t, "the counted none baseline", countedModeEnv+"=none")
	return countedStatementRun{statements: profile.total}, err
}

func countedBuildReady(t *testing.T) error {
	t.Helper()
	countedBuild.buildOnce.Do(func() { countedBuild.buildErr = buildCounted(t) })
	return countedBuild.buildErr
}

func runCountedLeaf(t *testing.T, row string, leaf countedShape) {
	t.Helper()
	t.Parallel()
	if err := countedBuildReady(t); err != nil {
		t.Fatal(err)
	}
	none := countedNone(t, leaf)
	var samples [2]countedSample
	for i, size := range leaf.sizes {
		if leaf.fixedSize && i == 1 {
			break
		}
		samples[i] = readCountedLeafSample(t, row, leaf, size, none)
	}
	failures, readings := countedVerdict(leaf.countedLeaf, samples)
	t.Log(readings)
	for _, failure := range failures {
		t.Error(failure)
	}
}

func countedNone(t *testing.T, leaf countedShape) *countedStatementRun {
	t.Helper()
	if !leaf.heavyBody {
		return nil
	}
	countedBuild.noneOnce.Do(func() { countedBuild.none, countedBuild.noneErr = readCountedNone(t) })
	if countedBuild.noneErr != nil {
		t.Fatal(countedBuild.noneErr)
	}
	return &countedBuild.none
}

func readCountedLeafSample(t *testing.T, row string, leaf countedShape, size int, none *countedStatementRun) countedSample {
	t.Helper()
	sample := readCountedSample(t, row, leaf, size, none, false)
	if leaf.prepareWalks != nil {
		walks := readCountedSample(t, row, leaf, size, nil, true)
		if walks.units != sample.units || walks.characters != sample.characters {
			t.Fatalf("%s at %d: Update and its ygo comparison built different inputs", leaf.name, size)
		}
		sample.walks = &walks
	}
	return sample
}

func readCountedSample(t *testing.T, row string, leaf countedShape, size int, none *countedStatementRun, walks bool) countedSample {
	t.Helper()
	what := fmt.Sprintf("%s at %d", leaf.name, size)
	suffix := ""
	if walks {
		what += " (ygo Delete and Insert)"
		suffix = "-walks"
	}
	env := func(mode string) []string {
		return []string{countedModeEnv + "=" + mode, countedRowEnv + "=" + row, countedShapeEnv + "=" + leaf.shape,
			countedOpEnv + "=" + leaf.operation, countedSizeEnv + "=" + strconv.Itoa(size)}
	}
	preparation, prepared, err := runProfiledCountedChild(t, "the prepare-only run of "+what, env("prepare"+suffix)...)
	if err != nil {
		t.Fatal(err)
	}
	measured, whole, err := runProfiledCountedChild(t, "the whole run of "+what, env("whole"+suffix)...)
	if err != nil {
		t.Fatal(err)
	}
	if preparation.Size != size || measured.Size != size {
		t.Fatalf("%s: the prepare-only and whole children built sizes %d and %d, want both to build %d", what, preparation.Size, measured.Size, size)
	}
	if preparation.Units != size || measured.Units != size {
		t.Fatalf("%s: the prepare-only and whole children built %d and %d units, want %d", what, preparation.Units, measured.Units, size)
	}
	if preparation.Characters != measured.Characters {
		t.Fatalf("%s: the prepare-only and whole children built %d and %d characters", what, preparation.Characters, measured.Characters)
	}
	op, err := countedWorkBetween(prepared, whole)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	operation, withPreparation, err := countedStatementDifferences(leaf.name, size, none,
		countedStatementRun{units: preparation.Units, statements: prepared.total},
		countedStatementRun{units: measured.Units, statements: whole.total})
	if err != nil {
		t.Fatal(err)
	}
	if op.total != operation {
		t.Fatalf("%s: the blocks count %d operation-only statements, but the profile totals differ by %d", what, op.total, operation)
	}
	var plain countedMeasurement
	if none != nil {
		plain, err = runCountedChild(t, os.Args[0], "the invoking build's run of "+what, "", env("plain")...)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		prepare := leaf.prepare
		if walks {
			prepare = leaf.prepareWalks
		}
		units, characters, run := prepare(t, size)
		plain = countedMeasurement{Units: units, Characters: characters, Outcome: run().outcome(t)}
	}
	if err := compareCountedAnswers(what, measured, plain); err != nil {
		t.Fatalf("%v", err)
	}
	return countedSample{
		units: measured.Units, characters: measured.Characters, operation: operation, withPreparation: withPreparation,
		operationByModule: op.byModule, countedBytes: measured.Bytes, invokingBytes: plain.Bytes,
		searchedBytes: measured.Stages.Parse + measured.Stages.Render, scanBytes: measured.Stages.Scan, stdBytes: measured.Stages.Std,
		stdStatements: measured.Stages.StdStatements, updateItems: measured.Stages.Update, busiest: op.busiest, busiestBlock: op.busiestBlock,
		moved: measured.Stages.Moved, compared: measured.Stages.Compared, cleared: measured.Stages.Cleared,
		mapSteps: measured.Stages.MapSteps, mapHashed: measured.Stages.MapHashed, spawned: measured.Stages.Spawned,
	}
}

func compareCountedAnswers(what string, measured, plain countedMeasurement) error {
	if measured.Outcome == plain.Outcome && measured.Units == plain.Units && measured.Characters == plain.Characters {
		return nil
	}
	return fmt.Errorf("%s: the counted build answered %q (%d units, %d characters), the invoking build answered %q (%d units, %d characters): a counter changed what it reads, so its count is of another path",
		what, measured.Outcome, measured.Units, measured.Characters, plain.Outcome, plain.Units, plain.Characters)
}

func TestHeavyBodiesCountedHelper(t *testing.T) {
	t.Parallel()
	mode := os.Getenv(countedModeEnv)
	if mode == "" {
		t.Skip("the child process the counted rows run to measure work")
	}
	if mode == "none" {
		printCountedMeasurement(t, countedMeasurement{})
		return
	}
	if mode == stdCheckMode {
		printCountedMeasurement(t, stdCheck(t))
		return
	}
	walks := mode == "prepare-walks" || mode == "whole-walks"
	if !walks && mode != "prepare" && mode != "whole" && mode != "plain" {
		t.Fatalf("%s = %q, want prepare, whole, prepare-walks, whole-walks, plain, none, or %s", countedModeEnv, mode, stdCheckMode)
	}
	row, shape, operation := os.Getenv(countedRowEnv), os.Getenv(countedShapeEnv), os.Getenv(countedOpEnv)
	shapes, ok := countedRows[row]
	if !ok {
		t.Fatalf("%s = %q names no counted row", countedRowEnv, row)
	}
	size, err := strconv.Atoi(os.Getenv(countedSizeEnv))
	if err != nil || size <= 0 {
		t.Fatalf("%s = %q, want a positive size", countedSizeEnv, os.Getenv(countedSizeEnv))
	}
	for _, leaf := range shapes() {
		if leaf.shape != shape || leaf.operation != operation {
			continue
		}
		prepare := leaf.prepare
		if walks {
			prepare = leaf.prepareWalks
			if prepare == nil {
				t.Fatalf("%s has no ygo comparison", leaf.name)
			}
		}
		units, characters, run := prepare(t, size)
		measured := countedMeasurement{Size: size, Units: units, Characters: characters}
		if mode != "prepare" && mode != "prepare-walks" {
			exactBytes := leaf.fixedSize || size != leaf.sizes[1]
			measured = measureCountedOperation(t, measured, run, exactBytes)
		}
		printCountedMeasurement(t, measured)
		return
	}
	t.Fatalf("%s has no counted shape %q with operation %q", row, shape, operation)
}

const countedWindowMemoryLimit = 256 << 20

func measureCountedOperation(t *testing.T, measured countedMeasurement, run func() countedResult, exactBytes bool) countedMeasurement {
	if err := countedStatementsPrepare(countedStdInstrumented(countedStdSources)); err != nil {
		t.Fatalf("prepare standard-library statement window: %v", err)
	}
	if err := countedNativePrepare(countedNativeEntries(countedNativeFamilies)); err != nil {
		t.Fatalf("prepare selected native guard: %v", err)
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer func(rate int) { runtime.MemProfileRate = rate }(runtime.MemProfileRate)
	if exactBytes {
		runtime.MemProfileRate = 1
	} else {
		runtime.MemProfileRate = 0
	}
	runtime.GC()
	runtime.GC()
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(min(debug.SetMemoryLimit(-1), countedWindowMemoryLimit)))

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	countedBuiltinStart()
	start := readCountedStages()
	stdStart := countedStatementsRead(true)
	result := callCountedOperation(run)
	stdEnd := countedStatementsRead(false)
	end := readCountedStages()
	countedBuiltinStop()
	runtime.ReadMemStats(&after)
	measured.Bytes = after.TotalAlloc - before.TotalAlloc
	if exactBytes {
		runtime.GC()
		runtime.GC()
		bookkeeping := runtimeBookkeepingBytes()
		if bookkeeping > measured.Bytes {
			t.Fatalf("the runtime's bookkeeping took %d bytes of a window that allocated %d", bookkeeping, measured.Bytes)
		}
		measured.Bytes -= bookkeeping
	}
	measured.Stages = countedStages{Parse: end.Parse - start.Parse, Render: end.Render - start.Render,
		Update: end.Update - start.Update, Scan: end.Scan - start.Scan, Std: end.Std - start.Std,
		Moved: end.Moved - start.Moved, Compared: end.Compared - start.Compared, Cleared: end.Cleared - start.Cleared,
		MapSteps: end.MapSteps - start.MapSteps, MapHashed: end.MapHashed - start.MapHashed, Spawned: end.Spawned - start.Spawned}
	checkCountedNativeWindow(t, stdStart[2], stdEnd[2])
	measured.Stages.StdStatements = countedStatementGrowth(t, stdStart, stdEnd)
	measured.Outcome = result.outcome(t)
	return measured
}

//go:noinline
func callCountedOperation(run func() countedResult) countedResult {
	return run()
}

var runtimeBookkeeping = []string{"runtime.buildTypeAssertCache", "runtime.buildInterfaceSwitchCache", "runtime.(*timers).addHeap"}

func runtimeBookkeepingBytes() uint64 {
	var records []runtime.MemProfileRecord
	for n, _ := runtime.MemProfile(nil, true); ; {
		records = make([]runtime.MemProfileRecord, n+256)
		var ok bool
		if n, ok = runtime.MemProfile(records, true); ok {
			records = records[:n]
			break
		}
	}
	operation := reflect.ValueOf(callCountedOperation).Pointer()
	var total uint64
	for _, record := range records {
		var bookkeeping bool
		frames := runtime.CallersFrames(record.Stack())
		for {
			frame, more := frames.Next()
			if frame.Entry == operation {
				if bookkeeping {
					total += uint64(record.AllocBytes)
				}
				break
			}
			bookkeeping = bookkeeping || slices.Contains(runtimeBookkeeping, frame.Function)
			if !more {
				break
			}
		}
	}
	return total
}

func printCountedMeasurement(t *testing.T, result countedMeasurement) {
	t.Helper()
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s%s\n", countedMark, encoded)
}

type countedProfile struct {
	total  uint64
	blocks []countedProfileBlock
}

type countedProfileBlock struct {
	position, pkg, module string
	statements, count     uint64
	std                   bool
}

type countedProfileDifference struct {
	total, busiest uint64
	byModule       map[string]uint64
	busiestBlock   string
}

func countedWorkBetween(prepared, whole countedProfile) (countedProfileDifference, error) {
	if len(prepared.blocks) != len(whole.blocks) {
		return countedProfileDifference{}, fmt.Errorf("the prepare-only and whole profiles have %d and %d blocks", len(prepared.blocks), len(whole.blocks))
	}
	op := countedProfileDifference{byModule: make(map[string]uint64)}
	for i, after := range whole.blocks {
		before := prepared.blocks[i]
		if before.position != after.position || before.statements != after.statements {
			return countedProfileDifference{}, fmt.Errorf("the prepare-only profile has %s (%d statements), but the whole profile has %s (%d statements) at block %d",
				before.position, before.statements, after.position, after.statements, i+1)
		}
		for _, count := range [2]uint64{before.count, after.count} {
			if count > op.busiest {
				op.busiest, op.busiestBlock = count, after.position
			}
		}
		if after.std {
			continue
		}
		if after.count < before.count {
			return countedProfileDifference{}, fmt.Errorf("the block %s has whole count %d below its prepare-only count %d", after.position, after.count, before.count)
		}
		count := after.count - before.count
		work := after.statements * count
		op.total += work
		op.byModule[after.module] += work
	}
	return op, nil
}

var countedPosition = regexp.MustCompile(`^[0-9]+\.[0-9]+,[0-9]+\.[0-9]+$`)

func parseCountedProfile(r io.Reader, modules map[string]string) (countedProfile, error) {
	lines := bufio.NewScanner(r)
	if !lines.Scan() && lines.Err() != nil {
		return countedProfile{}, lines.Err()
	}
	if lines.Text() != "mode: count" {
		return countedProfile{}, fmt.Errorf("coverage mode: got %q, want mode: count", lines.Text())
	}
	var result countedProfile
	for lines.Scan() {
		line := lines.Text()
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return countedProfile{}, fmt.Errorf("profile line %q: want a block position, statements and count", line)
		}
		block := fields[0]
		file, pos, _ := strings.Cut(block, ":")
		if file == "" || !countedPosition.MatchString(pos) {
			return countedProfile{}, fmt.Errorf("profile line %q: invalid block position", line)
		}
		pkg := path.Dir(file)
		module, ok := modules[pkg]
		std := slices.Contains(countedStdPackages, pkg)
		if !ok && !std {
			return countedProfile{}, fmt.Errorf("profile line %q: package %q is not counted", line, pkg)
		}
		readNumber := func(field, raw string) (uint64, error) {
			n, err := strconv.ParseUint(raw, 10, 63)
			if err != nil {
				return 0, fmt.Errorf("profile line %q: %s %q is not a decimal integer from 0 to %d", line, field, raw, int64(math.MaxInt64))
			}
			return n, nil
		}
		statements, err := readNumber("statements", fields[1])
		if err != nil {
			return countedProfile{}, err
		}
		count, err := readNumber("count", fields[2])
		if err != nil {
			return countedProfile{}, err
		}
		statements = max(statements, 1)
		if !std {
			hi, work := bits.Mul64(statements, count)
			if hi != 0 || work > math.MaxUint64-result.total {
				return countedProfile{}, fmt.Errorf("profile line %q: statement total overflows uint64", line)
			}
			result.total += work
		}
		result.blocks = append(result.blocks, countedProfileBlock{position: block, pkg: pkg, module: module, statements: statements, count: count, std: std})
	}
	if err := lines.Err(); err != nil {
		return countedProfile{}, err
	}
	return result, nil
}

package cifold

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/modelreplay"
)

// modelMain is the model's file, and schedulesMain the one fixed file, relative to a repository
// root, that holds it verbatim followed by every schedule's driver (scheduleTraces).
const (
	modelMain     = "tests/models/ci-fold/ci_fold.qnt"
	schedulesMain = "tests/models/ci-fold/ci_fold_schedules.qnt"
	pinsFile      = ".github/ci-tools.yaml"
)

// scheduleNames are the scripted runs of the concrete module ci_fold that the replay drives
// deterministically, each from its own run declaration.
var scheduleNames = []string{
	"aSharedNameFailureCannotPassAfterABuildBeforeWriteTest",
	"anUnpublishedSharedNameUnresolvedRunCannotPassAfterALegacyWriteTest",
	"aResolvedSharedNameFailureCannotPassAfterALegacyWriteTest",
	"aBareReadAnswerCannotHideAnotherAppsFailureInADerivedRecordTest",
	"aBareReadAnswerCannotHideASameAppRerunFailureTest",
	"aSameAppRerunCanPassAfterItsOlderFailureTest",
	"aValidPublishedPassRemainsValidAfterLaterEvidenceTest",
	"aMaskedQueuedProjectionNeverAdvancesKnownSourceProgressTest",
	"aMaskedProjectionAfterExpiryAcceptsAQueuedReadTest",
	"aLegacyCompletedEntryStillAdvancesAKnownRunTest",
	"aCarryOfAMaskedEntryIsNotGenuineProgressTest",
	"aCarriedRevisionRunStaysVisibleUnderASparseLegacyUpdateTest",
	"aProvenanceConfirmationCommitsOneVersionAndDuplicatesCommitNoneTest",
	"optionXGenerationsMatchBothEvidenceBranchesTest",
	"aLegacyPrimaryTimestampClearsOnRecreationTest",
	"aLegacyRecordFirstBridgedAfterTheFirstCommitIsGuardedTest",
	"anOldReadIsNoProofForALateRecordTest",
	"aConcludedOlderRunRearmsAQueuedPrimaryTest",
	"aSuccessThenAFailureLeaveOneUnresolvedRunTest",
	"aFailureThenASuccessLeaveOneUnresolvedRunTest",
	"twoEqualReadsThenADifferingCompletionTest",
	"aReadEqualToTheRunItsOwnBridgeImportsTest",
}

// scheduleCall is how a chain step's callee is driven: the leaf whose carrier it writes, the fields
// of expectedCall its arguments bind, in order, and whether it is an `...Of(t)` helper, whose one
// argument is a read time. A direct answer of a read (core::answerRead(rd)) takes a whole read
// expression, which expectedCall does not carry, so no schedule step may make one.
type scheduleCall struct {
	leaf   string
	fields []string
	helper bool
}

var scheduleCalls = map[string]scheduleCall{
	"core::advance":                   {"advance", []string{"id"}, false},
	"core::changeConclusion":          {"changeConclusion", []string{"id"}, false},
	"core::rerun":                     {"rerun", nil, false},
	"core::secondApp":                 {"secondApp", nil, false},
	"core::listOnSecondPullRequest":   {"listOnSecondPullRequest", nil, false},
	"core::recreate":                  {"recreate", []string{"observation"}, false},
	"core::observe":                   {"observe", []string{"observation"}, false},
	"core::expire":                    {"expire", nil, false},
	"core::startRead":                 {"startRead", nil, false},
	"core::legacyWrite":               {"legacyWrite", []string{"p", "observation"}, false},
	"core::legacyObserve":             {"legacyObserve", []string{"p"}, false},
	"core::legacyCarryMasked":         {"legacyCarryMasked", []string{"p"}, false},
	"core::publishRevision":           {"publishRevision", nil, false},
	"core::crashBeforeRevisionMark":   {"crashBeforeRevisionMark", nil, false},
	"core::publishSettlements":        {"publishSettlements", nil, false},
	"core::crashBeforeSettlementMark": {"crashBeforeSettlementMark", nil, false},
	"core::answerReadOf":              {"answerRead", []string{"readTime"}, true},
	"core::answerPartialReadOf":       {"answerPartialRead", []string{"readTime"}, true},
	"core::answerUnreadableOf":        {"answerUnreadable", []string{"readTime"}, true},
}

// chainStep is one `.then` of a parsed chain: its callee, how it is driven, and each argument's
// expression exactly as the model's source writes it.
type chainStep struct {
	callee string
	scheduleCall
	args []string
}

// chainSchedule is a scripted run of ci_fold as the pinned parser read it: the steps after its
// leading init, with every `.expect` left out.
type chainSchedule struct {
	name  string
	steps []chainStep
}

// driverName is the module that drives schedule s.
func driverName(s string) string { return "driver_" + s }

// The parts of the pinned parser's intermediate representation the chain parser reads.
type quintIR struct {
	Errors  []json.RawMessage `json:"errors"`
	Modules []struct {
		Name         string   `json:"name"`
		Declarations []irDecl `json:"declarations"`
	} `json:"modules"`
}

type irDecl struct {
	Kind          string            `json:"kind"`
	Name          string            `json:"name"`
	Qualifier     string            `json:"qualifier"`
	QualifiedName string            `json:"qualifiedName"`
	ProtoName     string            `json:"protoName"`
	Overrides     []json.RawMessage `json:"overrides"`
	Expr          *irExpr           `json:"expr"`
}

type irExpr struct {
	ID     int64    `json:"id"`
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	Opcode string   `json:"opcode"`
	Args   []irExpr `json:"args"`
}

// irPosition is a position of the parser's source map: the index is the offset in the source, and
// the end of a span is its last character's.
type irPosition struct {
	Index int `json:"index"`
}

// parseChains reads the schedules' run declarations from root's model file with the pinned parser
// (`quint parse`, its intermediate representation and its source map): each must be a run of the
// concrete module ci_fold, which instantiates ci_fold_core as core with NORMALIZE false, begin with
// core::init, and chain only core's leaves and `...Of` helpers by `.then`, each at its arity, with
// arguments made of core's names, literals and record literals; `.expect` nodes are left out. The
// file must import nothing: the source map names it alone. Each argument is kept as the text its
// source span holds.
func parseChains(t *testing.T, root string) []chainSchedule {
	t.Helper()
	file := filepath.Join(root, modelMain)
	source, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the model: %v", err)
	}
	out := t.TempDir()
	binary, err := exec.LookPath("quint")
	if err != nil {
		t.Fatalf("model replay unavailable: pinned quint not on PATH: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "parse", file, "--out="+filepath.Join(out, "ir.json"), "--source-map="+filepath.Join(out, "map.json"))
	cmd.Dir = filepath.Dir(file)
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "FORCE_COLOR=0", "PWD="+cmd.Dir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("model replay unavailable: quint parse %s: %v\n%s", modelMain, err, output)
	}
	var ir quintIR
	if err := readJSON(filepath.Join(out, "ir.json"), &ir); err != nil {
		t.Fatal(err)
	}
	var sources struct {
		SourceIndex map[string]string            `json:"sourceIndex"`
		Map         map[string][]json.RawMessage `json:"map"`
	}
	if err := readJSON(filepath.Join(out, "map.json"), &sources); err != nil {
		t.Fatal(err)
	}
	chains, err := chainsOf(ir, sources.SourceIndex, sources.Map, file, string(source))
	if err != nil {
		t.Fatalf("the model's scripted runs: %v", err)
	}
	return chains
}

func readJSON(path string, target any) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(content, target); err != nil {
		return fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	return nil
}

// chainsOf is parseChains' reading of the parser's output for file, whose text is source.
func chainsOf(ir quintIR, index map[string]string, spans map[string][]json.RawMessage, file, source string) ([]chainSchedule, error) {
	if len(ir.Errors) != 0 {
		return nil, fmt.Errorf("the parser reported %d errors", len(ir.Errors))
	}
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		return nil, err
	}
	if len(index) != 1 {
		return nil, fmt.Errorf("the model resolves to %d source files %v, want itself alone: it imports another file", len(index), index)
	}
	var fileIndex string
	for key, path := range index {
		if p, err := filepath.EvalSymlinks(path); err != nil || p != resolved {
			return nil, fmt.Errorf("the parser's one source is %s, not the model %s", path, resolved)
		}
		fileIndex = key
	}
	slice, err := codePointSlicer(source)
	if err != nil {
		return nil, err
	}
	text := func(id int64) (string, error) {
		span, ok := spans[strconv.FormatInt(id, 10)]
		if !ok || len(span) != 3 {
			return "", fmt.Errorf("the source map holds no span of expression %d", id)
		}
		var at string
		var start, end irPosition
		if err := json.Unmarshal(span[0], &at); err != nil {
			var n json.Number
			if err := json.Unmarshal(span[0], &n); err != nil {
				return "", fmt.Errorf("the span of expression %d names no source: %s", id, span[0])
			}
			at = n.String()
		}
		if err := errors.Join(json.Unmarshal(span[1], &start), json.Unmarshal(span[2], &end)); err != nil {
			return "", fmt.Errorf("the span of expression %d: %w", id, err)
		}
		if at != fileIndex {
			return "", fmt.Errorf("the span of expression %d is %v, outside the model", id, span)
		}
		arg, ok := slice(start.Index, end.Index)
		if !ok {
			return "", fmt.Errorf("the span of expression %d is %v, outside the model", id, span)
		}
		return arg, nil
	}
	var module []irDecl
	found := false
	for _, m := range ir.Modules {
		if m.Name == "ci_fold" {
			if found {
				return nil, errors.New("the model declares the module ci_fold twice")
			}
			module, found = m.Declarations, true
		}
	}
	if !found {
		return nil, errors.New("the model declares no module ci_fold")
	}
	if err := checkCoreBinding(module); err != nil {
		return nil, err
	}
	var chains []chainSchedule
	for _, name := range scheduleNames {
		var decl *irDecl
		for i := range module {
			if module[i].Kind == "def" && module[i].Name == name {
				if decl != nil {
					return nil, fmt.Errorf("ci_fold declares %s twice", name)
				}
				decl = &module[i]
			}
		}
		if decl == nil || decl.Qualifier != "run" || decl.Expr == nil {
			return nil, fmt.Errorf("ci_fold declares no run %s", name)
		}
		chain, err := chainOf(name, *decl.Expr, text)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		chains = append(chains, chain)
	}
	return chains, nil
}

// codePointSlicer answers the text of an inclusive span of source whose ends are Unicode code-point
// offsets, as Quint 0.35.0's source map gives them: its parser reads the file decoded from UTF-8
// through antlr4ts' CharStreams.fromString, whose stream counts code points (a surrogate pair is
// one), and records each token's startIndex and stopIndex. The slice answers false for a span
// outside source. A model that is not valid UTF-8 has no code points to count.
func codePointSlicer(source string) (func(start, end int) (string, bool), error) {
	if !utf8.ValidString(source) {
		return nil, errors.New("the model is not valid UTF-8, so the parser's code-point offsets name no bytes of it")
	}
	offsets := make([]int, 0, utf8.RuneCountInString(source)+1)
	for at := range source {
		offsets = append(offsets, at)
	}
	offsets = append(offsets, len(source))
	return func(start, end int) (string, bool) {
		if start < 0 || end < start || end >= len(offsets)-1 {
			return "", false
		}
		return source[offsets[start]:offsets[end+1]], true
	}, nil
}

// checkCoreBinding reports where module, ci_fold's declarations, does not instantiate ci_fold_core
// exactly once, as core, with NORMALIZE false: the binding every core:: name of a chain resolves
// through, which each driver repeats.
func checkCoreBinding(module []irDecl) error {
	var instances []irDecl
	for _, decl := range module {
		if decl.Kind == "instance" || decl.Kind == "import" {
			instances = append(instances, decl)
		}
	}
	if len(instances) != 1 {
		return fmt.Errorf("ci_fold imports %d modules, want ci_fold_core alone", len(instances))
	}
	core := instances[0]
	if core.Kind != "instance" || core.ProtoName != "ci_fold_core" || core.QualifiedName != "core" || len(core.Overrides) != 1 {
		return fmt.Errorf("ci_fold's import is %+v, want ci_fold_core(NORMALIZE = false) as core", core)
	}
	var override []struct {
		Name  string `json:"name"`
		Kind  string `json:"kind"`
		Value any    `json:"value"`
	}
	if err := json.Unmarshal(core.Overrides[0], &override); err != nil || len(override) != 2 ||
		override[0].Name != "NORMALIZE" || override[1].Kind != "bool" || override[1].Value != false {
		return fmt.Errorf("ci_fold's core binding sets %s, want NORMALIZE = false", core.Overrides[0])
	}
	return nil
}

// chainOf is the chain expr, a run's body, as schedule name: a nest of `then` and `expect` whose
// innermost is core::init.
func chainOf(name string, expr irExpr, text func(int64) (string, error)) (chainSchedule, error) {
	var nodes []irExpr
	e := expr
	for e.Kind == "app" && (e.Opcode == "then" || e.Opcode == "expect") {
		if len(e.Args) != 2 {
			return chainSchedule{}, fmt.Errorf("a %s with %d arguments", e.Opcode, len(e.Args))
		}
		if e.Opcode == "then" {
			nodes = append(nodes, e.Args[1])
		}
		e = e.Args[0]
	}
	if e.Kind != "name" || e.Name != "core::init" {
		return chainSchedule{}, fmt.Errorf("the chain begins with %s %q, not core::init", e.Kind, e.Name+e.Opcode)
	}
	slices.Reverse(nodes)
	chain := chainSchedule{name: name}
	for _, node := range nodes {
		var callee string
		var args []irExpr
		switch node.Kind {
		case "name":
			callee = node.Name
		case "app":
			callee, args = node.Opcode, node.Args
		default:
			return chainSchedule{}, fmt.Errorf("a step of kind %s", node.Kind)
		}
		call, ok := scheduleCalls[callee]
		if !ok {
			return chainSchedule{}, fmt.Errorf("the step %s is none of core's leaves or answer helpers a schedule drives", callee)
		}
		if len(args) != len(call.fields) {
			return chainSchedule{}, fmt.Errorf("the step %s takes %d arguments, want %d", callee, len(args), len(call.fields))
		}
		step := chainStep{callee: callee, scheduleCall: call}
		for _, arg := range args {
			if err := checkArgument(arg); err != nil {
				return chainSchedule{}, fmt.Errorf("an argument of %s: %w", callee, err)
			}
			written, err := text(arg.ID)
			if err != nil {
				return chainSchedule{}, err
			}
			step.args = append(step.args, written)
		}
		chain.steps = append(chain.steps, step)
	}
	if len(chain.steps) == 0 {
		return chainSchedule{}, errors.New("the chain takes no step")
	}
	return chain, nil
}

// checkArgument reports a name or an operator in e that a driver could not resolve as ci_fold does:
// every name must be core's, and every operator core's or a record literal.
func checkArgument(e irExpr) error {
	switch e.Kind {
	case "int", "str", "bool":
		return nil
	case "name":
		if !strings.HasPrefix(e.Name, "core::") {
			return fmt.Errorf("the name %s is not core's", e.Name)
		}
		return nil
	case "app":
		if !strings.HasPrefix(e.Opcode, "core::") && e.Opcode != "Rec" {
			return fmt.Errorf("the operator %s is neither core's nor a record literal", e.Opcode)
		}
		for _, arg := range e.Args {
			if err := checkArgument(arg); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("an expression of kind %s", e.Kind)
}

// expectedCallType is the structural type of a driver's expectedCall, written whole since a type
// alias of the core does not cross its instance's qualifier.
const expectedCallType = "{ leaf: str, id: int, p: int, observation: { id: int, status: int, conclusion: str }, readTime: int }"

// driverModule is the Quint module that runs chain s step by step: it imports ci_fold_core as
// ci_fold does, so each argument expression resolves there as in the run, binds each argument once,
// passes it to the real callee and records it in expectedCall beside the parser-known leaf.
func driverModule(s chainSchedule) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n// The schedule %s, driven step by step (packages/envoy/modelreplay/cifold).\n", s.name)
	fmt.Fprintf(&b, "module %s {\n", driverName(s.name))
	b.WriteString("  import ci_fold_core(NORMALIZE = false) as core\n\n")
	b.WriteString("  var schedulePosition: int\n")
	fmt.Fprintf(&b, "  var expectedCall: %s\n\n", expectedCallType)
	fmt.Fprintf(&b, "  pure val NO_EXPECTED_CALL: %s =\n", expectedCallType)
	b.WriteString("    { leaf: \"\", id: 0, p: 0, observation: { id: 0, status: core::ABSENT, conclusion: core::NONE }, readTime: 0 }\n\n")
	b.WriteString("  action init = all {\n    core::init,\n    schedulePosition' = 0,\n    expectedCall' = { ...NO_EXPECTED_CALL, leaf: \"init\" },\n  }\n")
	for k, step := range s.steps {
		n := k + 1
		names := make([]string, len(step.args))
		fields := []string{fmt.Sprintf("leaf: %q", step.leaf)}
		for j := range step.args {
			names[j] = fmt.Sprintf("arg%d_%d", n, j)
			fields = append(fields, step.fields[j]+": "+names[j])
		}
		call := step.callee
		if len(names) > 0 {
			call += "(" + strings.Join(names, ", ") + ")"
		}
		if len(names) == 0 {
			fmt.Fprintf(&b, "\n  action step%d = %s\n", n, driverStepBlock("  ", k, n, call, fields))
			continue
		}
		fmt.Fprintf(&b, "\n  action step%d = {\n", n)
		for j, arg := range step.args {
			fmt.Fprintf(&b, "    val %s = %s\n", names[j], arg)
		}
		fmt.Fprintf(&b, "    %s\n  }\n", driverStepBlock("    ", k, n, call, fields))
	}
	b.WriteString("\n  action step = any {\n")
	for k := range s.steps {
		fmt.Fprintf(&b, "    step%d,\n", k+1)
	}
	b.WriteString("  }\n}\n")
	return b.String()
}

// driverStepBlock is a driver step's `all` block at indent: it runs at position, makes call, moves
// to next and records the call's fields in expectedCall.
func driverStepBlock(indent string, position, next int, call string, fields []string) string {
	return fmt.Sprintf("all {\n%[1]s  schedulePosition == %[2]d,\n%[1]s  %[3]s,\n%[1]s  schedulePosition' = %[4]d,\n%[1]s  expectedCall' = { ...NO_EXPECTED_CALL, %[5]s },\n%[1]s}",
		indent, position, call, next, strings.Join(fields, ", "))
}

// scheduleTraces runs each chain's driver once with the pinned Quint, through modelreplay's runner
// unchanged, from a root of its own: a canonical temporary directory holding a copy of the
// repository's tool pins and the one generated file schedulesMain, the model verbatim followed by
// every driver. It runs in a subtest of its own, whose working directory is that root while it
// runs; nothing is written into the checkout. Each trace must hold exactly one state for init and
// one for each step of the chain: a step that is not enabled ends a trace short.
func scheduleTraces(t *testing.T, root string, chains []chainSchedule) map[string]modelreplay.Trace {
	t.Helper()
	model, err := os.ReadFile(filepath.Join(root, modelMain))
	if err != nil {
		t.Fatal(err)
	}
	pins, err := os.ReadFile(filepath.Join(root, pinsFile))
	if err != nil {
		t.Fatal(err)
	}
	var generated strings.Builder
	generated.Write(model)
	if !strings.HasSuffix(generated.String(), "\n") {
		generated.WriteString("\n")
	}
	for _, chain := range chains {
		generated.WriteString(driverModule(chain))
	}
	traces := map[string]modelreplay.Trace{}
	if !t.Run("schedule traces", func(t *testing.T) {
		temp, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for path, content := range map[string][]byte{pinsFile: pins, schedulesMain: []byte(generated.String())} {
			full := filepath.Join(temp, path)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, content, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Chdir(temp)
		quint := modelreplay.Quint(t)
		// The drivers' Quint runs take most of the replay's time, so they run side by side, at most
		// two at once, which the CI runner fits; the checks below then read their traces in chain
		// order. A run that fails marks the test failed and ends its own goroutine (QuintRunner.Run
		// calls t.Fatalf), so the check of its chain then fails on the missing trace.
		runs := make([][]modelreplay.Trace, len(chains))
		slots := make(chan struct{}, 2)
		var running sync.WaitGroup
		for i, chain := range chains {
			opts := modelreplay.RunOptions{Main: schedulesMain, Module: driverName(chain.name), Seed: "0x1", Traces: 1, Samples: 1, Steps: len(chain.steps)}
			running.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				runs[i] = quint.Run(t, opts)
			})
		}
		running.Wait()
		for i, chain := range chains {
			got := runs[i]
			if len(got) != 1 {
				t.Fatalf("%s: read %d traces, want 1", chain.name, len(got))
			}
			if want := len(chain.steps) + 1; len(got[0].States) != want {
				t.Fatalf("%s: the driver's trace holds %d states, want exactly %d (init and %d steps): a step was not enabled",
					chain.name, len(got[0].States), want, len(chain.steps))
			}
			trace := got[0]
			trace.Name = chain.name
			traces[chain.name] = trace
		}
	}) {
		t.FailNow()
	}
	return traces
}

// checkoutRoot is the repository root above the test's working directory: the directory holding
// the tool pins, as modelreplay finds it.
func checkoutRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, pinsFile)); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no %s above the test's directory", pinsFile)
		}
		dir = parent
	}
}

// The spans below are the ones the pinned Quint 0.35.0's `quint parse --source-map` gave for the
// literals of this source, with LF and with CRLF line ends: code-point offsets, end inclusive, where
// byte offsets (81, 98, 126 with LF) and UTF-16 offsets (72, 89, 114) differ. A file that starts with
// a byte-order mark does not parse there (QNT000 at offset 0), so no span of a parsed model counts it.
func TestASpanOfTheSourceMapCountsCodePoints(t *testing.T) {
	const lf = "// é ✓ 😀 before the module\nmodule probe {\n  // ñ 😀 é\n  pure val two = 2\n  pure val s = \"😀é\"\n  pure val three = 3\n}\n"
	for _, tc := range []struct {
		name, source string
		spans        [][2]int
	}{
		{"LF", lf, [][2]int{{70, 70}, {87, 90}, {111, 111}}},
		{"CRLF", strings.ReplaceAll(lf, "\n", "\r\n"), [][2]int{{73, 73}, {91, 94}, {116, 116}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slice, err := codePointSlicer(tc.source)
			if err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{"2", `"😀é"`, "3"} {
				if got, ok := slice(tc.spans[i][0], tc.spans[i][1]); !ok || got != want {
					t.Errorf("span %v is %q (%t), want %q", tc.spans[i], got, ok, want)
				}
			}
			last := utf8.RuneCountInString(tc.source) - 1
			if got, ok := slice(last, last); !ok || got != "\n" {
				t.Errorf("the last code point's span is %q (%t), want the last line end", got, ok)
			}
			if got, ok := slice(last, last+1); ok {
				t.Errorf("a span past the end answers %q", got)
			}
		})
	}
	if _, err := codePointSlicer("module m {}\xff\n"); err == nil {
		t.Error("a model that is not valid UTF-8 got a slicer")
	}
}

package textcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// supportEntryKind names the role of an entry in the committed support list.
type supportEntryKind string

const (
	entryTestSupport  supportEntryKind = "test support"
	entryNamedMain    supportEntryKind = "named main"
	entryKeptImport   supportEntryKind = "kept import"
	entryNoProgramYet supportEntryKind = "no program yet"
)

// supportListEntry is one committed classification or exception, paired with a one-sentence reason.
type supportListEntry struct {
	kind   supportEntryKind
	entry  string
	target string // non-empty only for entryKeptImport
	until  string // only for entryNoProgramYet: the change whose program will link the package
	reason string
}

// label formats the entry for logs and failure lines.
func (e supportListEntry) label() string {
	if e.kind == entryKeptImport {
		return fmt.Sprintf("%s -> %s", e.entry, e.target)
	}
	return e.entry
}

// envoySupportList holds the committed exceptions and classifications for the Envoy module:
// packages that are test support despite their names, test/CI/seed mains allowed to link test
// support, temporary kept imports, and server packages whose program has not landed yet, each
// accepted by rule 3 only until a program links it. Every entry carries a one-sentence reason.
var envoySupportList = []supportListEntry{
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/benchtime",
		reason: "The SQL timing harness that tests run; it imports internal/explaintest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/answerswindow",
		reason: "The window rule that the seed main and the measurements share.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/testlimits",
		reason: "The connection budget of Dispatch's test suites, read by CI through store/cmd/connections.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/delivery/deliveryseed",
		reason: "The delivery-history writer behind deliverytest.Seed.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/pmdoc/heavybodies",
		reason: "The heavy bodies that pmdoc's and the API's tests write.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/legionfacts/independent",
		reason: "The independent reading of the per-issue Legion facts, the second side of their checks.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/text/fencecases",
		reason: "The fence table's row schema and decoder that the tests of text, pmdoc and refs share; no production code imports it.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/model/answercases",
		reason: "The answer table's row schema and decoder that the tests of model and of every reader of an answer's line share; no production code imports it.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/dispatch/text/units16cases",
		reason: "The UTF-16 table's row schema, decoder and fuzz seeds that the tests of text and of every UTF-16 counter share; no production code imports it.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/tests3",
		reason: "The S3 container rig for tests.",
	},
	{
		kind:   entryTestSupport,
		entry:  "testnatscallout",
		reason: "The NATS auth hub fixture for packages/daemon's tests.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint",
		reason: "Part of CI's code-rule vettool, which only cmd/code-rules links: the list of its analyzers, which links the analyzers that read the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/copylockorder",
		reason: "Part of CI's code-rule vettool, which cmd/code-rules links, and of api's test binary through keyedwrite: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/decisionblock",
		reason: "Part of CI's code-rule vettool, which only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/eventinsert",
		reason: "Part of CI's code-rule vettool, which only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/fixtureimports",
		reason: "Part of CI's code-rule vettool, which only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/indexwriters",
		reason: "Part of CI's code-rule vettool, which only cmd/code-rules links: an analyzer that reads the store's writers, the test-support census graphstoretest.WriteFunctions.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/internal/program",
		reason: "Part of CI's code-rule vettool, which cmd/code-rules links, and of api's test binary through keyedwrite and projectionwrites: the program summary its analyzers share, which reads the test-support censuses graphstoretest.WriteFunctions and censustest.ProjectedColumns.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/keyedwrite",
		reason: "Part of CI's code-rule vettool, which cmd/code-rules links, and of api's test binary, whose census test reads keyedwrite.WritingSQLFunctions: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/projectionwrites",
		reason: "Part of CI's code-rule vettool, which cmd/code-rules links, and of api's test binary, whose tests import it: an analyzer that reads the projected columns, the test-support census censustest.ProjectedColumns.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/storewriters",
		reason: "Part of CI's code-rule vettool, which only cmd/code-rules links: an analyzer that reads the store's writers and their register, the test-support censuses graphstoretest.WriteFunctions and StoreWriteCallSites.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/v2rawquery",
		reason: "Part of CI's code-rule vettool, which only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryNamedMain,
		entry:  "cmd/dispatch-seed",
		reason: "Seeds a measurement database.",
	},
	{
		kind:   entryNamedMain,
		entry:  "cmd/dispatch-freeze-test",
		reason: "Drives real-server HNSW freeze scenarios, seed measurements and wrong-build controls.",
	},
	{
		kind:   entryNamedMain,
		entry:  "internal/dispatch/store/cmd/connections",
		reason: "Computes CI's Postgres connection budget for .github/scripts/pg-connection-ceiling.sh.",
	},
	{
		kind:   entryNamedMain,
		entry:  "cmd/dev-oidc-issuer",
		reason: "Runs a local sign-in rig for development and tests.",
	},
	{
		kind:   entryNamedMain,
		entry:  "internal/cipher/ciphertest/requestseed",
		reason: "Seeds broker requests as a Cipher test rig.",
	},
	{
		kind:   entryNamedMain,
		entry:  "cmd/dev-proxy-stands",
		reason: "Runs a local proxy rig for development and tests.",
	},
	{
		kind:   entryNamedMain,
		entry:  "loadtest",
		reason: "Drives the load test; its client loadtest/listenerclient sits under its directory.",
	},
	{
		kind:   entryNamedMain,
		entry:  "internal/dispatch/legionfacts/independent/cmd",
		reason: "Runs the independent check of stored Legion facts against production's database after a deploy.",
	},
	{
		kind:   entryNamedMain,
		entry:  "cmd/code-rules",
		reason: "The code-rule analyzers' vettool, which CI runs with go vet -vettool; it links the test-support packages whose censuses its analyzers read.",
	},
	{
		kind:   entryNamedMain,
		entry:  "internal/testnats/cmd/fixturebuckets",
		reason: "Provisions the copied KV buckets on a test or local-stack NATS server.",
	},
	{
		kind:   entryNamedMain,
		entry:  "internal/testnats/cmd/refillrig",
		reason: "Seeds and recreates KV buckets on a fixture NATS server for the refill e2e rig.",
	},
	{
		kind:   entryNamedMain,
		entry:  "internal/testnats/cmd/natsd",
		reason: "Runs the loopback NATS server of the e2e-local and e2e-refill scripts, and provisions its private-projects bucket through bustest.",
	},
	{
		kind:   entryNoProgramYet,
		entry:  "internal/dispatch/rerank",
		until:  "INFRA-5540's integrate-selected change (the reranker step in runSearch) links it",
		reason: "The Cohere Rerank client on Azure AI Foundry, which no setting selects yet.",
	},
	{
		kind:   entryNoProgramYet,
		entry:  "internal/dispatch/lanerepair",
		until:  "INFRA-3663's backfill and reconcile changes, which call its publisher from envoy-dispatch, link it",
		reason: "The publisher of Dispatch's own CI reads on the GitHub lane's repair subject, which nothing calls yet.",
	},
	{
		kind:   entryKeptImport,
		entry:  "internal/dispatch/docs/testhooks.go",
		target: "internal/dispatch/pmdoc/pmdoctest/crafted",
		reason: "That file stays in the untagged build until the test-hook split, cybermonklabs/legion#6852, puts it behind the testhooks build tag.",
	},
}

// envoyRequiredTestSupport lists the packages that rule 6 requires to be classified as test
// support.
var envoyRequiredTestSupport = []string{
	"internal/dispatch/benchtime",
	"internal/dispatch/answerswindow",
	"internal/dispatch/testlimits",
	"internal/dispatch/horizontest",
	"internal/githubtest",
	"internal/dispatch/legion/legiontest",
	"internal/dispatch/api/apitest",
	"internal/dispatch/pmdoc/pmdoctest/crafted",
	"internal/dispatch/docs/docstest",
	"internal/dispatch/delivery/deliveryseed",
	"internal/dispatch/pmdoc/heavybodies",
	"internal/dispatch/legionfacts/independent",
	"internal/dispatch/text/fencecases",
	"internal/dispatch/text/units16cases",
	"internal/dispatch/model/answercases",
}

// testSupportConfig configures analyzeTestSupport for either the real Envoy module or a fixture.
type testSupportConfig struct {
	repoRoot           string
	moduleDir          string
	modulePath         string
	serverTreePrefix   string
	strictPathElemMain string
	explaintestPkg     string
	testkitPrefix      string
	list               []supportListEntry
	minMains           int
	requiredMains      []string
	listEnv            []string
}

// goListError is the subset of go list's PackageError JSON this check reads.
type goListError struct {
	ImportStack []string `json:"ImportStack"`
	Pos         string   `json:"Pos"`
	Err         string   `json:"Err"`
}

// goListPackage is the subset of go list's Package JSON this check reads.
type goListPackage struct {
	ImportPath string        `json:"ImportPath"`
	Name       string        `json:"Name"`
	GoFiles    []string      `json:"GoFiles"`
	CgoFiles   []string      `json:"CgoFiles"`
	Imports    []string      `json:"Imports"`
	Deps       []string      `json:"Deps"`
	Error      *goListError  `json:"Error"`
	DepsErrors []goListError `json:"DepsErrors"`
}

// isMain reports whether go list described a buildable main package.
func (p goListPackage) isMain() bool {
	return p.Name == "main" && (len(p.GoFiles) > 0 || len(p.CgoFiles) > 0)
}

// parsedGoFile holds the imports and build metadata extracted from one .go file during the walk.
type parsedGoFile struct {
	absDir               string
	displayPath          string // relative to moduleDir if inModule, else relative to repoRoot
	inModule             bool
	inTestdata           bool
	pkgRel               string // module-relative package dir if inModule && !inTestdata
	pkgName              string
	isTestFile           bool
	isTesthooks          bool
	matchesLinuxUntagged bool
	imports              []string
}

// modulePkgInfo summarizes the non-test Go files found in one package directory of the module.
type modulePkgInfo struct {
	absDir         string
	allNonTestMain bool
	nonTestCount   int
	// holdsCode is whether a non-test file of the package declares or imports anything beyond its
	// package clause. It is read only for a server package that no main builds (rule 3).
	holdsCode bool
}

// testSupportAnalysis holds the combined results of go list and the walk over the repository.
type testSupportAnalysis struct {
	cfg               testSupportConfig
	listByImport      map[string]goListPackage
	mains             map[string]goListPackage // relPath -> goListPackage (from go list)
	builtByAnyMain    map[string]bool          // relPath -> true
	listErrors        []string
	files             []parsedGoFile
	modulePackages    map[string]*modulePkgInfo
	nestedModPrefixes []string
	listedTestSupport map[string]bool
	namedMains        map[string]bool
	noProgramYet      map[string]string // relPath -> the until of its entryNoProgramYet entry
	keptByFileTarget  map[string]bool   // "file\x00target" -> true
	keptPkgsByTarget  map[string]map[string]bool
	importersByRelPkg map[string]bool // target relPath -> imported by any file outside its own dir
	moduleFileByRel   map[string]parsedGoFile
	moduleFilesByPkg  map[string][]parsedGoFile
}

// supportClass names the rule that classifies a package as test support.
type supportClass string

const (
	classNone    supportClass = ""
	className    supportClass = "name"
	classPlace   supportClass = "place"
	classTestkit supportClass = "internal/testkit/"
	classList    supportClass = "list"
)

// within reports whether rel is prefix or lies below it in slash-separated path form.
func within(rel, prefix string) bool {
	return prefix != "" && (rel == prefix || strings.HasPrefix(rel, prefix+"/"))
}

// isModuleImport returns the module-relative package path for imp when imp belongs to the module
// and not a nested module.
func (a *testSupportAnalysis) isModuleImport(imp string) (string, bool) {
	if imp == a.cfg.modulePath {
		return ".", true
	}
	rel, ok := strings.CutPrefix(imp, a.cfg.modulePath+"/")
	if !ok {
		return "", false
	}
	for _, nested := range a.nestedModPrefixes {
		if within(imp, nested) {
			return "", false
		}
	}
	return rel, true
}

// anyPathElemEndsInTest reports whether any slash-separated segment of rel ends in "test".
func anyPathElemEndsInTest(rel string) bool {
	if rel == "." || rel == "" {
		return false
	}
	for _, elem := range strings.Split(rel, "/") {
		if strings.HasSuffix(elem, "test") {
			return true
		}
	}
	return false
}

// naturalSupportClass returns why rel is test support without consulting the committed list, or
// classNone if only the list could classify it.
func (a *testSupportAnalysis) naturalSupportClass(rel string) supportClass {
	if rel == "" || rel == "." {
		return classNone
	}
	if strings.HasSuffix(path.Base(rel), "test") {
		return className
	}
	if within(rel, a.cfg.testkitPrefix) {
		return classTestkit
	}
	cur := rel
	for {
		i := strings.LastIndex(cur, "/")
		if i < 0 {
			break
		}
		cur = cur[:i]
		if _, isPkg := a.modulePackages[cur]; isPkg && strings.HasSuffix(path.Base(cur), "test") {
			return classPlace
		}
	}
	return classNone
}

// supportClass returns why rel is test support, checking natural rules before the committed list.
func (a *testSupportAnalysis) supportClass(rel string) supportClass {
	if c := a.naturalSupportClass(rel); c != classNone {
		return c
	}
	if a.listedTestSupport[rel] {
		return classList
	}
	return classNone
}

// isTestSupport reports whether rel is classified as a test-support package.
func (a *testSupportAnalysis) isTestSupport(rel string) bool {
	return a.supportClass(rel) != classNone
}

// isMain reports whether rel is a main package according to go list or the walk.
func (a *testSupportAnalysis) isMain(rel string) bool {
	if _, ok := a.mains[rel]; ok {
		return true
	}
	if info, ok := a.modulePackages[rel]; ok && info.nonTestCount > 0 && info.allNonTestMain {
		return true
	}
	return false
}

// underServerTree reports whether rel lies under the configured server package tree.
func (a *testSupportAnalysis) underServerTree(rel string) bool {
	return within(rel, a.cfg.serverTreePrefix)
}

// unbuiltServerPackages returns the sorted non-test, non-main server packages that hold code and
// that no main builds.
func (a *testSupportAnalysis) unbuiltServerPackages() []string {
	var pkgs []string
	for rel, info := range a.modulePackages {
		if !a.underServerTree(rel) || info.nonTestCount == 0 || a.isMain(rel) || a.builtByAnyMain[rel] || !info.holdsCode {
			continue
		}
		pkgs = append(pkgs, rel)
	}
	slices.Sort(pkgs)
	return pkgs
}

// runGoList runs go list -e -json ./... for linux with no build tags in cfg.moduleDir and returns
// the packages and any list errors.
func runGoList(cfg testSupportConfig) ([]goListPackage, []string, error) {
	args := []string{
		"list",
		"-e",
		"-json=ImportPath,Name,GoFiles,CgoFiles,Imports,Deps,Error,DepsErrors",
		"./...",
	}
	cmd := exec.Command("go", args...)
	// Under Bazel the module's directory is its runfiles copy, whose files are links, and go:embed
	// refuses a link, so go list runs in the checkout's copy (testcheckout.Path); a fixture
	// module's directory is absolute and stays as it is.
	dir, err := testcheckout.Path(cfg.moduleDir)
	if err != nil {
		return nil, nil, fmt.Errorf("find the checkout's copy of %s: %w", cfg.moduleDir, err)
	}
	cmd.Dir = dir
	overrides := append([]string{
		"CGO_ENABLED=0",
		"GOOS=linux",
		"GOFLAGS=",
	}, cfg.listEnv...)
	cmd.Env = append(os.Environ(), overrides...)
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr = strings.TrimSpace(string(exitErr.Stderr))
		}
		return nil, nil, fmt.Errorf("go %s in %s: %v: %s", strings.Join(args, " "), cfg.moduleDir, err, stderr)
	}

	var pkgs []goListPackage
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg goListPackage
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, nil, fmt.Errorf("decode go list JSON in %s: %v", cfg.moduleDir, err)
		}
		pkgs = append(pkgs, pkg)
	}

	var errs []string
	mains := make(map[string]bool)
	for _, pkg := range pkgs {
		if pkg.Error != nil {
			errs = append(errs, formatListError(pkg.ImportPath, *pkg.Error))
		}
		for _, de := range pkg.DepsErrors {
			errs = append(errs, formatListError(pkg.ImportPath, de))
		}
		if pkg.isMain() {
			mains[pkg.ImportPath] = true
		}
	}
	if cfg.minMains > 0 && len(mains) < cfg.minMains {
		errs = append(errs, fmt.Sprintf("go list returned %d mains, want at least %d", len(mains), cfg.minMains))
	}
	for _, req := range cfg.requiredMains {
		want := cfg.modulePath + "/" + req
		if req == "." {
			want = cfg.modulePath
		}
		if !mains[want] {
			errs = append(errs, fmt.Sprintf("go list missed required main %s", req))
		}
	}
	slices.Sort(errs)
	return pkgs, errs, nil
}

// formatListError formats one go list package or dependency error for failure output.
func formatListError(pkgPath string, e goListError) string {
	if e.Pos != "" {
		return fmt.Sprintf("%s (%s): %s", pkgPath, e.Pos, e.Err)
	}
	return fmt.Sprintf("%s: %s", pkgPath, e.Err)
}

// linuxNoTagBuildContext returns the linux, cgo-free, tag-free build context used to match files.
func linuxNoTagBuildContext() build.Context {
	ctx := build.Default
	ctx.GOOS = "linux"
	ctx.GOARCH = runtime.GOARCH
	ctx.CgoEnabled = false
	ctx.BuildTags = nil
	ctx.ToolTags = nil
	ctx.UseAllFiles = false
	return ctx
}

// parseFileBuildConstraint extracts the effective build constraint expression from the file's
// leading comments (before the package clause), preferring //go:build over legacy // +build lines.
func parseFileBuildConstraint(file *ast.File) (constraint.Expr, error) {
	var goBuild constraint.Expr
	var plusBuild constraint.Expr
	for _, cg := range file.Comments {
		if cg.Pos() >= file.Package {
			break
		}
		for _, c := range cg.List {
			text := c.Text
			if constraint.IsGoBuild(text) {
				expr, err := constraint.Parse(text)
				if err != nil {
					return nil, err
				}
				goBuild = expr
			} else if constraint.IsPlusBuild(text) {
				expr, err := constraint.Parse(text)
				if err != nil {
					return nil, err
				}
				if plusBuild == nil {
					plusBuild = expr
				} else {
					plusBuild = &constraint.AndExpr{X: plusBuild, Y: expr}
				}
			}
		}
	}
	if goBuild != nil {
		return goBuild, nil
	}
	return plusBuild, nil
}

// requiresTesthooks reports whether expr is unsatisfiable with testhooks=false across every
// true/false assignment of its other tags.
func requiresTesthooks(expr constraint.Expr) bool {
	if expr == nil {
		return false
	}
	tags := collectConstraintTags(expr)
	if !slices.Contains(tags, "testhooks") {
		return false
	}
	others := make([]string, 0, len(tags)-1)
	for _, tag := range tags {
		if tag != "testhooks" {
			others = append(others, tag)
		}
	}
	// Evaluate every assignment of the other tags with testhooks=false.
	n := len(others)
	if n > 20 {
		// Unlikely in real Go build lines; fail closed (not a testhooks file).
		return false
	}
	total := 1 << n
	assign := make(map[string]bool, n+1)
	assign["testhooks"] = false
	for mask := range total {
		for i, tag := range others {
			assign[tag] = (mask & (1 << i)) != 0
		}
		if expr.Eval(func(tag string) bool { return assign[tag] }) {
			return false
		}
	}
	return true
}

// collectConstraintTags returns the sorted unique build tags referenced by expr.
func collectConstraintTags(expr constraint.Expr) []string {
	seen := make(map[string]bool)
	var walk func(constraint.Expr)
	walk = func(e constraint.Expr) {
		switch x := e.(type) {
		case *constraint.TagExpr:
			seen[x.Tag] = true
		case *constraint.NotExpr:
			walk(x.X)
		case *constraint.AndExpr:
			walk(x.X)
			walk(x.Y)
		case *constraint.OrExpr:
			walk(x.X)
			walk(x.Y)
		}
	}
	walk(expr)
	return slices.Sorted(maps.Keys(seen))
}

// analyzeTestSupport runs go list and walks the repository to index packages, mains, and imports.
func analyzeTestSupport(cfg testSupportConfig) (*testSupportAnalysis, error) {
	absRepoRoot, err := filepath.Abs(cfg.repoRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve repo root %s: %w", cfg.repoRoot, err)
	}
	absModuleDir, err := filepath.Abs(cfg.moduleDir)
	if err != nil {
		return nil, fmt.Errorf("resolve module dir %s: %w", cfg.moduleDir, err)
	}

	listPkgs, listErrs, err := runGoList(cfg)
	if err != nil {
		return nil, err
	}

	a := &testSupportAnalysis{
		cfg:               cfg,
		listByImport:      make(map[string]goListPackage, len(listPkgs)),
		mains:             make(map[string]goListPackage),
		builtByAnyMain:    make(map[string]bool),
		listErrors:        listErrs,
		modulePackages:    make(map[string]*modulePkgInfo),
		listedTestSupport: make(map[string]bool),
		namedMains:        make(map[string]bool),
		noProgramYet:      make(map[string]string),
		keptByFileTarget:  make(map[string]bool),
		keptPkgsByTarget:  make(map[string]map[string]bool),
		importersByRelPkg: make(map[string]bool),
		moduleFileByRel:   make(map[string]parsedGoFile),
		moduleFilesByPkg:  make(map[string][]parsedGoFile),
	}

	for _, e := range cfg.list {
		switch e.kind {
		case entryTestSupport:
			a.listedTestSupport[e.entry] = true
		case entryNamedMain:
			a.namedMains[e.entry] = true
		case entryKeptImport:
			a.keptByFileTarget[e.entry+"\x00"+e.target] = true
			pkgDir := path.Dir(e.entry)
			if a.keptPkgsByTarget[e.target] == nil {
				a.keptPkgsByTarget[e.target] = make(map[string]bool)
			}
			a.keptPkgsByTarget[e.target][pkgDir] = true
		case entryNoProgramYet:
			a.noProgramYet[e.entry] = e.until
		}
	}

	// The walk: walk inside moduleDir first to discover nested modules and module packages.
	fset := token.NewFileSet()
	buildCtx := linuxNoTagBuildContext()
	var nestedModDirs []string

	parseOne := func(absPath string, inModule, inTestdata bool) error {
		astFile, err := parser.ParseFile(fset, absPath, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return fmt.Errorf("parse %s: %w", absPath, err)
		}
		expr, err := parseFileBuildConstraint(astFile)
		if err != nil {
			return fmt.Errorf("parse build constraint in %s: %w", absPath, err)
		}

		imports := make([]string, 0, len(astFile.Imports))
		for _, spec := range astFile.Imports {
			unquoted, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("unquote import in %s: %w", absPath, err)
			}
			imports = append(imports, unquoted)
		}

		absDir := filepath.Dir(absPath)
		var displayPath string
		var pkgRel string
		if inModule {
			rel, err := filepath.Rel(absModuleDir, absPath)
			if err != nil {
				return err
			}
			displayPath = filepath.ToSlash(rel)
			if !inTestdata {
				relDir, err := filepath.Rel(absModuleDir, absDir)
				if err != nil {
					return err
				}
				pkgRel = filepath.ToSlash(relDir)
			}
		} else {
			rel, err := filepath.Rel(absRepoRoot, absPath)
			if err != nil {
				return err
			}
			displayPath = filepath.ToSlash(rel)
		}

		isTest := strings.HasSuffix(absPath, "_test.go")
		matchedLinux := false
		if inModule && !inTestdata {
			m, err := buildCtx.MatchFile(absDir, filepath.Base(absPath))
			if err != nil {
				return fmt.Errorf("match build tags for %s: %w", absPath, err)
			}
			matchedLinux = m
		}

		pf := parsedGoFile{
			absDir:               absDir,
			displayPath:          displayPath,
			inModule:             inModule,
			inTestdata:           inTestdata,
			pkgRel:               pkgRel,
			pkgName:              astFile.Name.Name,
			isTestFile:           isTest,
			isTesthooks:          requiresTesthooks(expr),
			matchesLinuxUntagged: matchedLinux,
			imports:              imports,
		}
		a.files = append(a.files, pf)

		if inModule && !inTestdata {
			info, ok := a.modulePackages[pkgRel]
			if !ok {
				info = &modulePkgInfo{
					absDir:         absDir,
					allNonTestMain: true,
				}
				a.modulePackages[pkgRel] = info
			}
			if !isTest {
				info.nonTestCount++
				if pf.pkgName != "main" {
					info.allNonTestMain = false
				}
			}
			a.moduleFileByRel[displayPath] = pf
			a.moduleFilesByPkg[pkgRel] = append(a.moduleFilesByPkg[pkgRel], pf)
		}
		return nil
	}

	walkTestdata := func(root string, inModule bool) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				name := d.Name()
				if name == "vendor" || name == "node_modules" || name == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			return parseOne(p, inModule, true)
		})
	}

	// Walk inside the Envoy/fixture module.
	err = filepath.WalkDir(absModuleDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == absModuleDir {
				return nil
			}
			name := d.Name()
			if name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if name == "testdata" {
				if err := walkTestdata(p, true); err != nil {
					return err
				}
				return filepath.SkipDir
			}
			if _, statErr := os.Stat(filepath.Join(p, "go.mod")); statErr == nil {
				nestedModDirs = append(nestedModDirs, p)
				rel, relErr := filepath.Rel(absModuleDir, p)
				if relErr != nil {
					return relErr
				}
				a.nestedModPrefixes = append(a.nestedModPrefixes, cfg.modulePath+"/"+filepath.ToSlash(rel))
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		return parseOne(p, true, false)
	})
	if err != nil {
		return nil, fmt.Errorf("walk module %s: %w", absModuleDir, err)
	}

	// Walk outside the Envoy/fixture module (repo root skipping moduleDir, plus each nested module).
	walkOutside := func(root string, skipDir string) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if skipDir != "" && p == skipDir {
					return filepath.SkipDir
				}
				name := d.Name()
				if p != root && (name == ".git" || name == "node_modules" || name == "vendor") {
					return filepath.SkipDir
				}
				if name == "testdata" {
					if err := walkTestdata(p, false); err != nil {
						return err
					}
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") {
				return nil
			}
			return parseOne(p, false, false)
		})
	}
	if err := walkOutside(absRepoRoot, absModuleDir); err != nil {
		return nil, fmt.Errorf("walk outside module under %s: %w", absRepoRoot, err)
	}
	for _, nested := range nestedModDirs {
		if err := walkOutside(nested, ""); err != nil {
			return nil, fmt.Errorf("walk nested module %s: %w", nested, err)
		}
	}

	// Index go list packages now that nestedModPrefixes are known.
	for _, pkg := range listPkgs {
		a.listByImport[pkg.ImportPath] = pkg
		rel, ok := a.isModuleImport(pkg.ImportPath)
		if !ok {
			continue
		}
		if pkg.isMain() {
			a.mains[rel] = pkg
			for _, dep := range pkg.Deps {
				if depRel, ok := a.isModuleImport(dep); ok {
					a.builtByAnyMain[depRel] = true
				}
			}
		}
	}

	// A server package that no main builds breaks rule 3 only where it holds code. One whose
	// non-test files hold nothing but their package clause links nothing into any program, as a
	// package made empty ahead of the code a move brings into it links nothing.
	for rel, info := range a.modulePackages {
		if !a.underServerTree(rel) || info.nonTestCount == 0 || a.isMain(rel) || a.builtByAnyMain[rel] {
			continue
		}
		for _, pf := range a.moduleFilesByPkg[rel] {
			if pf.isTestFile {
				continue
			}
			full, err := parser.ParseFile(fset, filepath.Join(pf.absDir, path.Base(pf.displayPath)), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", pf.displayPath, err)
			}
			if len(full.Decls) > 0 {
				info.holdsCode = true
				break
			}
		}
	}

	// Index external-to-directory importers for rule 4 (every file in the repo counts, including
	// test files, tagged files, testdata files, and outside-module files).
	for _, pf := range a.files {
		for _, imp := range pf.imports {
			targetRel, ok := a.isModuleImport(imp)
			if !ok {
				continue
			}
			if info, exists := a.modulePackages[targetRel]; exists && pf.absDir == info.absDir {
				continue
			}
			a.importersByRelPkg[targetRel] = true
		}
	}

	return a, nil
}

// rule1Importers checks rule 1: non-test files outside test support and named mains may not
// import test support.
func (a *testSupportAnalysis) rule1Importers() []string {
	var breaks []string
	for _, pf := range a.files {
		if pf.inTestdata || pf.isTestFile || pf.isTesthooks {
			continue
		}
		if pf.inModule && (a.isTestSupport(pf.pkgRel) || a.namedMains[pf.pkgRel]) {
			continue
		}
		for _, imp := range pf.imports {
			targetRel, ok := a.isModuleImport(imp)
			if !ok || !a.isTestSupport(targetRel) {
				continue
			}
			if pf.inModule && a.keptByFileTarget[pf.displayPath+"\x00"+targetRel] {
				continue
			}
			targetName := imp
			if pf.inModule {
				targetName = targetRel
			}
			breaks = append(breaks, fmt.Sprintf("%s imports %s", pf.displayPath, targetName))
		}
	}
	slices.Sort(breaks)
	return slices.Compact(breaks)
}

// rule2Programs checks rule 2: unnamed mains may not link test-support packages (or, for the
// strict main, any path segment ending in "test").
func (a *testSupportAnalysis) rule2Programs() []string {
	var breaks []string
	for _, mainRel := range slices.Sorted(maps.Keys(a.mains)) {
		if a.namedMains[mainRel] {
			continue
		}
		mainPkg := a.mains[mainRel]
		// Collect packages in this main's build (the main itself + its Deps).
		buildPkgs := make([]goListPackage, 0, 1+len(mainPkg.Deps))
		buildPkgs = append(buildPkgs, mainPkg)
		for _, dep := range mainPkg.Deps {
			if dp, ok := a.listByImport[dep]; ok {
				buildPkgs = append(buildPkgs, dp)
			}
		}

		for _, dep := range mainPkg.Deps {
			depRel, ok := a.isModuleImport(dep)
			if !ok {
				continue
			}
			forbidden := a.isTestSupport(depRel) || (mainRel == a.cfg.strictPathElemMain && anyPathElemEndsInTest(depRel))
			if !forbidden {
				continue
			}

			keptPkgs := a.keptPkgsByTarget[depRel]
			if len(keptPkgs) == 0 {
				breaks = append(breaks, fmt.Sprintf("%s links %s", mainRel, depRel))
				continue
			}

			// A kept import excuses a main's link of depRel only when every package of the main's
			// build whose go list Imports lists dep is a kept import's package, and in each such
			// package every file of the linux, tag-free build that imports dep is a kept import's
			// file.
			var otherImporters []string
			var keptImportersSeen []string
			for _, bp := range buildPkgs {
				if !slices.Contains(bp.Imports, dep) {
					continue
				}
				bpRel, ok := a.isModuleImport(bp.ImportPath)
				if !ok {
					otherImporters = append(otherImporters, bp.ImportPath)
					continue
				}
				if !keptPkgs[bpRel] {
					otherImporters = append(otherImporters, bpRel)
					continue
				}
				keptImportersSeen = append(keptImportersSeen, bpRel)
			}
			if len(otherImporters) > 0 {
				slices.Sort(otherImporters)
				for _, other := range otherImporters {
					breaks = append(breaks, fmt.Sprintf("%s links %s through %s", mainRel, depRel, other))
				}
			}
			// Also verify the kept package(s) have no second linux untagged non-test file importing dep.
			var extraFiles []string
			foundKeptFile := false
			for _, kpRel := range keptImportersSeen {
				for _, pf := range a.moduleFilesByPkg[kpRel] {
					if pf.isTestFile || !pf.matchesLinuxUntagged {
						continue
					}
					if !slices.Contains(pf.imports, dep) {
						continue
					}
					if a.keptByFileTarget[pf.displayPath+"\x00"+depRel] {
						foundKeptFile = true
					} else {
						extraFiles = append(extraFiles, pf.displayPath)
					}
				}
			}
			if len(extraFiles) > 0 {
				slices.Sort(extraFiles)
				breaks = append(breaks, fmt.Sprintf("%s links %s through %s", mainRel, depRel, strings.Join(extraFiles, ", ")))
			} else if len(otherImporters) == 0 && !foundKeptFile {
				breaks = append(breaks, fmt.Sprintf("%s links %s", mainRel, depRel))
			}
		}
	}
	slices.Sort(breaks)
	return slices.Compact(breaks)
}

// rule3ServerPackages checks rule 3: non-test server packages that hold code must be in at least
// one main's build unless classified as test support, or listed as having no program yet (rule 5
// asks for that entry's removal once a program links the package).
func (a *testSupportAnalysis) rule3ServerPackages() []string {
	var breaks []string
	for _, rel := range a.unbuiltServerPackages() {
		if _, noProgramYet := a.noProgramYet[rel]; !noProgramYet && !a.isTestSupport(rel) {
			breaks = append(breaks, rel)
		}
	}
	return breaks
}

// programsLinking returns the sorted mains whose build holds rel.
func (a *testSupportAnalysis) programsLinking(rel string) []string {
	imp := a.cfg.modulePath + "/" + rel
	var programs []string
	for mainRel, mainPkg := range a.mains {
		if slices.Contains(mainPkg.Deps, imp) {
			programs = append(programs, mainRel)
		}
	}
	slices.Sort(programs)
	return programs
}

// rule4UnimportedTestSupport checks rule 4: every test-support package under the server tree must
// be imported by at least one file outside its directory.
func (a *testSupportAnalysis) rule4UnimportedTestSupport() []string {
	var breaks []string
	for rel := range a.modulePackages {
		if !a.underServerTree(rel) {
			continue
		}
		if !a.isTestSupport(rel) || a.isMain(rel) {
			continue
		}
		if !a.importersByRelPkg[rel] {
			breaks = append(breaks, rel)
		}
	}
	slices.Sort(breaks)
	return breaks
}

// rule5List checks rule 5: every entry in the committed support list must be valid, non-redundant,
// and have a reason; an entryNoProgramYet entry also names its until, and breaks as soon as a
// program links its package, so the change that adds the program removes the entry.
func (a *testSupportAnalysis) rule5List() []string {
	var breaks []string
	for _, e := range a.cfg.list {
		if strings.TrimSpace(e.reason) == "" {
			breaks = append(breaks, fmt.Sprintf("%s (%s): empty reason", e.label(), e.kind))
		}
		switch e.kind {
		case entryTestSupport:
			if _, ok := a.modulePackages[e.entry]; !ok {
				breaks = append(breaks, fmt.Sprintf("%s (%s): package does not exist", e.entry, e.kind))
				continue
			}
			if nat := a.naturalSupportClass(e.entry); nat != classNone {
				breaks = append(breaks, fmt.Sprintf("%s (%s): already test support by %s", e.entry, e.kind, nat))
			}
		case entryNamedMain:
			mainPkg, ok := a.mains[e.entry]
			if !ok {
				breaks = append(breaks, fmt.Sprintf("%s (%s): not a main", e.entry, e.kind))
				continue
			}
			linksSupport := false
			for _, dep := range mainPkg.Deps {
				if depRel, ok := a.isModuleImport(dep); ok && a.isTestSupport(depRel) {
					linksSupport = true
					break
				}
			}
			if !linksSupport {
				breaks = append(breaks, fmt.Sprintf("%s (%s): links no test-support package", e.entry, e.kind))
			}
		case entryKeptImport:
			pf, ok := a.moduleFileByRel[e.entry]
			if !ok {
				breaks = append(breaks, fmt.Sprintf("%s (%s): file does not exist", e.label(), e.kind))
				continue
			}
			wantImport := a.cfg.modulePath + "/" + e.target
			if !slices.Contains(pf.imports, wantImport) {
				breaks = append(breaks, fmt.Sprintf("%s (%s): file does not import %s", e.label(), e.kind, e.target))
				continue
			}
			if !pf.matchesLinuxUntagged {
				breaks = append(breaks, fmt.Sprintf("%s (%s): file is outside the linux, tag-free build", e.label(), e.kind))
			}
			if !a.isTestSupport(e.target) {
				breaks = append(breaks, fmt.Sprintf("%s (%s): target %s is not test support", e.label(), e.kind, e.target))
			}
		case entryNoProgramYet:
			if strings.TrimSpace(e.until) == "" {
				breaks = append(breaks, fmt.Sprintf("%s (%s): empty until", e.entry, e.kind))
			}
			if _, ok := a.modulePackages[e.entry]; !ok {
				breaks = append(breaks, fmt.Sprintf("%s (%s): package does not exist", e.entry, e.kind))
				continue
			}
			if programs := a.programsLinking(e.entry); len(programs) > 0 {
				verb := "links"
				if len(programs) > 1 {
					verb = "link"
				}
				breaks = append(breaks, fmt.Sprintf("remove the entryNoProgramYet entry for %s: %s now %s it", e.entry, strings.Join(programs, ", "), verb))
				continue
			}
			if !slices.Contains(a.unbuiltServerPackages(), e.entry) || a.isTestSupport(e.entry) {
				breaks = append(breaks, fmt.Sprintf("%s (%s): rule 3 asks no program of it", e.entry, e.kind))
			}
		default:
			breaks = append(breaks, fmt.Sprintf("%s: unknown entry kind %q", e.label(), e.kind))
		}
	}
	slices.Sort(breaks)
	return breaks
}

// rule6NamedClassifications checks rule 6: the named test-support packages, the connections main,
// and legion/metrics in cmd/dispatch's own build.
func (a *testSupportAnalysis) rule6NamedClassifications() []string {
	var breaks []string
	for _, pkg := range envoyRequiredTestSupport {
		if _, ok := a.modulePackages[pkg]; !ok {
			breaks = append(breaks, fmt.Sprintf("%s: package not found", pkg))
			continue
		}
		if !a.isTestSupport(pkg) {
			breaks = append(breaks, fmt.Sprintf("%s: not classified as test support", pkg))
		}
	}
	const connectionsMain = "internal/dispatch/store/cmd/connections"
	if !a.namedMains[connectionsMain] {
		breaks = append(breaks, fmt.Sprintf("%s: not a named main", connectionsMain))
	} else if _, ok := a.mains[connectionsMain]; !ok {
		breaks = append(breaks, fmt.Sprintf("%s: not listed as a main", connectionsMain))
	}

	const metricsPkg = "internal/dispatch/legion/metrics"
	dispatchMain, ok := a.mains["cmd/dispatch"]
	if !ok {
		breaks = append(breaks, "cmd/dispatch: not listed as a main")
	} else if !slices.Contains(dispatchMain.Deps, a.cfg.modulePath+"/"+metricsPkg) {
		breaks = append(breaks, fmt.Sprintf("%s: not in cmd/dispatch's own build", metricsPkg))
	}
	for _, e := range a.cfg.list {
		if e.entry == metricsPkg || e.target == metricsPkg {
			breaks = append(breaks, fmt.Sprintf("%s: must not appear in the check's list", metricsPkg))
		}
	}
	slices.Sort(breaks)
	return breaks
}

// rule7Explaintest checks rule 7: non-test files outside test-support packages may not import
// internal/explaintest.
func (a *testSupportAnalysis) rule7Explaintest() []string {
	if a.cfg.explaintestPkg == "" {
		return nil
	}
	targetImport := a.cfg.modulePath + "/" + a.cfg.explaintestPkg
	var breaks []string
	for _, pf := range a.files {
		if pf.inTestdata || pf.isTestFile {
			continue
		}
		if pf.inModule && a.isTestSupport(pf.pkgRel) {
			continue
		}
		if slices.Contains(pf.imports, targetImport) {
			breaks = append(breaks, pf.displayPath)
		}
	}
	slices.Sort(breaks)
	return slices.Compact(breaks)
}

// TestTestSupportStaysInTestsAndEachServerPackageIsInAProgram checks the test-support, program,
// and server-package boundaries across the Envoy module and repository.
func TestTestSupportStaysInTestsAndEachServerPackageIsInAProgram(t *testing.T) {
	t.Parallel()

	cfg := testSupportConfig{
		repoRoot:           "../../../..",
		moduleDir:          envoyRoot,
		modulePath:         envoyModule,
		serverTreePrefix:   "internal/dispatch",
		strictPathElemMain: "cmd/dispatch",
		explaintestPkg:     "internal/explaintest",
		testkitPrefix:      "internal/testkit",
		list:               envoySupportList,
		minMains:           25,
		requiredMains: []string{
			"cmd/dispatch",
			"cmd/cipherd",
			"cmd/cipher",
			"loadtest/browsertype",
		},
	}

	a, err := analyzeTestSupport(cfg)
	if err != nil {
		t.Fatalf("analyze module: %v", err)
	}
	if len(a.listErrors) > 0 {
		t.Fatalf("go list failed:\n\t%s", strings.Join(a.listErrors, "\n\t"))
	}

	t.Logf("read %d mains and %d Go files across the repository", len(a.mains), len(a.files))
	t.Logf("list entries (%d):", len(cfg.list))
	for _, e := range cfg.list {
		t.Logf("  [%s] %s — %s", e.kind, e.label(), e.reason)
	}
	unbuiltServerPkgs := a.unbuiltServerPackages()
	t.Logf("non-test packages under %s in no main's build (%d):", cfg.serverTreePrefix, len(unbuiltServerPkgs))
	for _, rel := range unbuiltServerPkgs {
		class := a.supportClass(rel)
		until, noProgramYet := a.noProgramYet[rel]
		switch {
		case class != classNone:
			t.Logf("  %s — test support by %s", rel, class)
		case noProgramYet:
			t.Logf("  %s — no program yet, until %s", rel, until)
		default:
			t.Logf("  %s — none (break)", rel)
		}
	}

	report := func(t *testing.T, what string, breaks []string) {
		t.Helper()
		if len(breaks) > 0 {
			t.Errorf("%s (%d):\n%s", what, len(breaks), strings.Join(breaks, "\n"))
		}
	}

	t.Run("importers", func(t *testing.T) {
		report(t, "disallowed non-test imports of test support", a.rule1Importers())
	})
	t.Run("programs", func(t *testing.T) {
		report(t, "unnamed mains linking test support", a.rule2Programs())
	})
	t.Run("server packages", func(t *testing.T) {
		report(t, "non-test server packages in no main's build", a.rule3ServerPackages())
	})
	t.Run("unimported test support", func(t *testing.T) {
		report(t, "unimported test-support packages under internal/dispatch", a.rule4UnimportedTestSupport())
	})
	t.Run("list", func(t *testing.T) {
		report(t, "invalid or unused list entries", a.rule5List())
	})
	t.Run("named classifications", func(t *testing.T) {
		report(t, "named classifications and legion/metrics", a.rule6NamedClassifications())
	})
	t.Run("explaintest", func(t *testing.T) {
		report(t, "non-test imports of internal/explaintest outside test support", a.rule7Explaintest())
	})
}

// writeFixtureTree writes files relative to a temporary repository root, with module
// "example.com/fixture" under "fixture/". If files has no "fixture/go.mod", writeFixtureTree adds a
// default one to the caller's map.
func writeFixtureTree(t *testing.T, files map[string]string) (repoRoot, moduleDir string) {
	t.Helper()
	repoRoot = t.TempDir()
	moduleDir = filepath.Join(repoRoot, "fixture")
	if err := os.MkdirAll(moduleDir, 0o755); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}
	if _, hasGoMod := files["fixture/go.mod"]; !hasGoMod {
		files["fixture/go.mod"] = "module example.com/fixture\n\ngo 1.24\n"
	}
	for rel, content := range files {
		full := filepath.Join(repoRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return repoRoot, moduleDir
}

// fixtureConfig returns a testSupportConfig targeting the temporary fixture module.
func fixtureConfig(repoRoot, moduleDir string, list []supportListEntry) testSupportConfig {
	return testSupportConfig{
		repoRoot:           repoRoot,
		moduleDir:          moduleDir,
		modulePath:         "example.com/fixture",
		serverTreePrefix:   "internal/dispatch",
		strictPathElemMain: "cmd/dispatch",
		explaintestPkg:     "internal/explaintest",
		testkitPrefix:      "internal/testkit",
		list:               list,
		listEnv: []string{
			"GOWORK=off",
			"GOFLAGS=-mod=mod",
			"GOPROXY=off",
		},
	}
}

// analyzeFixture writes a fixture repository, analyzes it, and fails t on any setup or go list
// error.
func analyzeFixture(t *testing.T, files map[string]string, list []supportListEntry) *testSupportAnalysis {
	t.Helper()
	repoRoot, moduleDir := writeFixtureTree(t, files)
	a, err := analyzeTestSupport(fixtureConfig(repoRoot, moduleDir, list))
	if err != nil {
		t.Fatalf("analyzeFixture: %v", err)
	}
	if len(a.listErrors) > 0 {
		t.Fatalf("unexpected go list errors:\n\t%s", strings.Join(a.listErrors, "\n\t"))
	}
	return a
}

// assertExactBreaks fails t unless got matches want element for element.
func assertExactBreaks(t *testing.T, rule string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s breaks:\n got: %q\nwant: %q", rule, got, want)
	}
}

// TestTheTestSupportRulesFindEachBreak exercises each test-support rule against temporary fixture
// modules.
func TestTheTestSupportRulesFindEachBreak(t *testing.T) {
	t.Parallel()

	const footestFile = "package footest\n\nconst Marker = 1\n"

	// Row 1: A non-test file of an ordinary package imports a/footest.
	t.Run("row01_ordinary_imports_footest", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/ord.go imports a/footest"})
	})

	// Row 2: Same import under //go:build testhooks.
	t.Run("row02_testhooks_tag_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build testhooks\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 3: Same import under //go:build linux && testhooks.
	t.Run("row03_linux_and_testhooks_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build linux && testhooks\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 4: Same import under //go:build testhooks || linux.
	t.Run("row04_testhooks_or_linux_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build testhooks || linux\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/hooks.go imports a/footest"})
	})

	// Row 5: Same import under //go:build !testhooks.
	t.Run("row05_not_testhooks_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build !testhooks\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/hooks.go imports a/footest"})
	})

	// Row 6: Same import under //go:build darwin, beside untagged files of the package.
	t.Run("row06_darwin_tag_beside_untagged_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n",
			"fixture/ord/ord_darwin.go":    "//go:build darwin\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/ord_darwin.go imports a/footest"})
	})

	// Row 7: Same import in internal _test.go and external _test.go.
	t.Run("row07_internal_and_external_test_files_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n",
			"fixture/ord/ord_test.go":      "package ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/ord/ord_ext_test.go":  "package ord_test\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 8: A test-support package imports another.
	t.Run("row08_test_support_imports_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/b/bartest/bartest.go": "package bartest\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 9: A named main imports a test-support package.
	t.Run("row09_named_main_imports_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/cmd/seed/main.go":     "package main\n\nimport _ \"example.com/fixture/a/footest\"\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryNamedMain, entry: "cmd/seed", reason: "Seed main for fixture."},
		})
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), nil)
	})

	// Row 10: An unnamed main links a test-support package through an ordinary package.
	t.Run("row10_unnamed_main_links_test_support_through_ordinary", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/cmd/app/main.go":      "package main\n\nimport _ \"example.com/fixture/ord\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/ord.go imports a/footest"})
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/app links a/footest"})
	})

	// Row 11: A package under the directory of x/sometest is test support (place).
	t.Run("row11_under_sometest_is_test_support_by_place", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":     footestFile,
			"fixture/x/sometest/sometest.go":   "package sometest\n",
			"fixture/x/sometest/sub/helper.go": "package sub\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 12: A package under internal/testkit/ is test support.
	t.Run("row12_under_testkit_is_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":    footestFile,
			"fixture/internal/testkit/kit.go": "package testkit\n",
			"fixture/internal/testkit/h/h.go": "package h\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 13: A package the list names is test support.
	t.Run("row13_listed_package_is_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/rig/rig.go":           "package rig\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "rig", reason: "Fixture test rig."},
		})
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), nil)
	})

	// Row 14: Main named drivetest with package drivetest/client it imports.
	t.Run("row14_drivetest_main_named_vs_unnamed", func(t *testing.T) {
		files := map[string]string{
			"fixture/drivetest/main.go":          "package main\n\nimport _ \"example.com/fixture/drivetest/client\"\n\nfunc main() {}\n",
			"fixture/drivetest/client/client.go": "package client\n",
		}
		named := analyzeFixture(t, files, []supportListEntry{
			{kind: entryNamedMain, entry: "drivetest", reason: "Load driver main."},
		})
		assertExactBreaks(t, "rule2 (named)", named.rule2Programs(), nil)
		assertExactBreaks(t, "rule5 (named)", named.rule5List(), nil)

		unnamed := analyzeFixture(t, files, nil)
		assertExactBreaks(t, "rule2 (unnamed)", unnamed.rule2Programs(), []string{"drivetest links drivetest/client"})
	})

	// Row 15: Ordinary package under internal/dispatch/ with one declaration, in no main's build.
	t.Run("row15_unbuilt_server_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/orphan/orphan.go": "package orphan\n\nconst Marker = 1\n",
		}, nil)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), []string{"internal/dispatch/orphan"})
	})

	// Row 16: Directory under internal/dispatch/ with only _test.go files.
	t.Run("row16_test_only_dir_under_dispatch", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/onlytests/only_test.go": "package onlytests\n",
		}, nil)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), nil)
	})

	// Row 17: Ordinary package under internal/dispatch/ in a main's build.
	t.Run("row17_built_server_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/live/live.go": "package live\n",
			"fixture/cmd/app/main.go":                "package main\n\nimport _ \"example.com/fixture/internal/dispatch/live\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), nil)
	})

	// Row 18: Test-support package under internal/dispatch/ that no file outside its directory imports.
	t.Run("row18_unimported_dispatch_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/unusedtest/u.go":      "package unusedtest\n",
			"fixture/internal/dispatch/unusedtest/u_test.go": "package unusedtest_test\n\nimport _ \"example.com/fixture/internal/dispatch/unusedtest\"\n",
		}, nil)
		assertExactBreaks(t, "rule4", a.rule4UnimportedTestSupport(), []string{"internal/dispatch/unusedtest"})
	})

	// Row 19: Same package imported only by another package's _test.go file, or only by a tagged file.
	t.Run("row19_imported_only_by_test_or_tagged_file", func(t *testing.T) {
		byTest := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/usedtest/u.go": "package usedtest\n",
			"fixture/other/other_test.go":             "package other\n\nimport _ \"example.com/fixture/internal/dispatch/usedtest\"\n",
		}, nil)
		assertExactBreaks(t, "rule4 (by _test.go)", byTest.rule4UnimportedTestSupport(), nil)

		byTagged := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/usedtest/u.go": "package usedtest\n",
			"fixture/other/tagged.go":                 "//go:build testhooks\n\npackage other\n\nimport _ \"example.com/fixture/internal/dispatch/usedtest\"\n",
		}, nil)
		assertExactBreaks(t, "rule4 (by tagged file)", byTagged.rule4UnimportedTestSupport(), nil)
	})

	// Row 20: List entry for a package that does not exist.
	t.Run("row20_list_entry_nonexistent_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/ord/ord.go": "package ord\n",
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "internal/dispatch/ghost", reason: "Does not exist."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"internal/dispatch/ghost (test support): package does not exist"})
	})

	// Row 21: List entry for a package already test support by name.
	t.Run("row21_list_entry_already_test_support_by_name", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "a/footest", reason: "Redundant entry."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"a/footest (test support): already test support by name"})
	})

	// Row 22: Named main that links no test-support package.
	t.Run("row22_named_main_links_no_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/cmd/plain/main.go": "package main\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryNamedMain, entry: "cmd/plain", reason: "Does not link test support."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"cmd/plain (named main): links no test-support package"})
	})

	// Row 23: Kept import whose file does not import the target.
	t.Run("row23_kept_import_file_does_not_import_target", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "package ord\n",
		}, []supportListEntry{
			{kind: entryKeptImport, entry: "ord/hooks.go", target: "a/footest", reason: "Temporary kept import."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"ord/hooks.go -> a/footest (kept import): file does not import a/footest"})
	})

	// Row 24: Named main entry for a package that is not a main.
	t.Run("row24_named_main_entry_not_a_main", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/lib/lib.go": "package lib\n",
		}, []supportListEntry{
			{kind: entryNamedMain, entry: "lib", reason: "Not a main."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"lib (named main): not a main"})
	})

	// Row 25: Entry with an empty reason.
	t.Run("row25_entry_empty_reason", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rig/rig.go": "package rig\n",
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "rig", reason: ""},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"rig (test support): empty reason"})
	})

	// Row 26: Package under internal/dispatch/ whose every file is under //go:build darwin.
	t.Run("row26_darwin_only_dispatch_package_breaks_rules_1_and_3", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":                  footestFile,
			"fixture/internal/dispatch/maconly/mac_only.go": "//go:build darwin\n\npackage maconly\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"internal/dispatch/maconly/mac_only.go imports a/footest"})
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), []string{"internal/dispatch/maconly"})
	})

	// Row 27: Rows 1, 10, 15 and 18 in one module; every break reported once.
	t.Run("row27_combined_rows_1_10_15_18", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":               footestFile,
			"fixture/ord1/ord1.go":                       "package ord1\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/ord10/ord10.go":                     "package ord10\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/cmd/app/main.go":                    "package main\n\nimport _ \"example.com/fixture/ord10\"\n\nfunc main() {}\n",
			"fixture/internal/dispatch/orphan/orphan.go": "package orphan\n\nconst Marker = 1\n",
			"fixture/internal/dispatch/unusedtest/u.go":  "package unusedtest\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{
			"ord1/ord1.go imports a/footest",
			"ord10/ord10.go imports a/footest",
		})
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/app links a/footest"})
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), []string{"internal/dispatch/orphan"})
		assertExactBreaks(t, "rule4", a.rule4UnimportedTestSupport(), []string{"internal/dispatch/unusedtest"})
	})

	// Row 28: Package imports a package the module does not hold -> go list DepsErrors.
	t.Run("row28_missing_import_fails_reading1_deps_errors", func(t *testing.T) {
		repoRoot, moduleDir := writeFixtureTree(t, map[string]string{
			"fixture/a/a.go": "package a\n\nimport _ \"example.com/fixture/missing\"\n",
		})
		a, err := analyzeTestSupport(fixtureConfig(repoRoot, moduleDir, nil))
		if err != nil {
			t.Fatalf("analyzeTestSupport: %v", err)
		}
		if len(a.listErrors) != 1 {
			t.Fatalf("listErrors = %q, want 1 error", a.listErrors)
		}
		got := a.listErrors[0]
		pkg, ok := a.listByImport["example.com/fixture/a"]
		if !ok || len(pkg.DepsErrors) != 1 {
			t.Fatalf("expected 1 DepsErrors entry on example.com/fixture/a, got %+v", pkg.DepsErrors)
		}
		de := pkg.DepsErrors[0]
		if de.Pos != "a/a.go:3:8" {
			t.Errorf("DepsErrors[0].Pos = %q, want %q", de.Pos, "a/a.go:3:8")
		}
		if de.Err == "" {
			t.Errorf("DepsErrors[0].Err is empty")
		}
		want := fmt.Sprintf("example.com/fixture/a (%s): %s", de.Pos, de.Err)
		assertExactBreaks(t, "go list", []string{got}, []string{want})
	})

	// Row 29: Verify exact go list -e -json shapes on the fixture module.
	t.Run("row29_go_list_json_shapes", func(t *testing.T) {
		repoRoot, moduleDir := writeFixtureTree(t, map[string]string{
			"fixture/a/footest/footest.go":   footestFile,
			"fixture/ord/ord.go":             "package ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/cmd/app/main.go":        "package main\n\nimport _ \"example.com/fixture/ord\"\n\nfunc main() {}\n",
			"fixture/onlytests/only_test.go": "package onlytests\n",
			"fixture/maconly/mac_only.go":    "//go:build darwin\n\npackage maconly\n",
			"fixture/broken/broken.go":       "package broken\n\nimport _ \"example.com/fixture/missing\"\n",
		})
		a, err := analyzeTestSupport(fixtureConfig(repoRoot, moduleDir, nil))
		if err != nil {
			t.Fatalf("analyzeTestSupport: %v", err)
		}

		// Test-only directory is listed with empty GoFiles.
		onlyTests, ok := a.listByImport["example.com/fixture/onlytests"]
		if !ok {
			t.Errorf("go list did not list test-only directory example.com/fixture/onlytests")
		} else if len(onlyTests.GoFiles) != 0 {
			t.Errorf("onlytests GoFiles = %v, want empty", onlyTests.GoFiles)
		}

		// Row 26's darwin-only directory is omitted by go list -e ./... on linux.
		if _, ok := a.listByImport["example.com/fixture/maconly"]; ok {
			t.Errorf("go list unexpectedly listed darwin-only directory example.com/fixture/maconly")
		}

		// Row 10's main has Deps without the main itself.
		app, ok := a.listByImport["example.com/fixture/cmd/app"]
		if !ok {
			t.Errorf("go list did not list example.com/fixture/cmd/app")
		} else {
			if slices.Contains(app.Deps, app.ImportPath) {
				t.Errorf("cmd/app Deps contains itself: %v", app.Deps)
			}
			if !slices.Contains(app.Deps, "example.com/fixture/a/footest") {
				t.Errorf("cmd/app Deps missing a/footest: %v", app.Deps)
			}
		}

		// Row 28's importer has empty Error and one DepsErrors entry with ImportStack, Pos and Err.
		broken, ok := a.listByImport["example.com/fixture/broken"]
		if !ok {
			t.Errorf("go list did not list example.com/fixture/broken")
		} else {
			if broken.Error != nil {
				t.Errorf("broken.Error = %+v, want nil", broken.Error)
			}
			if len(broken.DepsErrors) != 1 {
				t.Fatalf("broken.DepsErrors len = %d, want 1", len(broken.DepsErrors))
			}
			de := broken.DepsErrors[0]
			if len(de.ImportStack) == 0 || de.Pos != "broken/broken.go:3:8" || de.Err == "" {
				t.Errorf("unexpected DepsErrors[0] shape: %+v", de)
			}
		}
	})

	// Row 30: Unnamed main links dispatch/docs whose untagged hooks.go imports y/footest (kept).
	t.Run("row30_kept_import_excuses_single_link", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/y/footest/footest.go":   footestFile,
			"fixture/dispatch/docs/hooks.go": "package docs\n\nimport _ \"example.com/fixture/y/footest\"\n",
			"fixture/cmd/app/main.go":        "package main\n\nimport _ \"example.com/fixture/dispatch/docs\"\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryKeptImport, entry: "dispatch/docs/hooks.go", target: "y/footest", reason: "Kept until test-hook split."},
		})
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), nil)
	})

	// Row 31: Row 30's module plus a second package (or the main itself) importing y/footest.
	t.Run("row31_kept_import_does_not_excuse_second_importer", func(t *testing.T) {
		kept := []supportListEntry{
			{kind: entryKeptImport, entry: "dispatch/docs/hooks.go", target: "y/footest", reason: "Kept until test-hook split."},
		}
		secondPkg := analyzeFixture(t, map[string]string{
			"fixture/y/footest/footest.go":   footestFile,
			"fixture/dispatch/docs/hooks.go": "package docs\n\nimport _ \"example.com/fixture/y/footest\"\n",
			"fixture/other/other.go":         "package other\n\nimport _ \"example.com/fixture/y/footest\"\n",
			"fixture/cmd/app/main.go":        "package main\n\nimport (\n\t_ \"example.com/fixture/dispatch/docs\"\n\t_ \"example.com/fixture/other\"\n)\n\nfunc main() {}\n",
		}, kept)
		assertExactBreaks(t, "rule1 (second pkg)", secondPkg.rule1Importers(), []string{"other/other.go imports y/footest"})
		assertExactBreaks(t, "rule2 (second pkg)", secondPkg.rule2Programs(), []string{"cmd/app links y/footest through other"})

		mainItself := analyzeFixture(t, map[string]string{
			"fixture/y/footest/footest.go":   footestFile,
			"fixture/dispatch/docs/hooks.go": "package docs\n\nimport _ \"example.com/fixture/y/footest\"\n",
			"fixture/cmd/app/main.go":        "package main\n\nimport (\n\t_ \"example.com/fixture/dispatch/docs\"\n\t_ \"example.com/fixture/y/footest\"\n)\n\nfunc main() {}\n",
		}, kept)
		assertExactBreaks(t, "rule1 (main itself)", mainItself.rule1Importers(), []string{"cmd/app/main.go imports y/footest"})
		assertExactBreaks(t, "rule2 (main itself)", mainItself.rule2Programs(), []string{"cmd/app links y/footest through cmd/app"})
	})

	// Row 32: Row 30's module with hooks.go put under //go:build testhooks, entry still standing.
	t.Run("row32_kept_import_stale_after_testhooks_tag", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/y/footest/footest.go":   footestFile,
			"fixture/dispatch/docs/docs.go":  "package docs\n",
			"fixture/dispatch/docs/hooks.go": "//go:build testhooks\n\npackage docs\n\nimport _ \"example.com/fixture/y/footest\"\n",
			"fixture/cmd/app/main.go":        "package main\n\nimport _ \"example.com/fixture/dispatch/docs\"\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryKeptImport, entry: "dispatch/docs/hooks.go", target: "y/footest", reason: "Kept until test-hook split."},
		})
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), []string{
			"dispatch/docs/hooks.go -> y/footest (kept import): file is outside the linux, tag-free build",
		})
	})

	// Row 33: Row 30's module with a second untagged file of dispatch/docs importing y/footest.
	t.Run("row33_kept_import_second_file_in_same_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/y/footest/footest.go":   footestFile,
			"fixture/dispatch/docs/hooks.go": "package docs\n\nimport _ \"example.com/fixture/y/footest\"\n",
			"fixture/dispatch/docs/extra.go": "package docs\n\nimport _ \"example.com/fixture/y/footest\"\n",
			"fixture/cmd/app/main.go":        "package main\n\nimport _ \"example.com/fixture/dispatch/docs\"\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryKeptImport, entry: "dispatch/docs/hooks.go", target: "y/footest", reason: "Kept until test-hook split."},
		})
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"dispatch/docs/extra.go imports y/footest"})
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/app links y/footest through dispatch/docs/extra.go"})
	})

	// Row 34: Non-test file of a named main imports internal/explaintest.
	t.Run("row34_named_main_imports_explaintest", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/explaintest/explain.go": "package explaintest\n",
			"fixture/cmd/seed/main.go":                "package main\n\nimport _ \"example.com/fixture/internal/explaintest\"\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryNamedMain, entry: "cmd/seed", reason: "Seed main."},
		})
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), nil)
		assertExactBreaks(t, "rule7", a.rule7Explaintest(), []string{"cmd/seed/main.go"})
	})

	// Row 35: Test file of an ordinary package and non-test file of a test-support package import explaintest.
	t.Run("row35_explaintest_in_test_and_test_support_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/explaintest/explain.go": "package explaintest\n",
			"fixture/ord/ord.go":                      "package ord\n",
			"fixture/ord/ord_test.go":                 "package ord\n\nimport _ \"example.com/fixture/internal/explaintest\"\n",
			"fixture/bench/bench.go":                  "package bench\n\nimport _ \"example.com/fixture/internal/explaintest\"\n",
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "bench", reason: "SQL timing harness."},
		})
		assertExactBreaks(t, "rule7", a.rule7Explaintest(), nil)
	})

	// Row 36: Directory whose two files name two packages -> go list Error.
	t.Run("row36_mixed_package_names_fails_reading1_error", func(t *testing.T) {
		repoRoot, moduleDir := writeFixtureTree(t, map[string]string{
			"fixture/mixed/a.go": "package mixed\n",
			"fixture/mixed/b.go": "package other\n",
		})
		a, err := analyzeTestSupport(fixtureConfig(repoRoot, moduleDir, nil))
		if err != nil {
			t.Fatalf("analyzeTestSupport: %v", err)
		}
		pkg, ok := a.listByImport["example.com/fixture/mixed"]
		if !ok || pkg.Error == nil {
			t.Fatalf("expected Error on example.com/fixture/mixed, got %+v", pkg)
		}
		if pkg.Error.Pos != "" {
			t.Errorf("mixed.Error.Pos = %q, want empty", pkg.Error.Pos)
		}
		if len(pkg.DepsErrors) != 0 {
			t.Errorf("mixed.DepsErrors = %+v, want empty", pkg.DepsErrors)
		}
		wantDir := filepath.Join(moduleDir, "mixed")
		wantErr := fmt.Sprintf("found packages mixed (a.go) and other (b.go) in %s", wantDir)
		if pkg.Error.Err != wantErr {
			t.Errorf("mixed.Error.Err = %q, want %q", pkg.Error.Err, wantErr)
		}
		assertExactBreaks(t, "go list", a.listErrors, []string{
			fmt.Sprintf("example.com/fixture/mixed: %s", wantErr),
		})
	})

	// Row 37: rigtest/client whose parent rigtest/ holds no Go file, linked by cmd/dispatch.
	t.Run("row37_path_element_test_refused_in_dispatch_main", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rigtest/client/client.go": "package client\n",
			"fixture/cmd/dispatch/main.go":     "package main\n\nimport _ \"example.com/fixture/rigtest/client\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/dispatch links rigtest/client"})
	})

	// Row 38: Same rigtest/client imported from ordinary package and linked by another unnamed main cmd/other.
	t.Run("row38_path_element_test_allowed_outside_dispatch_main", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rigtest/client/client.go": "package client\n",
			"fixture/ord/ord.go":               "package ord\n\nimport _ \"example.com/fixture/rigtest/client\"\n",
			"fixture/cmd/other/main.go":        "package main\n\nimport _ \"example.com/fixture/ord\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), nil)
	})

	// Row 39: Second module consumer beside fixture requiring fixture; non-test breaks, _test.go passes.
	t.Run("row39_consumer_module_nontest_breaks_test_passes", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"consumer/go.mod":              "module example.com/consumer\n\ngo 1.24\n\nrequire example.com/fixture v0.0.0\n\nreplace example.com/fixture => ../fixture\n",
			"consumer/c/c.go":              "package c\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"consumer/c/c_test.go":         "package c\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"consumer/c/c.go imports example.com/fixture/a/footest"})
	})

	// Row 40: Module b with no fixture require, joined by go.work; non-test file breaks.
	t.Run("row40_gowork_module_without_gomod_require_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"go.work":                      "go 1.24\n\nuse (\n\t./fixture\n\t./b\n)\n",
			"fixture/a/footest/footest.go": footestFile,
			"b/go.mod":                     "module example.com/b\n\ngo 1.24\n",
			"b/b.go":                       "package b\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"b/b.go imports example.com/fixture/a/footest"})
	})

	// Row 41: Package consumer/xtest outside fixture module is never test support.
	t.Run("row41_outside_module_xtest_is_not_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"consumer/go.mod":              "module example.com/consumer\n\ngo 1.24\n\nrequire example.com/fixture v0.0.0\n\nreplace example.com/fixture => ../fixture\n",
			"consumer/xtest/x.go":          "package xtest\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"consumer/xtest/x.go imports example.com/fixture/a/footest"})
	})

	// Row 42: Dispatch test-support package imported only by consumer's tagged test file.
	t.Run("row42_outside_module_tagged_test_importer_counts_for_rule4", func(t *testing.T) {
		withImporter := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/onlyoutsidetest/o.go": "package onlyoutsidetest\n",
			"consumer/go.mod":            "module example.com/consumer\n\ngo 1.24\n",
			"consumer/c/outside_test.go": "//go:build livetest\n\npackage c\n\nimport _ \"example.com/fixture/internal/dispatch/onlyoutsidetest\"\n",
		}, nil)
		assertExactBreaks(t, "rule4 (with importer)", withImporter.rule4UnimportedTestSupport(), nil)

		withoutImporter := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/onlyoutsidetest/o.go": "package onlyoutsidetest\n",
			"consumer/go.mod": "module example.com/consumer\n\ngo 1.24\n",
		}, nil)
		assertExactBreaks(t, "rule4 (without importer)", withoutImporter.rule4UnimportedTestSupport(), []string{
			"internal/dispatch/onlyoutsidetest",
		})
	})

	// Row 43: rigtest has darwin-only parent_darwin.go; rigtest/client builds on linux, linked by cmd/other.
	t.Run("row43_darwin_only_parent_makes_child_test_support_by_place", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rigtest/parent_darwin.go": "//go:build darwin\n\npackage rigtest\n",
			"fixture/rigtest/client/client.go": "package client\n",
			"fixture/cmd/other/main.go":        "package main\n\nimport _ \"example.com/fixture/rigtest/client\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/other links rigtest/client"})
	})

	// Row 44: Consumer module with testhooks file beside untagged file importing footest.
	t.Run("row44_consumer_testhooks_allowed_beside_untagged_break", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"consumer/go.mod":              "module example.com/consumer\n\ngo 1.24\n\nrequire example.com/fixture v0.0.0\n\nreplace example.com/fixture => ../fixture\n",
			"consumer/c/c.go":              "package c\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"consumer/c/hooks.go":          "//go:build testhooks\n\npackage c\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"consumer/c/c.go imports example.com/fixture/a/footest"})
	})

	// Row 45: .github/scripts/tool.go at root outside every module imports footest.
	t.Run("row45_dot_dir_outside_module_is_read", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			".github/scripts/tool.go":      "package main\n\nimport _ \"example.com/fixture/a/footest\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{".github/scripts/tool.go imports example.com/fixture/a/footest"})
	})

	// Row 46: Files under testdata inside and outside fixture module count as test code, not mains.
	t.Run("row46_testdata_files_are_test_code", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":       footestFile,
			"fixture/x/testdata/standin/main.go": "package main\n\nimport _ \"example.com/fixture/a/footest\"\n\nfunc main() {}\n",
			"consumer/go.mod":                    "module example.com/consumer\n\ngo 1.24\n",
			"consumer/testdata/tool.go":          "package main\n\nimport _ \"example.com/fixture/a/footest\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), nil)
	})

	// Row 47: Dispatch test-support package imported only by a file under testdata.
	t.Run("row47_testdata_importer_counts_for_rule4", func(t *testing.T) {
		withImport := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/standintest/s.go": "package standintest\n",
			"fixture/x/testdata/standin/main.go":         "package main\n\nimport _ \"example.com/fixture/internal/dispatch/standintest\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule4 (with testdata import)", withImport.rule4UnimportedTestSupport(), nil)

		withoutImport := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/standintest/s.go": "package standintest\n",
			"fixture/x/testdata/standin/main.go":         "package main\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule4 (without testdata import)", withoutImport.rule4UnimportedTestSupport(), []string{
			"internal/dispatch/standintest",
		})
	})

	noProgramYet := []supportListEntry{
		{kind: entryNoProgramYet, entry: "internal/dispatch/runner", until: "cmd/runner links it", reason: "Its program comes in a later change."},
	}

	// Row 48: A no-program-yet entry accepts its own unlinked server package in rule 3, and only
	// that one: another unlinked package without an entry still breaks rule 3.
	t.Run("row48_no_program_yet_accepts_only_its_unlinked_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/runner/runner.go": "package runner\n\nconst Marker = 1\n",
			"fixture/internal/dispatch/orphan/orphan.go": "package orphan\n\nconst Marker = 1\n",
		}, noProgramYet)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), []string{"internal/dispatch/orphan"})
		assertExactBreaks(t, "rule4", a.rule4UnimportedTestSupport(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), nil)
	})

	// Row 49: The entry expires: once a program links its package, rule 5 asks for its removal.
	t.Run("row49_no_program_yet_entry_breaks_once_a_program_links_it", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/runner/runner.go": "package runner\n\nconst Marker = 1\n",
			"fixture/cmd/runner/main.go":                 "package main\n\nimport _ \"example.com/fixture/internal/dispatch/runner\"\n\nfunc main() {}\n",
		}, noProgramYet)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), []string{
			"remove the entryNoProgramYet entry for internal/dispatch/runner: cmd/runner now links it",
		})
	})

	// Row 50: The entry on a package that programs already link breaks at once, naming each.
	t.Run("row50_no_program_yet_entry_on_a_linked_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/lib/lib.go": "package lib\n\nconst Marker = 1\n",
			"fixture/cmd/a/main.go":                "package main\n\nimport _ \"example.com/fixture/internal/dispatch/lib\"\n\nfunc main() {}\n",
			"fixture/cmd/b/main.go":                "package main\n\nimport _ \"example.com/fixture/internal/dispatch/lib\"\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryNoProgramYet, entry: "internal/dispatch/lib", until: "cmd/a links it", reason: "Linked already."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{
			"remove the entryNoProgramYet entry for internal/dispatch/lib: cmd/a, cmd/b now link it",
		})
	})

	// Row 51: An entry rule 3 has no use for, or one that names no until, breaks rule 5.
	t.Run("row51_no_program_yet_entry_rule_3_has_no_use_for", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/runner/runner.go": "package runner\n\nconst Marker = 1\n",
			"fixture/internal/dispatch/rigtest/rig.go":   "package rigtest\n\nconst Marker = 1\n",
			"fixture/lib/lib.go":                         "package lib\n\nconst Marker = 1\n",
		}, []supportListEntry{
			{kind: entryNoProgramYet, entry: "internal/dispatch/ghost", until: "cmd/ghost links it", reason: "Does not exist."},
			{kind: entryNoProgramYet, entry: "internal/dispatch/rigtest", until: "cmd/rig links it", reason: "Test support by name."},
			{kind: entryNoProgramYet, entry: "internal/dispatch/runner", until: "", reason: "No until."},
			{kind: entryNoProgramYet, entry: "lib", until: "cmd/lib links it", reason: "Outside the server tree."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{
			"internal/dispatch/ghost (no program yet): package does not exist",
			"internal/dispatch/rigtest (no program yet): rule 3 asks no program of it",
			"internal/dispatch/runner (no program yet): empty until",
			"lib (no program yet): rule 3 asks no program of it",
		})
	})

	// Row 52: A package under internal/dispatch/ whose non-test file holds its package clause and
	// a comment alone, in no main's build, links nothing, so rule 3 passes it; its test file's
	// declaration does not count.
	t.Run("row52_unbuilt_server_package_with_no_code_passes_rule3", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/later/doc.go":    "// Package later is the place of code a move brings.\npackage later\n",
			"fixture/internal/dispatch/later/a_test.go": "package later\n\nconst probe = 1\n",
		}, nil)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), nil)
	})
}

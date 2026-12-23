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
	"github.com/sjawhar/envoy/testgo"
)

type supportEntryKind string

const (
	entryTestSupport  supportEntryKind = "test support"
	entryNamedMain    supportEntryKind = "named main"
	entryKeptImport   supportEntryKind = "kept import"
	entryNoProgramYet supportEntryKind = "no program yet"
)

type supportListEntry struct {
	kind   supportEntryKind
	entry  string
	target string
	until  string
	reason string
}

func (e supportListEntry) label() string {
	if e.kind == entryKeptImport {
		return fmt.Sprintf("%s -> %s", e.entry, e.target)
	}
	return e.entry
}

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
		reason: "Part of the code-rule analyzers, which in this module only cmd/code-rules links: the list of its analyzers, which links the analyzers that read the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/copylockorder",
		reason: "Part of the code-rule analyzers, which cmd/code-rules links, and of api's test binary through keyedwrite: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/decisionblock",
		reason: "Part of the code-rule analyzers, which in this module only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/eventinsert",
		reason: "Part of the code-rule analyzers, which in this module only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/fixtureimports",
		reason: "Part of the code-rule analyzers, which in this module only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/indexwriters",
		reason: "Part of the code-rule analyzers, which in this module only cmd/code-rules links: an analyzer that reads the store's writers, the test-support census graphstoretest.WriteFunctions.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/internal/program",
		reason: "Part of the code-rule analyzers, which cmd/code-rules links, and of api's test binary through keyedwrite and projectionwrites: the program summary its analyzers share, which reads the test-support censuses graphstoretest.WriteFunctions and censustest.ProjectedColumns.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/keyedwrite",
		reason: "Part of the code-rule analyzers, which cmd/code-rules links, and of api's test binary, whose census test reads keyedwrite.WritingSQLFunctions: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/projectionwrites",
		reason: "Part of the code-rule analyzers, which cmd/code-rules links, and of api's test binary, whose tests import it: an analyzer that reads the projected columns, the test-support census censustest.ProjectedColumns.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/storewriters",
		reason: "Part of the code-rule analyzers, which in this module only cmd/code-rules links: an analyzer that reads the store's writers and their register, the test-support censuses graphstoretest.WriteFunctions and StoreWriteCallSites.",
	},
	{
		kind:   entryTestSupport,
		entry:  "internal/lint/v2rawquery",
		reason: "Part of the code-rule analyzers, which in this module only cmd/code-rules links: an analyzer that links internal/lint/internal/program, which reads the test-support censuses of graphstoretest and censustest.",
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
		reason: "The code-rule analyzers' vettool for a local go vet -vettool run (CI runs them in Bazel's nogo); it links the test-support packages whose censuses its analyzers read.",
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

type goListError struct {
	ImportStack []string `json:"ImportStack"`
	Pos         string   `json:"Pos"`
	Err         string   `json:"Err"`
}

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

func (p goListPackage) isMain() bool {
	return p.Name == "main" && (len(p.GoFiles) > 0 || len(p.CgoFiles) > 0)
}

type parsedGoFile struct {
	absDir               string
	displayPath          string
	inModule             bool
	inTestdata           bool
	pkgRel               string
	pkgName              string
	isTestFile           bool
	isTesthooks          bool
	matchesLinuxUntagged bool
	imports              []string
}

type modulePkgInfo struct {
	absDir         string
	allNonTestMain bool
	nonTestCount   int
}

type testSupportAnalysis struct {
	cfg               testSupportConfig
	listByImport      map[string]goListPackage
	mains             map[string]goListPackage
	builtByAnyMain    map[string]bool
	listErrors        []string
	files             []parsedGoFile
	modulePackages    map[string]*modulePkgInfo
	nestedModPrefixes []string
	listedTestSupport map[string]bool
	namedMains        map[string]bool
	noProgramYet      map[string]string
	keptByFileTarget  map[string]bool
	keptPkgsByTarget  map[string]map[string]bool
	importersByRelPkg map[string]bool
	moduleFileByRel   map[string]parsedGoFile
	moduleFilesByPkg  map[string][]parsedGoFile
}

type supportClass string

const (
	classNone    supportClass = ""
	className    supportClass = "name"
	classPlace   supportClass = "place"
	classTestkit supportClass = "internal/testkit/"
	classList    supportClass = "list"
)

func within(rel, prefix string) bool {
	return prefix != "" && (rel == prefix || strings.HasPrefix(rel, prefix+"/"))
}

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

func (a *testSupportAnalysis) supportClass(rel string) supportClass {
	if c := a.naturalSupportClass(rel); c != classNone {
		return c
	}
	if a.listedTestSupport[rel] {
		return classList
	}
	return classNone
}

func (a *testSupportAnalysis) isTestSupport(rel string) bool {
	return a.supportClass(rel) != classNone
}

func (a *testSupportAnalysis) isMain(rel string) bool {
	if _, ok := a.mains[rel]; ok {
		return true
	}
	if info, ok := a.modulePackages[rel]; ok && info.nonTestCount > 0 && info.allNonTestMain {
		return true
	}
	return false
}

func (a *testSupportAnalysis) underServerTree(rel string) bool {
	return within(rel, a.cfg.serverTreePrefix)
}

func (a *testSupportAnalysis) unbuiltServerPackages() []string {
	var pkgs []string
	for rel, info := range a.modulePackages {
		if !a.underServerTree(rel) || info.nonTestCount == 0 || a.isMain(rel) || a.builtByAnyMain[rel] {
			continue
		}
		pkgs = append(pkgs, rel)
	}
	slices.Sort(pkgs)
	return pkgs
}

func runGoList(cfg testSupportConfig) ([]goListPackage, []string, error) {
	args := []string{
		"list",
		"-e",
		"-json=ImportPath,Name,GoFiles,CgoFiles,Imports,Deps,Error,DepsErrors",
		"./...",
	}
	cmd := exec.Command("go", args...)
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
	out, err := testgo.Output(cmd)
	if err != nil {
		return nil, nil, fmt.Errorf("go %s in %s: %w", strings.Join(args, " "), cfg.moduleDir, err)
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

func formatListError(pkgPath string, e goListError) string {
	if e.Pos != "" {
		return fmt.Sprintf("%s (%s): %s", pkgPath, e.Pos, e.Err)
	}
	return fmt.Sprintf("%s: %s", pkgPath, e.Err)
}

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

// testOnlyBuildTags are the build tags only a test build sets, so a file that builds only with one
// of them set is test code: testhooks, the test-hook split's tag, and envoy_observation_test, the
// listener's and the probe's observation build, whose normal build refuses its settings
// (packages/envoy/cmd/listener/observation_hooks.go) and which no image build sets.
var testOnlyBuildTags = []string{"testhooks", "envoy_observation_test"}

func requiresTesthooks(expr constraint.Expr) bool {
	return slices.ContainsFunc(testOnlyBuildTags, func(tag string) bool { return requiresTag(expr, tag) })
}

// requiresTag reports whether expr is unsatisfiable with tag=false across every true/false
// assignment of its other tags.
func requiresTag(expr constraint.Expr, tag string) bool {
	if expr == nil {
		return false
	}
	tags := collectConstraintTags(expr)
	if !slices.Contains(tags, tag) {
		return false
	}
	others := make([]string, 0, len(tags)-1)
	for _, other := range tags {
		if other != tag {
			others = append(others, other)
		}
	}
	n := len(others)
	if n > 20 {
		return false
	}
	total := 1 << n
	assign := make(map[string]bool, n+1)
	assign[tag] = false
	for mask := range total {
		for i, other := range others {
			assign[other] = (mask & (1 << i)) != 0
		}
		if expr.Eval(func(t string) bool { return assign[t] }) {
			return false
		}
	}
	return true
}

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

func (a *testSupportAnalysis) rule2Programs() []string {
	var breaks []string
	for _, mainRel := range slices.Sorted(maps.Keys(a.mains)) {
		if a.namedMains[mainRel] {
			continue
		}
		mainPkg := a.mains[mainRel]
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

func (a *testSupportAnalysis) rule3ServerPackages() []string {
	var breaks []string
	for _, rel := range a.unbuiltServerPackages() {
		if _, noProgramYet := a.noProgramYet[rel]; !noProgramYet && !a.isTestSupport(rel) {
			breaks = append(breaks, rel)
		}
	}
	return breaks
}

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

func assertExactBreaks(t *testing.T, rule string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s breaks:\n got: %q\nwant: %q", rule, got, want)
	}
}

func TestTheTestSupportRulesFindEachBreak(t *testing.T) {
	t.Parallel()

	const footestFile = "package footest\n\nconst Marker = 1\n"

	t.Run("row01_ordinary_imports_footest", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/ord.go imports a/footest"})
	})

	t.Run("row02_testhooks_tag_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build testhooks\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 2b: Same import under //go:build envoy_observation_test, the observation build's tag.
	t.Run("row02b_observation_tag_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build envoy_observation_test\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	// Row 2c: Same import under //go:build !envoy_observation_test, the normal build's side.
	t.Run("row02c_not_observation_tag_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build !envoy_observation_test\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/hooks.go imports a/footest"})
	})

	t.Run("row03_linux_and_testhooks_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build linux && testhooks\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	t.Run("row04_testhooks_or_linux_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build testhooks || linux\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/hooks.go imports a/footest"})
	})

	t.Run("row05_not_testhooks_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "//go:build !testhooks\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/hooks.go imports a/footest"})
	})

	t.Run("row06_darwin_tag_beside_untagged_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n",
			"fixture/ord/ord_darwin.go":    "//go:build darwin\n\npackage ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/ord_darwin.go imports a/footest"})
	})

	t.Run("row07_internal_and_external_test_files_allowed", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n",
			"fixture/ord/ord_test.go":      "package ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/ord/ord_ext_test.go":  "package ord_test\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	t.Run("row08_test_support_imports_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/b/bartest/bartest.go": "package bartest\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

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

	t.Run("row10_unnamed_main_links_test_support_through_ordinary", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/ord.go":           "package ord\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/cmd/app/main.go":      "package main\n\nimport _ \"example.com/fixture/ord\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"ord/ord.go imports a/footest"})
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/app links a/footest"})
	})

	t.Run("row11_under_sometest_is_test_support_by_place", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":     footestFile,
			"fixture/x/sometest/sometest.go":   "package sometest\n",
			"fixture/x/sometest/sub/helper.go": "package sub\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

	t.Run("row12_under_testkit_is_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":    footestFile,
			"fixture/internal/testkit/kit.go": "package testkit\n",
			"fixture/internal/testkit/h/h.go": "package h\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
	})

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

	t.Run("row15_unbuilt_server_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/orphan/orphan.go": "package orphan\n",
		}, nil)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), []string{"internal/dispatch/orphan"})
	})

	t.Run("row16_test_only_dir_under_dispatch", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/onlytests/only_test.go": "package onlytests\n",
		}, nil)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), nil)
	})

	t.Run("row17_built_server_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/live/live.go": "package live\n",
			"fixture/cmd/app/main.go":                "package main\n\nimport _ \"example.com/fixture/internal/dispatch/live\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), nil)
	})

	t.Run("row18_unimported_dispatch_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/unusedtest/u.go":      "package unusedtest\n",
			"fixture/internal/dispatch/unusedtest/u_test.go": "package unusedtest_test\n\nimport _ \"example.com/fixture/internal/dispatch/unusedtest\"\n",
		}, nil)
		assertExactBreaks(t, "rule4", a.rule4UnimportedTestSupport(), []string{"internal/dispatch/unusedtest"})
	})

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

	t.Run("row20_list_entry_nonexistent_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/ord/ord.go": "package ord\n",
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "internal/dispatch/ghost", reason: "Does not exist."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"internal/dispatch/ghost (test support): package does not exist"})
	})

	t.Run("row21_list_entry_already_test_support_by_name", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "a/footest", reason: "Redundant entry."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"a/footest (test support): already test support by name"})
	})

	t.Run("row22_named_main_links_no_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/cmd/plain/main.go": "package main\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryNamedMain, entry: "cmd/plain", reason: "Does not link test support."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"cmd/plain (named main): links no test-support package"})
	})

	t.Run("row23_kept_import_file_does_not_import_target", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"fixture/ord/hooks.go":         "package ord\n",
		}, []supportListEntry{
			{kind: entryKeptImport, entry: "ord/hooks.go", target: "a/footest", reason: "Temporary kept import."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"ord/hooks.go -> a/footest (kept import): file does not import a/footest"})
	})

	t.Run("row24_named_main_entry_not_a_main", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/lib/lib.go": "package lib\n",
		}, []supportListEntry{
			{kind: entryNamedMain, entry: "lib", reason: "Not a main."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"lib (named main): not a main"})
	})

	t.Run("row25_entry_empty_reason", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rig/rig.go": "package rig\n",
		}, []supportListEntry{
			{kind: entryTestSupport, entry: "rig", reason: ""},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{"rig (test support): empty reason"})
	})

	t.Run("row26_darwin_only_dispatch_package_breaks_rules_1_and_3", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":                  footestFile,
			"fixture/internal/dispatch/maconly/mac_only.go": "//go:build darwin\n\npackage maconly\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"internal/dispatch/maconly/mac_only.go imports a/footest"})
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), []string{"internal/dispatch/maconly"})
	})

	t.Run("row27_combined_rows_1_10_15_18", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go":               footestFile,
			"fixture/ord1/ord1.go":                       "package ord1\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/ord10/ord10.go":                     "package ord10\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"fixture/cmd/app/main.go":                    "package main\n\nimport _ \"example.com/fixture/ord10\"\n\nfunc main() {}\n",
			"fixture/internal/dispatch/orphan/orphan.go": "package orphan\n",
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

		onlyTests, ok := a.listByImport["example.com/fixture/onlytests"]
		if !ok {
			t.Errorf("go list did not list test-only directory example.com/fixture/onlytests")
		} else if len(onlyTests.GoFiles) != 0 {
			t.Errorf("onlytests GoFiles = %v, want empty", onlyTests.GoFiles)
		}

		if _, ok := a.listByImport["example.com/fixture/maconly"]; ok {
			t.Errorf("go list unexpectedly listed darwin-only directory example.com/fixture/maconly")
		}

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

	t.Run("row37_path_element_test_refused_in_dispatch_main", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rigtest/client/client.go": "package client\n",
			"fixture/cmd/dispatch/main.go":     "package main\n\nimport _ \"example.com/fixture/rigtest/client\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/dispatch links rigtest/client"})
	})

	t.Run("row38_path_element_test_allowed_outside_dispatch_main", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rigtest/client/client.go": "package client\n",
			"fixture/ord/ord.go":               "package ord\n\nimport _ \"example.com/fixture/rigtest/client\"\n",
			"fixture/cmd/other/main.go":        "package main\n\nimport _ \"example.com/fixture/ord\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), nil)
	})

	t.Run("row39_consumer_module_nontest_breaks_test_passes", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"consumer/go.mod":              "module example.com/consumer\n\ngo 1.24\n\nrequire example.com/fixture v0.0.0\n\nreplace example.com/fixture => ../fixture\n",
			"consumer/c/c.go":              "package c\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"consumer/c/c_test.go":         "package c\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"consumer/c/c.go imports example.com/fixture/a/footest"})
	})

	t.Run("row40_gowork_module_without_gomod_require_breaks", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"go.work":                      "go 1.24\n\nuse (\n\t./fixture\n\t./b\n)\n",
			"fixture/a/footest/footest.go": footestFile,
			"b/go.mod":                     "module example.com/b\n\ngo 1.24\n",
			"b/b.go":                       "package b\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"b/b.go imports example.com/fixture/a/footest"})
	})

	t.Run("row41_outside_module_xtest_is_not_test_support", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"consumer/go.mod":              "module example.com/consumer\n\ngo 1.24\n\nrequire example.com/fixture v0.0.0\n\nreplace example.com/fixture => ../fixture\n",
			"consumer/xtest/x.go":          "package xtest\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"consumer/xtest/x.go imports example.com/fixture/a/footest"})
	})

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

	t.Run("row43_darwin_only_parent_makes_child_test_support_by_place", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/rigtest/parent_darwin.go": "//go:build darwin\n\npackage rigtest\n",
			"fixture/rigtest/client/client.go": "package client\n",
			"fixture/cmd/other/main.go":        "package main\n\nimport _ \"example.com/fixture/rigtest/client\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule2", a.rule2Programs(), []string{"cmd/other links rigtest/client"})
	})

	t.Run("row44_consumer_testhooks_allowed_beside_untagged_break", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			"consumer/go.mod":              "module example.com/consumer\n\ngo 1.24\n\nrequire example.com/fixture v0.0.0\n\nreplace example.com/fixture => ../fixture\n",
			"consumer/c/c.go":              "package c\n\nimport _ \"example.com/fixture/a/footest\"\n",
			"consumer/c/hooks.go":          "//go:build testhooks\n\npackage c\n\nimport _ \"example.com/fixture/a/footest\"\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{"consumer/c/c.go imports example.com/fixture/a/footest"})
	})

	t.Run("row45_dot_dir_outside_module_is_read", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/a/footest/footest.go": footestFile,
			".github/scripts/tool.go":      "package main\n\nimport _ \"example.com/fixture/a/footest\"\n\nfunc main() {}\n",
		}, nil)
		assertExactBreaks(t, "rule1", a.rule1Importers(), []string{".github/scripts/tool.go imports example.com/fixture/a/footest"})
	})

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

	t.Run("row48_no_program_yet_accepts_only_its_unlinked_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/runner/runner.go": "package runner\n",
			"fixture/internal/dispatch/orphan/orphan.go": "package orphan\n",
		}, noProgramYet)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), []string{"internal/dispatch/orphan"})
		assertExactBreaks(t, "rule4", a.rule4UnimportedTestSupport(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), nil)
	})

	t.Run("row49_no_program_yet_entry_breaks_once_a_program_links_it", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/runner/runner.go": "package runner\n",
			"fixture/cmd/runner/main.go":                 "package main\n\nimport _ \"example.com/fixture/internal/dispatch/runner\"\n\nfunc main() {}\n",
		}, noProgramYet)
		assertExactBreaks(t, "rule3", a.rule3ServerPackages(), nil)
		assertExactBreaks(t, "rule5", a.rule5List(), []string{
			"remove the entryNoProgramYet entry for internal/dispatch/runner: cmd/runner now links it",
		})
	})

	t.Run("row50_no_program_yet_entry_on_a_linked_package", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/lib/lib.go": "package lib\n",
			"fixture/cmd/a/main.go":                "package main\n\nimport _ \"example.com/fixture/internal/dispatch/lib\"\n\nfunc main() {}\n",
			"fixture/cmd/b/main.go":                "package main\n\nimport _ \"example.com/fixture/internal/dispatch/lib\"\n\nfunc main() {}\n",
		}, []supportListEntry{
			{kind: entryNoProgramYet, entry: "internal/dispatch/lib", until: "cmd/a links it", reason: "Linked already."},
		})
		assertExactBreaks(t, "rule5", a.rule5List(), []string{
			"remove the entryNoProgramYet entry for internal/dispatch/lib: cmd/a, cmd/b now link it",
		})
	})

	t.Run("row51_no_program_yet_entry_rule_3_has_no_use_for", func(t *testing.T) {
		a := analyzeFixture(t, map[string]string{
			"fixture/internal/dispatch/runner/runner.go": "package runner\n",
			"fixture/internal/dispatch/rigtest/rig.go":   "package rigtest\n",
			"fixture/lib/lib.go":                         "package lib\n",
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
}

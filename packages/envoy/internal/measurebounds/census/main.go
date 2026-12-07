// Command census lists each call that a Go module's code makes of a function or a method of
// nats.go (module github.com/nats-io/nats.go), so that the check c-census can judge
// packages/envoy's NATS requests. It reads only the standard library, and the compiler's export
// data that go list writes, so it adds no module to the one it lives in.
//
//	census [-callers | -requests] [-left-out] [-tests] <absolute module root>
//
// It runs `go list -e -deps -export -json ./...` in the root, -json naming the fields it reads,
// and reads the packages of the root's own module (its go.mod's module path, neither standard nor
// DepOnly). From their non-test imports it leaves out each package that imports testing, or
// imports a package of the module it leaves out, and prints `SKIP <import path>` for each. It
// parses the non-test files (GoFiles and CgoFiles) of every other package of the module and
// type-checks them with go/types, each import read from the export data go list named for it
// (through the package's ImportMap). For each call of a function or a method of nats.go it prints
// `REQ <file>:<line> <callee>` when the callee is in the REQ set and `LOCAL <file>:<line>
// <callee>` otherwise, and for each method of nats.go taken as a value or a method expression and
// not called, `VALUE <file>:<line> (*<pkg>.<Type>).<Method>`, or (<pkg>.<Type>).<Method> for a
// value receiver or an interface. <file> is relative to the module root, <line> is the line of
// the callee's name (the selector's method name), and <callee> is `<package name>.<receiver
// type>.<method>` (nats.Conn.RequestWithContext) for a method, the receiver type being the named
// type that declares the method, interface or concrete, pointer taken off, and `<package
// name>.<function>` for a function. The lines come sorted by file, then line.
//
// The REQ set is computed from nats.go's own source, whose packages go list names with the rest
// (requestSet): the methods Request, RequestWithContext, RequestMsg and RequestMsgWithContext of
// *nats.Conn; each function or method of the module whose body, its function literals included,
// calls one of the set and waits for it, which a call that a go statement starts does not; and
// each method of an interface of the module that a type of the module implements with a method of
// the set. nats.go's JetStream API requests are in it that way, and every other call of the
// module, PublishRequest, Flush and Connect among them, is LOCAL.
//
// It prints `UNKNOWN: loaded no packages` when go list names no package of the module,
// `UNKNOWN: scanned no non-test file` when it type-checks none, and `UNKNOWN: <import path>:
// <error>` for each error go list reports for a package or one of its dependencies, and each
// error of a package it type-checks; then it exits 2. It exits 2 on a usage error too, and 0
// otherwise.
//
// The flags:
//
//   - -left-out also type-checks the non-test files of the packages it leaves out, and prints
//     their lines with LEFTOUT as an extra first field (LEFTOUT REQ …, LEFTOUT LOCAL …, LEFTOUT
//     VALUE …), which c-census's awk does not read.
//   - -tests runs `go list -e -deps -test -export -json ./...` instead, and also type-checks each
//     package's test variant (its files with its _test.go files) and its external test package,
//     each with its own imports, for every package of the module, left-out ones included. It
//     prints the lines of the _test.go files only, with TEST as an extra first field (TEST REQ …,
//     TEST LOCAL …, TEST VALUE …).
//   - -requests prints only the REQ set, one callee a line, sorted.
//   - -callers prints only `CALL <file>:<line> <function> <helper>` for each call of a request
//     helper (requestHelpers) in a non-test file of any package of the module, left-out ones
//     included, and `CALL <file>:<line> <function> bus.namedRequests` for each REQ line of a
//     method of nats.go's JetStreamContext, or of an interface it embeds, in a non-test file of a
//     package it keeps: a call of the wrappers, the bus's legacy JetStream contexts. A call
//     inside a helper's or a wrapper's own body prints nothing. A call of a place of Decision 14
//     (the wrappers, and each helper requestHelpers marks a place) in a function leftAlone names
//     prints `LEFT <file>:<line> <function> <reason>` instead. <function> is the named function
//     the call is in, `Recv.Method` for a method (the receiver's base type, without pointer or
//     type parameters), with function literals belonging to the function that holds them, and
//     init for a package-level initializer.
//
// Its tests run only when ENVOY_CENSUS_ROOT names a module root (an absolute path), as c-census's
// command sets it: each type-checks a whole module, once or six times, and #4278's tree among
// them, which is heavy work that runs in a build Job rather than beside a package's other tests.
// Without the variable each test skips, naming it.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// natsModule is the module whose calls the census lists.
const natsModule = "github.com/nats-io/nats.go"

// requestSeeds are the methods of nats.go's *Conn that send a request and wait for its reply:
// the REQ set grows from them (requestSet).
var requestSeeds = []string{"Request", "RequestWithContext", "RequestMsg", "RequestMsgWithContext"}

// busPackage is the package of the request helpers.
const busPackage = "github.com/sjawhar/envoy/internal/bus"

// helper is one request helper whose calls -callers prints.
type helper struct {
	// pkg is the import path of the helper's package.
	pkg string
	// recv is the base type of the helper's receiver for a method, and "" for a function.
	recv string
	// name is the helper's name.
	name string
	// label is the helper as a CALL line prints it.
	label string
	// place is whether the helper is one of the places Decision 14 of INFRA-8447's plan routes
	// requests through, whose calls in a function of leftAlone are printed LEFT.
	place bool
}

// requestHelpers are the helpers that bind a request to its connection: each call of one of them
// outside them is a caller that the table of callers_table_test.go gives its recovery. The
// helpers that the routed sites go through join the list as they are written (Decision 13 of
// INFRA-8447's plan), one line each.
var requestHelpers = []helper{
	{pkg: busPackage, recv: "Client", name: "requestConfirmed", label: "requestConfirmed"},
	{pkg: busPackage, recv: "Client", name: "requestConfirmedOn", label: "requestConfirmedOn"},
	{pkg: busPackage, recv: "Client", name: "RequestCore", label: "RequestCore"},
	{pkg: busPackage, name: "BoundedOn", label: "BoundedOn"},
	{pkg: busPackage, name: "BoundedOnConnection", label: "BoundedOnConnection"},
	{pkg: busPackage, name: "RequestOnConnection", label: "RequestOnConnection"},
	// The concrete places of Decision 14, matched by their callee as the helpers above are: the
	// bus.KeyValue methods, through their owner client.
	{pkg: busPackage, recv: "KeyValue", name: "Get", label: "KeyValue.Get", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "GetRevision", label: "KeyValue.GetRevision", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Put", label: "KeyValue.Put", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "PutString", label: "KeyValue.PutString", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Create", label: "KeyValue.Create", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Update", label: "KeyValue.Update", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Delete", label: "KeyValue.Delete", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Purge", label: "KeyValue.Purge", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "Status", label: "KeyValue.Status", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "ReadStreamState", label: "KeyValue.ReadStreamState", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "tooLarge", label: "KeyValue.tooLarge", place: true},
	// The Stop of the bus's own watcher type, which KeyValue.WatchKeys, WatchFilteredKeys and
	// watchRefused return in place of jetstream.KeyWatcher, goes here once the type is written.
	// The role lane's forward: its publish and its reply wait.
	{pkg: busPackage, recv: "Client", name: "StartRequestStoredTo", label: "Client.StartRequestStoredTo", place: true},
	{pkg: busPackage, recv: "PendingForward", name: "Wait", label: "PendingForward.Wait", place: true},
	// The KeyValue's open of its bucket.
	{pkg: busPackage, name: "wrapKeyValue", label: "wrapKeyValue", place: true},
}

// The wrappers, the place of Decision 14 that the bus's legacy JetStream contexts are: every
// such context the bus builds is a namedRequests (JetStreamOn), or a refusalReads over one, and
// sends each JetStream API request of its methods through the connection's watch. Their callers
// call no method of theirs by name: they call a method of nats.go's JetStreamContext, or of an
// interface it embeds (legacyContext), on a context the bus built. So -callers prints each REQ
// line of such a method, in a package the census keeps, as a call of the wrappers, wrappersLabel.
// The calls in the wrappers' own methods are the wrappers' own.
const (
	legacyContext = "JetStreamContext"
	wrappersLabel = "bus.namedRequests"
)

var wrapperTypes = []struct{ pkg, recv string }{
	{busPackage, "namedRequests"},
	{busPackage, "refusalReads"},
}

// leftAlone are the calls of the places that the route leaves alone (t-bound-jetstream): a call
// of a place in a function an entry names is printed LEFT with the entry's reason, and has no row
// of callers_table_test.go. An entry's pkg is the package's directory relative to the module root,
// "dir/..." for it and each package under it; its function is the function as CALL lines name it,
// "Recv.*" for each method of Recv and "*" for each function of the package. A call of the six
// helpers of main is never left alone: it is a caller with its row.
var leftAlone = []struct{ pkg, function, reason string }{
	{"internal/bus", "bind", "the durable bind's Subscribe, one of R3's five: it answers at its bound, not at the drop"},
	{"internal/bus", "purgeLegacyRoleMessages", streamEnsure},
	{"internal/bus", "migrateLegacyConsumerFilters", streamEnsure},
	{"internal/bus", "ensureStreamWithConfig", streamEnsure},
	{"internal/bus", "contextRequests.*", "the stream ensure's requests at a reconnect (requestsUnder), R3's own: they end at the run's context and at the hang guard"},
	{"internal/bus", "Client.HandoverSuccessors", ownRead},
	{"internal/bus", "Client.TakeoverRecords", ownRead},
	{"loadtest/...", "*", "a load test, which builds its JetStream contexts outside JetStreamOn: no listener's or relay's request"},
	{"internal/testnats/cmd/refillrig", "*", "a test rig, which builds its JetStream contexts outside JetStreamOn: no listener's or relay's request"},
}

const (
	streamEnsure = "the stream ensure at the start and at a reconnect, R3's own: its requests end at its caller's context and at the hang guard, and its JetStream context carries the marker"
	ownRead      = "RequestOnConnection's own read, which RequestOnConnection bounds: its context carries the marker the places leave alone"
)

// leftAloneReason is the reason leftAlone gives a call of a place in function, of the package at
// dir, and whether it names one.
func leftAloneReason(dir, function string) (string, bool) {
	recv, _, isMethod := strings.Cut(function, ".")
	for _, entry := range leftAlone {
		inPackage := entry.pkg == dir
		if base, ok := strings.CutSuffix(entry.pkg, "/..."); ok {
			inPackage = dir == base || strings.HasPrefix(dir, base+"/")
		}
		if inPackage && (entry.function == "*" || entry.function == function || isMethod && entry.function == recv+".*") {
			return entry.reason, true
		}
	}
	return "", false
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// options are the flags of one run.
type options struct {
	callers, requests, leftOut, tests bool
}

// run is the census of the module root args name: it writes its lines to stdout, its usage and
// its summary to stderr, and returns its exit code.
func run(args []string, stdout, stderr io.Writer) int {
	var o options
	flags := flag.NewFlagSet("census", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.BoolVar(&o.callers, "callers", false, "print only the CALL lines: each call of a request helper in a non-test file of any package of the module")
	flags.BoolVar(&o.requests, "requests", false, "print only the REQ set: each function or method of nats.go the census classes REQ")
	flags.BoolVar(&o.leftOut, "left-out", false, "also type-check the non-test files of the packages left out, and print their lines after LEFTOUT")
	flags.BoolVar(&o.tests, "tests", false, "also type-check the _test.go files of every package, and print their lines after TEST")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: census [-callers | -requests] [-left-out] [-tests] <absolute module root>")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 1 {
		flags.Usage()
		return 2
	}
	if o.callers && (o.requests || o.leftOut || o.tests) || o.requests && (o.leftOut || o.tests) {
		fmt.Fprintln(stderr, "census: -callers and -requests each print a list of their own, and take no other flag")
		flags.Usage()
		return 2
	}
	root := flags.Arg(0)
	if !filepath.IsAbs(root) {
		fmt.Fprintf(stderr, "census: %s is not an absolute path: the census names each file relative to the module root\n", root)
		flags.Usage()
		return 2
	}
	c := &census{root: filepath.Clean(root), fset: token.NewFileSet(), seen: map[string]bool{}}
	out := bufio.NewWriter(stdout)
	code := c.report(o, out, stderr)
	if err := out.Flush(); err != nil {
		fmt.Fprintf(stderr, "census: %v\n", err)
		return 2
	}
	return code
}

// listFields are the fields of go list's packages the census reads.
const listFields = "Dir,ImportPath,Name,Export,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Imports,ImportMap,ForTest,Standard,DepOnly,Module,Error,DepsErrors"

// listedPackage is what the census reads of one package go list names.
type listedPackage struct {
	Dir          string
	ImportPath   string
	Name         string
	Export       string
	GoFiles      []string
	CgoFiles     []string
	TestGoFiles  []string
	XTestGoFiles []string
	Imports      []string
	ImportMap    map[string]string
	ForTest      string
	Standard     bool
	DepOnly      bool
	Module       *struct{ Path, Dir string }
	Error        *struct{ Err string }
	DepsErrors   []*struct{ Err string }
}

// census is one run's reading of the module.
type census struct {
	root string
	// module is the root's module path, and dir its directory as go list names it.
	module, dir string
	fset        *token.FileSet
	// plain are the packages of the plain build, the module's and their dependencies, by import
	// path, and exports their export data files; packages are the module's, sorted, and nats
	// nats.go's, in go list's order, which lists each package after its dependencies.
	plain    map[string]*listedPackage
	exports  map[string]string
	packages []*listedPackage
	nats     []*listedPackage
	// variants are the packages go list -test builds for each package's test binary, by the
	// package under test.
	variants map[string][]*listedPackage
	// legacy are the names of the interfaces of nats.go's root package whose methods a legacy
	// JetStream context answers (legacyInterfaces), read by requestSet.
	legacy map[string]bool
	// unknown are the UNKNOWN lines, and seen each one written, so a dependency's error that many
	// packages share is written once.
	unknown []string
	seen    map[string]bool
}

// site is one line the census prints for a place in a file.
type site struct {
	file string
	line int
	text string
}

// report loads the module and writes the lines o asks for, and returns the exit code.
func (c *census) report(o options, stdout, stderr io.Writer) int {
	c.load(o.tests)
	if len(c.packages) == 0 {
		c.unknownf("loaded no packages")
		return c.finish(stdout)
	}
	for _, p := range c.packages {
		c.listErrors(p)
	}
	switch {
	case o.callers:
		c.callers(stdout, stderr)
	case o.requests:
		names := slices.Sorted(maps.Values(c.requestSet()))
		for _, name := range names {
			fmt.Fprintln(stdout, name)
		}
		fmt.Fprintf(stderr, "census: %d functions and methods of %s in the REQ set\n", len(names), natsModule)
	default:
		c.sites(o, stdout, stderr)
	}
	return c.finish(stdout)
}

// callers writes the CALL and LEFT lines: each call of a request helper in a non-test file of any
// package of the module, and each call of the wrappers in one of a package the census keeps.
func (c *census) callers(stdout, stderr io.Writer) {
	requests := c.requestSet()
	if c.plain[natsModule] != nil && len(c.legacy) == 0 {
		c.unknownf("%s: declares no interface %s, whose methods are the wrappers' calls", natsModule, legacyContext)
	}
	leftOut := c.leftOut()
	var calls []site
	scanned := 0
	found := map[*helper]bool{}
	foundWrappers := map[string]bool{}
	world := c.newWorld(nil)
	for _, p := range c.packages {
		checked := c.typeCheck(p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, nil))
		if checked == nil {
			continue
		}
		scanned += len(checked.files)
		c.declaredHelpers(p.ImportPath, checked.pkg, found, foundWrappers)
		calls = append(calls, c.helperCalls(checked, requests, !leftOut[p.ImportPath])...)
	}
	for i := range requestHelpers {
		if h := &requestHelpers[i]; !found[h] {
			c.unknownf("%s: declares no request helper %s", h.pkg, h.qualified())
		}
	}
	for _, w := range wrapperTypes {
		if !foundWrappers[w.pkg+"."+w.recv] {
			c.unknownf("%s: declares no type %s, one of the wrappers", w.pkg, w.recv)
		}
	}
	if scanned == 0 {
		c.unknownf("scanned no non-test file")
	}
	writeSites(stdout, calls)
	left := 0
	for _, s := range calls {
		if strings.HasPrefix(s.text, "LEFT ") {
			left++
		}
	}
	fmt.Fprintf(stderr, "census: %d calls of the request helpers and the wrappers, %d of them left alone, in %d non-test files of %d packages of %s\n", len(calls), left, scanned, len(c.packages), c.module)
}

// sites writes the SKIP lines, then the REQ, LOCAL and VALUE lines of the packages not left out,
// then the LEFTOUT lines and the TEST lines o asks for.
func (c *census) sites(o options, stdout, stderr io.Writer) {
	leftOut := c.leftOut()
	requests := c.requestSet()

	var skipped []string
	var sites, leftOutSites, testSites []site
	scanned, packages := 0, 0
	world := c.newWorld(nil)
	for _, p := range c.packages {
		if leftOut[p.ImportPath] {
			skipped = append(skipped, p.ImportPath)
			if !o.leftOut {
				continue
			}
		}
		checked := c.typeCheck(p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, nil))
		if checked == nil {
			continue
		}
		if leftOut[p.ImportPath] {
			leftOutSites = append(leftOutSites, c.natsSites(checked, requests, "LEFTOUT ", nil)...)
			continue
		}
		packages++
		scanned += len(checked.files)
		sites = append(sites, c.natsSites(checked, requests, "", nil)...)
	}
	if scanned == 0 {
		c.unknownf("scanned no non-test file")
	}
	if o.tests {
		testSites = c.testSites(requests)
	}
	slices.Sort(skipped)
	for _, path := range skipped {
		fmt.Fprintf(stdout, "SKIP %s\n", path)
	}
	writeSites(stdout, sites)
	writeSites(stdout, leftOutSites)
	writeSites(stdout, testSites)
	counts := map[string]int{}
	for _, s := range sites {
		counts[strings.Fields(s.text)[0]]++
	}
	fmt.Fprintf(stderr, "census: %d REQ, %d LOCAL and %d VALUE lines in %d non-test files of %d packages scanned of %d of %s, %d left out\n",
		counts["REQ"], counts["LOCAL"], counts["VALUE"], scanned, packages, len(c.packages), c.module, len(skipped))
}

// finish writes the UNKNOWN lines and returns the exit code.
func (c *census) finish(stdout io.Writer) int {
	for _, line := range c.unknown {
		fmt.Fprintf(stdout, "UNKNOWN: %s\n", line)
	}
	if len(c.unknown) > 0 {
		return 2
	}
	return 0
}

func (c *census) unknownf(format string, args ...any) {
	line := oneLine(fmt.Sprintf(format, args...))
	if !c.seen[line] {
		c.seen[line] = true
		c.unknown = append(c.unknown, line)
	}
}

// listErrors records the errors go list reports for p and for its dependencies.
func (c *census) listErrors(p *listedPackage) {
	if p.Error != nil {
		c.unknownf("%s: %s", p.ImportPath, p.Error.Err)
	}
	for _, e := range p.DepsErrors {
		c.unknownf("%s: %s", p.ImportPath, e.Err)
	}
}

// load runs go list in the root and sorts the packages it names.
func (c *census) load(tests bool) {
	module, err := modulePath(c.root)
	if err != nil {
		c.unknownf("%s: %v", c.root, err)
		return
	}
	c.module = module
	args := []string{"list", "-e", "-deps", "-export", "-json=" + listFields, "./..."}
	if tests {
		args = slices.Insert(args, 3, "-test")
	}
	command := exec.Command("go", args...)
	command.Dir = c.root
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		c.unknownf("go %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	c.plain = map[string]*listedPackage{}
	c.exports = map[string]string{}
	c.variants = map[string][]*listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		p := new(listedPackage)
		if err := decoder.Decode(p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			c.unknownf("go %s: read its answer: %v", strings.Join(args, " "), err)
			break
		}
		switch {
		case p.ForTest != "":
			c.variants[p.ForTest] = append(c.variants[p.ForTest], p)
		case isTestMain(p):
		default:
			c.plain[p.ImportPath] = p
			c.exports[p.ImportPath] = p.Export
			if p.Module != nil && p.Module.Path == natsModule {
				c.nats = append(c.nats, p)
			}
			if p.Module != nil && p.Module.Path == c.module && !p.Standard && !p.DepOnly {
				c.packages = append(c.packages, p)
				if c.dir == "" {
					c.dir = p.Module.Dir
				}
			}
		}
	}
	if c.dir == "" {
		c.dir = c.root
	}
	slices.SortFunc(c.packages, func(a, b *listedPackage) int { return cmp.Compare(a.ImportPath, b.ImportPath) })
}

// isTestMain reports whether p is the main package go list -test generates for a test binary.
func isTestMain(p *listedPackage) bool {
	return p.Name == "main" && strings.HasSuffix(p.ImportPath, ".test") && slices.Contains(p.Imports, "testing/internal/testdeps")
}

// modulePath is the module path the go.mod of root declares.
func modulePath(root string) (string, error) {
	command := exec.Command("go", "mod", "edit", "-json", filepath.Join(root, "go.mod"))
	command.Dir = root
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("go mod edit -json: %v: %s", err, stderr.String())
	}
	var mod struct{ Module struct{ Path string } }
	if err := json.Unmarshal(output, &mod); err != nil {
		return "", fmt.Errorf("go mod edit -json: %v", err)
	}
	if mod.Module.Path == "" {
		return "", fmt.Errorf("%s names no module", filepath.Join(root, "go.mod"))
	}
	return mod.Module.Path, nil
}

// leftOut is the set of the module's packages the rule leaves out: each that imports testing in
// a non-test file, or imports a package of the module that is left out.
func (c *census) leftOut() map[string]bool {
	module := map[string]*listedPackage{}
	for _, p := range c.packages {
		module[p.ImportPath] = p
	}
	left := map[string]bool{}
	done := map[string]bool{}
	var visit func(p *listedPackage) bool
	visit = func(p *listedPackage) bool {
		if done[p.ImportPath] {
			return left[p.ImportPath]
		}
		done[p.ImportPath] = true
		for _, path := range p.Imports {
			if imported := module[path]; path == "testing" || imported != nil && visit(imported) {
				left[p.ImportPath] = true
			}
		}
		return left[p.ImportPath]
	}
	for _, p := range c.packages {
		visit(p)
	}
	return left
}

// nonTestFiles are the files of p's own build.
func nonTestFiles(p *listedPackage) []string {
	return slices.Concat(p.GoFiles, p.CgoFiles)
}

// world is one build's packages, each imported from the export data go list wrote for it: the
// plain build, or a test binary's, in which the packages go list built again for the test take the
// place of their plain builds. Each world has an importer of its own, whose packages are keyed by
// their path without go list's " [p.test]" suffix, as the compiler wrote them into export data.
type world struct {
	overlay map[string]string
	gc      types.Importer
}

// newWorld is the plain build, with overlay's export data, by path, in place of the plain one's.
func (c *census) newWorld(overlay map[string]string) *world {
	w := &world{overlay: overlay}
	w.gc = importer.ForCompiler(c.fset, "gc", func(path string) (io.ReadCloser, error) {
		file, ok := w.overlay[path]
		if !ok {
			file = c.exports[path]
		}
		if file == "" {
			return nil, fmt.Errorf("go list gave no export data for %s", path)
		}
		return os.Open(file)
	})
	return w
}

// importer imports for a package whose ImportMap is importMap; a package of sources, checked from
// its source, is taken before export data.
func (w *world) importer(importMap map[string]string, sources map[string]*types.Package) types.Importer {
	return packageImporter{world: w, importMap: importMap, sources: sources}
}

type packageImporter struct {
	world     *world
	importMap map[string]string
	sources   map[string]*types.Package
}

func (i packageImporter) Import(path string) (*types.Package, error) {
	if mapped, ok := i.importMap[path]; ok {
		path = mapped
	}
	path = withoutVariant(path)
	if pkg := i.sources[path]; pkg != nil {
		return pkg, nil
	}
	return i.world.gc.Import(path)
}

// withoutVariant is an import path without go list's suffix for a package built for a test
// binary ("p [p.test]").
func withoutVariant(path string) string {
	if i := strings.Index(path, " ["); i >= 0 {
		return path[:i]
	}
	return path
}

// checked is one package parsed and type-checked from its source.
type checked struct {
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

// typeCheck parses the files of p that names lists and type-checks them as package path,
// recording each error as UNKNOWN. It returns nil when a file does not parse.
func (c *census) typeCheck(p *listedPackage, path string, names []string, imports types.Importer) *checked {
	var files []*ast.File
	for _, name := range names {
		if !filepath.IsAbs(name) {
			name = filepath.Join(p.Dir, name)
		}
		file, err := parser.ParseFile(c.fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			c.unknownf("%s: %v", p.ImportPath, err)
			return nil
		}
		files = append(files, file)
	}
	info := &types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	var errs []error
	config := types.Config{
		Importer:    imports,
		FakeImportC: len(p.CgoFiles) > 0,
		Sizes:       types.SizesFor("gc", runtime.GOARCH),
		Error:       func(err error) { errs = append(errs, err) },
	}
	pkg, _ := config.Check(path, c.fset, files, info)
	if len(errs) > 0 {
		more := ""
		if len(errs) > 1 {
			more = fmt.Sprintf(" (and %d more errors)", len(errs)-1)
		}
		c.unknownf("%s: %v%s", p.ImportPath, errs[0], more)
	}
	return &checked{files: files, info: info, pkg: pkg}
}

// requestSet is the REQ set, each member's key to the callee its lines print. It type-checks the
// packages of nats.go that go list names from their source, each package of the module imported
// as checked, and grows the set from requestSeeds to a fixed point: a function or a method of
// the module joins when its body, its function literals included, calls a member and waits for
// that call (waitedCalls: the call a go statement starts runs on a goroutine of its own, as
// Connect's read loop and Subscribe's delivery loop do, and makes nothing a member), and a method
// of an interface of the module joins when a type of the module implements that interface with a
// method of the same name that is a member.
func (c *census) requestSet() map[string]string {
	if len(c.nats) == 0 {
		return nil
	}
	world := c.newWorld(nil)
	sources := map[string]*types.Package{}
	// joins holds, for each function or method of the module, the members that make it one.
	joins := map[string][]string{}
	names := map[string]string{}
	declared := map[string]bool{}
	var declaredTypes []*types.Named
	for _, p := range c.nats {
		c.listErrors(p)
		checked := c.typeCheck(p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, sources))
		if checked == nil || checked.pkg == nil {
			continue
		}
		sources[p.ImportPath] = checked.pkg
		for _, file := range checked.files {
			for _, decl := range file.Decls {
				decl, ok := decl.(*ast.FuncDecl)
				if !ok || decl.Body == nil {
					continue
				}
				fn, ok := checked.info.Defs[decl.Name].(*types.Func)
				if !ok {
					continue
				}
				k := funcKey(fn)
				declared[k], names[k] = true, calleeName(fn)
				waitedCalls(decl.Body, func(call *ast.CallExpr) {
					if callee, _ := calleeOf(checked.info, call); callee != nil && isNats(callee) {
						joins[k] = append(joins[k], funcKey(callee))
					}
				})
			}
		}
		scope := checked.pkg.Scope()
		for _, name := range scope.Names() {
			if typeName, ok := scope.Lookup(name).(*types.TypeName); ok && !typeName.IsAlias() {
				if named, ok := typeName.Type().(*types.Named); ok && named.TypeParams().Len() == 0 {
					declaredTypes = append(declaredTypes, named)
				}
			}
		}
	}
	if root := sources[natsModule]; root != nil {
		c.legacy = legacyInterfaces(root)
	}
	for _, named := range declaredTypes {
		iface, ok := named.Underlying().(*types.Interface)
		if !ok || iface.NumMethods() == 0 {
			continue
		}
		for _, concrete := range declaredTypes {
			if types.IsInterface(concrete) {
				continue
			}
			pointer := types.NewPointer(concrete)
			if !types.Implements(pointer, iface) {
				continue
			}
			for i := range iface.NumMethods() {
				method := iface.Method(i)
				if !isNats(method) {
					continue // error's Error, which an interface of the module embeds
				}
				object, _, _ := types.LookupFieldOrMethod(pointer, false, method.Pkg(), method.Name())
				if implementation, ok := object.(*types.Func); ok {
					k := funcKey(method)
					joins[k], names[k] = append(joins[k], funcKey(implementation)), calleeName(method)
				}
			}
		}
	}
	members := map[string]bool{}
	if c.plain[natsModule] != nil {
		for _, name := range requestSeeds {
			k := keyOf(natsModule, "Conn", name)
			if !declared[k] {
				c.unknownf("%s: declares no (*Conn).%s, from which the REQ set grows", natsModule, name)
			}
			members[k] = true
		}
	}
	for grew := true; grew; {
		grew = false
		for k, by := range joins {
			if !members[k] && slices.ContainsFunc(by, func(member string) bool { return members[member] }) {
				members[k], grew = true, true
			}
		}
	}
	set := map[string]string{}
	for k := range members {
		if names[k] != "" {
			set[k] = names[k]
		}
	}
	return set
}

// natsSites are the lines of checked's calls of nats.go, and of its methods taken as values, in
// the files keep keeps (every file for nil), each line's text after prefix.
func (c *census) natsSites(checked *checked, requests map[string]string, prefix string, keep func(file string) bool) []site {
	var sites []site
	add := func(pos token.Pos, kind, callee string) {
		file, line := c.position(pos)
		sites = append(sites, site{file: file, line: line, text: fmt.Sprintf("%s%s %s:%d %s", prefix, kind, file, line, callee)})
	}
	for _, file := range checked.files {
		if keep != nil && !keep(c.fset.File(file.Pos()).Name()) {
			continue
		}
		called := map[ast.Expr]bool{}
		ast.Inspect(file, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				called[calledExpr(call)] = true
			}
			return true
		})
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.CallExpr:
				callee, name := calleeOf(checked.info, node)
				if callee == nil || !isNats(callee) {
					break
				}
				kind := "LOCAL"
				if _, ok := requests[funcKey(callee)]; ok {
					kind = "REQ"
				}
				add(name.Pos(), kind, calleeName(callee))
			case *ast.SelectorExpr:
				selection, ok := checked.info.Selections[node]
				if !ok || called[node] || selection.Kind() == types.FieldVal {
					break
				}
				if method, ok := selection.Obj().(*types.Func); ok && isNats(method) {
					add(node.Sel.Pos(), "VALUE", methodValueName(method))
				}
			}
			return true
		})
	}
	return sites
}

// testSites are the lines of the _test.go files of every package of the module: each package's
// test variant and its external test package are type-checked in the world of its test binary.
func (c *census) testSites(requests map[string]string) []site {
	var sites []site
	isTest := func(file string) bool { return strings.HasSuffix(file, "_test.go") }
	for _, p := range c.packages {
		variants := c.variants[p.ImportPath]
		var own, external *listedPackage
		overlay := map[string]string{}
		for _, v := range variants {
			overlay[withoutVariant(v.ImportPath)] = v.Export
			switch withoutVariant(v.ImportPath) {
			case p.ImportPath:
				own = v
			case p.ImportPath + "_test":
				external = v
			}
		}
		if own == nil && len(p.TestGoFiles) > 0 || external == nil && len(p.XTestGoFiles) > 0 {
			c.unknownf("%s: go list -test built no test package of its _test.go files", p.ImportPath)
		}
		var world *world
		for _, v := range []*listedPackage{own, external} {
			if v == nil || !slices.ContainsFunc(v.GoFiles, isTest) {
				continue
			}
			c.listErrors(v)
			if world == nil {
				world = c.newWorld(overlay)
			}
			files := v.GoFiles
			if v == own {
				files = nonTestFiles(v)
			}
			checked := c.typeCheck(v, withoutVariant(v.ImportPath), files, world.importer(v.ImportMap, nil))
			if checked != nil {
				sites = append(sites, c.natsSites(checked, requests, "TEST ", isTest)...)
			}
		}
	}
	return sites
}

// helperCalls are the CALL and LEFT lines of checked's calls of the request helpers and, when
// kept, of the wrappers, but for those in a helper's or a wrapper's own body: a call of a place in
// a function leftAlone names is printed LEFT with its reason.
func (c *census) helperCalls(checked *checked, requests map[string]string, kept bool) []site {
	var sites []site
	for _, file := range checked.files {
		for _, decl := range file.Decls {
			function := "init"
			if decl, ok := decl.(*ast.FuncDecl); ok {
				if fn, ok := checked.info.Defs[decl.Name].(*types.Func); ok && (helperOf(fn) != nil || isWrapperMethod(fn)) {
					continue
				}
				function = declName(decl)
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee, name := calleeOf(checked.info, call)
				if callee == nil {
					return true
				}
				var label string
				var place bool
				if h := helperOf(callee); h != nil {
					label, place = h.label, h.place
				} else if kept && c.isWrapperCall(callee, requests) {
					label, place = wrappersLabel, true
				} else {
					return true
				}
				file, line := c.position(name.Pos())
				text := fmt.Sprintf("CALL %s:%d %s %s", file, line, function, label)
				if reason, ok := leftAloneReason(path.Dir(file), function); place && ok {
					text = fmt.Sprintf("LEFT %s:%d %s %s", file, line, function, reason)
				}
				sites = append(sites, site{file: file, line: line, text: text})
				return true
			})
		}
	}
	return sites
}

// isWrapperCall reports whether fn, a call's callee, is a call of the wrappers: a method of
// legacyContext, or of an interface it embeds, that is in the REQ set.
func (c *census) isWrapperCall(fn *types.Func, requests map[string]string) bool {
	fn = fn.Origin()
	if fn.Pkg() == nil || fn.Pkg().Path() != natsModule {
		return false
	}
	recv, _ := receiverOf(fn)
	_, isRequest := requests[funcKey(fn)]
	return isRequest && c.legacy[recv]
}

// isWrapperMethod reports whether fn is a method of one of wrapperTypes.
func isWrapperMethod(fn *types.Func) bool {
	fn = fn.Origin()
	if fn.Pkg() == nil {
		return false
	}
	recv, _ := receiverOf(fn)
	for _, w := range wrapperTypes {
		if w.pkg == fn.Pkg().Path() && w.recv == recv {
			return true
		}
	}
	return false
}

// legacyInterfaces are the names of legacyContext, an interface of nats, the package of
// natsModule's root, and of each interface of nats it embeds, at any depth: the interfaces whose
// methods a legacy JetStream context of nats.go answers.
func legacyInterfaces(nats *types.Package) map[string]bool {
	names := map[string]bool{}
	var add func(t types.Type)
	add = func(t types.Type) {
		named, ok := types.Unalias(t).(*types.Named)
		if !ok || named.Obj().Pkg() != nats || names[named.Obj().Name()] {
			return
		}
		iface, ok := named.Underlying().(*types.Interface)
		if !ok {
			return
		}
		names[named.Obj().Name()] = true
		for i := range iface.NumEmbeddeds() {
			add(iface.EmbeddedType(i))
		}
	}
	if typeName, ok := nats.Scope().Lookup(legacyContext).(*types.TypeName); ok {
		add(typeName.Type())
	}
	return names
}

// declaredHelpers marks found each request helper that pkg, the package at path, declares, and
// foundWrappers each of wrapperTypes, by its package and name.
func (c *census) declaredHelpers(path string, pkg *types.Package, found map[*helper]bool, foundWrappers map[string]bool) {
	if pkg == nil {
		return
	}
	for i := range requestHelpers {
		h := &requestHelpers[i]
		if h.pkg != path {
			continue
		}
		object := pkg.Scope().Lookup(h.name)
		if h.recv != "" {
			object = nil
			if typeName, ok := pkg.Scope().Lookup(h.recv).(*types.TypeName); ok {
				object, _, _ = types.LookupFieldOrMethod(types.NewPointer(typeName.Type()), false, pkg, h.name)
			}
		}
		if fn, ok := object.(*types.Func); ok && helperOf(fn) == h {
			found[h] = true
		}
	}
	for _, w := range wrapperTypes {
		if _, ok := pkg.Scope().Lookup(w.recv).(*types.TypeName); ok && w.pkg == path {
			foundWrappers[w.pkg+"."+w.recv] = true
		}
	}
}

// helperOf is the request helper fn is, or nil.
func helperOf(fn *types.Func) *helper {
	fn = fn.Origin()
	if fn.Pkg() == nil {
		return nil
	}
	recv, _ := receiverOf(fn)
	for i := range requestHelpers {
		if h := &requestHelpers[i]; h.pkg == fn.Pkg().Path() && h.recv == recv && h.name == fn.Name() {
			return h
		}
	}
	return nil
}

// qualified is h's name with its receiver's type, Recv.Name, or its name for a function.
func (h *helper) qualified() string {
	if h.recv != "" {
		return h.recv + "." + h.name
	}
	return h.name
}

// declName is the name of decl as a CALL line prints it: Recv.Method for a method, the base
// type of its receiver without pointer or type parameters, and the function's name otherwise.
func declName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	recv := decl.Recv.List[0].Type
	for {
		switch x := recv.(type) {
		case *ast.StarExpr:
			recv = x.X
			continue
		case *ast.ParenExpr:
			recv = x.X
			continue
		case *ast.IndexExpr:
			recv = x.X
			continue
		case *ast.IndexListExpr:
			recv = x.X
			continue
		}
		break
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return ident.Name + "." + decl.Name.Name
	}
	return decl.Name.Name
}

// waitedCalls calls visit for each call in node that the code holding it waits for: every call,
// those of its function literals included, but the call a go statement starts, which runs on a
// goroutine of its own; the calls of that call's arguments, which the go statement evaluates, are
// waited for.
func waitedCalls(node ast.Node, visit func(*ast.CallExpr)) {
	ast.Inspect(node, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.GoStmt:
			if selector, ok := ast.Unparen(node.Call.Fun).(*ast.SelectorExpr); ok {
				waitedCalls(selector.X, visit)
			}
			for _, arg := range node.Call.Args {
				waitedCalls(arg, visit)
			}
			return false
		case *ast.CallExpr:
			visit(node)
		}
		return true
	})
}

// calledExpr is the expression a call names its function by, without parentheses or type
// arguments.
func calledExpr(call *ast.CallExpr) ast.Expr {
	fun := ast.Unparen(call.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	return fun
}

// calleeOf is the function or method call calls, with the identifier that names it; nil for a
// call of a function value, a conversion or a builtin.
func calleeOf(info *types.Info, call *ast.CallExpr) (*types.Func, *ast.Ident) {
	switch fun := calledExpr(call).(type) {
	case *ast.Ident:
		callee, _ := info.Uses[fun].(*types.Func)
		return callee, fun
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[fun]; ok {
			callee, _ := selection.Obj().(*types.Func)
			return callee, fun.Sel
		}
		callee, _ := info.Uses[fun.Sel].(*types.Func)
		return callee, fun.Sel
	}
	return nil, nil
}

// isNats reports whether fn is declared in a package of nats.go.
func isNats(fn *types.Func) bool {
	if fn.Pkg() == nil {
		return false
	}
	path := fn.Pkg().Path()
	return path == natsModule || strings.HasPrefix(path, natsModule+"/")
}

// receiverOf is the base type of fn's receiver: the name of the named type that declares the
// method, interface or concrete, with whether the receiver is a pointer; "" for a function.
func receiverOf(fn *types.Func) (string, bool) {
	recv := fn.Origin().Type().(*types.Signature).Recv()
	if recv == nil {
		return "", false
	}
	t := types.Unalias(recv.Type())
	pointer := false
	if p, ok := t.(*types.Pointer); ok {
		t, pointer = types.Unalias(p.Elem()), true
	}
	if named, ok := t.(*types.Named); ok {
		return named.Origin().Obj().Name(), pointer
	}
	return strings.ReplaceAll(types.TypeString(t, packageName), " ", ""), pointer
}

func packageName(pkg *types.Package) string { return pkg.Name() }

// keyOf is the key of a function or method in the REQ set: its package's path, the base type of
// its receiver ("" for a function) and its name.
func keyOf(pkg, recv, name string) string {
	return pkg + " " + recv + " " + name
}

func funcKey(fn *types.Func) string {
	fn = fn.Origin()
	recv, _ := receiverOf(fn)
	path := ""
	if fn.Pkg() != nil {
		path = fn.Pkg().Path()
	}
	return keyOf(path, recv, fn.Name())
}

// calleeName is fn as REQ and LOCAL lines print it: pkg.Type.Method or pkg.Function.
func calleeName(fn *types.Func) string {
	fn = fn.Origin()
	if recv, _ := receiverOf(fn); recv != "" {
		return fn.Pkg().Name() + "." + recv + "." + fn.Name()
	}
	return fn.Pkg().Name() + "." + fn.Name()
}

// methodValueName is a method as VALUE lines print it: (*pkg.Type).Method, or (pkg.Type).Method
// for a method of a value receiver or of an interface.
func methodValueName(fn *types.Func) string {
	fn = fn.Origin()
	recv, pointer := receiverOf(fn)
	star := ""
	if pointer {
		star = "*"
	}
	return fmt.Sprintf("(%s%s.%s).%s", star, fn.Pkg().Name(), recv, fn.Name())
}

// position is pos's file, relative to the module's directory, and line, as the file reads before
// any //line directive.
func (c *census) position(pos token.Pos) (string, int) {
	position := c.fset.PositionFor(pos, false)
	file := position.Filename
	if relative, err := filepath.Rel(c.dir, file); err == nil && filepath.IsLocal(relative) {
		file = relative
	}
	return filepath.ToSlash(file), position.Line
}

// writeSites writes sites sorted by file, then line, then text.
func writeSites(w io.Writer, sites []site) {
	slices.SortFunc(sites, func(a, b site) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.text, b.text))
	})
	for _, s := range sites {
		fmt.Fprintln(w, s.text)
	}
}

// oneLine is s on one line: its lines trimmed and joined by "; ".
func oneLine(s string) string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "; ")
}

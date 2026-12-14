// Command census lists each call that a Go module's code makes of a function or a method of
// nats.go (module github.com/nats-io/nats.go), so that the check c-census can judge
// packages/envoy's NATS requests. It reads only the standard library, and the compiler's export
// data that go list writes, so it adds no module to the one it lives in.
//
//	census [-callers | -requests] [-left-out] [-tests [-base-tags <list>]] <absolute module root>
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
// otherwise. On Linux it ends by writing `census: peak RSS <n> MiB` to its standard error
// (rssWatch): its own process's peak, not that of the go commands it starts.
//
// The flags:
//
//   - -left-out also type-checks the non-test files of the packages it leaves out, and prints
//     their lines with LEFTOUT as an extra first field (LEFTOUT REQ …, LEFTOUT LOCAL …, LEFTOUT
//     VALUE …), which c-census's awk does not read.
//   - -tests reads each package's _test.go files too, under each build of them (testRuns): it
//     runs `go list -e -deps -test -export -json ./...` once for each run, on linux/amd64 with no
//     feature tag, with each feature tag the module's _test.go build lines name, and with -race,
//     then on another GOOS/GOARCH for each file none of those builds, and type-checks each
//     package's test variant (its files with its _test.go files) and its external test package,
//     each with its own imports, for every package of the module, left-out ones included. It
//     writes, after the rest of its lines, the union of the runs' lines of the _test.go files as
//     the runs make them, each once, with TEST as an extra first field (TEST REQ …, TEST LOCAL …,
//     TEST VALUE …), and `READ <file> <run>` for each test file when the first run reads it; then
//     `UNREAD <file> <build line>` for each one no run read, with the error each run that builds
//     it met on its package; an UNREAD line does not change the exit code. Its first run, CI's own
//     build, is the listing of the rest of its lines. Each run's listing, and each package's test
//     binary within it, is read and dropped in turn (testInventory, readTests), so its memory is
//     that of one test binary's world, not of the module's. -base-tags gives the module's base
//     tags, the tags its CI joins to every go test, which each run with a feature tag and the
//     -race run then hold; a run with no feature tag is made both with no tag and with the base
//     tags alone.
//   - -requests prints only the REQ set, one callee a line, sorted.
//   - -callers prints only `CALL <file>:<line> <function> <helper>` for each call of a request
//     helper (requestHelpers) in a non-test file of any package of the module, left-out ones
//     included, and, for each REQ line of a method of nats.go's JetStreamContext, or of an
//     interface it embeds, in a non-test file of a package it keeps, `CALL <file>:<line>
//     <function> bus.namedRequests` when one of the wrappers, the bus's legacy JetStream
//     contexts, declares the method, and `UNWATCHED <file>:<line> <function> <callee>` when none
//     does. A helper or a wrapper's method taken as a value is a call of it where it is taken,
//     since what it is handed to sends it. A call inside a helper's or a wrapper's own body prints
//     nothing. A call of a place of Decision 14 (the wrappers, and each helper requestHelpers
//     marks a place) or an unwatched call in a function leftAlone names prints `LEFT <file>:<line>
//     <function> <reason>` instead. <function> is the named function the call is in,
//     `Recv.Method` for a method (the receiver's base type, without pointer or type parameters),
//     with function literals belonging to the function that holds them, and init for a
//     package-level initializer.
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
	"go/build"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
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
	// place is whether the helper is one of the places the routed requests go through, whose
	// calls in a function of leftAlone are printed LEFT.
	place bool
	// stands is the interface method, as funcKey keys it, whose calls are calls of the helper: a
	// caller that keeps the helper's receiver as that interface calls the helper through it.
	stands string
}

// requestHelpers are the helpers that bind a request to its connection: each call of one of them
// outside them is a caller that the table of callers_table_test.go gives its recovery. The
// helpers that the routed sites go through join the list as they are written, one line each.
var requestHelpers = []helper{
	{pkg: busPackage, recv: "Client", name: "requestConfirmed", label: "requestConfirmed"},
	{pkg: busPackage, recv: "Client", name: "requestConfirmedOn", label: "requestConfirmedOn"},
	// requestConfirmed sends through these, so a call inside them is the helper's own.
	{pkg: busPackage, recv: "Client", name: "requestConfirmedMsg", label: "requestConfirmedMsg"},
	{pkg: busPackage, recv: "Client", name: "requestGated", label: "requestGated"},
	{pkg: busPackage, recv: "Client", name: "request", label: "Client.request"},
	{pkg: busPackage, recv: "Client", name: "RequestCore", label: "RequestCore"},
	{pkg: busPackage, name: "BoundedOn", label: "BoundedOn"},
	{pkg: busPackage, name: "BoundedOnConnection", label: "BoundedOnConnection"},
	{pkg: busPackage, name: "RequestOnConnection", label: "RequestOnConnection"},
	{pkg: busPackage, name: "RequestOnConnectionWithoutWait", label: "RequestOnConnectionWithoutWait"},
	// The helpers I1's routed sites go through (t-route-sites): the form for a connection no bus
	// client owns, which the records copy (internal/bus/kvrecords) and the key list of a KeyValue no
	// client owns ask through, and the room request, whose wait the routing ends at a replacement
	// or a close of its running client's connection.
	{pkg: busPackage, name: "RequestConfirmedOnConn", label: "RequestConfirmedOnConn"},
	{pkg: busPackage, name: "RequestConfirmedMsgOnConn", label: "RequestConfirmedMsgOnConn"},
	{pkg: busPackage, recv: "Rooms", name: "Request", label: "Rooms.Request"},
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
	{pkg: busPackage, recv: "KeyValue", name: "GetWithin", label: "KeyValue.GetWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "CreateWithin", label: "KeyValue.CreateWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "UpdateWithin", label: "KeyValue.UpdateWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "PutWithin", label: "KeyValue.PutWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "DeleteWithin", label: "KeyValue.DeleteWithin", place: true},
	{pkg: busPackage, recv: "KeyValue", name: "tooLarge", label: "KeyValue.tooLarge", place: true},
	// The Stop of the bus's own watcher type, which KeyValue.WatchKeys, WatchFilteredKeys and
	// watchRefused return in place of jetstream.KeyWatcher, and which their callers keep as that.
	{pkg: busPackage, recv: "KeyWatcher", name: "Stop", label: "KeyWatcher.Stop", place: true, stands: keyOf(natsModule+"/jetstream", "KeyWatcher", "Stop")},
	// The role lane's forward: its publish and its reply wait.
	{pkg: busPackage, recv: "Client", name: "StartRequestStoredTo", label: "Client.StartRequestStoredTo", place: true},
	{pkg: busPackage, recv: "Client", name: "StartRequestStoredWithin", label: "Client.StartRequestStoredWithin", place: true},
	{pkg: busPackage, recv: "PendingForward", name: "Wait", label: "PendingForward.Wait", place: true},
	// The KeyValue's open of its bucket.
	{pkg: busPackage, name: "wrapKeyValue", label: "wrapKeyValue", place: true},
}

// The wrappers, the place of Decision 14 that the bus's legacy JetStream contexts are: every
// such context the bus builds is a namedRequests (JetStreamOn), or a refusalReads over one, and
// sends each JetStream API request of the methods they declare through the connection's watch.
// Their callers call no method of theirs by name: they call a method of nats.go's
// JetStreamContext, or of an interface it embeds (legacyContext), on a context the bus built. So
// -callers prints each REQ line of such a method, in a package the census keeps, as a call of the
// wrappers, wrappersLabel, when a wrapper declares the method; a method neither declares is the
// one the embedded nats.go context promotes, which sends with no watch. The calls in the wrappers'
// own methods are the wrappers' own.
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
// "Recv.*" for each method of Recv and "*" for each function of the package. A call of a helper
// that is no place is never left alone: it is a caller with its row.
var leftAlone = []struct{ pkg, function, reason string }{
	{"internal/bus", "bind", "the durable bind's Subscribe, one of R3's five: it answers at its bound, not at the drop"},
	{"internal/bus", "purgeLegacyRoleMessages", streamEnsure},
	{"internal/bus", "migrateLegacyConsumerFilters", streamEnsure},
	{"internal/bus", "ensureStreamWithConfig", streamEnsure},
	{"internal/bus", "contextRequests.*", "the stream ensure's requests at a reconnect (requestsUnder), R3's own: they end at the run's context and at the hang guard"},
	{"internal/bus", "Client.HandoverSuccessors", ownRead},
	{"internal/bus", "Client.TakeoverRecords", ownRead},
	{"internal/bus", "Client.KeptRoleForLaneSubjects", ownRead},
	{"loadtest/...", "*", "a load test, which builds its JetStream contexts outside JetStreamOn: no listener's or relay's request"},
	{"internal/testnats/cmd/refillrig", "*", "a test rig, which builds its JetStream contexts outside JetStreamOn: no listener's or relay's request"},
	{"testnatsstream", "*", "a test fixture, which provisions the stream for a test and closes its client before it returns: no listener's or relay's request"},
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
	// baseTags are the module's base tags (-base-tags), which each -tests run but one joins.
	baseTags []string
}

// diagnosticWriter forwards stderr unchanged and keeps its first write error, including a short
// write, so run fails when a diagnostic or summary could not be written.
type diagnosticWriter struct {
	w   io.Writer
	err error
}

func (w *diagnosticWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

// run is the census of the module root args name: it writes its lines to stdout, its usage and
// its summary to stderr, and returns its exit code. Individual fmt results are discarded because
// stdout's buffer and diagnosticWriter retain write errors; run checks both before returning.
func run(args []string, stdout, stderr io.Writer) int {
	diagnostics := &diagnosticWriter{w: stderr}
	stderr = diagnostics
	var o options
	flags := flag.NewFlagSet("census", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.BoolVar(&o.callers, "callers", false, "print only the CALL lines: each call of a request helper in a non-test file of any package of the module")
	flags.BoolVar(&o.requests, "requests", false, "print only the REQ set: each function or method of nats.go the census classes REQ")
	flags.BoolVar(&o.leftOut, "left-out", false, "also type-check the non-test files of the packages left out, and print their lines after LEFTOUT")
	flags.BoolVar(&o.tests, "tests", false, "also type-check the _test.go files of every package under each build of them, and print their lines after TEST")
	baseTags := flags.String("base-tags", "", "with -tests: the module's base tags, comma-separated, which its CI joins to every go test")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: census [-callers | -requests] [-left-out] [-tests [-base-tags <list>]] <absolute module root>")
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
		_, _ = fmt.Fprintln(stderr, "census: -callers and -requests each print a list of their own, and take no other flag")
		flags.Usage()
		return 2
	}
	for _, tag := range strings.Split(*baseTags, ",") {
		if tag = strings.TrimSpace(tag); tag != "" {
			o.baseTags = append(o.baseTags, tag)
		}
	}
	if len(o.baseTags) > 0 && !o.tests {
		_, _ = fmt.Fprintln(stderr, "census: -base-tags gives the tags of the -tests runs, and takes -tests")
		flags.Usage()
		return 2
	}
	root := flags.Arg(0)
	if !filepath.IsAbs(root) {
		_, _ = fmt.Fprintf(stderr, "census: %s is not an absolute path: the census names each file relative to the module root\n", root)
		flags.Usage()
		return 2
	}
	c := &census{root: filepath.Clean(root), fset: token.NewFileSet(), seen: map[string]bool{}}
	out := bufio.NewWriter(stdout)
	rss := watchRSS()
	code := c.report(o, out, stderr)
	err := out.Flush()
	if mib, ok := rss.peak(); ok {
		_, _ = fmt.Fprintf(stderr, "census: peak RSS %d MiB\n", mib)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "census: %v\n", err)
		return 2
	}
	if diagnostics.err != nil {
		return 2
	}
	return code
}

// listFields are the fields of go list's packages the census reads.
const listFields = "Dir,ImportPath,Name,Export,GoFiles,CgoFiles,Imports,ImportMap,ForTest,Standard,DepOnly,Module,Error,DepsErrors"

// listedPackage is what the census reads of one package go list names.
type listedPackage struct {
	Dir        string
	ImportPath string
	Name       string
	Export     string
	GoFiles    []string
	CgoFiles   []string
	Imports    []string
	ImportMap  map[string]string
	ForTest    string
	Standard   bool
	DepOnly    bool
	Module     *struct{ Path, Dir string }
	Error      *struct{ Err string }
	DepsErrors []*struct{ Err string }
}

// census is one run's reading of the module.
type census struct {
	root string
	// module is the root's module path, and dir its directory as go list names it.
	module, dir string
	fset        *token.FileSet
	// goarch is the GOARCH the listing was built for, whose sizes the type checks use; "" for the
	// census's own.
	goarch string
	// exports are the export data files of the plain build's packages, by import path;
	// packages are the module's, sorted, and nats nats.go's, in go list's order,
	// which lists each package after its dependencies.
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

// report loads the module and writes the lines o asks for, and returns the exit code. Under
// -tests the listing is the first of the test runs, CI's own build (firstTestRun), whose plain
// packages are the same as go list's without -test.
func (c *census) report(o options, stdout, stderr io.Writer) int {
	if o.tests {
		c.goarch = firstTestRun.goarch
		c.load(firstTestRun.listArgs(), firstTestRun.environ())
	} else {
		c.load([]string{"list", "-e", "-deps", "-export", "-json=" + listFields, "./..."}, nil)
	}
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
			_, _ = fmt.Fprintln(stdout, name)
		}
		_, _ = fmt.Fprintf(stderr, "census: %d functions and methods of %s in the REQ set\n", len(names), natsModule)
	default:
		c.sites(o, stdout, stderr)
	}
	return c.finish(stdout)
}

// callers writes the CALL, LEFT and UNWATCHED lines: each call of a request helper in a non-test
// file of any package of the module, and each REQ call of a method of legacyContext in one of a
// package the census keeps.
func (c *census) callers(stdout, stderr io.Writer) {
	requests := c.requestSet()
	if _, ok := c.exports[natsModule]; ok && len(c.legacy) == 0 {
		c.unknownf("%s: declares no interface %s, whose methods are the wrappers' calls", natsModule, legacyContext)
	}
	leftOut := c.leftOut()
	var calls []site
	var legacy []legacyCall
	scanned := 0
	found := map[*helper]bool{}
	foundWrappers := map[string]bool{}
	wrapped := map[string]bool{}
	world := c.newWorld(c.fset, nil)
	for _, p := range c.packages {
		checked := c.typeCheck(world.fset, p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, nil))
		if checked == nil {
			continue
		}
		scanned += len(checked.files)
		c.declaredHelpers(p.ImportPath, checked.pkg, found, foundWrappers, wrapped)
		helpers, legacyCalls := c.helperCalls(checked, requests, !leftOut[p.ImportPath])
		calls = append(calls, helpers...)
		legacy = append(legacy, legacyCalls...)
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
	calls = append(calls, wrapperLines(legacy, wrapped)...)
	writeSites(stdout, calls)
	left, unwatched := 0, 0
	for _, s := range calls {
		switch {
		case strings.HasPrefix(s.text, "LEFT "):
			left++
		case strings.HasPrefix(s.text, "UNWATCHED "):
			unwatched++
		}
	}
	_, _ = fmt.Fprintf(stderr, "census: %d calls of the request helpers and of nats.go's legacy JetStream context, %d of them left alone and %d unwatched, in %d non-test files of %d packages of %s\n", len(calls), left, unwatched, scanned, len(c.packages), c.module)
}

// sites writes the SKIP lines, then the REQ, LOCAL and VALUE lines of the packages not left out,
// then the LEFTOUT lines, and the TEST, READ and UNREAD lines o asks for.
func (c *census) sites(o options, stdout, stderr io.Writer) {
	leftOut := c.leftOut()
	requests := c.requestSet()

	var skipped []string
	var sites, leftOutSites []site
	scanned, packages := 0, 0
	world := c.newWorld(c.fset, nil)
	for _, p := range c.packages {
		if leftOut[p.ImportPath] {
			skipped = append(skipped, p.ImportPath)
			if !o.leftOut {
				continue
			}
		}
		checked := c.typeCheck(world.fset, p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, nil))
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
	slices.Sort(skipped)
	for _, path := range skipped {
		_, _ = fmt.Fprintf(stdout, "SKIP %s\n", path)
	}
	writeSites(stdout, sites)
	writeSites(stdout, leftOutSites)
	counts := map[string]int{}
	for _, s := range sites {
		counts[strings.Fields(s.text)[0]]++
	}
	_, _ = fmt.Fprintf(stderr, "census: %d REQ, %d LOCAL and %d VALUE lines in %d non-test files of %d packages scanned of %d of %s, %d left out\n",
		counts["REQ"], counts["LOCAL"], counts["VALUE"], scanned, packages, len(c.packages), c.module, len(skipped))
	if o.tests {
		// The plain build's world and its importer's cache are no longer reachable, and its file
		// set goes with c.fset's: the test runs each make worlds of their own.
		c.fset = token.NewFileSet()
		c.testInventory(o.baseTags, requests, stdout, stderr)
	}
}

// finish writes the UNKNOWN lines and returns the exit code.
func (c *census) finish(stdout io.Writer) int {
	for _, line := range c.unknown {
		_, _ = fmt.Fprintf(stdout, "UNKNOWN: %s\n", line)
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

// load reads the root's module path, then lists its packages (list).
func (c *census) load(args, env []string) {
	module, err := modulePath(c.root)
	if err != nil {
		c.unknownf("%s: %v", c.root, err)
		return
	}
	c.module = module
	c.list(args, env)
}

// list runs go with args in the root, with env (nil for the census's own environment), and sorts
// the packages it names.
func (c *census) list(args, env []string) {
	command := exec.Command("go", args...)
	command.Dir = c.root
	if env != nil {
		command.Env = append(env, "PWD="+c.root)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		c.unknownf("go %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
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
// their path without go list's " [p.test]" suffix, as the compiler wrote them into export data,
// and the file set that importer and the sources checked in the world share: the importer adds a
// file to it for each source file its export data names, so a world, its cache and its file set go
// together, and a test binary's are dropped with it (readTests).
type world struct {
	fset    *token.FileSet
	overlay map[string]string
	gc      types.Importer
}

// newWorld is the plain build, with overlay's export data, by path, in place of the plain one's,
// over fset.
func (c *census) newWorld(fset *token.FileSet, overlay map[string]string) *world {
	w := &world{fset: fset, overlay: overlay}
	w.gc = importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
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

// checked is one package parsed and type-checked from its source, over fset.
type checked struct {
	fset  *token.FileSet
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

// typeCheck is check, with its error recorded as UNKNOWN.
func (c *census) typeCheck(fset *token.FileSet, p *listedPackage, path string, names []string, imports types.Importer) *checked {
	checked, err := c.check(fset, p, path, names, imports)
	if err != nil {
		c.unknownf("%s: %v", p.ImportPath, err)
	}
	return checked
}

// check parses the files of p that names lists into fset, the file set of the world imports
// belongs to, and type-checks them as package path, for the census's GOARCH, and returns its first
// error, with how many more there are. It returns no package when a file does not parse.
func (c *census) check(fset *token.FileSet, p *listedPackage, path string, names []string, imports types.Importer) (*checked, error) {
	var files []*ast.File
	for _, name := range names {
		if !filepath.IsAbs(name) {
			name = filepath.Join(p.Dir, name)
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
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
		Sizes:       types.SizesFor("gc", cmp.Or(c.goarch, runtime.GOARCH)),
		Error:       func(err error) { errs = append(errs, err) },
	}
	pkg, _ := config.Check(path, fset, files, info)
	result := &checked{fset: fset, files: files, info: info, pkg: pkg}
	switch len(errs) {
	case 0:
		return result, nil
	case 1:
		return result, errs[0]
	}
	return result, fmt.Errorf("%w (and %d more errors)", errs[0], len(errs)-1)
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
	world := c.newWorld(token.NewFileSet(), nil)
	sources := map[string]*types.Package{}
	// joins holds, for each function or method of the module, the members that make it one.
	joins := map[string][]string{}
	names := map[string]string{}
	declared := map[string]bool{}
	var declaredTypes []*types.Named
	for _, p := range c.nats {
		c.listErrors(p)
		checked := c.typeCheck(world.fset, p, p.ImportPath, nonTestFiles(p), world.importer(p.ImportMap, sources))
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
	if _, ok := c.exports[natsModule]; ok {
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
		file, line := c.position(checked.fset, pos)
		sites = append(sites, site{file: file, line: line, text: fmt.Sprintf("%s%s %s:%d %s", prefix, kind, file, line, callee)})
	}
	for _, file := range checked.files {
		if keep != nil && !keep(checked.fset.File(file.Pos()).Name()) {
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

// testRun is one build of the module's test files that -tests reads (testRuns): its target, its
// tags and -race.
type testRun struct {
	goos, goarch string
	// tags are its -tags: its feature tag, where it has one, then the base tags.
	tags []string
	race bool
	// cgo is its CGO_ENABLED: "1" under -race, "0" on a target other than linux/amd64, and "" to
	// keep the census's own.
	cgo string
}

// firstTestRun is CI's own build, linux/amd64 with no tag: the listing -tests reports the
// module's non-test files from, as the census without -tests does.
var firstTestRun = testRun{goos: "linux", goarch: "amd64"}

// targetOrder are the GOOS/GOARCH pairs that a test file no linux/amd64 run builds is tried on
// first, in this order, before the rest of go tool dist list's, in its order.
var targetOrder = []string{"darwin/arm64", "darwin/amd64", "windows/amd64"}

// String is r as READ and UNREAD lines name it: its GOOS/GOARCH, -race, and its tags.
func (r testRun) String() string {
	name := r.goos + "/" + r.goarch
	if r.race {
		name += " -race"
	}
	if len(r.tags) > 0 {
		name += " -tags " + strings.Join(r.tags, ",")
	}
	return name
}

// listArgs are the arguments of r's go list.
func (r testRun) listArgs() []string {
	args := []string{"list", "-e", "-deps", "-test", "-export", "-json=" + listFields}
	if r.race {
		args = append(args, "-race")
	}
	if len(r.tags) > 0 {
		args = append(args, "-tags", strings.Join(r.tags, ","))
	}
	return append(args, "./...")
}

// environ is the census's environment with r's GOOS, GOARCH and CGO_ENABLED.
func (r testRun) environ() []string {
	env := append(os.Environ(), "GOOS="+r.goos, "GOARCH="+r.goarch)
	if r.cgo != "" {
		env = append(env, "CGO_ENABLED="+r.cgo)
	}
	return env
}

// builds reports whether go builds the test file name of dir under r, by its build line and by
// the GOOS and GOARCH its name holds, as go/build matches them; cgo is the census's own
// CGO_ENABLED, for a run that keeps it.
func (r testRun) builds(dir, name string, cgo bool) bool {
	ctxt := build.Default
	ctxt.GOOS, ctxt.GOARCH = r.goos, r.goarch
	ctxt.CgoEnabled = r.cgo == "1" || r.cgo == "" && cgo
	ctxt.BuildTags = slices.Clone(r.tags)
	if r.race {
		ctxt.BuildTags = append(ctxt.BuildTags, "race")
	}
	if r.goos != build.Default.GOOS || r.goarch != build.Default.GOARCH {
		ctxt.ToolTags = nil
	}
	match, err := ctxt.MatchFile(dir, name)
	return err == nil && match
}

// testFile is one _test.go file of the module that the walk finds (testFilesOf).
type testFile struct {
	// file is its path relative to the module's directory, with slashes; dir and name are its
	// directory and its name.
	file, dir, name string
	// line is its //go:build line, "" where it has none, and tags the tags it names.
	line string
	tags []string
}

// testFilesOf are the _test.go files under root that go's ./... reaches, whatever their build
// lines say: the walk skips each directory named testdata or vendor, each whose name starts with _
// or ., and each below root that holds a go.mod of its own.
func testFilesOf(root string) ([]testFile, error) {
	var files []testFile
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path == root {
				return nil
			}
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			return nil
		}
		line, tags, err := buildLine(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, testFile{file: filepath.ToSlash(relative), dir: filepath.Dir(path), name: name, line: line, tags: tags})
		return nil
	})
	return files, err
}

// buildLine is the //go:build line of the Go file at path, read with go/build/constraint, and the
// tags it names; a file with // +build lines alone has them joined by "; ", and "" none.
func buildLine(path string) (string, []string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	// The file is read-only; there is no pending write for Close to report.
	defer func() { _ = file.Close() }()
	lines := bufio.NewScanner(file)
	// Allow any header line length, as os.ReadFile did.
	lines.Buffer(nil, int(^uint(0)>>1))
	var plus []string
	var exprs []constraint.Expr
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if strings.HasPrefix(line, "package ") {
			break
		}
		if !constraint.IsGoBuild(line) && !constraint.IsPlusBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %v", path, err)
		}
		if constraint.IsGoBuild(line) {
			return line, exprTags(expr), nil
		}
		plus, exprs = append(plus, line), append(exprs, expr)
	}
	if err := lines.Err(); err != nil {
		return "", nil, err
	}
	var tags []string
	for _, expr := range exprs {
		tags = append(tags, exprTags(expr)...)
	}
	slices.Sort(tags)
	return strings.Join(plus, "; "), slices.Compact(tags), nil
}

// exprTags are the tags expr names, sorted.
func exprTags(expr constraint.Expr) []string {
	var tags []string
	var walk func(constraint.Expr)
	walk = func(expr constraint.Expr) {
		switch expr := expr.(type) {
		case *constraint.TagExpr:
			tags = append(tags, expr.Tag)
		case *constraint.NotExpr:
			walk(expr.X)
		case *constraint.AndExpr:
			walk(expr.X)
			walk(expr.Y)
		case *constraint.OrExpr:
			walk(expr.X)
			walk(expr.Y)
		}
	}
	walk(expr)
	slices.Sort(tags)
	return slices.Compact(tags)
}

// targets are the GOOS and GOARCH values go tool dist list names, and its pairs in its order.
type targets struct {
	os, arch map[string]bool
	pairs    []string
}

// releaseTag is a Go release's build tag, go1.N.
var releaseTag = regexp.MustCompile(`^go1\.[0-9]+$`)

// distList is go tool dist list's targets.
func distList() (*targets, error) {
	output, err := exec.Command("go", "tool", "dist", "list").Output()
	if err != nil {
		return nil, err
	}
	t := &targets{os: map[string]bool{}, arch: map[string]bool{}}
	for _, pair := range strings.Fields(string(output)) {
		goos, goarch, ok := strings.Cut(pair, "/")
		if !ok {
			return nil, fmt.Errorf("go tool dist list printed %q, which is no GOOS/GOARCH pair", pair)
		}
		t.os[goos], t.arch[goarch] = true, true
		t.pairs = append(t.pairs, pair)
	}
	return t, nil
}

// isTarget reports whether tag is a target tag, which a run meets through GOOS and GOARCH, or
// through the toolchain, rather than through -tags: a GOOS or GOARCH, unix, cgo, gc, gccgo, a
// go1.N release tag or a goexperiment. tag. race is -race's, and every other tag a feature tag.
func (t *targets) isTarget(tag string) bool {
	switch tag {
	case "unix", "cgo", "gc", "gccgo":
		return true
	}
	return t.os[tag] || t.arch[tag] || releaseTag.MatchString(tag) || strings.HasPrefix(tag, "goexperiment.")
}

// testRuns are the builds -tests reads the test files under. On linux/amd64, which CI runs: one with no
// feature tag, one for each feature tag the files' build lines name, and one with -race, under
// CGO_ENABLED=1, for the race and !race files. Then, for each file none of those builds, one on
// the first pair of targetOrder and of go tool dist list's under which it builds with no feature
// tag or with one of the feature tags it names, under CGO_ENABLED=0. The base tags join the tags
// of each run that has a feature tag, and of the -race run; a run with no feature tag is made both
// with no tag, for the files a base tag's absence selects, and with the base tags alone, as CI's
// go test is. cgo is the census's own CGO_ENABLED.
func testRuns(files []testFile, t *targets, baseTags []string, cgo bool) []testRun {
	var features []string
	for _, f := range files {
		for _, tag := range f.tags {
			if !t.isTarget(tag) && tag != "race" {
				features = append(features, tag)
			}
		}
	}
	slices.Sort(features)
	features = slices.Compact(features)
	var runs []testRun
	add := func(added ...testRun) {
		for _, r := range added {
			if !slices.ContainsFunc(runs, func(run testRun) bool { return run.String() == r.String() }) {
				runs = append(runs, r)
			}
		}
	}
	tagged := func(goos, goarch, feature, cgo string) []testRun {
		if feature == "" {
			made := []testRun{{goos: goos, goarch: goarch, cgo: cgo}}
			if len(baseTags) > 0 {
				made = append(made, testRun{goos: goos, goarch: goarch, tags: slices.Clone(baseTags), cgo: cgo})
			}
			return made
		}
		tags := []string{feature}
		for _, tag := range baseTags {
			if tag != feature {
				tags = append(tags, tag)
			}
		}
		return []testRun{{goos: goos, goarch: goarch, tags: tags, cgo: cgo}}
	}
	add(tagged(firstTestRun.goos, firstTestRun.goarch, "", "")...)
	for _, feature := range features {
		add(tagged(firstTestRun.goos, firstTestRun.goarch, feature, "")...)
	}
	add(testRun{goos: firstTestRun.goos, goarch: firstTestRun.goarch, tags: slices.Clone(baseTags), race: true, cgo: "1"})
	onLinux := slices.Clone(runs)
	pairs := slices.Clone(targetOrder)
	for _, pair := range t.pairs {
		if !slices.Contains(pairs, pair) && pair != firstTestRun.goos+"/"+firstTestRun.goarch {
			pairs = append(pairs, pair)
		}
	}
	for _, f := range files {
		if slices.ContainsFunc(onLinux, func(r testRun) bool { return r.builds(f.dir, f.name, cgo) }) {
			continue
		}
		candidates := []string{""}
		for _, tag := range f.tags {
			if slices.Contains(features, tag) {
				candidates = append(candidates, tag)
			}
		}
	found:
		for _, pair := range pairs {
			goos, goarch, _ := strings.Cut(pair, "/")
			for _, feature := range candidates {
				made := tagged(goos, goarch, feature, "0")
				if slices.ContainsFunc(made, func(r testRun) bool { return r.builds(f.dir, f.name, false) }) {
					add(made...)
					break found
				}
			}
		}
	}
	return runs
}

// testInventory reads the module's test files under each of testRuns' builds, one run after
// another, each run's listing its own and dropped before the next, and writes its lines as it
// goes: the union of the runs' TEST lines, each once; `READ <file> <run>` for each test file a run
// reads, when the first run reads it; and at the end, for each test file the walk finds that no
// run reads, `UNREAD <file> <build line>`, with each error a run that builds the file met on its
// package. A run decides only for the test files of the packages it builds: another package's
// error in it reads or leaves unread no file of the rest. It keeps, across the runs, only the text
// of each TEST line written, which keeps each written once, and each file's first run and errors.
func (c *census) testInventory(baseTags []string, requests map[string]string, stdout, stderr io.Writer) {
	files, err := testFilesOf(c.dir)
	if err != nil {
		c.unknownf("find the test files of %s: %v", c.dir, err)
		return
	}
	t, err := distList()
	if err != nil {
		c.unknownf("go tool dist list: %v", err)
		return
	}
	cgoEnabled := exec.Command("go", "env", "CGO_ENABLED")
	cgoEnabled.Dir = c.root
	cgo, err := cgoEnabled.Output()
	if err != nil {
		c.unknownf("go env CGO_ENABLED: %v", err)
		return
	}
	defaultCgo := strings.TrimSpace(string(cgo)) == "1"
	runs := testRuns(files, t, baseTags, defaultCgo)

	printed := map[string]bool{}
	readBy := map[string]string{}
	failures := map[string][]string{}
	for i, r := range runs {
		listing := c
		if i > 0 {
			listing = &census{root: c.root, module: c.module, dir: c.dir, fset: token.NewFileSet(), goarch: r.goarch, seen: map[string]bool{}}
			listing.list(r.listArgs(), r.environ())
		}
		read, failed := map[string]bool{}, map[string]bool{}
		listing.readTests(requests, func(tests []string, sites []site) {
			var fresh []site
			for _, s := range sites {
				if !printed[s.text] {
					printed[s.text] = true
					fresh = append(fresh, s)
				}
			}
			writeSites(stdout, fresh)
			for _, file := range tests {
				read[file] = true
				if readBy[file] == "" {
					readBy[file] = r.String()
					_, _ = fmt.Fprintf(stdout, "READ %s %s\n", file, r.String())
				}
			}
		}, func(file string, err error) {
			failed[file] = true
			failures[file] = append(failures[file], r.String()+": "+oneLine(err.Error()))
		})
		for _, f := range files {
			if !read[f.file] && !failed[f.file] && r.builds(f.dir, f.name, defaultCgo) {
				why := "go list built no test package of it"
				if i > 0 && len(listing.unknown) > 0 {
					why = strings.Join(listing.unknown, "; ")
				}
				failures[f.file] = append(failures[f.file], r.String()+": "+why)
			}
		}
		if i == 0 {
			// The first run's listing is the census's own, whose test variants no later run reads.
			c.variants = nil
		}
	}

	unread := 0
	for _, f := range files {
		if readBy[f.file] != "" {
			continue
		}
		unread++
		line := fmt.Sprintf("UNREAD %s %s", f.file, cmp.Or(f.line, "(no build line)"))
		if why := failures[f.file]; len(why) > 0 {
			line += " (" + strings.Join(why, "; ") + ")"
		}
		_, _ = fmt.Fprintln(stdout, line)
	}
	names := make([]string, len(runs))
	for i, r := range runs {
		names[i] = r.String()
	}
	_, _ = fmt.Fprintf(stderr, "census: %d test runs (%s) read %d of %d test files, %d unread\n", len(runs), strings.Join(names, "; "), len(files)-unread, len(files), unread)
}

// readTests type-checks the test variant and the external test package of every package of c's
// listing, one test binary's world at a time: each package's world, its importer's cache and its
// file set serve its two variants alone, and nothing of them is kept once their lines are out.
// read is called with the test files of each variant that type-checks clean and the TEST lines
// of their calls; failed with each test file of a variant that go list or the type check finds an
// error in, and the error.
func (c *census) readTests(requests map[string]string, read func(tests []string, sites []site), failed func(file string, err error)) {
	isTest := func(file string) bool { return strings.HasSuffix(file, "_test.go") }
	for _, p := range c.packages {
		var own, external *listedPackage
		overlay := map[string]string{}
		for _, v := range c.variants[p.ImportPath] {
			overlay[withoutVariant(v.ImportPath)] = v.Export
			switch withoutVariant(v.ImportPath) {
			case p.ImportPath:
				own = v
			case p.ImportPath + "_test":
				external = v
			}
		}
		var world *world
		for _, v := range []*listedPackage{own, external} {
			if v == nil {
				continue
			}
			var tests []string
			for _, name := range v.GoFiles {
				if isTest(name) {
					tests = append(tests, c.relative(filepath.Join(v.Dir, name)))
				}
			}
			if len(tests) == 0 {
				continue
			}
			err := variantError(v)
			var result *checked
			if err == nil {
				if world == nil {
					world = c.newWorld(token.NewFileSet(), overlay)
				}
				files := v.GoFiles
				if v == own {
					files = nonTestFiles(v)
				}
				result, err = c.check(world.fset, v, withoutVariant(v.ImportPath), files, world.importer(v.ImportMap, nil))
			}
			if err != nil {
				for _, file := range tests {
					failed(file, fmt.Errorf("%s: %w", v.ImportPath, err))
				}
				continue
			}
			read(tests, c.natsSites(result, requests, "TEST ", isTest))
		}
	}
}

// variantError is the first error go list reports for v or for one of its dependencies, with how
// many more there are; nil for none.
func variantError(v *listedPackage) error {
	var errs []string
	if v.Error != nil {
		errs = append(errs, v.Error.Err)
	}
	for _, e := range v.DepsErrors {
		errs = append(errs, e.Err)
	}
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errors.New(errs[0])
	}
	return fmt.Errorf("%s (and %d more errors)", errs[0], len(errs)-1)
}

// relative is file, an absolute path, relative to the module's directory, with slashes.
func (c *census) relative(file string) string {
	if relative, err := filepath.Rel(c.dir, file); err == nil && filepath.IsLocal(relative) {
		file = relative
	}
	return filepath.ToSlash(file)
}

// helperCalls are the CALL and LEFT lines of checked's calls of the request helpers, each a call
// or a value of one, but for those in a helper's or a wrapper's own body: a call of a place in a
// function leftAlone names is printed LEFT with its reason. When kept, it also gives the REQ calls
// of a method of legacyContext, whose lines wait for the wrappers' declared methods. Each use of a
// function names it by an identifier, so the identifiers are the calls.
func (c *census) helperCalls(checked *checked, requests map[string]string, kept bool) ([]site, []legacyCall) {
	var sites []site
	var legacy []legacyCall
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
				name, ok := node.(*ast.Ident)
				if !ok {
					return true
				}
				callee, ok := checked.info.Uses[name].(*types.Func)
				if !ok {
					return true
				}
				h := helperOf(callee)
				label, isLegacy := c.legacyRequest(callee, requests)
				if h == nil && !(kept && isLegacy) {
					return true
				}
				file, line := c.position(checked.fset, name.Pos())
				reason, left := leftAloneReason(path.Dir(file), function)
				if h != nil {
					text := fmt.Sprintf("CALL %s:%d %s %s", file, line, function, h.label)
					if h.place && left {
						text = fmt.Sprintf("LEFT %s:%d %s %s", file, line, function, reason)
					}
					sites = append(sites, site{file: file, line: line, text: text})
					return true
				}
				call := legacyCall{site: site{file: file, line: line}, function: function, method: callee.Name(), callee: label}
				if left {
					call.text = fmt.Sprintf("LEFT %s:%d %s %s", file, line, function, reason)
				}
				legacy = append(legacy, call)
				return true
			})
		}
	}
	return sites, legacy
}

// legacyCall is a REQ call of a method of legacyContext in a package the census keeps. Its text
// is its LEFT line when leftAlone names its function; else it waits for wrapperLines.
type legacyCall struct {
	site
	function, method, callee string
}

// wrapperLines are calls' lines: a call of a method that one of wrapperTypes declares, in wrapped,
// is a call of the wrappers; a call of any other method reaches the method that the wrapper's
// embedded nats.go context promotes, which no watch ends at the drop, and prints UNWATCHED.
func wrapperLines(calls []legacyCall, wrapped map[string]bool) []site {
	sites := make([]site, 0, len(calls))
	for _, call := range calls {
		switch {
		case call.text != "":
		case wrapped[call.method]:
			call.text = fmt.Sprintf("CALL %s:%d %s %s", call.file, call.line, call.function, wrappersLabel)
		default:
			call.text = fmt.Sprintf("UNWATCHED %s:%d %s %s", call.file, call.line, call.function, call.callee)
		}
		sites = append(sites, call.site)
	}
	return sites
}

// legacyRequest is fn's REQ name when fn, a call's callee, is a method of legacyContext, or of an
// interface it embeds, that is in the REQ set.
func (c *census) legacyRequest(fn *types.Func, requests map[string]string) (string, bool) {
	fn = fn.Origin()
	if fn.Pkg() == nil || fn.Pkg().Path() != natsModule {
		return "", false
	}
	recv, _ := receiverOf(fn)
	label, isRequest := requests[funcKey(fn)]
	return label, isRequest && c.legacy[recv]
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
// foundWrappers each of wrapperTypes, by its package and name, and adds to wrapped the name of
// each method a wrapper declares itself, not one its embedded context promotes.
func (c *census) declaredHelpers(path string, pkg *types.Package, found map[*helper]bool, foundWrappers, wrapped map[string]bool) {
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
		typeName, ok := pkg.Scope().Lookup(w.recv).(*types.TypeName)
		if !ok || w.pkg != path {
			continue
		}
		foundWrappers[w.pkg+"."+w.recv] = true
		if named, ok := typeName.Type().(*types.Named); ok {
			for i := range named.NumMethods() {
				wrapped[named.Method(i).Name()] = true
			}
		}
	}
}

// helperOf is the request helper fn is, or stands for (helper.stands), or nil.
func helperOf(fn *types.Func) *helper {
	fn = fn.Origin()
	if fn.Pkg() == nil {
		return nil
	}
	recv, _ := receiverOf(fn)
	key := keyOf(fn.Pkg().Path(), recv, fn.Name())
	for i := range requestHelpers {
		if h := &requestHelpers[i]; h.pkg == fn.Pkg().Path() && h.recv == recv && h.name == fn.Name() || h.stands == key {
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

// position is pos's file, relative to the module's directory, and line, in fset, as the file
// reads before any //line directive.
func (c *census) position(fset *token.FileSet, pos token.Pos) (string, int) {
	position := fset.PositionFor(pos, false)
	return c.relative(position.Filename), position.Line
}

// writeSites writes sites sorted by file, then line, then text.
func writeSites(w io.Writer, sites []site) {
	slices.SortFunc(sites, func(a, b site) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.text, b.text))
	})
	for _, s := range sites {
		_, _ = fmt.Fprintln(w, s.text)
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

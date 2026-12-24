// Command census lists each call that a Go module's code makes of a function or a method of
// nats.go (module github.com/nats-io/nats.go), so that the module's NATS requests can be judged
// from its lines. It reads only the standard library, and the compiler's export data that go list
// writes, so it adds no module to the one it lives in.
//
//	census [-callers | -requests] [-left-out] [-tests [-base-tags <list>]] <absolute module root>
//	census -jsapi [-exceptions <file>] <absolute module root> [package patterns]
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
// error of a package it type-checks; then it exits 2. It exits 2 on a usage error too, 1 when
// -callers prints an UNWATCHED line or -jsapi a MISSING or a STRAY line, and 0 otherwise. On Linux
// it ends by writing `census: peak RSS <n> MiB` to its standard error (rssWatch): its own
// process's peak, not that of the go commands it starts.
//
// The flags:
//
//   - -left-out also type-checks the non-test files of the packages it leaves out, and prints
//     their lines with LEFTOUT as an extra first field (LEFTOUT REQ …, LEFTOUT LOCAL …, LEFTOUT
//     VALUE …), so that no reader takes them for the lines of a package it keeps.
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
//     package-level initializer. An UNWATCHED line is a request whose wait no watch ends at the
//     drop, so -callers exits 1 when it prints one. callers.json, beside this file, gives each
//     caller its recovery, keyed by its package directory, function and helper, for a reader to
//     hold against the CALL lines; the census does not read it.
//   - -jsapi prints only the sites that handle a JetStream API answer, and the calls of the API
//     error line helpers, in the non-test files of the packages of the module that its programs
//     build (programs): for github.com/sjawhar/envoy the packages ./cmd/listener, ./cmd/dispatch
//     and ./cmd/intake-receiver depend on, for github.com/sjawhar/legion/daemon those
//     ./cmd/legion depends on; it reads no other module. It runs `go list -e -deps -export -json`
//     over those programs and type-checks every package of the module among them from source,
//     each over the sources of those it imports. Package patterns after the root, which go list
//     matches, narrow the packages it prints lines for, not those it reads. A site is a call of a
//     function or a method, or one taken as a value, outside a request helper's or a wrapper's own
//     body (as -callers reads them), of a method of nats.go in the JS set, of a request helper, a
//     wrapper's method called by its name or a method of an interface of the module that makes an
//     API request, or of a request handed a JetStream API subject. The JS set grows as the REQ set
//     does, from the two methods every JetStream API request of nats.go is sent through and the
//     Stop of each of its two key-value watchers, which deletes the consumer nats.go made for the
//     watch through a subscription's Unsubscribe (jsapiSeeds), less the pulls and that Unsubscribe
//     (jsapiLeftOut); a publish waits on no API request, and is in neither. A function or a
//     method of the module reaches a request when its body calls and waits on a member of the REQ
//     set or a function of the module that reaches one, or takes as a value such a method of
//     nats.go, request helper, wrapper's method or method of an interface of the module; a call
//     the exceptions name reaches none, and neither does a value of another function, which is
//     handed over to be called later. A method of an interface of the module reaches one when a
//     type of the module or of nats.go implements the interface with a method that reaches one,
//     the interface named by a declaration or not (a struct field's). A request is a member of the
//     REQ set, or a
//     function or a method of an interface of the module that reaches one; it is handed a
//     JetStream API subject when an argument, or the Subject of a nats.Msg that its literal or
//     nats.NewMsg builds, starts with $JS.API. as far as its function's source shows it: through
//     constants, concatenations, fmt.Sprintf's format, the values that each assignment in the
//     function gives a variable it declares (the first value of a call that answers more than one
//     among them), and the functions of the module whose every return is such a subject, but a
//     return with an error other than the nil literal, which answers "". A request helper's or a
//     wrapper method's body, or an implementation of a method of an interface, makes an API
//     request when it reaches, in the same way, a member of the JS set or a request handed a
//     JetStream API subject, through the bodies of helpers and wrappers and the implementations
//     of interfaces alone: any other function of the module holds the sites of the requests it
//     makes and writes their lines, so a site of its caller would be a second line for one answer.
//     Each site prints
//     `SITE <file>:<line> <function> <callee>`, <file>, <line> and <callee> as REQ lines print
//     them and <function> as -callers prints it: Recv.Method for a method, the base type of its
//     receiver without pointer or type parameters, the function's name for a function, init for a
//     package-level initializer, a function literal being its enclosing function's. A line helper
//     call is a call of APIError or APIErrorCode of github.com/sjawhar/envoy/eventline, whose
//     first argument names its caller; a site's function writes its line when it makes a line
//     helper call whose caller is a constant spelled as <function>. The census reads no family
//     from a line helper call, so one such call passes every site of its function, whatever
//     family each site's request is of: a function with sites of two families passes on the line
//     of one, and a reader holds each of its sites to its own line. A site whose function writes
//     none prints `EXCEPTED <file>:<line> <function> <callee> <reason>` when
//     jsapi-exceptions.txt, which the census embeds, or the file -exceptions names, holds the line
//     `<import path> <function> <callee> <reason>` for its package, function and callee, and
//     `MISSING <file>:<line> <function> <callee>` otherwise. A line helper call in a request
//     helper's or a wrapper's own body, a function literal of it included, whose caller is a
//     constant spelled as that body's function, prints `INNER <file>:<line> <function> <helper>
//     <caller>`: such a body handles an answer itself, which no call of it hands its caller, and
//     the line changes no exit code. A line helper call in another function, whose caller is a
//     constant spelled as that function, where the function has no site and hands a request a
//     subject the census cannot read (one whose start, as far as its source shows it, can still be
//     $JS.API. and is not all of it, such as a parameter or a prefix its caller gives), prints
//     `UNTRACED <file>:<line> <function> <helper> <caller>`: its request can be a JetStream API
//     request no SITE line names, and the line changes no exit code either. Any other line helper
//     call whose caller is no function of a site in its own function prints `STRAY <file>:<line>
//     <function> <helper> <caller>`. In each, <helper> is eventline.APIError or
//     eventline.APIErrorCode and <caller> the constant quoted, or nonconstant for an argument that
//     is no constant. The SITE lines come first, then the EXCEPTED, the INNER, the UNTRACED, the
//     MISSING and the STRAY lines, each sorted by file, then line.
package main

import (
	"bufio"
	"cmp"
	"flag"
	"fmt"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// options are the flags of one run.
type options struct {
	callers, requests, leftOut, tests, jsapi bool
	// baseTags are the module's base tags (-base-tags), which each -tests run but one joins.
	baseTags []string
	// exceptions is the file -jsapi reads its exceptions from (-exceptions), "" for
	// jsapi-exceptions.txt, and patterns are the package patterns that narrow its lines.
	exceptions string
	patterns   []string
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
	flags.BoolVar(&o.jsapi, "jsapi", false, "print only the JetStream API sites of the packages the module's programs build, and the API error line helper calls that name none")
	flags.StringVar(&o.exceptions, "exceptions", "", "with -jsapi: read the exceptions from this file in place of jsapi-exceptions.txt")
	baseTags := flags.String("base-tags", "", "with -tests: the module's base tags, comma-separated, which its CI joins to every go test")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: census [-callers | -requests] [-left-out] [-tests [-base-tags <list>]] <absolute module root>")
		_, _ = fmt.Fprintln(stderr, "       census -jsapi [-exceptions <file>] <absolute module root> [package patterns]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() == 0 || flags.NArg() > 1 && !o.jsapi {
		flags.Usage()
		return 2
	}
	lists := 0
	for _, list := range []bool{o.callers, o.requests, o.jsapi} {
		if list {
			lists++
		}
	}
	if lists > 1 || lists == 1 && (o.leftOut || o.tests) {
		_, _ = fmt.Fprintln(stderr, "census: -callers, -requests and -jsapi each print a list of their own, and take no other flag")
		flags.Usage()
		return 2
	}
	if o.exceptions != "" && !o.jsapi {
		_, _ = fmt.Fprintln(stderr, "census: -exceptions gives the exceptions of -jsapi, and takes -jsapi")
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
	o.patterns = flags.Args()[1:]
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
	// dependencies keeps among packages those go list names only as dependencies of what it
	// lists: -jsapi lists the programs, and reads each package of the module they build.
	dependencies bool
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
	switch {
	case o.tests:
		c.goarch = firstTestRun.goarch
		c.load(firstTestRun.listArgs(), firstTestRun.environ())
	case o.jsapi:
		c.loadPrograms()
	default:
		c.load([]string{"list", "-e", "-deps", "-export", "-json=" + listFields, "./..."}, nil)
	}
	if len(c.packages) == 0 {
		c.unknownf("loaded no packages")
		return c.finish(stdout)
	}
	for _, p := range c.packages {
		c.listErrors(p)
	}
	code := 0
	switch {
	case o.callers:
		if unwatched := c.callers(stdout, stderr); unwatched > 0 {
			code = 1
		}
	case o.requests:
		names := slices.Sorted(maps.Values(c.requestSet()))
		for _, name := range names {
			_, _ = fmt.Fprintln(stdout, name)
		}
		_, _ = fmt.Fprintf(stderr, "census: %d functions and methods of %s in the REQ set\n", len(names), natsModule)
	case o.jsapi:
		code = c.jsapi(o, stdout, stderr)
	default:
		c.sites(o, stdout, stderr)
	}
	// An UNKNOWN line says the census could not read all it lists, so its 2 outranks the 1 of an
	// UNWATCHED, a MISSING or a STRAY line.
	return max(c.finish(stdout), code)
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

// relative is file, an absolute path, relative to the module's directory, with slashes.
func (c *census) relative(file string) string {
	if relative, err := filepath.Rel(c.dir, file); err == nil && filepath.IsLocal(relative) {
		file = relative
	}
	return filepath.ToSlash(file)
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

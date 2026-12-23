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

type options struct {
	callers, requests, leftOut, tests, jsapi bool
	baseTags                                 []string
	// exceptions is the file -jsapi reads its exceptions from (-exceptions), "" for
	// jsapi-exceptions.txt, and patterns are the package patterns that narrow its lines.
	exceptions string
	patterns   []string
}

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

type census struct {
	root        string
	module, dir string
	fset        *token.FileSet
	goarch      string
	exports     map[string]string
	packages    []*listedPackage
	nats        []*listedPackage
	// dependencies keeps among packages those go list names only as dependencies of what it
	// lists: -jsapi lists the programs, and reads each package of the module they build.
	dependencies bool
	variants     map[string][]*listedPackage
	legacy       map[string]bool
	unknown      []string
	seen         map[string]bool
}

type site struct {
	file string
	line int
	text string
}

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
	return max(c.finish(stdout), code)
}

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
		c.fset = token.NewFileSet()
		c.testInventory(o.baseTags, requests, stdout, stderr)
	}
}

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

func (c *census) relative(file string) string {
	if relative, err := filepath.Rel(c.dir, file); err == nil && filepath.IsLocal(relative) {
		file = relative
	}
	return filepath.ToSlash(file)
}

func (c *census) position(fset *token.FileSet, pos token.Pos) (string, int) {
	position := fset.PositionFor(pos, false)
	return c.relative(position.Filename), position.Line
}

func writeSites(w io.Writer, sites []site) {
	slices.SortFunc(sites, func(a, b site) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.text, b.text))
	})
	for _, s := range sites {
		_, _ = fmt.Fprintln(w, s.text)
	}
}

func oneLine(s string) string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "; ")
}

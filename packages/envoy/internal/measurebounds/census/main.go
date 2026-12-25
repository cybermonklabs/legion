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
	os.Exit(run(os.Args[1:], programModules, os.Stdout, os.Stderr))
}

type options struct {
	callers, requests, leftOut, tests, jsapi, programs bool
	baseTags                                           []string
	exceptions, overlay                                string
	patterns                                           []string
	modules                                            []programModule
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

func run(args []string, modules []programModule, stdout, stderr io.Writer) int {
	diagnostics := &diagnosticWriter{w: stderr}
	stderr = diagnostics
	o := options{modules: modules}
	dirs := make([]string, len(modules))
	for i, m := range modules {
		dirs[i] = m.dir
	}
	flags := flag.NewFlagSet("census", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.BoolVar(&o.callers, "callers", false, "print only the CALL lines: each call of a request helper in a non-test file of any package of the module")
	flags.BoolVar(&o.requests, "requests", false, "print only the REQ set: each function or method of nats.go the census classes REQ")
	flags.BoolVar(&o.leftOut, "left-out", false, "also type-check the non-test files of the packages left out, and print their lines after LEFTOUT")
	flags.BoolVar(&o.tests, "tests", false, "also type-check the _test.go files of every package under each build of them, and print their lines after TEST")
	flags.BoolVar(&o.jsapi, "jsapi", false, "print only the JetStream API sites of the packages the module's programs build, and the API error line helper calls that name none")
	flags.BoolVar(&o.programs, "programs", false, "run -jsapi over the module in each of "+strings.Join(dirs, " and ")+" of the repository, print only their MISSING, STRAY and UNKNOWN lines, each after its module's directory, and exit non-zero on any")
	flags.StringVar(&o.exceptions, "exceptions", "", "with -jsapi: read the exceptions from this file in place of jsapi-exceptions.txt")
	flags.StringVar(&o.overlay, "overlay", "", "with -jsapi or -programs: hand go list this overlay file, and type-check each file it replaces from its replacement")
	baseTags := flags.String("base-tags", "", "with -tests: the module's base tags, comma-separated, which its CI joins to every go test")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: census [-callers | -requests] [-left-out] [-tests [-base-tags <list>]] <absolute module root>")
		_, _ = fmt.Fprintln(stderr, "       census -jsapi [-exceptions <file>] [-overlay <file>] <absolute module root> [package patterns]")
		_, _ = fmt.Fprintln(stderr, "       census -programs [-overlay <file>] <absolute repository root>")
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
	for _, list := range []bool{o.callers, o.requests, o.jsapi, o.programs} {
		if list {
			lists++
		}
	}
	if lists > 1 || lists == 1 && (o.leftOut || o.tests) {
		_, _ = fmt.Fprintln(stderr, "census: -callers, -requests, -jsapi and -programs each print a list of their own, and take no other flag")
		flags.Usage()
		return 2
	}
	if o.exceptions != "" && !o.jsapi {
		_, _ = fmt.Fprintln(stderr, "census: -exceptions gives the exceptions of -jsapi, and takes -jsapi")
		flags.Usage()
		return 2
	}
	if o.overlay != "" && !o.jsapi && !o.programs {
		_, _ = fmt.Fprintln(stderr, "census: -overlay gives the files of -jsapi, and takes -jsapi or -programs")
		flags.Usage()
		return 2
	}
	if o.overlay != "" {
		overlay, err := filepath.Abs(o.overlay)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "census: %v\n", err)
			return 2
		}
		o.overlay = overlay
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
	root = filepath.Clean(root)
	var code int
	if o.programs {
		code = o.eachProgram(root, stdout, stderr)
	} else {
		code = o.census(root, stdout, stderr)
	}
	if diagnostics.err != nil {
		return 2
	}
	return code
}

func (o options) census(root string, stdout, stderr io.Writer) int {
	c := o.newCensus(root)
	out := bufio.NewWriter(stdout)
	rss := watchRSS()
	code := c.report(o, out, stderr)
	err := out.Flush()
	writePeakRSS(stderr, rss)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "census: %v\n", err)
		return 2
	}
	return code
}

func (o options) eachProgram(root string, stdout, stderr io.Writer) int {
	out := bufio.NewWriter(stdout)
	code := 0
	for _, m := range o.modules {
		c := o.newCensus(filepath.Join(root, m.dir))
		rss := watchRSS()
		c.loadPrograms(o.modules)
		var lines jsapiLines
		if c.loaded() {
			lines = c.jsapi(o, stderr)
		}
		writePeakRSS(stderr, rss)
		for _, group := range [][]site{lines.missing, lines.stray} {
			sortSites(group)
			for _, s := range group {
				_, _ = fmt.Fprintf(out, "%s: %s\n", m.dir, s.text)
			}
		}
		for _, line := range c.unknown {
			_, _ = fmt.Fprintf(out, "%s: UNKNOWN: %s\n", m.dir, line)
		}
		code = max(code, lines.code())
		if len(c.unknown) > 0 {
			code = 2
		}
	}
	if err := out.Flush(); err != nil {
		_, _ = fmt.Fprintf(stderr, "census: %v\n", err)
		return 2
	}
	return code
}

func (o options) newCensus(root string) *census {
	return &census{root: root, fset: token.NewFileSet(), seen: map[string]bool{}, overlayFile: o.overlay}
}

func writePeakRSS(w io.Writer, rss *rssWatch) {
	if mib, ok := rss.peak(); ok {
		_, _ = fmt.Fprintf(w, "census: peak RSS %d MiB\n", mib)
	}
}

type census struct {
	root         string
	module, dir  string
	programs     []string
	fset         *token.FileSet
	goarch       string
	exports      map[string]string
	packages     []*listedPackage
	nats         []*listedPackage
	dependencies bool
	variants     map[string][]*listedPackage
	legacy       map[string]bool
	overlayFile  string
	replaced     map[string]string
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
		c.loadPrograms(o.modules)
	default:
		c.load([]string{"list", "-e", "-deps", "-export", "-json=" + listFields, "./..."}, nil)
	}
	if !c.loaded() {
		return c.finish(stdout)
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
		lines := c.jsapi(o, stderr)
		lines.write(stdout)
		code = lines.code()
	default:
		c.sites(o, stdout, stderr)
	}
	return max(c.finish(stdout), code)
}

func (c *census) loaded() bool {
	if len(c.packages) == 0 {
		c.unknownf("loaded no packages")
		return false
	}
	for _, p := range c.packages {
		c.listErrors(p)
	}
	return true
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
	sortSites(sites)
	for _, s := range sites {
		_, _ = fmt.Fprintln(w, s.text)
	}
}

func sortSites(sites []site) {
	slices.SortFunc(sites, func(a, b site) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.text, b.text))
	})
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

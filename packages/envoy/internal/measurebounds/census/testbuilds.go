package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"go/build"
	"go/build/constraint"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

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

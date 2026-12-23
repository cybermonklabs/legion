// Package textreaders holds the rule that the Go code of packages/envoy reads the Dispatch server's
// lines through the shared readers, never by a raw pattern of slog's text form, the form the server
// writes. The shared readers (dispatchlog, and internal/logtest over it) take each form the server
// and its writers write, so code that reads through them reads whatever form a build writes, and a
// raw pattern reads one form alone.
//
// The rule reads each Go file, test and non-test (loadtest and cmd/dispatch-freeze-test among
// them), of every package of the module but the shared readers' packages (dispatchlog,
// internal/logtest) and this one, whose census holds the reads it admits: the files the pass
// compiles, and of those its build tags leave out (pass.IgnoredFiles) each that no linux tag set of
// go_build_tags.py compiles on the architecture the vet runs on, as its //go:build line and its
// name's GOOS and GOARCH alone decide (a race, odatrace, ignore, !linux, darwin or windows file, one
// of another architecture, or one whose go1.N tag the vet's toolchain does not set), read by its
// syntax alone; one that a set compiles is judged in that set. A package none of whose files a set
// compiles has no pass, in go vet or in nogo, so the pass of this package reads its files by their
// syntax, from the module's directory: go vet runs in the module's tree, code_rules_vet's and a
// build Job's, while nogo's action holds this package's own files alone, so there it finds none.
//
// It judges each string value a file holds as one value: a literal, a constant expression (a + of
// literals and constants, whose value the type checker folds; in a file no set compiles, which it
// does not check, a + of literals), strconv.Quote of a constant string, and a call of fmt.Sprintf
// or fmt.Errorf whose format is constant, with each constant argument written into its verb (the
// argument a verb's index names, as in %[1]q, where it names one). A named constant alone is
// judged where it is declared.
//
// A raw read is a value that holds msg= (not as a member of something else, so jsonPayload.msg= is
// none, though a pattern's \b, \B or \A before it is a boundary), any run of quotes, backslashes,
// question marks and dots, and one of the server's messages: each line of messages.txt, a message or
// the start a family of them shares, with its writers. So msg="dispatch, msg=dispatch and
// msg=\"dispatch are raw reads, and a pattern's escapes are read too. A value that reads the access
// line by its text attributes is one too: route= or path= with a value of one of the server's own
// routes, route= with one of the router's own route values, or method= or status= on a line that
// names the access line's message (accessRoot, accessRoute, accessAttribute say which and why). A
// bare level=WARN is none, since the daemon's own lines hold it too. A Cloud Logging filter on
// textPayload that holds such a read is such a value, and so is such a read beside a read of the
// Cloud form: a reader of both forms is a census entry.
//
// It passes over three kinds of value, which are no raw read:
//   - a captured line inside a _test.go file: a string that starts with a whole time= stamp (a date
//     and a time to the second), at the start of a line of the value, after the quote that opens a
//     string within it or after a string's escaped newline, and runs to that string's end or the
//     line's, holding none of a regular expression's own syntax after its stamp: a line the test
//     feeds a reader rather than a read; in the format of fmt.Sprintf or fmt.Errorf the stamp may
//     be a verb, since that call writes the line and a constant stamp is already written into it,
//     while a bare literal's verb is filled by whatever the code passes, a pattern among them. In
//     a non-test file such a line is a read, as in scripts/text-readers.ts;
//   - a shell's declaration of a route or a path (readonly, local, export or declare before the
//     key), which names no line;
//   - a read TextReaders admits, each by its file and text, with its class, its evidence and its
//     count: the number of raw reads of the file that hold the text. A read beyond the count is
//     reported as one no entry admits.
//
// A fixture file (testdata/, a captured .stderr file) is no Go file of a package, and the rule reads
// none. The scripts (one without an extension that starts with #! among them), the documents, the
// JSON and YAML files, the tests in other languages, the daemon's Go files and packages/envoy/infra,
// a Go module of its own that this module's vet does not reach, are held to the same rule by
// scripts/text-readers.test.ts, which reads messages.txt and keys the access line as this rule does;
// each case of testdata/cases.txt is judged by both, so the two cannot part.
//
// The rule fails on a raw read that no entry admits, and on nothing else. CI runs it in nogo, on
// each package Bazel compiles, and in //packages/envoy:code_rules_vet. By hand it runs from
// packages/envoy over ./..., which holds this package, once for each flag that
// ../../.github/scripts/go_build_tags.py prints, with one empty GOCACHE across them, since a vet
// result's cache key holds only the files the build compiles (internal/lint/livecommits says so
// too):
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && rc=0 && for flag in $(python3 ../../.github/scripts/go_build_tags.py . linux "$(go env GOARCH)"); do GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" -textreaders "$flag" ./... || rc=1; done; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
//
// (-textreaders runs this analyzer alone.) A census line that says nothing (an entry that admits
// fewer reads than its count, or none, and a writer of messages.txt that holds no text of its
// message) fails nothing, so a change that deletes a read or a line its writer logs, or the file
// that holds it, fails no check because the census still names it. The stale mode reports each
// such line, and fails on one; whoever merges main runs it, as two commands: the bun test's, from
// the repository root,
//
//	bazel test //scripts:bun_test_text_readers --test_env=TEXT_READERS_STALE=1
//
// and this analyzer's flag stale, from packages/envoy in a build Job (not a Bazel target), the loop
// above with the flag:
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && rc=0 && for flag in $(python3 ../../.github/scripts/go_build_tags.py . linux "$(go env GOARCH)"); do GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" -textreaders -textreaders.stale "$flag" ./... || rc=1; done; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
//
// In that mode, an entry whose file the module lacks (os.Stat of its path under the module's
// directory) is reported by the pass of this package, at its census, and an entry whose reads the
// file does not hold, and a writer that holds no text of its message, by the pass that reads that
// file. A package has several passes, each a variant of it (its test variant, its external _test
// package, its build under another tag set), and a pass judges no entry of a file it does not
// read: a file a tag set leaves out is judged under the set that compiles it, one no set compiles
// in each pass that reads it by its syntax, and one of a package with no pass in this package's. A
// writer that is a directory is judged in the pass of the package in it, and one that holds no
// package of its own (internal/dispatch) by its being there alone.
package textreaders

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each raw read of the server's text form in a Go file of the module that
// TextReaders does not admit, and with its flag stale each census line that says nothing.
var Analyzer = newAnalyzer(TextReaders, Messages)

// newAnalyzer is the rule over readers, the census of the reads it admits, and messages, the
// server's messages: the module's own (TextReaders, Messages), or a test's.
func newAnalyzer(readers map[string]map[string]Entry, messages []Message) *analysis.Analyzer {
	analyzer := &analysis.Analyzer{
		Name: "textreaders",
		Doc:  "reports a string value of a Go file of the module, but the shared readers' packages, that reads the Dispatch server's text form raw - msg= and one of the server's messages (textreaders' messages.txt), or the access line's route=, path=, method= or status= - and is neither a captured line, nor a shell's declaration, nor among the reads textreaders.TextReaders admits; with -stale, also each entry of TextReaders that admits fewer reads than its count, and each writer of messages.txt that holds no text of its message",
	}
	stale := analyzer.Flags.Bool("stale", false, "also report each entry of textreaders.TextReaders that admits fewer reads than its count (judged in the pass that reads its file) or whose file the module lacks (judged in the pass of package textreaders), and each writer of messages.txt that holds no text of its message")
	rawRead := rawReadOf(messages)
	analyzer.Run = func(pass *analysis.Pass) (any, error) {
		return nil, rule{readers: readers, messages: messages, rawRead: rawRead, stale: *stale}.run(pass)
	}
	return analyzer
}

// censusPackage is this package's path within packages/envoy, whose pass judges whether each
// entry's file is in the module, and reads the packages no pass reads.
const censusPackage = "internal/lint/textreaders"

// Passed are the packages, by their paths within packages/envoy, whose files the rule does not
// read: the shared readers', which read every form, and this one, whose census names the reads.
var Passed = []string{"dispatchlog", "internal/logtest", censusPackage}

// rule is one run's rule: the census of the reads it admits, the server's messages and the pattern
// of a raw read of them, and whether it reports what says nothing.
type rule struct {
	readers  map[string]map[string]Entry
	messages []Message
	rawRead  *regexp.Regexp
	stale    bool
}

// textReaderRule is what a raw read is told: how the server's lines are read, and what the rule
// passes over.
const textReaderRule = "The server's lines are read through the shared readers, which take each form the server and its writers " +
	"write (logtest.ServerLines, logtest.ServerLinesEitherForm, dispatchlog). A test's captured line, which starts with a whole time= stamp " +
	"and holds no pattern, is no raw read; textreaders.TextReaders names, by its file and text, with its class, evidence and count, " +
	"each raw read that stays"

// heldFile is a file a pass reads, with its path within the module and the type checker's
// record of it, which a file the build leaves out has none of.
type heldFile struct {
	syntax *ast.File
	path   string
	info   *types.Info
}

func (r rule) run(pass *analysis.Pass) error {
	within, ok := strings.CutPrefix(strings.TrimSuffix(pass.Pkg.Path(), "_test"), report.ModulePath+"/")
	if !ok {
		return nil
	}
	if within == censusPackage {
		return r.runCensus(pass)
	}
	if slices.Contains(Passed, within) {
		return nil
	}
	var held []heldFile
	for _, file := range pass.Files {
		if site, ok := report.SiteOf(pass, file.Package); ok {
			held = append(held, heldFile{file, site.Path, pass.TypesInfo})
		}
	}
	// A file the build leaves out that a linux tag set compiles is judged in that set, with the type
	// checker; only one no set compiles is read here, by its syntax alone.
	reads := func(name string) bool { return strings.HasSuffix(name, ".go") }
	for file := range astread.IgnoredFiles(pass, parser.ParseComments|parser.SkipObjectResolution, "a Go file", reads) {
		site, ok := report.SiteOf(pass, file.Package)
		if ok && !builtBySomeSet(pass.Fset.PositionFor(file.Package, false).Filename, file, build.Default.GOARCH, build.Default.ReleaseTags) {
			held = append(held, heldFile{file, site.Path, nil})
		}
	}
	values := map[string][]string{}
	for _, file := range held {
		counts, fileValues := r.judge(pass, file)
		if r.stale {
			values[file.path] = fileValues
			reportStale(pass, file, r.readers[file.path], counts)
		}
	}
	if r.stale {
		reportSilentWriters(pass, r.messages, within, held, values)
	}
	return nil
}

// runCensus is the pass of this package's own files, which holds the census: in the stale mode it
// reports each entry whose file is gone, and it judges the files of each package no pass reads
// (passless). Its test variant reads the same directory, and does neither again.
func (r rule) runCensus(pass *analysis.Pass) error {
	if slices.ContainsFunc(pass.Files, func(file *ast.File) bool {
		return strings.HasSuffix(pass.Fset.PositionFor(file.Package, false).Filename, "_test.go")
	}) {
		return nil
	}
	root, err := moduleRoot(pass)
	if err != nil {
		return err
	}
	if r.stale {
		if err := reportGone(pass, root, r.readers); err != nil {
			return err
		}
	}
	files, err := passless(pass.Fset, root, build.Default.GOARCH, build.Default.ReleaseTags)
	if err != nil {
		return err
	}
	for _, file := range files {
		if slices.Contains(Passed, path.Dir(file.path)) {
			continue
		}
		counts, _ := r.judge(pass, file)
		if r.stale {
			reportStale(pass, file, r.readers[file.path], counts)
		}
	}
	return nil
}

// judge reports each raw read of file that no entry of its census admits, and returns how many of
// its raw reads hold each text of the census, and in the stale mode every string value it holds.
func (r rule) judge(pass *analysis.Pass, file heldFile) (counts map[string]int, values []string) {
	entries := r.readers[file.path]
	test := strings.HasSuffix(file.path, "_test.go")
	counts = map[string]int{}
	eachValue(file.info, file.syntax, func(node ast.Node, value string, formatted bool) {
		if r.stale {
			values = append(values, value)
		}
		if !readsRaw(r.rawRead, value, formatted, test) {
			return
		}
		admitted, spent := false, ""
		for _, text := range slices.Sorted(maps.Keys(entries)) {
			if !strings.Contains(value, text) {
				continue
			}
			counts[text]++
			if counts[text] <= entries[text].Reads {
				admitted = true
			} else if spent == "" {
				spent = text
			}
		}
		switch {
		case admitted:
		case spent != "":
			report.Reportf(pass, node.Pos(), "%s reads the server's text form raw (%q), a read beyond the %d its entry %q of textreaders.TextReaders counts. %s",
				file.path, excerpt(value), entries[spent].Reads, spent, textReaderRule)
		default:
			report.Reportf(pass, node.Pos(), "%s reads the server's text form raw (%q). %s", file.path, excerpt(value), textReaderRule)
		}
	})
	return counts, values
}

// excerpt is value cut to its first 160 runes, so a long line does not fill the report.
func excerpt(value string) string {
	if utf8.RuneCountInString(value) <= 160 {
		return value
	}
	return string([]rune(value)[:160]) + "..."
}

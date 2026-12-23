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
// compiles has no pass in go vet or nogo. The supplemental code-rule target
// //packages/envoy/internal/lint/textreaders/passless:passless_test reads those packages by syntax
// from a declared source tree containing the module's Go files and go.mod boundaries. It uses
// the same predicate, census and stale reports without compiling the packages or their imports.
//
// It judges each string value a file holds as one value: a literal, a constant expression (a + of
// literals and constants, whose value the type checker folds; in a file no set compiles, which it
// does not check, a + of literals), strconv.Quote of a constant string and fmt.Sprintf of a
// constant format and constant arguments, each wherever it stands in such an expression, and a
// call of fmt.Sprintf or fmt.Errorf whose format is constant, with each constant argument written
// into its verb (the argument a verb's index names, as in %[1]q, where it names one). Where every
// argument is constant, the value is what fmt writes, * widths and precisions among it; where one
// is not, a * width or precision, or an index before one, leaves the rest of the format as it
// stands. A named constant alone is judged where it is declared. The rule reads a pattern's text,
// not what the pattern matches, so a spelling of a read that the shared cases (testdata/cases.txt)
// do not hold may pass: the census of readers that the server's switch to the Cloud form takes is
// the backstop.
//
// A raw read is a key of the server's text form on a line of a value, judged by what comes before
// it and after it on that line: msg= with one of the server's messages (each line of messages.txt,
// a message or the start a family of them shares, with its writers) after any run of quotes,
// backslashes, question marks, dots, a group's opening and an alternation's members, so
// msg="dispatch, msg=dispatch, msg=\"dispatch and msg="(other|dispatch are raw reads; route= or
// path= with a value of one of the server's own routes, route= with one of the router's own route
// values, and beside the access line's message route= or path= whose value is itself a pattern;
// and method= or status= beside the access line's message, whatever follows but a shell's
// expansion or a format's verb (reads, in patterns.go, says which and why). A key stands beside
// the access line's message where the value's line names it, or another string constant of the
// statement that holds the value does, as in strings.Contains(line, "dispatch: request") &&
// strings.Contains(line, "status=500"). A key counts at a line's start, after a pattern's escape,
// after a quantifier of an escape or of a character no word holds, or after any character but one
// that makes it a member of another name or a query's parameter (jsonPayload.msg=, --method=,
// ?status=), and each key is judged apart, so two keys side by side are two reads. A bare
// level=WARN is none, since the daemon's own lines hold it too. A Cloud Logging filter on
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
//   - a key of the access line that a shell statement assigns outside a quoted pattern (a
//     declaring keyword at the line's start, or ;, && or | before it), which names no line;
//   - a read TextReaders admits, each by its file and text, with its class, its evidence and its
//     count: the number of places in the file where the text stands over the key (msg=, route=,
//     path=, method= or status=) of a raw read. Each raw read of a value is judged on its own: a
//     place over several keys of a value is counted once, and a read no place stands over, or
//     whose places are all beyond their count, is reported as one no entry admits.
//
// A fixture file (testdata/, a captured .stderr file) is no Go file of a package, and the rule reads
// none. The scripts (one without an extension that starts with #! among them), the documents, the
// JSON and YAML files, the tests in other languages, the daemon's Go files and packages/envoy/infra,
// a Go module of its own that this module's vet does not reach, are held to the same rule by
// scripts/text-readers.test.ts, which reads messages.txt and judges each key by the same words. The
// two differ in what stands beside a key: here the value's line and the other constants of its
// statement, there the file's line. Each case of testdata/cases.txt is judged by both, so the two
// cannot part.
//
// The rule fails on a raw read that no entry admits, and on nothing else. CI runs it in nogo on
// each package Bazel compiles; //packages/envoy:code_rules_vet checks those findings across the tag
// sets. The supplement covers packages that have no pass. Run the default checks from the
// repository root:
//
//	bazel test //scripts:bun_test_text_readers //packages/envoy:code_rules_vet //packages/envoy/internal/lint/textreaders/passless:passless_test
//
// By hand, the analyzer runs from packages/envoy once per tag set, with one empty GOCACHE across
// them, since a vet result's key holds only the files the build compiles. Run the supplement too:
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && rc=0 && for flag in $(python3 ../../.github/scripts/go_build_tags.py . linux "$(go env GOARCH)"); do GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" -textreaders "$flag" ./... || rc=1; done; rm -rf -- "$dir"; [ "$rc" -eq 0 ] && go test -count=1 ./internal/lint/textreaders/passless
//
// (-textreaders runs this analyzer alone.) A census line that says nothing (an entry that admits
// fewer reads than its count, or none, and a writer of messages.txt that holds no text of its
// message or that the module lacks) fails nothing, so a change that deletes a read or a line its
// writer logs, or the file that holds it, fails no check because the census still names it. The
// stale mode reports each such line, and fails on one; whoever merges main runs the stale checks.
// From the repository root, the Bun rule and the supplement take the same variable:
//
//	bazel test //scripts:bun_test_text_readers //packages/envoy/internal/lint/textreaders/passless:passless_test --test_env=TEXT_READERS_STALE=1
//
// Run the analyzer's stale mode from packages/envoy in a build Job, followed by the supplement
// (TEXT_READERS_STALE=1 also works with its direct go test):
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && rc=0 && for flag in $(python3 ../../.github/scripts/go_build_tags.py . linux "$(go env GOARCH)"); do GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" -textreaders -textreaders.stale "$flag" ./... || rc=1; done; rm -rf -- "$dir"; [ "$rc" -eq 0 ] && TEXT_READERS_STALE=1 go test -count=1 ./internal/lint/textreaders/passless
//
// In that mode, an entry whose file the module lacks, and a writer of messages.txt the module lacks
// (os.Stat of its path under the module's directory), are reported by each pass of this package
// (go vet makes one, its test variant, since its tests are internal), at its census, and an entry
// whose reads the file does not hold, and a writer that holds no text of its message, by the pass
// that reads that file. A package has several passes, each a variant of it (its test variant, its
// external _test package, its build under another tag set), and a pass judges no entry of a file
// it does not read: a file a tag set leaves out is judged under the set that compiles it, and one
// no set compiles in each pass that reads it by syntax. The supplement judges files of packages
// with no pass. A writer that is a directory is judged in that package's pass; one that holds no
// package of its own (internal/dispatch) only by its being there.
package textreaders

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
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
		Doc:  "reports a string value of a Go file of the module, but the shared readers' packages, that reads the Dispatch server's text form raw - msg= and one of the server's messages (textreaders' messages.txt), or the access line's route=, path=, method= or status= - and is neither a captured line, nor a shell's declaration, nor among the reads textreaders.TextReaders admits; with -stale, also each entry of TextReaders that admits fewer reads than its count, and each writer of messages.txt that holds no text of its message or that the module lacks",
	}
	stale := analyzer.Flags.Bool("stale", false, "also report each entry of textreaders.TextReaders that admits fewer reads than its count (judged in the pass that reads its file) or whose file the module lacks (judged in the pass of package textreaders), and each writer of messages.txt that holds no text of its message (judged in the pass that reads it) or that the module lacks (judged in the pass of package textreaders)")
	built := newRule(readers, messages, false)
	analyzer.Run = func(pass *analysis.Pass) (any, error) {
		// The flag holds its value only once go vet has parsed it, after the analyzer is built.
		r := built
		r.stale = *stale
		return nil, r.run(pass)
	}
	return analyzer
}

// censusPackage is this package's path within packages/envoy, whose stale pass checks entry paths.
const censusPackage = "internal/lint/textreaders"

// Passed are the packages, by their paths within packages/envoy, whose files the rule does not
// read: the shared readers', which read every form, and this one, whose census names the reads.
var Passed = []string{"dispatchlog", "internal/logtest", censusPackage}

// rule is one run's rule: the census of the reads it admits, the server's messages and the pattern
// of what follows msg= in a raw read of them, and whether it reports what says nothing.
type rule struct {
	readers  map[string]map[string]Entry
	messages []Message
	message  *regexp.Regexp
	stale    bool
}

// newRule is the rule over readers and messages, reporting what says nothing where stale holds.
func newRule(readers map[string]map[string]Entry, messages []Message, stale bool) rule {
	return rule{readers: readers, messages: messages, message: messageAfterKey(messages), stale: stale}
}

// reporter reports a diagnostic at pos whose message is the analyzer's name, ": " and the
// formatted text.
type reporter func(pos token.Pos, format string, args ...any)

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
	pkg := strings.TrimSuffix(pass.Pkg.Path(), "_test")
	if !report.InModule(pkg) {
		return nil
	}
	within := "."
	if rest, ok := strings.CutPrefix(pkg, report.ModulePath+"/"); ok {
		within = rest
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
	reportf := func(pos token.Pos, format string, args ...any) { report.Reportf(pass, pos, format, args...) }
	values := map[string][]string{}
	for _, file := range held {
		counts, fileValues := r.judge(reportf, file)
		if r.stale {
			values[file.path] = fileValues
			reportStale(reportf, file, r.readers[file.path], counts)
		}
	}
	if r.stale {
		reportSilentWriters(pass, r.messages, within, held, values)
	}
	return nil
}

func (r rule) runCensus(pass *analysis.Pass) error {
	if !r.stale {
		return nil
	}
	root, err := moduleRoot(pass)
	if err != nil {
		return err
	}
	if err := reportGone(pass, root, r.readers); err != nil {
		return err
	}
	return reportGoneWriters(pass, root, r.messages)
}

// judge reports each value of file that holds a raw read no entry of its census admits, and returns
// how many places of each text of the census stand over a raw read's key, and in the stale mode
// every string value it holds.
func (r rule) judge(reportf reporter, file heldFile) (counts map[string]int, values []string) {
	census := allowance{entries: r.readers[file.path], counts: map[string]int{}}
	census.texts = slices.Sorted(maps.Keys(census.entries))
	test := strings.HasSuffix(file.path, "_test.go")
	accesses := map[ast.Node][][2]token.Pos{}
	eachValue(file.info, file.syntax, func(node, statement ast.Node, value string, formatted bool) {
		if r.stale {
			values = append(values, value)
		}
		if !keyCandidate.MatchString(value) {
			return
		}
		beside := false
		if statement != nil {
			extents, ok := accesses[statement]
			if !ok {
				extents = accessConstants(file.info, statement)
				accesses[statement] = extents
			}
			beside = slices.ContainsFunc(extents, func(extent [2]token.Pos) bool { return extent[1] <= node.Pos() || node.End() <= extent[0] })
		}
		keys := rawReads(r.message, value, formatted, test, beside)
		if len(keys) == 0 {
			return
		}
		places := map[place]bool{}
		reported := false
		for _, key := range keys {
			admitted, beyond := census.admit(value, key, places)
			if admitted || reported {
				continue
			}
			reported = true
			if beyond != "" {
				reportf(node.Pos(), "%s reads the server's text form raw (%q), a read beyond the %d its entry %q of textreaders.TextReaders counts. %s",
					file.path, excerpt(value), census.entries[beyond].Reads, beyond, textReaderRule)
			} else {
				reportf(node.Pos(), "%s reads the server's text form raw (%q). %s", file.path, excerpt(value), textReaderRule)
			}
		}
	})
	return census.counts, values
}

// place is where a text of a census stands in a value.
type place struct {
	start int
	text  string
}

// allowance is a file's census, with the number of places of each of its texts over a raw read's
// key that the file's values counted so far hold.
type allowance struct {
	entries map[string]Entry
	texts   []string
	counts  map[string]int
}

// admit reports whether a place of a text of the census over key, a raw read's key in value, admits
// the read, and otherwise the text of a place over it that is beyond its count, if one is. Each
// place, the nearest first as scripts/text-readers.ts takes them, counts once in the file (places
// holds those of value counted so far) and admits while its text's count is within its entry's.
func (a allowance) admit(value string, key int, places map[place]bool) (admitted bool, beyond string) {
	for _, text := range a.texts {
		for end := min(key+len(text), len(value)); ; {
			start := strings.LastIndex(value[:end], text)
			if start < 0 || key >= start+len(text) {
				break
			}
			at := place{start, text}
			within, counted := places[at]
			if !counted {
				a.counts[text]++
				within = a.counts[text] <= a.entries[text].Reads
				places[at] = within
			}
			if within {
				admitted = true
			} else if beyond == "" {
				beyond = text
			}
			end = start + len(text) - 1
		}
	}
	return admitted, beyond
}

// excerpt is value cut to its first 160 runes, so a long line does not fill the report.
func excerpt(value string) string {
	if utf8.RuneCountInString(value) <= 160 {
		return value
	}
	return string([]rune(value)[:160]) + "..."
}

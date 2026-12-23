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
// name's GOOS and GOARCH alone decide (a race, odatrace, ignore, !linux, darwin or windows file, or
// one of another architecture), read by its syntax alone; one that a set compiles is judged in that
// set. It judges each string value a file holds as
// one value: a literal, a constant expression (a + of literals and constants, whose value the type
// checker folds; in a file no set compiles, which it does not check, a + of literals), and a call of
// fmt.Sprintf or fmt.Errorf whose format is constant, with each constant argument written into its
// verb. A named constant alone is judged where it is declared.
//
// A raw read is a value that holds msg= (not as a member of something else, so jsonPayload.msg= is
// none, though a pattern's \b, \B or \A before it is a boundary), any run of quotes, backslashes,
// question marks and dots, and one of the server's messages: each line of messages.txt, a message or
// the start a family of them shares, with its writers. So msg="dispatch, msg=dispatch and
// msg=\"dispatch are raw reads, and a pattern's escapes are read too. A value that reads the access
// line by its text attributes is one too: route= or path= with a path under one of Dispatch's own
// roots, or method= or status= on a line that names the access line's message (accessRoute,
// accessAttribute say why each key is keyed so). A bare level=WARN is none, since the daemon's own
// lines hold it too. A Cloud Logging filter on textPayload that holds such a read is such a value.
//
// It passes over four kinds of line, which are no raw read:
//   - a captured line: a string that starts with a whole time= stamp (a date and a time to the
//     second), at the start of a line of the value, after the quote that opens a string within it
//     or after a string's escaped newline, and runs to that string's end or the line's, holding
//     none of a regular expression's own syntax after its stamp: a line the code feeds a reader
//     rather than a read; in the format of fmt.Sprintf or fmt.Errorf the stamp may be a verb,
//     since that call writes the line and a constant stamp is already written into it, while a
//     bare literal's verb is filled by whatever the code passes, a pattern among them;
//   - a shell's declaration of a route or a path (readonly, local, export or declare before the
//     key), which names no line;
//   - a read beside the Cloud form: a value on a line where a string value names
//     jsonPayload.message, one of the access line's members under jsonPayload, or "message":, as a
//     read of both forms does;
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
// The rule fails on a raw read that no entry admits, and on nothing else. A census line that says
// nothing (an entry that admits fewer reads than its count, or none, and a writer of messages.txt
// that holds no text of its message) fails nothing, so a change that deletes a read or a line its
// writer logs, or the file that holds it, fails no check because the census still names it. The
// stale mode reports each such line, and fails on one; whoever merges main runs it, as two
// commands: the bun test's, from the repository root,
//
//	bazel test //scripts:bun_test_text_readers --test_env=TEXT_READERS_STALE=1
//
// and this analyzer's flag stale, from packages/envoy in a build Job (not a Bazel target), once for
// each flag that ../../.github/scripts/go_build_tags.py prints, with one empty GOCACHE across them,
// since a vet result's cache key holds only the files the build compiles (internal/lint/livecommits
// says so too):
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && rc=0 && for flag in $(python3 ../../.github/scripts/go_build_tags.py . linux "$(go env GOARCH)"); do GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" -textreaders -textreaders.stale "$flag" ./... || rc=1; done; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
//
// (-textreaders runs this analyzer alone.) In that mode, an entry whose file the module lacks (os.Stat
// of its path under the module's directory) is reported by the pass of this package, at its census,
// and an entry whose reads the file does not hold, and a writer that holds no text of its message,
// by the pass that reads that file. A package has several passes, each a variant of it (its test
// variant, its external _test package, its build under another tag set), and a pass judges no entry
// of a file it does not read: a file a tag set leaves out is judged under the set that compiles it,
// and one no set compiles in each pass that reads it by its syntax. A writer that is a directory is
// judged in the pass of the package in it, and one that holds no package of its own
// (internal/dispatch) by its being there alone.
package textreaders

import (
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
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
var Analyzer = newAnalyzer(TextReaders)

// newAnalyzer is the rule over readers, the census of the reads it admits: the module's own
// (TextReaders), or a test's.
func newAnalyzer(readers map[string]map[string]Entry) *analysis.Analyzer {
	analyzer := &analysis.Analyzer{
		Name: "textreaders",
		Doc:  "reports a string value of a Go file of the module, but the shared readers' packages, that reads the Dispatch server's text form raw - msg= and one of the server's messages (textreaders' messages.txt), or the access line's route=, path=, method= or status= - and is neither a captured line, nor a shell's declaration, nor on a line that names the Cloud form, nor among the reads textreaders.TextReaders admits; with -stale, also each entry of TextReaders that admits fewer reads than its count, and each writer of messages.txt that holds no text of its message",
	}
	stale := analyzer.Flags.Bool("stale", false, "also report each entry of textreaders.TextReaders that admits fewer reads than its count (judged in the pass that reads its file) or whose file the module lacks (judged in the pass of package textreaders), and each writer of messages.txt that holds no text of its message")
	analyzer.Run = func(pass *analysis.Pass) (any, error) { return nil, run(pass, readers, *stale) }
	return analyzer
}

// censusPackage is this package's path within packages/envoy, whose pass judges whether each
// entry's file is in the module.
const censusPackage = "internal/lint/textreaders"

// Passed are the packages, by their paths within packages/envoy, whose files the rule does not
// read: the shared readers', which read every form, and this one, whose census names the reads.
var Passed = []string{"dispatchlog", "internal/logtest", censusPackage}

// messagesTxt is the census of the server's messages as this file's directory holds it.
//
//go:embed messages.txt
var messagesTxt string

// Messages are the server's messages of messages.txt, each a message or the start of a family, with
// its writers.
var Messages = parseMessages(messagesTxt)

// Message is one line of messages.txt.
type Message struct {
	// Text is the message, or the start a family of messages shares.
	Text string
	// Writers are the files or directories, within packages/envoy, that write it.
	Writers []string
}

// parseMessages reads messages.txt's form: a line "<message>\t<writer> <writer>..." for each
// message, a line that starts with # a comment. A line it cannot read stops the tool.
func parseMessages(text string) []Message {
	var messages []Message
	for number, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		message, writers, ok := strings.Cut(line, "\t")
		if !ok || strings.TrimSpace(message) != message || message == "" || len(strings.Fields(writers)) == 0 {
			panic(fmt.Sprintf("textreaders: messages.txt line %d is no message, a tab and its writers: %q", number+1, line))
		}
		messages = append(messages, Message{Text: message, Writers: strings.Fields(writers)})
	}
	return messages
}

// Class is why a raw read stays.
type Class int

const (
	// ChangesWithTheFormat is a read that changes in the change that makes the server write the
	// Cloud form: a reader of packages/daemon/internal/daemon/outbox_scratch_dispatch_test.go, one
	// that main added after a159b46f, or a writer test that asserts the text form.
	ChangesWithTheFormat Class = iota + 1
	// OlderBuilds is a reader of older builds' logs, which hold text lines.
	OlderBuilds
	// OwnLogger is a test's read of a logger it builds itself, which writes the form the test
	// chose, or a parser's text fixtures.
	OwnLogger
)

// Entry is why the raw reads of one text stay in one file: their class, the evidence of it, which
// is prose nothing reads, and their count, the number of raw reads of the file that hold the text,
// which the entry admits and no more.
type Entry struct {
	Class    Class
	Evidence string
	Reads    int
}

// admitting is e with a count of reads.
func (e Entry) admitting(reads int) Entry {
	e.Reads = reads
	return e
}

// dispatchRoots are the roots of the paths that only Dispatch serves, as an alternation: the roots
// its router reserves for itself (serverRoots, internal/dispatch/routes/router.go) less /v1, under
// which the daemon and the listener serve too, and /healthz, which the listener serves too. Each
// route the server logs (routing.Mount, internal/dispatch/routes/mounted_paths.go, and the API's
// own) is under one of them, but the dashboard's /, which logs no access line.
const dispatchRoots = `api|auth|ws`

// fullTime is a whole stamp's time: a date and a time to the second, with an optional fraction and
// its zone, as slog writes it.
const fullTime = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`

var (
	// rawRead matches slog's text form of the server's lines: the msg= key, not a member of
	// another name (after a pattern's boundary escape, \b, \B or \A, it is no member), any run of
	// quotes, backslashes, question marks and dots (a pattern's stand-in for the quote), and one of
	// the server's messages.
	rawRead = regexp.MustCompile(`(?:^|[^.\w]|\\[bBA])msg=[\\"?.]*(?:` + alternation(Messages) + `)`)
	// accessRoute matches the access line's route= and path= with a path under one of Dispatch's
	// own roots (dispatchRoots): no other line holds one, since the daemon's and the listener's are
	// under /v1/, so either alone reads the request line by its text attributes. Neither counts
	// after -, ., a word character, {, a comma, [ or +, where the key is a flag, a JSON member, a
	// metric's label or a query parameter.
	accessRoute = regexp.MustCompile(`(?:^|[^-.\w{,\[+])(?:route|path)=/(?:` + dispatchRoots + `)/`)
	// accessAttribute matches the access line's method= with an HTTP method and status= with a
	// code: the daemon's own lines hold such keys too, so they read the request line only on a
	// line that names it (accessLine).
	accessAttribute = regexp.MustCompile(`(?:^|[^-.\w{,\[+])(?:method=(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b|status=\d)`)
	// shellDeclaration matches what comes before a key on a line that declares it in a shell
	// (readonly route=/api/...): a variable's value, which names no line.
	shellDeclaration = regexp.MustCompile(`^\s*(?:readonly|local|export|declare)\s+$`)
	// cloudForm matches the Cloud form of a line: its message member, in a log entry or a line, or
	// one of the access line's members in a log entry.
	cloudForm = regexp.MustCompile(`jsonPayload\.(?:message|method|route|path|status)\b|\\*"message\\*"\s*:`)
	// capturedStamp matches the start of a captured line: at the start of a line, after the quote
	// that opens a string or after a string's escaped newline, a whole time= stamp, then a space.
	capturedStamp = regexp.MustCompile(`(^\s*|['"` + "`" + `]|\\n)(time=` + fullTime + `)(?:\s|$)`)
	// formattedStamp matches the start of a captured line that fmt.Sprintf or fmt.Errorf writes:
	// a whole stamp, or a verb in its place.
	formattedStamp = regexp.MustCompile(`(^\s*|['"` + "`" + `]|\\n)(time=(?:` + fullTime + `|%[-+# 0-9.]*[a-zA-Z]))(?:\s|$)`)
	// patternSyntax matches a regular expression's own syntax, which no line of a log holds: a class
	// escape or an escaped dot, a dot, class or group under a quantifier, a negated class, a
	// group's flags, an alternation within a group, or an anchor that ends the line.
	patternSyntax = regexp.MustCompile(`\\[sSdDwWbB.]|[.\])][*+?]|\[\^|\(\?|\([^()]*\|[^()]*\)|\$$`)
)

// accessLine is the access line's message, in any form.
const accessLine = "dispatch: request"

// alternation is the regular expression of any of messages' texts.
func alternation(messages []Message) string {
	quoted := make([]string, 0, len(messages))
	for _, message := range messages {
		quoted = append(quoted, regexp.QuoteMeta(message.Text))
	}
	return strings.Join(quoted, "|")
}

// textReaderRule is what a raw read is told: how the server's lines are read, and what the rule
// passes over.
const textReaderRule = "The server's lines are read through the shared readers, which take each form the server and its writers " +
	"write (logtest.ServerLines, logtest.ServerLinesEitherForm, dispatchlog). A captured line, which starts with a whole time= stamp " +
	"and holds no pattern, and a read on a line that names the Cloud form (jsonPayload.message, \"message\":) beside the text form " +
	"are no raw reads; textreaders.TextReaders names, by its file and text, with its class, evidence and count, each raw read that stays"

// heldFile is a file a pass reads, with its path within the module and the type checker's
// record of it, which a file the build leaves out has none of.
type heldFile struct {
	syntax *ast.File
	path   string
	info   *types.Info
}

func run(pass *analysis.Pass, readers map[string]map[string]Entry, stale bool) error {
	within, ok := strings.CutPrefix(strings.TrimSuffix(pass.Pkg.Path(), "_test"), report.ModulePath+"/")
	if !ok {
		return nil
	}
	if within == censusPackage && stale {
		return reportGone(pass, readers)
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
		if ok && !builtBySomeSet(pass.Fset.PositionFor(file.Package, false).Filename, file, build.Default.GOARCH) {
			held = append(held, heldFile{file, site.Path, nil})
		}
	}
	values := map[string][]string{}
	for _, file := range held {
		entries := readers[file.path]
		var counts map[string]int
		counts, values[file.path] = judge(pass, file, entries)
		if !stale {
			continue
		}
		for _, text := range slices.Sorted(maps.Keys(entries)) {
			switch count, entry := counts[text], entries[text]; {
			case count == 0:
				report.Absence(pass, file.syntax.Package, "%s's entry %q of textreaders.TextReaders admits no raw read of the server's text form, so it says nothing: "+
					"delete it, or name the text the read holds now", file.path, text)
			case count < entry.Reads:
				report.Absence(pass, file.syntax.Package, "%s's entry %q of textreaders.TextReaders counts %d raw reads of the server's text form, and the file holds %d: "+
					"make its count %d", file.path, text, entry.Reads, count, count)
			}
		}
	}
	if stale {
		reportSilentWriters(pass, within, held, values)
	}
	return nil
}

// The names a build constraint may use that are no tag a linux tag set chooses, as
// .github/scripts/go_build_tags.py reads them (NOT_TAGS, and its platform names): what a linux
// build of the toolchain makes each, and the platforms' names.
var (
	linuxNames = map[string]bool{"linux": true, "unix": true, "cgo": true, "gc": true,
		"gccgo": false, "race": false, "msan": false, "asan": false, "ignore": false, "boringcrypto": false, "odatrace": false}
	knownOS = map[string]bool{"aix": true, "android": true, "darwin": true, "dragonfly": true, "freebsd": true, "hurd": true,
		"illumos": true, "ios": true, "js": true, "linux": true, "nacl": true, "netbsd": true, "openbsd": true, "plan9": true,
		"solaris": true, "wasip1": true, "windows": true, "zos": true}
	knownArch = map[string]bool{"386": true, "amd64": true, "amd64p32": true, "arm": true, "armbe": true, "arm64": true,
		"arm64be": true, "loong64": true, "mips": true, "mipsle": true, "mips64": true, "mips64le": true, "mips64p32": true,
		"mips64p32le": true, "ppc": true, "ppc64": true, "ppc64le": true, "riscv": true, "riscv64": true, "s390": true,
		"s390x": true, "sparc": true, "sparc64": true, "wasm": true}
)

// builtBySomeSet reports whether a linux tag set compiles the Go file at name, whose syntax is file,
// on goarch, the architecture the vet runs on (natively, so each run reads every file once):
// whether its name's GOOS and GOARCH, if it has them, are linux and goarch, and its build constraint
// holds under some choice of the tags it names. go_build_tags.py's sets compile between them every
// file that some choice of tags compiles; a file another architecture alone compiles is read by its
// syntax here.
func builtBySomeSet(name string, file *ast.File, goarch string) bool {
	parts := strings.Split(strings.TrimSuffix(strings.TrimSuffix(filepath.Base(name), ".go"), "_test"), "_")
	var goos, fileArch string
	if n := len(parts); n >= 2 && knownArch[parts[n-1]] {
		fileArch = parts[n-1]
		if n >= 3 && knownOS[parts[n-2]] {
			goos = parts[n-2]
		}
	} else if n >= 2 && knownOS[parts[n-1]] {
		goos = parts[n-1]
	}
	if goos != "" && goos != "linux" || fileArch != "" && fileArch != goarch {
		return false
	}
	var expression constraint.Expr
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, comment := range group.List {
			if constraint.IsGoBuild(comment.Text) {
				expression, _ = constraint.Parse(comment.Text)
			}
		}
	}
	var tags []string
	var collect func(constraint.Expr)
	collect = func(expression constraint.Expr) {
		switch expression := expression.(type) {
		case *constraint.AndExpr:
			collect(expression.X)
			collect(expression.Y)
		case *constraint.OrExpr:
			collect(expression.X)
			collect(expression.Y)
		case *constraint.NotExpr:
			collect(expression.X)
		case *constraint.TagExpr:
			name := expression.Tag
			_, fixed := linuxNames[name]
			if !fixed && !knownOS[name] && !knownArch[name] && !strings.HasPrefix(name, "go1.") && !strings.HasPrefix(name, "goexperiment.") && !slices.Contains(tags, name) {
				tags = append(tags, name)
			}
		}
	}
	if expression != nil {
		collect(expression)
	}
	for choice := range 1 << len(tags) {
		holds := expression == nil || expression.Eval(func(name string) bool {
			if value, fixed := linuxNames[name]; fixed {
				return value
			}
			if index := slices.Index(tags, name); index >= 0 {
				return choice&(1<<index) != 0
			}
			return name == goarch || strings.HasPrefix(name, "go1.")
		})
		if holds {
			return true
		}
	}
	return false
}

// reportGone reports, in the pass of the census's own package, each entry of readers whose file is
// not under the module's directory: no pass reads a file that is gone, nor a directory that is.
func reportGone(pass *analysis.Pass, readers map[string]map[string]Entry) error {
	root := ""
	for _, file := range pass.Files {
		directory := filepath.ToSlash(filepath.Dir(pass.Fset.PositionFor(file.Package, false).Filename))
		if base, ok := strings.CutSuffix(directory, "/"+censusPackage); ok {
			root = filepath.FromSlash(base)
			break
		}
	}
	if root == "" {
		return fmt.Errorf("textreaders: no file of %s is in a directory %s of the module, so no entry's file can be found", pass.Pkg.Path(), censusPackage)
	}
	for _, file := range slices.Sorted(maps.Keys(readers)) {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(file)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			report.Absence(pass, token.NoPos, "%s is an entry of textreaders.TextReaders, and the module holds no such file, so it admits nothing: "+
				"delete it, or name the file that holds the read now", file)
		case err != nil:
			return fmt.Errorf("textreaders: %s, an entry of textreaders.TextReaders: %w", file, err)
		}
	}
	return nil
}

// reportSilentWriters reports each writer of a message of messages.txt that the pass of the
// package at within reads, a non-test file of it or its directory, whose string values hold no
// text of the message. values are the string values of each file held, by path.
func reportSilentWriters(pass *analysis.Pass, within string, held []heldFile, values map[string][]string) {
	external := strings.HasSuffix(pass.Pkg.Path(), "_test")
	for _, message := range Messages {
		for _, writer := range message.Writers {
			var files []heldFile
			for _, file := range held {
				if file.path == writer || writer == within && !external && path.Dir(file.path) == within && !strings.HasSuffix(file.path, "_test.go") {
					files = append(files, file)
				}
			}
			if len(files) == 0 {
				continue
			}
			writes := slices.ContainsFunc(files, func(file heldFile) bool {
				return slices.ContainsFunc(values[file.path], func(value string) bool { return strings.Contains(value, message.Text) })
			})
			if !writes {
				report.Absence(pass, files[0].syntax.Package, "messages.txt names %s as a writer of %q, and it holds no string with that text: "+
					"name the files that write the message now, or delete its line", writer, message.Text)
			}
		}
	}
}

// judge reports each raw read of file that the rule does not pass over, and returns how many of
// its raw reads hold each text of entries, the file's census, and every string value it holds.
func judge(pass *analysis.Pass, file heldFile, entries map[string]Entry) (counts map[string]int, values []string) {
	type read struct {
		at          token.Pos
		value       string
		first, last int
	}
	line := func(pos token.Pos) int { return pass.Fset.PositionFor(pos, false).Line }
	cloudLines := map[int]bool{}
	var raw []read
	eachValue(file.info, file.syntax, func(node ast.Node, value string, formatted bool) {
		values = append(values, value)
		first, last := line(node.Pos()), line(node.End())
		if cloudForm.MatchString(value) {
			for at := first; at <= last; at++ {
				cloudLines[at] = true
			}
		}
		if readsRaw(value, formatted) {
			raw = append(raw, read{node.Pos(), value, first, last})
		}
	})
	counts = map[string]int{}
	for _, each := range raw {
		beside := false
		for at := each.first; at <= each.last; at++ {
			beside = beside || cloudLines[at]
		}
		if beside {
			continue
		}
		admitted, spent := false, ""
		for _, text := range slices.Sorted(maps.Keys(entries)) {
			if !strings.Contains(each.value, text) {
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
			report.Reportf(pass, each.at, "%s reads the server's text form raw (%q), a read beyond the %d its entry %q of textreaders.TextReaders counts. %s",
				file.path, excerpt(each.value), entries[spent].Reads, spent, textReaderRule)
		default:
			report.Reportf(pass, each.at, "%s reads the server's text form raw (%q). %s", file.path, excerpt(each.value), textReaderRule)
		}
	}
	return counts, values
}

// eachValue calls judge with each string value of file the rule reads, at the node that holds it:
// each constant string expression no larger one holds, but a named constant alone, which is judged
// where it is declared; and each call of fmt.Sprintf or fmt.Errorf whose format is constant, with
// each constant argument written into its verb (formatted), whose other arguments are read on.
// info is the type checker's record of file, nil for a file the build leaves out.
func eachValue(info *types.Info, file *ast.File, judge func(node ast.Node, value string, formatted bool)) {
	var visit func(node ast.Node) bool
	visit = func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if format, args, ok := formatCall(info, call); ok {
				if value, ok := constantString(info, format); ok {
					judge(call, formatValue(info, value, args), true)
					for _, arg := range args {
						if constantOf(info, arg) == nil {
							ast.Inspect(arg, visit)
						}
					}
					return false
				}
			}
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		value, ok := constantString(info, expression)
		if !ok {
			return true
		}
		switch ast.Unparen(expression).(type) {
		case *ast.Ident, *ast.SelectorExpr:
		default:
			judge(expression, value, false)
		}
		return false
	}
	ast.Inspect(file, visit)
}

// constantOf is expression's constant value, or nil: the type checker's where info records the
// expression, and otherwise (a file the build leaves out, an import path, a struct tag) that of a
// literal or a + of literals.
func constantOf(info *types.Info, expression ast.Expr) constant.Value {
	if info != nil {
		if typed, ok := info.Types[expression]; ok {
			return typed.Value
		}
	}
	switch expression := expression.(type) {
	case *ast.BasicLit:
		if value := constant.MakeFromLiteral(expression.Value, expression.Kind, 0); value.Kind() != constant.Unknown {
			return value
		}
	case *ast.ParenExpr:
		return constantOf(info, expression.X)
	case *ast.BinaryExpr:
		x, y := constantOf(info, expression.X), constantOf(info, expression.Y)
		if expression.Op == token.ADD && x != nil && y != nil && x.Kind() == constant.String && y.Kind() == constant.String {
			return constant.BinaryOp(x, token.ADD, y)
		}
	}
	return nil
}

// constantString is expression's value where it is a constant string.
func constantString(info *types.Info, expression ast.Expr) (string, bool) {
	value := constantOf(info, expression)
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// formatCall is call's format and the arguments after it where call is of fmt.Sprintf or
// fmt.Errorf: by the type checker's record, or, where info is nil, by the package's name.
func formatCall(info *types.Info, call *ast.CallExpr) (format ast.Expr, args []ast.Expr, ok bool) {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 || selector.Sel.Name != "Sprintf" && selector.Sel.Name != "Errorf" {
		return nil, nil, false
	}
	if info != nil {
		function, ok := info.Uses[selector.Sel].(*types.Func)
		if !ok || function.Pkg() == nil || function.Pkg().Path() != "fmt" {
			return nil, nil, false
		}
	} else if name, ok := selector.X.(*ast.Ident); !ok || name.Name != "fmt" {
		return nil, nil, false
	}
	return call.Args[0], call.Args[1:], true
}

// formatValue is format with each verb whose argument is a constant written as fmt writes that
// argument, %% as %, and each other verb as it stands. A verb with an explicit argument index or a
// * width leaves it and the rest of format as they stand, since the arguments no longer go in order.
func formatValue(info *types.Info, format string, args []ast.Expr) string {
	var value strings.Builder
	next := 0
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			value.WriteByte(format[at])
			continue
		}
		end := at + 1
		for end < len(format) && strings.IndexByte("+-# 0123456789.", format[end]) >= 0 {
			end++
		}
		if end == len(format) || format[end] == '[' || format[end] == '*' {
			value.WriteString(format[at:])
			break
		}
		verb := format[at : end+1]
		at = end
		if format[end] == '%' {
			value.WriteByte('%')
			continue
		}
		var argument any
		if next < len(args) {
			argument = goValue(constantOf(info, args[next]))
		}
		next++
		if argument == nil {
			value.WriteString(verb)
		} else {
			fmt.Fprintf(&value, verb, argument)
		}
	}
	return value.String()
}

// goValue is value as the Go value fmt formats, or nil for no constant.
func goValue(value constant.Value) any {
	if value == nil {
		return nil
	}
	switch value.Kind() {
	case constant.String:
		return constant.StringVal(value)
	case constant.Bool:
		return constant.BoolVal(value)
	case constant.Int:
		if exact, ok := constant.Int64Val(value); ok {
			return exact
		}
	case constant.Float:
		float, _ := constant.Float64Val(value)
		return float
	}
	return nil
}

// readsRaw reports whether value, a string the code holds, reads the server's text form raw: on a
// line of value, a match of rawRead, of accessRoute that no shell's declaration comes before, or of
// accessAttribute on a line that names the access line, that no captured line holds. formatted is
// whether fmt writes value, whose stamp may then be a verb.
func readsRaw(value string, formatted bool) bool {
	stamp := capturedStamp
	if formatted {
		stamp = formattedStamp
	}
	for _, line := range strings.Split(value, "\n") {
		spans := capturedSpans(line, stamp)
		uncaptured := func(at int) bool {
			return !slices.ContainsFunc(spans, func(span [2]int) bool { return span[0] <= at && at < span[1] })
		}
		matched := func(pattern *regexp.Regexp) bool {
			return slices.ContainsFunc(pattern.FindAllStringIndex(line, -1), func(match []int) bool { return uncaptured(match[0]) })
		}
		if matched(rawRead) || strings.Contains(line, accessLine) && matched(accessAttribute) {
			return true
		}
		for _, match := range accessRoute.FindAllStringIndex(line, -1) {
			key := match[0] + strings.IndexAny(line[match[0]:match[1]], "rp")
			if uncaptured(key) && !shellDeclaration.MatchString(line[:key]) {
				return true
			}
		}
	}
	return false
}

// capturedSpans are the spans of line, as [start, end), that are captured lines: each from a stamp
// that stamp matches to the end of the string its quote opens (the next like quote with as many
// backslashes before it), or to the end of the line, that holds no pattern's syntax after its
// stamp.
func capturedSpans(line string, stamp *regexp.Regexp) [][2]int {
	var spans [][2]int
	for _, match := range stamp.FindAllStringSubmatchIndex(line, -1) {
		opener, start, stampEnd := match[2], match[3], match[5]
		end := len(line)
		if quote := line[opener:start]; quote == `'` || quote == `"` || quote == "`" {
			escapes := backslashesBefore(line, opener)
			for at := start; at < len(line); at++ {
				if line[at] == quote[0] && backslashesBefore(line, at) == escapes {
					end = at
					break
				}
			}
		}
		if !patternSyntax.MatchString(strings.TrimRight(line[stampEnd:end], " \t\r")) {
			spans = append(spans, [2]int{start, end})
		}
	}
	return spans
}

// backslashesBefore is the number of backslashes just before at in line.
func backslashesBefore(line string, at int) int {
	count := 0
	for at-count > 0 && line[at-count-1] == '\\' {
		count++
	}
	return count
}

// excerpt is value cut to its first 160 runes, so a long line does not fill the report.
func excerpt(value string) string {
	if utf8.RuneCountInString(value) <= 160 {
		return value
	}
	return string([]rune(value)[:160]) + "..."
}

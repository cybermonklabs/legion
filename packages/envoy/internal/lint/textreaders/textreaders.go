// Package textreaders holds the rule that the Go code of packages/envoy reads the Dispatch server's
// lines through the shared readers, never by a raw pattern of slog's text form, the form the server
// writes. The shared readers (dispatchlog, and internal/logtest over it) take each form the server
// and its writers write, so code that reads through them reads whatever form a build writes, and a
// raw pattern reads one form alone.
//
// The rule reads each string literal of each Go file, test and non-test (loadtest and
// cmd/dispatch-freeze-test among them), of every package of the module but the shared readers'
// packages (dispatchlog, internal/logtest) and this one, whose census holds the reads it admits. A
// raw read is a literal that holds msg= (not as a member of something else, so jsonPayload.msg= is
// none), any run of quotes, backslashes, question marks and dots, and one of the server's messages:
// each line of messages.txt, a message or the start a family of them shares, with its writers. So
// msg="dispatch, msg=dispatch and msg=\"dispatch are raw reads, and a pattern's escapes are read
// too. A literal that reads the access line by its text attributes is one too: route= or path= with
// one of Dispatch's own routes or paths, or method= or status= beside the access line's message
// (accessRoute, accessAttribute say why each key is keyed so). A bare level=WARN is none, since the
// daemon's own lines hold it too. A Cloud Logging filter on textPayload that holds such a read is
// such a literal.
//
// It passes over three kinds of literal, which are no raw read:
//   - a captured line: a match the literal's own time= stamp comes before (time= and then a digit,
//     a format verb or a placeholder), a line the code feeds a reader rather than a read;
//   - a read beside the Cloud form: a literal on a line where a string literal names
//     jsonPayload.message, one of the access line's members under jsonPayload, or "message":, as a
//     read of both forms does;
//   - a read TextReaders admits, each by its file and text, with its class and its evidence.
//
// A fixture file (testdata/, a captured .stderr file) is no Go file the build compiles, and the rule
// reads none. An entry whose file is in no pass of the package is judged by the package's directory:
// a pass holds one variant of a package, so an external test file or one a build tag leaves out is
// another pass's, and only a file the directory lacks is gone. The scripts, the documents and the
// tests in other languages, the daemon's Go files and packages/envoy/infra, a Go module of its own
// that this module's vet does not reach, are held to the same rule by scripts/text-readers.test.ts,
// which reads messages.txt and keys the access line as this rule does.
package textreaders

import (
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each raw read of the server's text form in a Go file of the module that
// TextReaders does not admit, and each entry of TextReaders that admits no read.
var Analyzer = newAnalyzer(TextReaders)

// newAnalyzer is the rule over readers, the census of the reads it admits: the module's own
// (TextReaders), or a test's.
func newAnalyzer(readers map[string]map[string]Entry) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "textreaders",
		Doc:  "reports a string literal of a Go file of the module, but the shared readers' packages, that reads the Dispatch server's text form raw - msg= and one of the server's messages (textreaders' messages.txt) - and is neither a captured line, nor on a line that names the Cloud form, nor admitted by textreaders.TextReaders, and an entry of TextReaders that admits no read",
		Run:  func(pass *analysis.Pass) (any, error) { return nil, run(pass, readers) },
	}
}

// Passed are the packages, by their paths within packages/envoy, whose literals the rule does not
// read: the shared readers', which read every form, and this one, whose census names the reads.
var Passed = []string{"dispatchlog", "internal/logtest", "internal/lint/textreaders"}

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

// Entry is why one raw read stays: its class, and the evidence of it, which is prose nothing
// reads.
type Entry struct {
	Class    Class
	Evidence string
}

var (
	// rawRead matches slog's text form of the server's lines: the msg= key, not a member of
	// another name, any run of quotes, backslashes, question marks and dots (a pattern's stand-in
	// for the quote), and one of the server's messages.
	rawRead = regexp.MustCompile(`(?:^|[^.\w])msg=[\\"?.]*(?:` + alternation(Messages) + `)`)
	// accessRoute matches the access line's route= and path= with Dispatch's own routes and paths
	// (/api/, /ws/): no other line holds them, since the daemon's and the listener's are under /v1/,
	// so either alone reads the request line by its text attributes. Neither counts after -, ., a
	// word character, {, a comma, [ or +, where the key is a flag, a JSON member, a metric's label or
	// a query parameter.
	accessRoute = regexp.MustCompile(`(?:^|[^-.\w{,\[+])(?:route|path)=/(?:api|ws)/`)
	// accessAttribute matches the access line's method= with an HTTP method and status= with a
	// code: the daemon's own lines hold such keys too, so they read the request line only in a
	// literal that names it (accessLine).
	accessAttribute = regexp.MustCompile(`(?:^|[^-.\w{,\[+])(?:method=(?:GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\b|status=\d)`)
	// cloudForm matches the Cloud form of a line: its message member, in a log entry or a line, or
	// one of the access line's members in a log entry.
	cloudForm = regexp.MustCompile(`jsonPayload\.(?:message|method|route|path|status)\b|\\*"message\\*"\s*:`)
	// capturedStamp matches a captured line's stamp, which comes before its level and message.
	capturedStamp = regexp.MustCompile(`time=[0-9%$]`)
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
	"write (logtest.ServerLines, logtest.ServerLinesEitherForm, dispatchlog). A captured line, with its time= stamp, " +
	"and a read on a line that names the Cloud form (jsonPayload.message, \"message\":) beside the text form are no raw " +
	"reads; textreaders.TextReaders names, by its file and text, with its class and evidence, each raw read that stays"

func run(pass *analysis.Pass, readers map[string]map[string]Entry) error {
	within, ok := strings.CutPrefix(strings.TrimSuffix(pass.Pkg.Path(), "_test"), report.ModulePath+"/")
	if !ok || slices.Contains(Passed, within) {
		return nil
	}
	admitted := map[string]map[string]bool{}
	present := map[string]*ast.File{}
	directory := ""
	for _, file := range pass.Files {
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		present[site.Path] = file
		directory = filepath.Dir(pass.Fset.PositionFor(file.Package, false).Filename)
		judge(pass, file, site.Path, readers[site.Path], admitted)
	}
	for _, file := range slices.Sorted(maps.Keys(readers)) {
		if path.Dir(file) != within {
			continue
		}
		syntax, there := present[file]
		if !there {
			// The external test package's pass leaves a gone file to the own package's passes.
			if _, err := os.Stat(filepath.Join(directory, path.Base(file))); errors.Is(err, fs.ErrNotExist) && !strings.HasSuffix(pass.Pkg.Path(), "_test") {
				report.Absence(pass, token.NoPos, "%s is an entry of textreaders.TextReaders, and %s holds no such file, so it admits nothing: "+
					"delete it, or name the file that holds the read now", file, within)
			}
			continue
		}
		for _, text := range slices.Sorted(maps.Keys(readers[file])) {
			if !admitted[file][text] {
				report.Absence(pass, syntax.Package, "%s's entry %q of textreaders.TextReaders admits no raw read of the server's text form, so it says nothing: "+
					"delete it, or name the text the read holds now", file, text)
			}
		}
	}
	return nil
}

// judge reports each raw read of file, at path within the module, that the rule does not pass
// over, and records in admitted each text of entries, the file's census, that admits one.
func judge(pass *analysis.Pass, file *ast.File, path string, entries map[string]Entry, admitted map[string]map[string]bool) {
	type read struct {
		literal     *ast.BasicLit
		value       string
		first, last int
	}
	line := func(pos token.Pos) int { return pass.Fset.PositionFor(pos, false).Line }
	cloudLines := map[int]bool{}
	var raw []read
	ast.Inspect(file, func(node ast.Node) bool {
		literal, value, ok := stringLiteral(node)
		if !ok {
			return true
		}
		first, last := line(literal.Pos()), line(literal.End())
		if cloudForm.MatchString(value) {
			for at := first; at <= last; at++ {
				cloudLines[at] = true
			}
		}
		if readsRaw(value) {
			raw = append(raw, read{literal, value, first, last})
		}
		return true
	})
	for _, each := range raw {
		beside := false
		for at := each.first; at <= each.last; at++ {
			beside = beside || cloudLines[at]
		}
		if beside || admit(path, each.value, entries, admitted) {
			continue
		}
		report.Reportf(pass, each.literal.Pos(), "%s reads the server's text form raw (%q). %s", path, excerpt(each.value), textReaderRule)
	}
}

// admit reports whether entries, the census of the file at path, admit value, and records each text
// that admits it.
func admit(path, value string, entries map[string]Entry, admitted map[string]map[string]bool) bool {
	found := false
	for text := range entries {
		if !strings.Contains(value, text) {
			continue
		}
		if admitted[path] == nil {
			admitted[path] = map[string]bool{}
		}
		admitted[path][text] = true
		found = true
	}
	return found
}

// stringLiteral is node as a string literal, with its value.
func stringLiteral(node ast.Node) (*ast.BasicLit, string, bool) {
	literal, ok := node.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return nil, "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return literal, value, err == nil
}

// readsRaw reports whether value reads the server's text form raw: a match of rawRead or
// accessRoute, or of accessAttribute in a value that names the access line, that no captured stamp
// of value comes before.
func readsRaw(value string) bool {
	uncaptured := func(pattern *regexp.Regexp) bool {
		for _, match := range pattern.FindAllStringIndex(value, -1) {
			if !capturedStamp.MatchString(value[:match[0]]) {
				return true
			}
		}
		return false
	}
	return uncaptured(rawRead) || uncaptured(accessRoute) || strings.Contains(value, accessLine) && uncaptured(accessAttribute)
}

// excerpt is value cut to its first 160 runes, so a long line does not fill the report.
func excerpt(value string) string {
	if utf8.RuneCountInString(value) <= 160 {
		return value
	}
	return string([]rune(value)[:160]) + "..."
}

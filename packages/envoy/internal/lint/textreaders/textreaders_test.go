package textreaders

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// rowMessages are the server's messages the rows read, with the writers of the stale tree.
var rowMessages = parseMessages("dispatch\tinternal/dispatch\n" +
	"envoy nats\tinternal/bus/connect.go internal/bus/kv.go\n" +
	"ci reconcile\tinternal/dispatch/cireconcile\n" +
	"webhook redeliver\tinternal/dispatch/redeliver\n")

// A raw read of one of the server's messages, in a non-test file or a test file, is reported in
// each spelling (msg="dispatch quoted, escaped, bare, as a pattern's optional quote or dot or after
// its \b, a message of a package the server links, a textPayload filter, a format, a CloudWatch
// filter, a value composed of constants, quoted from one or formatted from them, by an indexed verb
// too), and so is a read of the access line by route= or path= under each of the server's own roots
// or of / alone, an escaped slash too, by route= of the router's own values (in a tool's non-test
// file of loadtest too), or by status= beside its message; a read beside a read of the Cloud form;
// a pattern that starts with a stamp, a bare literal whose stamp is a verb, and a captured line in
// a non-test file; beyond the texts its file's entries name, and beyond an entry's count. A level
// alone, method= or status= without the access line's message, a daemon's path under /v1/, a flag,
// a metric's labels, a JSON member, a shell's declaration and its status=$?, a route that is no
// path, a query's status, a format of a status, a message the server does not write, a named
// constant alone, a test's captured line, by its whole stamp or one fmt.Sprintf writes into its
// verb, a read the census admits and the shared reader's package are not.
func TestARawReadOfTheTextFormIsReported(t *testing.T) {
	t.Parallel()
	analyzer := newAnalyzer(map[string]map[string]Entry{
		"internal/dispatch/api/admitted_test.go": {`msg="dispatch: open database; retrying"`: {OwnLogger, "the row's own logger", 1}},
	}, rowMessages)
	analysistest.Run(t, analysistest.TestData(), analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/api",
		"github.com/sjawhar/envoy/loadtest",
		"github.com/sjawhar/envoy/dispatchlog")
}

// staleCensus is the census of the stale tree's rows.
var staleCensus = map[string]map[string]Entry{
	"internal/dispatch/api/converted_test.go": {
		`msg="dispatch: listening"`:               {OwnLogger, "converted since", 1},
		`msg="dispatch: open database; retrying"`: {OwnLogger, "still read", 1},
		`msg="dispatch: starting"`:                {OwnLogger, "read once, counted twice", 2},
	},
	"internal/dispatch/api/external_test.go": {
		`msg="dispatch: listening"`: {OwnLogger, "converted since", 1},
		`msg="dispatch: request"`:   {OwnLogger, "an external test's read", 1},
	},
	"internal/dispatch/api/gone_test.go": {`msg="dispatch: listening"`: {OwnLogger, "its file deleted", 1}},
	"internal/dispatch/api/ignored_test.go": {
		`msg="dispatch: listening"`: {OwnLogger, "a read of a file no tag set compiles", 1},
		`msg="dispatch: request"`:   {OwnLogger, "converted since", 1},
	},
	"internal/dispatch/api/tagged_test.go": {`msg="dispatch: request"`: {OwnLogger, "judged in the tag set that compiles it", 1}},
	"internal/dispatch/gone/gone_test.go":  {`msg="dispatch: listening"`: {OwnLogger, "its package deleted", 1}},
	"internal/forcedorder/forcedorder.go": {
		`msg="dispatch: listening"`: {OwnLogger, "a read of a package no pass reads", 1},
		`msg="dispatch: request"`:   {OwnLogger, "converted since", 1},
	},
}

// The passes of the stale tree, as linttest.Reported names them: api's plain pass, its test
// variant, its external test package, and the stand-ins of messages.txt's writers and of the
// census's package.
const (
	apiPass         = "internal/dispatch/api: "
	apiTestPass     = "internal/dispatch/api [internal/dispatch/api.test]: "
	apiExternalPass = "internal/dispatch/api_test [internal/dispatch/api.test]: "
	busPass         = "internal/bus: "
	reconcilePass   = "internal/dispatch/cireconcile: "
	censusPass      = "internal/lint/textreaders: "
)

// Without the stale mode, a census line that says nothing is not reported (an entry that admits no
// read or fewer than its count, one whose file or package is gone, a writer of messages.txt that
// holds no text of its message), so a change that deletes a read fails nothing; a raw read no entry
// admits is, in a file no linux tag set compiles too, which is read by its syntax, and in a package
// none of whose files a set compiles, which the census's package reads, but not in one a tag set
// compiles and this build leaves out; and the census package's literals are no reads.
func TestAStaleEntryPassesWithoutTheMode(t *testing.T) {
	t.Parallel()
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "stale"), newAnalyzer(staleCensus, rowMessages), linttest.Unmatched, "github.com/sjawhar/envoy/...")
	linttest.Expect(t, got,
		apiTestPass+"internal/dispatch/api/ignored_test.go:16: textreaders: internal/dispatch/api/ignored_test.go reads the server's text form raw",
		apiPass+"internal/dispatch/api/ignored_test.go:16: textreaders: internal/dispatch/api/ignored_test.go reads the server's text form raw",
		censusPass+"internal/forcedorder/forcedorder.go:14: textreaders: internal/forcedorder/forcedorder.go reads the server's text form raw",
	)
}

// In the stale mode, an entry that admits fewer reads of its file than its count, or none, is
// reported at that file's package clause by the passes that read the file alone, so an external
// test file's entries are judged by the external test package's pass and never by the package's
// own, a file no linux tag set compiles is judged by its syntax, one of a package none of whose
// files a set compiles by the census's package, and one a set compiles that this build leaves out
// is judged in that set, not here; an entry whose file is gone, or whose package is, is reported at
// the census's package; and a writer of messages.txt, a file or a package's directory, whose strings
// hold no text of its message is reported at its package clause.
func TestAStaleEntryIsReportedInTheStaleMode(t *testing.T) {
	t.Parallel()
	analyzer := newAnalyzer(staleCensus, rowMessages)
	if err := analyzer.Flags.Set("stale", "true"); err != nil {
		t.Fatal(err)
	}
	got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "stale"), analyzer, linttest.Unmatched, "github.com/sjawhar/envoy/...")
	linttest.Expect(t, got,
		busPass+`internal/bus/kv.go:1: textreaders: messages.txt names internal/bus/kv.go as a writer of "envoy nats", and it holds no string with that text`,
		apiTestPass+`internal/dispatch/api/converted_test.go:1: textreaders: internal/dispatch/api/converted_test.go's entry "msg=\"dispatch: listening\"" of textreaders.TextReaders admits no raw read`,
		apiTestPass+`internal/dispatch/api/converted_test.go:1: textreaders: internal/dispatch/api/converted_test.go's entry "msg=\"dispatch: starting\"" of textreaders.TextReaders counts 2 raw reads of the server's text form, and the file holds 1`,
		apiTestPass+`internal/dispatch/api/ignored_test.go:16: textreaders: internal/dispatch/api/ignored_test.go reads the server's text form raw`,
		apiTestPass+`internal/dispatch/api/ignored_test.go:3: textreaders: internal/dispatch/api/ignored_test.go's entry "msg=\"dispatch: request\"" of textreaders.TextReaders admits no raw read`,
		apiPass+`internal/dispatch/api/ignored_test.go:16: textreaders: internal/dispatch/api/ignored_test.go reads the server's text form raw`,
		apiPass+`internal/dispatch/api/ignored_test.go:3: textreaders: internal/dispatch/api/ignored_test.go's entry "msg=\"dispatch: request\"" of textreaders.TextReaders admits no raw read`,
		apiExternalPass+`internal/dispatch/api/external_test.go:1: textreaders: internal/dispatch/api/external_test.go's entry "msg=\"dispatch: listening\"" of textreaders.TextReaders admits no raw read`,
		reconcilePass+`internal/dispatch/cireconcile/cireconcile.go:3: textreaders: messages.txt names internal/dispatch/cireconcile as a writer of "ci reconcile", and it holds no string with that text`,
		censusPass+`internal/forcedorder/forcedorder.go:14: textreaders: internal/forcedorder/forcedorder.go reads the server's text form raw`,
		censusPass+`internal/forcedorder/forcedorder.go:7: textreaders: internal/forcedorder/forcedorder.go's entry "msg=\"dispatch: request\"" of textreaders.TextReaders admits no raw read`,
		censusPass+`internal/lint/textreaders/census.go:4: textreaders: internal/dispatch/api/gone_test.go is an entry of textreaders.TextReaders, and the module holds no such file`,
		censusPass+`internal/lint/textreaders/census.go:4: textreaders: internal/dispatch/gone/gone_test.go is an entry of textreaders.TextReaders, and the module holds no such file`,
	)
}

// A file the build leaves out is compiled by a linux tag set on the vet's architecture with the
// vet's toolchain, and so judged there, where its name's GOOS and GOARCH are linux's and that
// architecture's and some choice of its own tags satisfies its constraint, with unix, gc and cgo
// true, race, msan, asan, ignore, boringcrypto, gccgo and odatrace false, and a go1.N tag true where
// the toolchain's release tags hold it; otherwise no set compiles it, and it is read by its syntax.
func TestAFileNoTagSetCompilesIsReadBySyntax(t *testing.T) {
	t.Parallel()
	toolchain := []string{"go1.1", "go1.2", "go1.21", "go1.27"}
	for _, row := range []struct {
		name, constraint, goarch string
		built                    bool
	}{
		{"tagged_test.go", "multiprocess", "arm64", true},
		{"either_test.go", "e2e && !multiprocess", "arm64", true},
		{"unix_test.go", "unix && gc && cgo", "arm64", true},
		{"not_unix_test.go", "!unix", "arm64", false},
		{"not_linux_test.go", "!linux", "arm64", false},
		{"race_test.go", "race", "arm64", false},
		{"odatrace_test.go", "odatrace", "arm64", false},
		{"generator.go", "ignore", "arm64", false},
		{"sanitized_test.go", "msan || asan || boringcrypto || gccgo", "arm64", false},
		{"probe_darwin.go", "", "arm64", false},
		{"probe_amd64.go", "", "arm64", false},
		{"probe_amd64.go", "", "amd64", true},
		{"probe_linux_arm64.go", "", "arm64", true},
		{"amd64_only_test.go", "amd64", "arm64", false},
		{"released_test.go", "go1.21", "arm64", true},
		{"unreleased_test.go", "go1.99", "arm64", false},
		{"before_test.go", "!go1.99", "arm64", true},
		{"unreleased_or_tagged_test.go", "go1.99 || multiprocess", "arm64", true},
	} {
		source := "package api\n"
		if row.constraint != "" {
			source = "//go:build " + row.constraint + "\n\n" + source
		}
		file, err := parser.ParseFile(token.NewFileSet(), row.name, source, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		if got := builtBySomeSet(row.name, file, row.goarch, toolchain); got != row.built {
			t.Errorf("%s (//go:build %s) on %s is compiled by a tag set: %t, want %t", row.name, row.constraint, row.goarch, got, row.built)
		}
	}
}

// Each case of testdata/cases.txt, which scripts/text-readers.test.ts judges too, is a raw read or
// none as the case says, judged as the analyzer judges a test file that holds it as one string's
// value, whose own lines are those it is beside, with the server's messages of messages.txt.
func TestEachSharedCaseIsJudgedAsItSays(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(filepath.Join(analysistest.TestData(), "cases.txt"))
	if err != nil {
		t.Fatal(err)
	}
	judging := rule{messages: Messages, rawRead: rawReadOf(Messages)}
	for number, line := range strings.Split(strings.TrimRight(string(text), "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, value, ok := strings.Cut(line, "\t")
		if !ok || kind != "read" && kind != "none" {
			t.Fatalf("cases.txt:%d is no \"read\" or \"none\", a tab and a value: %q", number+1, line)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "case_test.go", "package cases\n\nvar value = "+strconv.Quote(value)+"\n", parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}}
		if _, err := new(types.Config).Check("cases", fset, []*ast.File{file}, info); err != nil {
			t.Fatal(err)
		}
		reported := false
		pass := &analysis.Pass{Analyzer: Analyzer, Fset: fset, Report: func(analysis.Diagnostic) { reported = true }}
		judging.judge(pass, heldFile{file, "case_test.go", info})
		if reported != (kind == "read") {
			t.Errorf("cases.txt:%d: %q is judged a raw read: %t, want %t", number+1, value, reported, kind == "read")
		}
	}
}

// Each entry of TextReaders names its class, the evidence of it and a count of at least one read.
func TestEveryEntryHasItsClassEvidenceAndCount(t *testing.T) {
	t.Parallel()
	for file, texts := range TextReaders {
		for text, entry := range texts {
			if entry.Class < ChangesWithTheFormat || entry.Class > OwnLogger || entry.Evidence == "" || entry.Reads < 1 {
				t.Errorf("TextReaders' entry %s %q has class %d, evidence %q and count %d, want a class of 1 to 3, its evidence and a count of 1 or more", file, text, entry.Class, entry.Evidence, entry.Reads)
			}
		}
	}
}

// Each writer messages.txt names is a file or a directory of the module, so a writer that was
// moved or deleted fails here rather than leaving a message no writer names. go test runs this in
// internal/lint/textreaders, and under Bazel a file is there only where the census part's data
// holds it.
func TestEveryWriterOfAMessageIsInTheModule(t *testing.T) {
	t.Parallel()
	for _, message := range Messages {
		for _, writer := range message.Writers {
			if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(writer))); err != nil {
				t.Errorf("messages.txt's %s names %s, which is no file or directory of the module: %v", message.Text, writer, err)
			}
		}
	}
}

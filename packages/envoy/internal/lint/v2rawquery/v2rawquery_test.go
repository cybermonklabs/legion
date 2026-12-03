package v2rawquery

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

// serverFile is the testdata's file of api's handlers, whose functions the rows' census names.
const serverFile = "internal/dispatch/api/server.go"

// census is the rows' census: the decoder a reader, the writer only linkSuccessor builds, the
// index and listIssues, each of the testdata's api.
var census = Census{
	Readers:       []Exception{{Function{serverFile, "v2Decoder.readQuery"}, "the decoder"}},
	V1OnlyWriters: []V1OnlyWriter{{Writer: "successorWriter", BuiltBy: Function{serverFile, "linkSuccessor"}, Reason: "only a /api/v1 chain"}},
	Index:         Function{serverFile, "server.getRouteIndexV2"},
	V1Reader:      Function{serverFile, "server.listIssues"},
}

// roots are the testdata's roots that hold api: a main package, a test package whose test imports
// api, and api's own test variant, whose test file declares a route.
var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/apitest", "github.com/sjawhar/envoy/internal/dispatch/api"}

// rootNames are the roots as reported names their passes.
var rootNames = []string{"cmd/server", "internal/dispatch/api [internal/dispatch/api.test]", "internal/dispatch/apitest [internal/dispatch/apitest.test]"}

// reads are the reads of the raw query the rule reports over the testdata with the rows' census,
// each at its line of server.go, as each root reports it.
func reads(root string) []string {
	at := func(line int, message string) string {
		return fmt.Sprintf("%s: %s:%d: v2rawquery: %s", root, serverFile, line, message)
	}
	return []string{
		at(37, "the function literal at internal/dispatch/api/server.go:37 in api.server.getRouteIndexV2 reads the raw query (Form), and a /api/v2 handler reaches it"),
		at(43, "api.server.listUsersV2 reads the raw query (Query), and a /api/v2 handler reaches it"),
		at(47, "api.pageSize reads the raw query (FormValue), and a /api/v2 handler reaches it"),
		at(52, "api.shared reads the raw query (RawQuery), and a /api/v2 handler reaches it"),
		at(55, "api.stray reads the raw query (Query), and no handler reaches it: list it in v2rawquery.RawQueryReaders"),
	}
}

// The rule of the deleted TestNoV2HandlerReadsTheRawQuery, in each root that holds api: a read
// the index's handler hands a call in a function literal, the plant of the deleted rule in
// listUsersV2, a read of a helper a /api/v2 handler calls, one a /api/v1 handler and a /api/v2 one
// both reach, and one no handler reaches are reported where they are. What the rule leaves is
// not: the decoder the census lists, a /api/v1 handler's read, a test hook's, the read of a row
// of the INFRA-979 tree, the read of a method of a writer only a /api/v1 chain builds, which a
// /api/v2 handler's WriteHeader would reach through http.ResponseWriter, and a route and a read
// that api's own test file declares.
func TestEachRawQueryReadAV2HandlerReachesIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range rootNames {
		want = append(want, reads(root)...)
	}
	slices.Sort(want)
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(census), roots...), want...)
}

// Each census check: a reader the census lists that reads no raw query (each), and one that is
// gone, reported at its declaration and at api's clause; a writer built by a function the census
// does not hold it to, at the build, with that builder a /api/v2 handler reaches; a writer no
// function builds, at its builder; and a /api/v1 reader the other handlers do not reach (stray).
func TestAStaleEntryOfACensusIsReported(t *testing.T) {
	t.Parallel()
	stale := Census{
		Readers: []Exception{
			{Function{serverFile, "v2Decoder.readQuery"}, "the decoder"},
			{Function{serverFile, "server.each"}, "reads nothing"},
			{Function{serverFile, "server.gone"}, "is gone"},
		},
		V1OnlyWriters: []V1OnlyWriter{
			{Writer: "successorWriter", BuiltBy: Function{serverFile, "pageSize"}, Reason: "held to another"},
			{Writer: "nobodyWriter", BuiltBy: Function{serverFile, "linkSuccessor"}, Reason: "built by none"},
		},
		Index:    Function{serverFile, "server.getRouteIndexV2"},
		V1Reader: Function{serverFile, "stray"},
	}
	at := func(file string, line int, message string) string {
		return fmt.Sprintf("cmd/server: internal/dispatch/api/%s:%d: v2rawquery: %s", file, line, message)
	}
	want := append(reads("cmd/server"),
		at("routes_table.go", 3, "v2rawquery.RawQueryReaders lists api.server.gone, which reads no raw query"),
		at("server.go", 47, "a /api/v2 handler reaches api.pageSize, which builds successorWriter: a /api/v2 answer may go through it, so v2rawquery.V1OnlyWriters cannot name it (held to another)"),
		at("server.go", 49, "v2rawquery.RawQueryReaders lists api.server.each, which reads no raw query"),
		at("server.go", 55, "the rule does not reach api.stray (v2rawquery.V1Reader), a /api/v1 handler that reads the raw query"),
		at("server.go", 69, "v2rawquery.V1OnlyWriters names nobodyWriter, which no function of package api builds"),
		at("server.go", 71, "api.linkSuccessor builds a successorWriter at internal/dispatch/api/server.go:71, which v2rawquery.V1OnlyWriters holds to api.pageSize (held to another)"),
	)
	slices.Sort(want)
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(stale), "github.com/sjawhar/envoy/cmd/server"), want...)
}

// A rule that reaches no index from the /api/v2 handlers says so and judges nothing more, since it
// would pass by seeing nothing: with the index named as listIssues, a /api/v1 handler, it reports
// that at listIssues' declaration alone.
func TestAnIndexTheRuleDoesNotReachStopsIt(t *testing.T) {
	t.Parallel()
	unreached := census
	unreached.Index = Function{serverFile, "server.listIssues"}
	expect(t, reported(t, analysistest.TestData(), newAnalyzer(unreached), "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/server.go:17: v2rawquery: the rule reads 2 /api/v2 handlers and does not reach api.server.listIssues, GET /api/v2's (v2rawquery.Index)")
}

// A route table the reader cannot read whole is reported, at the root's own package clause where
// the function the reader misses has no place of its own (its // want row); and a table with no
// /api/v2 handler is reported at api's clause, where the index is gone.
func TestATableTheReaderCannotReadIsReported(t *testing.T) {
	t.Parallel()
	expect(t, reported(t, filepath.Join(analysistest.TestData(), "noroutes"), Analyzer, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/api.go:3: v2rawquery: the rule reads 0 /api/v2 handlers and does not reach api.server.getRouteIndexV2, GET /api/v2's (v2rawquery.Index)")
}

// Each function the censuses name is in a file of the module, packages/envoy, so an entry whose
// file was moved or deleted fails here rather than in no root at all.
func TestEveryEntryNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	entries := []Function{Index, V1Reader}
	for _, reader := range RawQueryReaders {
		entries = append(entries, reader.Function)
	}
	for _, writer := range V1OnlyWriters {
		entries = append(entries, writer.BuiltBy)
	}
	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(entry.File))); err != nil {
			t.Errorf("%s names %s, which is no file of the module: %v", entry.Name, entry.File, err)
		}
	}
}

// recorder takes analysistest's complaints in place of a *testing.T, so a test can judge a
// diagnostic that analysistest cannot match to a // want row: one a root reports in a file of
// another package, or in a file of its own that a package of the run shares with it.
type recorder struct {
	complaints []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.complaints = append(r.complaints, fmt.Sprintf(format, args...))
}

// reported runs a over patterns of dir, holding each // want row of a pass's own files as
// analysistest holds it, and returns each other diagnostic as "<pass>: <file>:<line>: <message>",
// the pass named by its package's ID and the file by its path in the module, each less the
// module's path, sorted. A diagnostic no // want row matches is one analysistest calls
// unexpected; each such complaint is taken as that diagnostic, and any other complaint fails the
// test. api's own test variant, a root, reports in api's files, which the plain api pass of the
// same run reads too, so those rows are held here rather than by // want rows the plain pass would
// miss.
func reported(t *testing.T, dir string, a *analysis.Analyzer, patterns ...string) []string {
	t.Helper()
	var complaints recorder
	results := analysistest.Run(&complaints, dir, a, patterns...)
	module := filepath.Join(dir, "src", "github.com", "sjawhar", "envoy")
	unexpected := map[string]int{}
	for _, complaint := range complaints.complaints {
		unexpected[complaint]++
	}
	var got []string
	for _, result := range results {
		if result.Pass == nil {
			continue
		}
		for _, diagnostic := range result.Diagnostics {
			at := result.Pass.Fset.Position(diagnostic.Pos)
			gopath := filepath.ToSlash(strings.TrimPrefix(at.Filename, filepath.Join(dir, "src")+string(filepath.Separator)))
			complaint := fmt.Sprintf("%s:%d:%d: unexpected diagnostic: %s", gopath, at.Line, at.Column, diagnostic.Message)
			if unexpected[complaint] == 0 {
				continue
			}
			unexpected[complaint]--
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			pass := strings.ReplaceAll(result.Action.Package.ID, "github.com/sjawhar/envoy/", "")
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", pass, filepath.ToSlash(file), at.Line, diagnostic.Message))
		}
	}
	for complaint, count := range unexpected {
		if count > 0 {
			t.Errorf("analysistest: %s", complaint)
		}
	}
	slices.Sort(got)
	return got
}

// expect holds got to want, line by line, each line of want the start of its line of got.
func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	matches := len(got) == len(want)
	for index := range want {
		if !matches {
			break
		}
		matches = strings.HasPrefix(got[index], want[index])
	}
	if !matches {
		t.Errorf("the roots report\n\t%s\nwant lines starting\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}
}

package v2rawquery

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// serverFile is the testdata's file of api's handlers, whose functions the rows' census names, and
// moreFile the file of the handler that parses the form, the session's reader and a writer the
// census does not name; recoveryFile holds the writer factories of the routes a Recovery binding
// serves, and formsFile the handler that clears the form.
const (
	serverFile   = "internal/dispatch/api/server.go"
	moreFile     = "internal/dispatch/api/server_more.go"
	recoveryFile = "internal/dispatch/api/server_recovery.go"
	formsFile    = "internal/dispatch/api/server_forms.go"
)

// census is the rows' census: the decoder and readSession readers, the writer only linkSuccessor
// builds, the index and listIssues, each of the testdata's api.
var census = Census{
	Readers:       []Exception{{Function{serverFile, "v2Decoder.readQuery"}, "the decoder"}, {Function{moreFile, "readSession"}, "the session"}},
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
// each at its line of server.go or server_more.go, as each root reports it.
func reads(root string) []string {
	at := func(file string, line int, message string) string {
		return fmt.Sprintf("%s: %s:%d: v2rawquery: %s", root, file, line, message)
	}
	return []string{
		at(serverFile, 37, "the function literal at internal/dispatch/api/server.go:37 in api.server.getRouteIndexV2 reads the raw query (Form), and a /api/v2 handler reaches it"),
		at(serverFile, 43, "api.server.listUsersV2 reads the raw query (Query), and a /api/v2 handler reaches it"),
		at(serverFile, 47, "api.pageSize reads the raw query (FormValue), and a /api/v2 handler reaches it"),
		at(serverFile, 52, "api.shared reads the raw query (RawQuery), and a /api/v2 handler reaches it"),
		at(serverFile, 55, "api.stray reads the raw query (Query), and no handler reaches it: list it in v2rawquery.RawQueryReaders"),
		at(moreFile, 8, "api.server.readFormsV2 reads the raw query (ParseForm), and a /api/v2 handler reaches it"),
		at(moreFile, 25, "api.queryWriter.WriteHeader reads the raw query (RawQuery), and a /api/v2 handler reaches it"),
		at(recoveryFile, 25, "the function literal at internal/dispatch/api/server_recovery.go:24 in api.server.createUploadV2 reads the raw query (FormValue), and a /api/v2 handler reaches it"),
		at(formsFile, 10, "api.server.clearFormV2 reads the raw query (Form), and a /api/v2 handler reaches it"),
		at(formsFile, 11, "api.server.clearFormV2 reads the raw query (Form), and a /api/v2 handler reaches it"),
		at(formsFile, 12, "api.server.clearFormV2 reads the raw query (RawQuery), and a /api/v2 handler reaches it"),
	}
}

// In each root that holds api: a read
// the index's handler hands a call in a function literal, the plant in
// listUsersV2, a read of a helper a /api/v2 handler calls, one a /api/v1 handler and a /api/v2 one
// both reach, one no handler reaches, a /api/v2 handler's ParseForm, the read of a method of a
// writer the census does not name, which a /api/v2 handler's WriteHeader reaches through
// http.ResponseWriter, the read in the function literal a /api/v2 row's Recovery binding's writer
// factory returns, which serves the row, and a /api/v2 handler's index of the form on the left of
// an assignment, its assignment of another value to the form and of an empty raw query, are
// reported where they are. What the rule leaves is not: the decoder the census lists, a read in a
// function literal of a reader the census lists, a /api/v1 handler's read, the read of the literal
// a /api/v1 route's binding returns, a test hook's, the read of a row of the INFRA-979 tree, the
// read of a method of a writer only a /api/v1 chain builds, a /api/v2 handler's clearing of the
// form with nil, alone or beside another field, and a route and a read that api's own test file
// declares.
func TestEachRawQueryReadAV2HandlerReachesIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range rootNames {
		want = append(want, reads(root)...)
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Unmatched, roots...), want...)
}

// Each census check: a reader the census lists that reads no raw query (each), and one that is
// gone, reported at its declaration and at api's clause; a writer built by a function the census
// does not hold it to, at the build, with that builder a /api/v2 handler reaches; a writer no
// function builds, at its builder; and a /api/v1 reader the other handlers do not reach (stray).
// readSession, which this census does not list, is reported at the read in its function literal.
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
		at("server_more.go", 14, "the function literal at internal/dispatch/api/server_more.go:14 in api.readSession reads the raw query (Query), and a /api/v2 handler reaches it"),
	)
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(stale), linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"), want...)
}

// A rule that reaches no index from the /api/v2 handlers says so and judges nothing more, since it
// would pass by seeing nothing: with the index named as listIssues, a /api/v1 handler, it reports
// that at listIssues' declaration alone.
func TestAnIndexTheRuleDoesNotReachStopsIt(t *testing.T) {
	t.Parallel()
	unreached := census
	unreached.Index = Function{serverFile, "server.listIssues"}
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(unreached), linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"),
		"cmd/server: internal/dispatch/api/server.go:17: v2rawquery: the rule reads 5 /api/v2 handlers and does not reach api.server.listIssues, GET /api/v2's (v2rawquery.Index)")
}

// A route declaration whose method, pattern, handler, test-hook mark, versions or INFRA-979 mark
// the route reader cannot read is reported at that field, one row each.
func TestAFieldTheReaderCannotReadIsReported(t *testing.T) {
	t.Parallel()
	unread := Census{
		Index:    Function{serverFile, "server.getRouteIndexV2"},
		V1Reader: Function{serverFile, "server.listIssues"},
	}
	at := func(line int, field, why string) string {
		return fmt.Sprintf("cmd/server: internal/dispatch/api/routes_table.go:%d: v2rawquery: the route reader cannot read the %s of a route of package api (%s), so the rule cannot tell whether the route is a /api/v2 one or what serves it", line, field, why)
	}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "unread"), newAnalyzer(unread), linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"),
		at(49, "Method", "a Method that is no Method constant of net/http"),
		at(51, "Pattern", "a Pattern that is neither a string literal nor a string constant"),
		at(53, "Handler", "a Handler that is no method of package api, as (*server).name or s.name writes one"),
		at(55, "TestHook", "a TestHook that is no constant"),
		at(58, "Versions", "Versions that are no constant, or a package api that declares no constant onlyV2 to compare them with"),
		at(62, "OfINFRA979", "an OfINFRA979 that is no constant"),
	)
}

// A route table the reader cannot read whole is reported, at the root's own package clause where
// the function the reader misses has no place of its own (its // want row); and a table with no
// /api/v2 handler is reported at api's clause, where the index is gone.
func TestATableTheReaderCannotReadIsReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "noroutes"), Analyzer, linttest.Unmatched, "github.com/sjawhar/envoy/cmd/server"),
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
		linttest.RequireFiles(t, entry.Name, entry.File)
	}
}

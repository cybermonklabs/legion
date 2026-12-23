package v2rawquery

import (
	"fmt"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	serverFile = "internal/dispatch/api/server.go"
	moreFile   = "internal/dispatch/api/server_more.go"
)

var census = Census{
	Readers:       []Exception{{Function{serverFile, "v2Decoder.readQuery"}, "the decoder"}, {Function{moreFile, "readSession"}, "the session"}},
	V1OnlyWriters: []V1OnlyWriter{{Writer: "successorWriter", BuiltBy: Function{serverFile, "linkSuccessor"}, Reason: "only a /api/v1 chain"}},
	Index:         Function{serverFile, "server.getRouteIndexV2"},
	V1Reader:      Function{serverFile, "server.listIssues"},
}

var roots = []string{"github.com/sjawhar/envoy/cmd/server", "github.com/sjawhar/envoy/internal/dispatch/apitest", "github.com/sjawhar/envoy/internal/dispatch/api"}

var rootNames = []string{"cmd/server", "internal/dispatch/api [internal/dispatch/api.test]", "internal/dispatch/apitest [internal/dispatch/apitest.test]"}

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
	}
}

// In each root that holds api: a read
// the index's handler hands a call in a function literal, the plant in
// listUsersV2, a read of a helper a /api/v2 handler calls, one a /api/v1 handler and a /api/v2 one
// both reach, one no handler reaches, a /api/v2 handler's ParseForm, and the read of a method of a
// writer the census does not name, which a /api/v2 handler's WriteHeader reaches through
// http.ResponseWriter, are reported where they are. What the rule leaves is not: the decoder the
// census lists, a read in a function literal of a reader the census lists, a /api/v1 handler's
// read, a test hook's, the read of a row of the INFRA-979 tree, the read of a method of a writer
// only a /api/v1 chain builds, and a route and a read that api's own test file declares.
func TestEachRawQueryReadAV2HandlerReachesIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range rootNames {
		want = append(want, reads(root)...)
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Unmatched, roots...), want...)
}

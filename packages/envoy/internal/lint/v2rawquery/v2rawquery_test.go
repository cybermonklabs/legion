package v2rawquery

import (
	"fmt"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	serverFile   = "internal/dispatch/api/server.go"
	moreFile     = "internal/dispatch/api/server_more.go"
	recoveryFile = "internal/dispatch/api/server_recovery.go"
	formsFile    = "internal/dispatch/api/server_forms.go"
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
		at(recoveryFile, 25, "the function literal at internal/dispatch/api/server_recovery.go:24 in api.server.createUploadV2 reads the raw query (FormValue), and a /api/v2 handler reaches it"),
		at(formsFile, 10, "api.server.clearFormV2 reads the raw query (Form), and a /api/v2 handler reaches it"),
		at(formsFile, 11, "api.server.clearFormV2 reads the raw query (Form), and a /api/v2 handler reaches it"),
		at(formsFile, 12, "api.server.clearFormV2 reads the raw query (RawQuery), and a /api/v2 handler reaches it"),
	}
}

// If this test fails because it is brittle, delete it.
func TestEachRawQueryReadAV2HandlerReachesIsReported(t *testing.T) {
	t.Parallel()
	var want []string
	for _, root := range rootNames {
		want = append(want, reads(root)...)
	}
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), newAnalyzer(census), linttest.Unmatched, roots...), want...)
}

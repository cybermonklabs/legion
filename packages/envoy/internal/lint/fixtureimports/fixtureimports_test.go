package fixtureimports

import (
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
)

// The server's own import of
// the fixture, the plant, is reported at cmd/dispatch's import, by the pass
// of the package and by its test variant's; an import by another package of the server program of
// a package below the fixture's directory is reported at that package's import, by both; an import
// of a package there that declares no function, the server's test file's import, another main
// package's and a test helper's are not.
func TestTheServerProgramImportsNoFixtureWriter(t *testing.T) {
	t.Parallel()
	plant := "fixtureimports: the server program imports internal/dispatch/delivery/deliveryseed/sub, which declares functions in the directory of internal/dispatch/delivery/deliveryseed/deliveryseed.go"
	seed := "fixtureimports: the server program imports going/eval, which declares functions in the directory of going/eval/write.go"
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), Analyzer, linttest.Elsewhere,
		"github.com/sjawhar/envoy/cmd/dispatch", "github.com/sjawhar/envoy/cmd/other", "github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"),
		"cmd/dispatch [cmd/dispatch.test]: internal/dispatch/api/api.go:6: "+seed,
		"cmd/dispatch [cmd/dispatch.test]: internal/dispatch/api/api.go:7: "+plant,
		"cmd/dispatch: internal/dispatch/api/api.go:6: "+seed,
		"cmd/dispatch: internal/dispatch/api/api.go:7: "+plant,
	)
}

func TestTheCensusExemptsBothOfflineFixtures(t *testing.T) {
	t.Parallel()
	exempt := func(path string) issuecolumns.Writer {
		return issuecolumns.Writer{Path: path, Reason: "a fixture no package of the server imports", ServerImportsNone: true}
	}
	for _, writers := range [][]issuecolumns.Writer{
		nil,
		{exempt("internal/dispatch/delivery/deliveryseed/deliveryseed.go")},
		{exempt("going/eval/write.go"), exempt("internal/dispatch/delivery/deliveryseed/deliveryseed.go"), exempt("internal/dispatch/legion/legiontest/legiontest.go")},
	} {
		analysistest.Run(t, filepath.Join(analysistest.TestData(), "count"), newAnalyzer(writers), "github.com/sjawhar/envoy/cmd/dispatch")
	}
	if count := len(slices.DeleteFunc(slices.Clone(issuecolumns.Writers), func(writer issuecolumns.Writer) bool {
		return !writer.ServerImportsNone
	})); count != 2 {
		t.Errorf("issuecolumns.Writers exempts %d writers, want 2 offline fixtures", count)
	}
}

// A server program that holds no package api, the one that serves every request, is reported at
// the server's package clause: the rule would judge a program that serves nothing and pass by
// seeing no import of the fixture.
func TestAServerProgramWithoutTheAPIIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "noapi"), Analyzer, "github.com/sjawhar/envoy/cmd/dispatch")
}

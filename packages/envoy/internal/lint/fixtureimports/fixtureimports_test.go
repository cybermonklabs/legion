package fixtureimports

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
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

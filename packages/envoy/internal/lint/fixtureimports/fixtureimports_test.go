package fixtureimports

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func TestTheServerProgramImportsNoFixtureWriter(t *testing.T) {
	t.Parallel()
	fixture := "fixtureimports: the server program imports internal/dispatch/issuelist/issuestore/sub, which declares functions in the directory of internal/dispatch/issuelist/issuestore/seed.go"
	seed := "fixtureimports: the server program imports going/eval, which declares functions in the directory of going/eval/write.go"
	linttest.Expect(t, linttest.Reported(t, analysistest.TestData(), Analyzer, linttest.Elsewhere,
		"github.com/sjawhar/envoy/cmd/dispatch", "github.com/sjawhar/envoy/cmd/other", "github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"),
		"cmd/dispatch [cmd/dispatch.test]: internal/dispatch/api/api.go:4: "+seed,
		"cmd/dispatch [cmd/dispatch.test]: internal/dispatch/api/api.go:5: "+fixture,
		"cmd/dispatch: internal/dispatch/api/api.go:4: "+seed,
		"cmd/dispatch: internal/dispatch/api/api.go:5: "+fixture,
	)
}

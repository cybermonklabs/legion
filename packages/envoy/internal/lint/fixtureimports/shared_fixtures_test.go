package fixtureimports

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/formgate"
	"github.com/sjawhar/envoy/internal/lint/indexwriters"
	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
	"github.com/sjawhar/envoy/internal/lint/itemwriters"
	"github.com/sjawhar/envoy/internal/lint/projectionwrites"
	"github.com/sjawhar/envoy/internal/lint/storewriters"
	"github.com/sjawhar/envoy/internal/lint/threadwrites"
)

func TestSharedFixturesDoNotBecomeProductionWriters(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	controls := []string{"internal/dispatch/refs/refstestextra", "internal/dispatch/refs/unregisteredtest", "internal/dispatch/refs/refstest/sub"}
	roots := []string{module + "cmd/writer-controls", module + "internal/dispatch/refs/refstest"}
	for _, path := range controls {
		roots = append(roots, module+path)
	}
	for _, test := range []struct {
		analyzer *analysis.Analyzer
		messages []string
	}{
		{formgate.Analyzer, []string{"writes a statement that opens an ask"}},
		{indexwriters.Analyzer, []string{`writes "insert into comments"`, `writes "graphstore.Write"`}},
		{issuecolumns.Analyzer, []string{"writes an issue's status, labels or parent"}},
		{itemwriters.Analyzer, []string{"writes an item row"}},
		{projectionwrites.Analyzer, []string{"which no store write reaches", "writers of comments the rule names"}},
		{storewriters.Analyzer, []string{"writes the store with a statement of its own", "writes the store (graphstore.Write"}},
		{threadwrites.Analyzer, []string{"insert asks writes into a thread", "insert comments writes into a thread", "insert messages writes into a thread"}},
	} {
		t.Run(test.analyzer.Name, func(t *testing.T) {
			got := linttest.Reported(t, filepath.Join(analysistest.TestData(), "shared"), test.analyzer,
				func(*analysis.Pass, analysis.Diagnostic, bool) bool { return true }, roots...)
			for _, diagnostic := range got {
				allowed := false
				for _, path := range controls {
					allowed = allowed || strings.Contains(diagnostic, ": "+path+"/seed.go:")
				}
				if !allowed {
					t.Errorf("unexpected diagnostic outside production controls: %s", diagnostic)
				}
			}
			for _, path := range controls {
				for _, message := range test.messages {
					found := false
					for _, diagnostic := range got {
						found = found || strings.Contains(diagnostic, ": "+path+"/seed.go:") && strings.Contains(diagnostic, message)
					}
					if !found {
						t.Errorf("no diagnostic containing %q for unregistered writer %s; got %q", message, path, got)
					}
				}
			}
		})
	}
}

func TestSharedFixturesRejectOrdinarySourceImports(t *testing.T) {
	t.Parallel()
	const module = "github.com/sjawhar/envoy/"
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "shared"), Analyzer,
		linttest.Unmatched, module+"cmd/writer-controls", module+"internal/consumer", module+"internal/testconsumer"),
		"cmd/writer-controls: cmd/writer-controls/main.go:4: fixtureimports: a non-test file imports the shared test fixture github.com/sjawhar/envoy/internal/dispatch/refs/refstest",
		"internal/consumer: internal/consumer/consumer.go:3: fixtureimports: a non-test file imports the shared test fixture github.com/sjawhar/envoy/internal/dispatch/refs/refstest",
	)
}

func TestSharedFixturesRejectImportsWithoutDeclaredFunctions(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "constants"), Analyzer,
		linttest.Unmatched, "github.com/sjawhar/envoy/cmd/constant-consumer"),
		"cmd/constant-consumer: cmd/constant-consumer/main.go:3: fixtureimports: a non-test file imports the shared test fixture github.com/sjawhar/envoy/internal/dispatch/refs/refstest",
	)
}

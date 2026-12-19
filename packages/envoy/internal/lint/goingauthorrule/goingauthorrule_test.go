package goingauthorrule_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/goingauthorrule"
)

// apiPackage is the package of the going routes.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// A func goingActorNamesSomebody in the going routes (the plant) is reported, and so is each call
// of graphstore.ProvesAuthor there, each call of graphstore.NamesCredential there beyond the one,
// and each call of graphstore.ProvesAuthor in route_callers.go beyond the one; the run's owner's
// one call, callerAuthor's one call, a call a comment names and a method of the copy's name are
// not.
func TestACopyOfTheAuthorRuleIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), goingauthorrule.Analyzer, apiPackage)
}

// A call a file no longer makes is reported at the function that held it (goingRunIsTheCallers),
// or at the file's package clause where that function is gone (callerKind.facts, which a method
// of another type of the same name is not), and a package with neither going_routes.go nor
// route_callers.go, each at its first file's package clause.
func TestAMissingCallIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "missing"), goingauthorrule.Analyzer, apiPackage)
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "nofile"), goingauthorrule.Analyzer, apiPackage)
}

package goingauthorrule_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/goingauthorrule"
)

// apiPackage is the package of the going routes.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// The rule of the deleted source-reading part of requireOneAuthorRule
// (TestNoReadAnswersANodeTheActingPersonMayNotSee): a func goingActorNamesSomebody in the going
// routes (the plant) is reported, and so is each call of graphstore.ProvesAuthor or
// graphstore.NamesCredential beyond the one; the asker's one call, the run's owner's one call, a
// call a comment names and a method of the copy's name are not.
func TestACopyOfTheAuthorRuleIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), goingauthorrule.Analyzer, apiPackage)
}

// A call the going routes no longer make is reported at the function that held it (goingAsker), or
// at the file's package clause where that function is gone too (goingRunIsTheCallers), and a
// package with no going_routes.go at its first file's package clause.
func TestAMissingCallIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "missing"), goingauthorrule.Analyzer, apiPackage)
	analysistest.Run(t, filepath.Join(analysistest.TestData(), "nofile"), goingauthorrule.Analyzer, apiPackage)
}

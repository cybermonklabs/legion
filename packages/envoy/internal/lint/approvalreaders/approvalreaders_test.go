package approvalreaders

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// testAnchors is the inventory of the tree at testdata: an anchor in each declaration and file
// the tree allows, and two that list nothing.
var testAnchors = []Anchor{
	{"G1", "envoy/internal/dispatch/model/model.go", "type MyReviewRow struct {"},
	{"G2", "envoy/internal/dispatch/docs/approval_review.go", "const ReviewColumns ="},
	{"G6", "envoy/internal/dispatch/docs/ledger.go", "type Ledger struct {"},
	{"G4", "envoy/internal/dispatch/api/display_trees.go", "type artifactReviewRead struct {"},
	{"G7", "envoy/internal/dispatch/api/display_trees.go", "func approvalOrigin(newest model.ArtifactReview) int {"},
	{"G3", "envoy/internal/dispatch/api/display_trees.go", "approvalFacts struct {"},
	{"G3", "envoy/internal/dispatch/api/reviews.go", "func (s *server) loadReviews("},
	{"G9", "envoy/internal/dispatch/api/reviews.go", "func (s *server) gone("},
	{"G10", "envoy/internal/dispatch/api/reviews.go", ""},
}

// A declaration that holds the review where no anchor stands is reported: a type that reaches it
// through a named type of the module (MyReviewsResponse, through MyReviewRow; a struct of a
// *docs.Ledger, through its map), an alias of it, a variable of another module's generic type of
// it, of an anonymous struct, a channel or an array of it, a function's parameter, its result, a
// parameter of a function type of it, a literal of it, and a spec of a declaration whose other
// spec holds an anchor. So is a file whose string names the table where no anchor stands: a
// select of it by its bare, quoted and schema-qualified name, its name handed to a function, a
// constant of another package that names it, a variable of another package, under another name
// of the package, that selects from it, and the text of a package Excluded does not name. An
// anchor that cites text its file does not hold, or none, is reported at the file's package
// clause. The review's own declaration, anchored declarations and files, a variable of a
// *docs.Ledger, an index named after the table, a table of another schema, a test file and a
// package under internal/lint are not.
func TestAHolderOrAReaderOfTheReviewWithNoAnchorIsReported(t *testing.T) {
	t.Parallel()
	const dispatch = report.ModulePath + "/internal/dispatch/"
	analysistest.Run(t, analysistest.TestData(), newAnalyzer(testAnchors),
		dispatch+"model", dispatch+"docs", dispatch+"api", dispatch+"asof", dispatch+"inventory", dispatch+"texttree",
		report.ModulePath+"/internal/lint/reviewrule", report.ModulePath+"/internal/other")
}

// Each file Anchors names is a file of the module, so an anchor whose file was moved or deleted
// fails here rather than in the pass of a package that is gone.
func TestEveryAnchorNamesAFileOfTheModule(t *testing.T) {
	t.Parallel()
	for _, anchor := range Anchors {
		relative, ok := strings.CutPrefix(anchor.File, fileRoot)
		if !ok {
			t.Errorf("approvalreaders.Anchors holds anchor %s of %s, which is no file of this module (%s...)", anchor.ID, anchor.File, fileRoot)
			continue
		}
		if _, err := os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(relative))); err != nil {
			t.Errorf("approvalreaders.Anchors holds anchor %s of %s, which is no file of the module: %v", anchor.ID, anchor.File, err)
		}
	}
}

// Each package Excluded names is a package of the module with a non-test Go file, so an entry for
// a package that was moved or deleted fails here.
func TestEveryExcludedPackageIsAPackageOfTheModule(t *testing.T) {
	t.Parallel()
	for path := range Excluded {
		linttest.RequirePackages(t, path)
	}
}

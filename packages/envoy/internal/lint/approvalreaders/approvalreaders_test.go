package approvalreaders

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

func TestPackageAnchors(t *testing.T) {
	const envoy = "github.com/sjawhar/envoy/"
	dir := analysistest.TestData()
	analysistest.Run(t, dir, Analyzer, envoy+"internal/dispatch/missing", envoy+"internal/dispatch/omitted")
	got := linttest.Reported(t, dir, Analyzer, linttest.Unmatched,
		envoy+"internal/dispatch/model", envoy+"internal/dispatch/readers", envoy+"internal/dispatch/malformed")
	const table = "internal/dispatch/readers: internal/dispatch/readers/approvalreaders_exemptions.go:"
	const readers = "internal/dispatch/readers: internal/dispatch/readers/readers.go:"
	linttest.Expect(t, got,
		"internal/dispatch/malformed: internal/dispatch/malformed/approvalreaders_exemptions.go:4: approvalreaders: //approvalreaders:exempt row must hold 3 nonempty strings",
		"internal/dispatch/malformed: internal/dispatch/malformed/readers.go:5: approvalreaders: anchored holds model.ArtifactReview",
		"internal/dispatch/model: internal/dispatch/model/approvalreaders_exemptions.go:4: approvalreaders: approval reader anchor G2 (packages/envoy/internal/dispatch/model/approvalreaders_exemptions.go) cites \"type ArtifactApproval struct{\", which no non-test file of envoy/internal/dispatch/model/ holds",
		table+"10: approvalreaders: an approval reader anchor must name a non-test .go basename or *.go, not \"readers_test.go\"",
		table+"11: approvalreaders: an approval reader anchor must name a non-test .go basename or *.go, not \"itemwriters_exemptions.go\"",
		table+"5: approvalreaders: duplicate approval reader anchor G1 for readers.go \"func anchored(\"",
		table+"6: approvalreaders: approval reader anchor G3 (packages/envoy/internal/dispatch/readers/approvalreaders_exemptions.go) cites \"func gone(\", which envoy/internal/dispatch/readers/readers.go does not hold",
		table+"7: approvalreaders: approval reader anchor G4 for before_move.go names no production file in this package",
		table+"8: approvalreaders: approval reader anchor G5 cites \"func plain\", which stands 2 times in envoy/internal/dispatch/readers/readers.go",
		table+"9: approvalreaders: an approval reader anchor must name a non-test .go basename or *.go, not \"../model/model.go\"",
		readers+"7: approvalreaders: unanchored holds model.ArtifactReview (var r model.ArtifactReview), and no approval reader anchor stands in it",
		"internal/dispatch/readers: internal/dispatch/readers/statements.go:3: approvalreaders: envoy/internal/dispatch/readers/statements.go selects from artifact_reviews",
	)
}

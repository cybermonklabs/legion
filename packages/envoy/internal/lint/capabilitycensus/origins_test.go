package capabilitycensus

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const (
	originsFile = "internal/dispatch/api/origins.go"
	keeperFile  = "internal/dispatch/keeper/keeper.go"
)

// The census reads an error's origin through the forms that hold no other value
// (testdata/origins), so no handler of the tree hands its writer a code the census cannot read:
// a conversion to error, as its operand (answerConversion's errClosed); a call whose arguments are
// another call's results, in package api (answerSpread) and in a summary (keeper.Check); the target
// of errors.As, as its first argument's chain, and the address of a local of an error type, as a
// value of that type made there (refusalNamed, and keeper.BadPointerError.NamedAt's copy, a rule
// where it is made); a value a function literal assigns to a local of the function, in package api
// (answerLiteral) and in a summary (keeper.Viewed); and a field package api writes only with values
// the census reads, which carries those values' origins, each counted where it is made: written
// off every route's walk (bodyLimit.tooLarge, whose 413s are no rule), with a constructor's result
// (answerConflict, conflictOf's 409), and by a two-value assignment whose code a check is given
// (answerReply, checkBlock's 410). A field one of whose writes the census does not read stays
// unread where it is read (handleOpenField, whose field is written through its address).
func TestOriginsAreReadThroughTheirForms(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "origins"), newAnalyzer(held(t, Census{StatusAnswerers: answerers}, "origins")), linttest.Unmatched, apiTree),
		handler(originsFile, 138, "POST /api/v2/origins/conflict", "api.conflictOf", "409 PARENT_STATUS_CONFLICT"),
		handler(originsFile, 166, "POST /api/v2/origins/reply", "api.checkBlock", "410 BLOCK_GONE"),
		handler(originsFile, 17, "POST /api/v2/origins/conversion", "api.server.answerConversion", "409 ISSUE_CLOSED"),
		handler(originsFile, 217, "POST /api/v2/origins/open-field", "api.server.handleOpenField", "a code it cannot read"),
		handler(keeperFile, 22, "POST /api/v2/origins/as-local", "keeper.BadPointerError.NamedAt",
			"400 INVALID_POINTER; beneath it keeper.BadPointerError.NamedAt ("+keeperFile+":22) 400 INVALID_POINTER"),
		handler(keeperFile, 32, "POST /api/v2/origins/as-local", "keeper.Write", "400 INVALID_POINTER; beneath it keeper.Write ("+keeperFile+":32) 400 INVALID_POINTER"),
		handler(keeperFile, 54, "POST /api/v2/origins/spread-summary", "keeper.Check", "404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND"),
		handler(keeperFile, 62, "POST /api/v2/origins/literal-summary", "keeper.Viewed", "404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND"),
	)
}

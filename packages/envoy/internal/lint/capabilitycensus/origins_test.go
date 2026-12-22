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
	hooksFile   = "internal/dispatch/keeper/hooks.go"
)

// The census reads an error's origin through the forms that hold no other value
// (testdata/origins), so no handler of the tree hands its writer a code the census cannot read:
// a conversion to error, as its operand (answerConversion's errClosed); a call whose arguments are
// another call's results, in package api (answerSpread) and in a summary (keeper.Check); the target
// of errors.As, as its first argument's chain, and the address of a local of an error type, as a
// value of that type made there (refusalNamed, and keeper.BadPointerError.NamedAt's copy, a rule
// where it is made); a value a function literal assigns to a local of the function, in package api
// (answerLiteral) and in a summary (keeper.Viewed), also the value of a local the literal declares
// itself (keeper.Kept); a parameter of a function a func value is given, read at the call through
// the value that the function it is passed to makes (keeper.Folded: foldRead calls it with the
// source it builds); and a field package api writes only with values
// the census reads, which carries those values' origins, each counted where it is made: written
// off every route's walk (bodyLimit.tooLarge, whose 413s are no rule), with a constructor's result
// (answerConflict, conflictOf's 409), and by a two-value assignment whose code a check is given
// (answerReply, checkBlock's 410). A field the census does not follow stays unread where it is
// read, each beside a control that differs from it in that alone and reports nothing: one with a
// write the census does not read (handleOpenField, written through its address; handleClosedField),
// one another package can write (handleSharedField, an exported field of an exported type;
// handleSealedField, an unexported field of one, and handleNamedField, an exported field of an
// unexported type), one written with the writer's own parameter (handleParamField;
// handleCallField), and one written in a function a walk stop holds (handleHeldField;
// handleFreeField). A read runs the values its field is written with, not the rest of the writer:
// handleMixedField counts conflictOf's refusal, the value recordMixed writes, and none of
// recordMixed's own (its 409 ISSUE_CLOSED, which no line names). A function an outside call runs
// is followed into its returns: the literal crdt.Doc.TransactE is given (keeper.Transacted), which
// the walk runs, so its refusal counts beneath the entry where the literal makes it; the function
// a sync/atomic.Pointer's Store writes and its Load reads back (keeper.Gated,
// the gate keeper.SetGate stores); and the hooks websocket.Server.Apply runs, the funcs its
// OnInject and OnLoadDocument fields hold and its persistence adapter's LoadDoc (keeper.Hooked),
// whose Apply's own errors stay a code the handler cannot read. An entry of Census.Callbacks that
// names a function the program does not hold as run by Apply's transact is reported.
func TestOriginsAreReadThroughTheirForms(t *testing.T) {
	t.Parallel()
	census := Census{StatusAnswerers: answerers, Walk: map[string]WalkStop{
		"api.heldPlan.recordHeld": {Kind: Holds, Reason: "a row of the census's origins tree: a stopped function that keeps its refusal in a field"},
	}, Callbacks: map[string]Callback{
		"github.com/reearth/ygo/provider/websocket.Server.Apply": {Arg: 2, Param: 1, Runs: []string{"keeper.Hooked", "keeper.unregistered"},
			Reason: "a test entry"},
	}}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "origins"), newAnalyzer(held(t, census, "origins")), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/callbacks.go", 13, checkRule, "api.transacted",
			"POST /api/v2/origins/transacted: the function literal #1 in api.transacted (internal/dispatch/api/callbacks.go:13) 409 ISSUE_CLOSED"),
		reported("internal/dispatch/api/callbacks.go", 1, checkUnread, "github.com/reearth/ygo/provider/websocket.Server.Apply",
			"Census.Callbacks names keeper.unregistered as run by a call of the parameter it hands the callback, and the program holds no function of that name"),
		handler(originsFile, 138, "POST /api/v2/origins/conflict", "api.conflictOf", "409 PARENT_STATUS_CONFLICT"),
		handler(originsFile, 138, "POST /api/v2/origins/mixed-field", "api.conflictOf", "409 PARENT_STATUS_CONFLICT"),
		handler(originsFile, 166, "POST /api/v2/origins/reply", "api.checkBlock", "410 BLOCK_GONE"),
		handler(originsFile, 17, "POST /api/v2/origins/conversion", "api.server.answerConversion", "409 ISSUE_CLOSED"),
		handler(originsFile, 217, "POST /api/v2/origins/open-field", "api.server.handleOpenField", "a code it cannot read"),
		handler(originsFile, 243, "POST /api/v2/origins/shared-field", "api.server.handleSharedField", "a code it cannot read"),
		handler(originsFile, 267, "POST /api/v2/origins/param-field", "api.server.handleParamField", "a code it cannot read"),
		handler(originsFile, 293, "POST /api/v2/origins/held-field", "api.server.handleHeldField", "a code it cannot read"),
		handler(originsFile, 360, "POST /api/v2/origins/hooked", "api.server.handleHooked", "a code it cannot read"),
		handler(hooksFile, 13, "POST /api/v2/origins/transacted", "keeper.Transacted",
			"404 NOT_FOUND; beneath it the function literal #1 in keeper.Transacted ("+hooksFile+":15) 404 NOT_FOUND"),
		handler(hooksFile, 39, "POST /api/v2/origins/gated", "keeper.Gated", "404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND"),
		handler(hooksFile, 80, "POST /api/v2/origins/hooked", "keeper.Hooked",
			"400 INVALID_POINTER, 404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND; keeper.refuseInject ("+hooksFile+":66) 400 INVALID_POINTER"),
		handler(keeperFile, 22, "POST /api/v2/origins/as-local", "keeper.BadPointerError.NamedAt",
			"400 INVALID_POINTER; beneath it keeper.BadPointerError.NamedAt ("+keeperFile+":22) 400 INVALID_POINTER"),
		handler(keeperFile, 32, "POST /api/v2/origins/as-local", "keeper.Write", "400 INVALID_POINTER; beneath it keeper.Write ("+keeperFile+":32) 400 INVALID_POINTER"),
		handler(keeperFile, 54, "POST /api/v2/origins/spread-summary", "keeper.Check", "404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND"),
		handler(keeperFile, 62, "POST /api/v2/origins/literal-summary", "keeper.Viewed", "404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND"),
		handler(keeperFile, 68, "POST /api/v2/origins/literal-local", "keeper.Kept", "404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND"),
		handler(keeperFile, 92, "POST /api/v2/origins/folded", "keeper.Folded", "404 NOT_FOUND; beneath it keeper.load ("+keeperFile+":39) 404 NOT_FOUND"),
	)
}

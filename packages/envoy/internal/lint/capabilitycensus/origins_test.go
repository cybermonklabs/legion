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

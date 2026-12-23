package api // want `^errortext: the allow list names writeDocumentTestHookError's refusal of code PauseNotArmed in api/document_test_hooks\.go, and no refusal there carries error text: remove the entry$`

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

const (
	TestHooksOff    = "TEST_HOOKS_OFF"
	PausePointInput = "PAUSE_POINT_INPUT"
	PauseArmed      = "PAUSE_ARMED"
)

var errTestHooksOff = errors.New("Dispatch's test hooks are disabled")

// Each writer names its code in the argument its signature gives it: apirefusal.WriteAt's is its
// fourth, testHookFailure's its first.
func writeDocumentTestHookError(w http.ResponseWriter, r *http.Request, err error) {
	apirefusal.WriteAt(w, r, 1, TestHooksOff, 0, errTestHooksOff.Error()) // allowed: Dispatch-authored sentinel at the allowed site
	testHookFailure(PausePointInput, errTestHooksOff.Error())             // allowed: Dispatch-authored sentinel at the allowed site
	writeErrorAt(w, r, PauseArmed, 409, errTestHooksOff.Error())          // allowed: Dispatch-authored sentinel at the allowed site
	testHookFailure(code, errTestHooksOff.Error())                        // want `error text in a refusal message`
	apirefusal.WriteAt(w, r, 1, code, 0, errTestHooksOff.Error())         // want `error text in a refusal message`
}

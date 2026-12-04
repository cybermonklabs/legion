package api

import (
	"errors"
	"net/http"
)

const (
	TestHooksOff    = "TEST_HOOKS_OFF"
	PausePointInput = "PAUSE_POINT_INPUT"
	PauseArmed      = "PAUSE_ARMED"
)

var errTestHooksOff = errors.New("Dispatch's test hooks are disabled")

// Each writer names its code in the argument its signature gives it: writeVersionedError's is its
// fourth, testHookFailure's its first.
func writeDocumentTestHookError(w http.ResponseWriter, r *http.Request, err error) {
	writeVersionedError(w, r, 1, TestHooksOff, 0, errTestHooksOff.Error()) // allowed: Dispatch-authored sentinel at the allowed site
	testHookFailure(PausePointInput, errTestHooksOff.Error())              // allowed: Dispatch-authored sentinel at the allowed site
	writeErrorAt(w, r, PauseArmed, 409, errTestHooksOff.Error())           // allowed: Dispatch-authored sentinel at the allowed site
	testHookFailure(code, errTestHooksOff.Error())                         // want `error text in a refusal message`
	writeVersionedError(w, r, 1, code, 0, errTestHooksOff.Error())         // want `error text in a refusal message`
}

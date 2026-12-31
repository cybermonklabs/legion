package apirefusal

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// LiveError constructs a live-socket refusal with the code's /api/v1 name, or its frame name
// for a frame code, and no HTTP status or problem members.
func LiveError(sub string, code apicode.Code, message string) dispatchwire.LiveError {
	name := code.V1Name()
	if code.IsFrame() {
		name = code.FrameName()
	}
	return dispatchwire.LiveError{Type: "error", Sub: sub, Code: name, Message: message}
}

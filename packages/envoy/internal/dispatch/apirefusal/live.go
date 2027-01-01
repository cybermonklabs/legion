package apirefusal

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

// LiveError constructs a live-socket refusal with the code's /api/v1 name, or its frame name
// for a frame code, and no HTTP status or problem members. A code with neither name, the zero
// code among them, is the server's own fault: it is written as INTERNAL and the site that wrote it
// is logged, as RenderCode does.
func LiveError(sub string, code apicode.Code, message string) dispatchwire.LiveError {
	name := code.V1Name()
	if code.IsFrame() {
		name = code.FrameName()
	}
	if name == "" {
		slog.Error("dispatch: a live-socket refusal was written with a code no frame carries",
			"code", code.String(), "site", CallerSite())
		name = apicode.InternalError.V1Name()
	}
	return dispatchwire.LiveError{Type: "error", Sub: sub, Code: name, Message: message}
}

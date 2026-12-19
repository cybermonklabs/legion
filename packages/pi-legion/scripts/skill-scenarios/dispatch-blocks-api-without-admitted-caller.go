// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// admitted-caller glue, the form for a commit whose api package declares no admittedCallerKey:
// such a commit's handlers read the caller its routes' layers decided (resolvedCallerKey), the one
// key a request carries it on there. dispatch-blocks-glue.ts admittedCallerGlue selects this form
// from that declaration, and dispatch-blocks.ts buildDispatchBlocks adds it to the api package
// (`go build -overlay`); dispatch-blocks-api-with-admitted-caller.go is the other form.

package api

import "context"

// skillScenariosCarryCaller is ctx carrying caller as the decided caller (resolvedCallerKey), the
// one key this commit's handlers read it from.
func skillScenariosCarryCaller(ctx context.Context, caller resolvedCaller) context.Context {
	return context.WithValue(ctx, resolvedCallerKey{}, caller)
}

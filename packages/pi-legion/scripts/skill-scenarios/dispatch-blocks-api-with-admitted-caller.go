// This file is the skill-scenario rig's, not Dispatch's: one of the two forms of the
// admitted-caller glue, through which dispatch-blocks-api.go hands a handler it calls a request
// that carries its caller as one that passed the route's caller gate carries it, the form for a
// commit whose api package declares admittedCallerKey, the key that gate alone sets and from which
// every layer and handler behind it reads the caller. dispatch-blocks-glue.ts admittedCallerGlue
// selects this form from that declaration, and dispatch-blocks.ts buildDispatchBlocks adds it to
// the api package (`go build -overlay`); dispatch-blocks-api-without-admitted-caller.go is the
// other form.

package api

import "context"

// skillScenariosCarryCaller is ctx carrying caller as the caller gate carries the caller it admits
// (gateCallerScopes): as the decided caller (resolvedCallerKey), which a layer that resolves the
// caller again reads, and as the admitted one (admittedCallerKey), without which a handler answers
// 500 before it reads the request.
func skillScenariosCarryCaller(ctx context.Context, caller resolvedCaller) context.Context {
	return context.WithValue(context.WithValue(ctx, resolvedCallerKey{}, caller), admittedCallerKey{}, caller)
}

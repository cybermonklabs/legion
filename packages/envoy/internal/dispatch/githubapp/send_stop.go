package githubapp

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/githubrate"
)

type sendStopKey struct{}

type sendStop struct {
	stop    context.Context
	stopped func(context.Context)
}

// WithSendStop is ctx whose GitHub calls end once stop ends, with stop's cause: the bound each
// call takes for itself (callTimeout) also ends at stop, in the REST transport (buildREST), at a
// GraphQL query's wait for its slot and at its send. A call whose stop has already ended ends at
// once and sends nothing. stop does not end ctx: the caller's other work on ctx, its database
// reads and writes, goes on. stopped, where not nil, is called with the call's context for each
// call the stop ended or kept from being sent, so the caller can name the limit that kept its
// read from GitHub. A nil stop is no stop.
func WithSendStop(ctx, stop context.Context, stopped func(context.Context)) context.Context {
	if stop == nil {
		return context.WithValue(ctx, sendStopKey{}, sendStop{})
	}
	return context.WithValue(ctx, sendStopKey{}, sendStop{stop: stop, stopped: stopped})
}

// stopBounded is ctx bounded by the send stop ctx carries (WithSendStop), and ctx itself where it
// carries none. The caller calls done once the call ends.
func stopBounded(ctx context.Context) (bounded context.Context, done func()) {
	held, _ := ctx.Value(sendStopKey{}).(sendStop)
	if held.stop == nil {
		return ctx, func() {}
	}
	stopped, cancel := context.WithCancelCause(ctx)
	end := func() {
		cancel(context.Cause(held.stop))
		if held.stopped != nil {
			held.stopped(ctx)
		}
	}
	if held.stop.Err() != nil {
		end()
		return stopped, func() {}
	}
	unhook := context.AfterFunc(held.stop, end)
	return stopped, func() {
		unhook()
		cancel(context.Canceled)
	}
}

type permitScopeKey struct{}

// PermitInstallation is the installation whose token signs the send a permit is asked for
// (WithRESTRequestPermit), as the permit's context names it, and false for a send no
// installation's token signs: a token mint or an installation lookup the App's JWT signs, or a
// user's call.
func PermitInstallation(ctx context.Context) (int64, bool) {
	scope, _ := ctx.Value(permitScopeKey{}).(string)
	id, installation := strings.CutPrefix(scope, installationScopePrefix)
	if !installation {
		return 0, false
	}
	parsed, err := strconv.ParseInt(id, 10, 64)
	return parsed, err == nil
}

// withPermitScope is the context a permit is asked on, naming the scope of the send: the REST
// call's own scope, or else the scope of the token its Authorization header carries.
func (c *Client) withPermitScope(ctx context.Context, call *restCall, req *http.Request) context.Context {
	scope := ""
	if call != nil {
		scope = call.scope
	} else if fields := strings.Fields(req.Header.Get("Authorization")); len(fields) == 2 {
		scope = c.TokenScope(fields[1])
	}
	return context.WithValue(ctx, permitScopeKey{}, scope)
}

// InstallationRemaining is how many core REST requests installation id has left in its current
// hour, as GitHub's answers to this client's Counter's calls named it (githubrate.Counter.Windows):
// in Dispatch, the answers of every client of the process. known is false where no answer of the
// current hour named it, or the client counts on no Counter (WithRateCounter): another process's
// answers are not here.
func (c *Client) InstallationRemaining(id int64) (remaining int, known bool) {
	if c == nil || c.rate == nil {
		return 0, false
	}
	for _, window := range c.rate.Windows(strconv.FormatInt(id, 10)) {
		if window.Resource == githubrate.Core {
			return window.Remaining, true
		}
	}
	return 0, false
}

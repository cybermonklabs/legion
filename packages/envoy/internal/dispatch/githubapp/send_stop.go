package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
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

// sendStopEnded is the cause of the send stop ctx carries (WithSendStop) where that stop has
// ended, and nil where ctx carries no stop or its stop goes on.
func sendStopEnded(ctx context.Context) error {
	held, _ := ctx.Value(sendStopKey{}).(sendStop)
	if held.stop == nil || held.stop.Err() == nil {
		return nil
	}
	return context.Cause(held.stop)
}

// withStopCause is err, the failure of a call on ctx, naming the cause of ctx's send stop where
// that stop ended while ctx itself still runs: the transport answers a call the stop cut short with
// its own context's error, and the caller tells the stop from a failed read by its cause
// (errors.Is). Any other err is as it is.
func withStopCause(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	cause := sendStopEnded(ctx)
	if cause == nil || errors.Is(err, cause) {
		return err
	}
	return fmt.Errorf("%w: %w", cause, err)
}

// withoutSendStop is ctx with no send stop: a lookup that callers share (ttlCache.get) is bounded
// by its own deadline, not by the stop of the caller that happened to lead it.
func withoutSendStop(ctx context.Context) context.Context {
	return context.WithValue(ctx, sendStopKey{}, sendStop{})
}

type sharedLookupsKey struct{}

// WithSharedLookups is ctx whose calls, which ask a permit (WithRESTRequestPermit), join the
// client's token and installation lookups that calls with no permit lead, and lead lookups those
// calls join: a lookup in flight is sent once for both. A lookup such a call leads still asks its
// permit, and a call with no permit that joined a lookup its permit refused asks again on its own.
func WithSharedLookups(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedLookupsKey{}, true)
}

// lookupPermitted says whether a lookup on ctx keeps to the lookups of calls that ask a permit:
// those of a context with a permit, other than one that shares its lookups (WithSharedLookups).
func lookupPermitted(ctx context.Context) bool {
	if restRequestPermit(ctx) == nil {
		return false
	}
	shared, _ := ctx.Value(sharedLookupsKey{}).(bool)
	return !shared
}

// appInstallationPath matches the App's own calls about one installation, which its JWT signs:
// the installation's read and its token's mint.
var appInstallationPath = regexp.MustCompile(`/app/installations/(\d+)(?:/access_tokens)?$`)

type permitScopeKey struct{}

// PermitInstallation is the installation a send a permit is asked for (WithRESTRequestPermit) is
// about, as the permit's context names it: the installation whose token signs the send, or the one
// whose read or token mint the App's JWT signs. It is false for any other send: the App's lookup of
// a repository's installation, which names none until it is answered, or a user's call.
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
	if !strings.HasPrefix(scope, installationScopePrefix) {
		if named := appInstallationPath.FindStringSubmatch(req.URL.Path); named != nil {
			scope = installationScopePrefix + named[1]
		}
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

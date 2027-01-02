package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	mintResponseLimit = 16 << 20
	mintEndpoint      = "/app/installations/{id}/access_tokens"
)

type restOptions struct {
	scope, accept, etag    string
	limit                  int64
	pastHold, raw, oneTrip bool
	// durable keeps the read's conditional answer in the ConditionalReads' DurableRead too
	// (ConditionalReads.KeepDurably).
	durable    bool
	wantStatus int
}

type restCallKey struct{}

type restCall struct {
	restOptions
	caller  context.Context
	bounded context.Context
	cancel  context.CancelFunc
	request *http.Request
	known   *rememberedHold

	refused  *restPermitRefusal
	answer   *restAnswer
	readErr  error
	terminal bool
	replayed bool

	// slot is the call's slot of the App holds (AppHolds), nil where it holds none (holdSlot).
	slot *appSlot
	// appRefused hands the App holds a refusal GitHub answers the call with, as it comes
	// (AppAdmission.Refused); nil where they take none.
	appRefused func(*RateLimitError)
	// confirm asks the App holds again immediately before each trip of the call goes out
	// (AppAdmission.Confirm); nil where they check nothing.
	confirm func(context.Context) (*AppAdmission, error)
}

type restAnswer struct {
	bytes.Reader
	body     []byte
	status   int
	header   http.Header
	limited  *RateLimitError
	complete bool
	primary  bool
}

// QuotaBodySnapshot reports whether the buffered bytes ended at a real EOF.
func (a *restAnswer) QuotaBodySnapshot() ([]byte, bool) { return a.body, a.complete }
func (*restAnswer) Close() error                        { return nil }

// ResponseReadError preserves GitHub's non-2xx status when its body could not be read.
// The cause can be a ResponseTooLargeError or a read error such as io.ErrUnexpectedEOF. A
// refusal whose status and headers name a rate limit is that *RateLimitError instead, its body
// read or not.
type ResponseReadError struct {
	Status int
	err    error
}

func (e *ResponseReadError) Error() string {
	return fmt.Sprintf("GitHub answered %d: %v", e.Status, e.err)
}

func (e *ResponseReadError) Unwrap() error { return e.err }

// FailureKind is what sort of failure of a GitHub read the error is, by the status.
func (e *ResponseReadError) FailureKind() githubreads.Kind { return kindOfStatus(e.Status) }

var errRESTStatusHandled = errors.New("dispatch handled the GitHub REST status")

type restPermitRefusal struct{ error }

func (e *restPermitRefusal) Unwrap() error { return e.error }

type restRequestPermitKey struct{}

// RequestAttempt is one transport attempt a RequestPermit admits: the installation whose token
// signs it, 0 for a call the App's JWT signs or a credential the client did not mint, and the
// installation's GitHub rate budget it draws on (githubrate.Core, githubrate.GraphQL or a search
// resource), "" where Installation is 0.
type RequestAttempt struct {
	Installation int64
	Resource     string
}

// RequestPermit admits one transport attempt of a request on the context WithRESTRequestPermit
// gave: a REST call's, retries, redirects and token requests included, or a GraphQL query's, which
// goes through the same transport. held reads the shared rate-limit holds of the attempt's scopes
// again and answers the one that refuses it, so a permit whose turn can come long after the
// transport's own reading calls it once the turn has come, and returns its error to refuse the
// attempt. For an App call held also asks the App holds again (AppAdmission.Confirm), and may wait
// there for the App holds' slot: a permit with a pace, a turn or a deadline calls held before it
// takes its turn, as the CI repair's and the CI reconcile verify's permits do, so that wait uses no
// turn. A permit that leaves held out lets that wait come after it, before the send, and
// WithRESTSendBy bounds it. The transport checks each admitted REST attempt against the holds this
// process has learned since its own reading, and asks the App holds again before the send (the
// wait above). A refused attempt sends nothing. An admitted attempt may carry the CI repair's
// charge for it (githubrate.Counter.Admit), its ticket, nil for an unguarded attempt: the transport
// puts the ticket on that attempt's request context alone (githubrate.WithRepairTicket), so the
// Counter settles it as it counts the attempt's answer, and each redirect hop takes a permit and a
// ticket of its own. The transport calls done once for each admitted attempt, when the attempt has
// ended, after the Counter (WithRateCounter) counted its answer: sent is whether the attempt went
// out.
type RequestPermit func(ctx context.Context, attempt RequestAttempt, held func() error) (done func(sent bool), ticket *githubrate.Ticket, err error)

// WithRESTRequestPermit asks permit to admit each transport attempt on ctx (RequestPermit). The call
// answers a refusing permit's error, also where the permit ended ctx: go-github answers an ended
// context's own error in place of the transport's.
func WithRESTRequestPermit(ctx context.Context, permit RequestPermit) context.Context {
	return context.WithValue(ctx, restRequestPermitKey{}, permit)
}

func restRequestPermit(ctx context.Context) RequestPermit {
	permit, _ := ctx.Value(restRequestPermitKey{}).(RequestPermit)
	return permit
}

type restSendByKey struct{}

type restSendBy struct {
	at    time.Time
	cause error
}

// WithRESTSendBy bounds each REST call on ctx that a RequestPermit admitted by at: its wait for the
// App holds' slot after the permit (AppAdmission.Confirm) ends at at, and a trip that reaches its
// send at or after at is not sent and answers cause. A shared lookup on context.WithoutCancel keeps
// this bound, as it keeps the permit, so its request goes out no later than the permit's deadline.
func WithRESTSendBy(ctx context.Context, at time.Time, cause error) context.Context {
	return context.WithValue(ctx, restSendByKey{}, restSendBy{at: at, cause: cause})
}

type restInstallationPermitKey struct{}

// WithRESTInstallationPermit asks permit, before each send of a REST request on ctx that carries an
// installation token (each page, each retry, each redirect, and each send net/http makes again of a
// request it has sent), for one request on the installation of that token: the one this client
// minted it for, or the one a token source or RegisterInstallationToken named. An attempt a shared
// rate limit holds is not sent and asks nothing. A request sent with the App's own key (an
// installation lookup or a token mint) is on the App's budget, not an installation's, and asks
// nothing; one whose token names no installation the client knows asks for installation 0. A
// refused permit sends nothing.
//
// net/http sends an idempotent request again on a new connection where a reused one closed after
// the request went out and before an answer came, and HTTP/2 does where the server refused the
// stream; GitHub may have read each send. Before it sends a request again, net/http asks the
// request for its body again (http.Request.GetBody), so each charged request goes to the transport
// with a body (askedBeforeResends) whose GetBody asks permit first: a refusal there stops that send,
// and the attempt answers the refusal. A send that failed before it wrote anything keeps its
// permit, so the budget can count a send that never went, never a send that went without a permit.
//
// Each ask for a permit gets InstallationPermitSpan, or runs to the caller's end for a call's first
// send and to the call's own bound for each send net/http makes again and each redirect, where that
// comes first. net/http asks for a body again before its retry loop looks at the request's
// context, so a send again asked on the caller's context could wait out the budget after the
// call's bound ended and take a permit for a send net/http then drops. What an ask that runs out
// answers is permit's: a nil answer still sends the request, so a budget that refuses no send of a
// read under way can send one whose count it could not write rather than fail it. No permit is
// asked for once the end its ask runs to has passed, and a permit granted past that end sends
// nothing. A send goes on the call's own bound, which begins at the send as it does without a
// permit, so a slow permit takes nothing from the time GitHub has to answer. A send's window,
// InstallationPermitSpan from its permit's grant, ends it, as a timeout, where net/http has not
// reported its headers written by then (permitSpan.gate), so a page read asks again. net/http
// reports them once it has written them, and from then HTTP/1 flushes the request and HTTP/2 its
// headers without checking again: a send that began within its window can reach GitHub after it,
// and so can one whose headers net/http wrote as the window ended, before that end closed its
// connection, and its page read then asks again for a request GitHub has. A call bound shorter
// than the window, as RequestTimeout's 20 s is, ends each send before its window does. The budget
// counts each permit for sends up to 120 s after its take read the database's clock, on a steady
// clock, or up to 60 s across an isolated forward step of up to a minute
// (delivery.CommitPullWindow); a send that reaches GitHub later can fall outside, and nothing
// enforces that bound.
func WithRESTInstallationPermit(ctx context.Context, permit func(ctx context.Context, installation int64) error) context.Context {
	return context.WithValue(ctx, restInstallationPermitKey{}, permit)
}

func restInstallationPermit(ctx context.Context) func(context.Context, int64) error {
	permit, _ := ctx.Value(restInstallationPermitKey{}).(func(context.Context, int64) error)
	return permit
}

// InstallationPermitSpan bounds each ask for a permit (WithRESTInstallationPermit), from the ask,
// and the start of the send a permit lets go, from the permit's grant. Where it comes first, the
// caller's end ends a call's first ask, and the call's own bound each ask for a send again or a
// redirect and each send's start. GitHub's answer to a send that began keeps the call's own bound,
// from the send. A budget that charges each permit to the minute it was taken in, grants it within
// seconds of reading that minute, and counts it for two minutes more than an hour counts each send
// that goes within 120 s of that read on a steady clock.
const InstallationPermitSpan = 50 * time.Second

// installationPermitSpan is the span of each ask and each send window: InstallationPermitSpan,
// which a test of this package shortens to watch an ask or a window end.
var installationPermitSpan = InstallationPermitSpan

// KnownInstallation is the installation this client holds in memory for owner/repo, and whether it
// holds one; it sends no request. It reads the entry RepositoryToken resolves the repository's
// installation from, the one that token is minted for and its sends are counted on, so a budget
// asked of it before a read is the budget of the installation the read's sends go on, also where
// the entry is stale: a token for an installation GitHub no longer has fails its mint, which
// forgets the entry, or is refused at its send, which forgets nothing here. A mint of a token
// scoped to the repository that GitHub refuses forgets the entry too (mintScoped); the merge-group
// cancel App's forget at a refused send is its own client's (CancelClient.refused). A repository
// reader holds none, as its token source names each token's installation only once asked.
func (c *Client) KnownInstallation(owner, repo string) (int64, bool) {
	if c == nil || c.key == nil || c.repositoryTokens != nil {
		return 0, false
	}
	return c.repositories.fresh(owner + "/" + repo)
}

// askedBeforeResends is req as the transport below it gets it, with each send of req again asked
// of take first. net/http asks a request for its body again (GetBody) before it sends the request
// again, and asks only a request that has a body: a request with none goes down with an empty one
// (emptyRequestBody), and a GetBody that answers take's refusal sends nothing. What HTTP/1 sends
// for the empty body depends on the method. A request of any method but POST, PUT and PATCH, a GET
// among them, carries it with the identity transfer encoding, so HTTP/1 sends neither
// Content-Length nor Transfer-Encoding, as for no body. Without it, net/http would first read the
// body for up to 200 ms only for GET, HEAD, DELETE, OPTIONS, PROPFIND and SEARCH, and would send an
// extension method such as REPORT in chunks at once. A POST, PUT or PATCH keeps any transfer
// encoding it already has; with none, its empty body goes with Transfer-Encoding: chunked and an
// empty last chunk, where net/http would send Content-Length: 0. For a normal request with no
// trailers, HTTP/2 ends the empty body of any method with an empty last DATA frame. A body with no
// GetBody is not sent again once written, so such a req goes down as it is.
func askedBeforeResends(req *http.Request, take func() error) *http.Request {
	again := req.GetBody
	empty := req.Body == nil || req.Body == http.NoBody
	if empty {
		again = func() (io.ReadCloser, error) { return emptyRequestBody{}, nil }
	} else if again == nil {
		return req
	}
	asked := *req
	if empty {
		asked.Body = emptyRequestBody{}
		if m := req.Method; m != http.MethodPost && m != http.MethodPut && m != http.MethodPatch {
			asked.TransferEncoding = []string{"identity"}
		}
	}
	asked.GetBody = func() (io.ReadCloser, error) {
		if err := take(); err != nil {
			return nil, err
		}
		return again()
	}
	return &asked
}

// emptyRequestBody is a request body that holds nothing and is not http.NoBody, which net/http sends
// again without asking (askedBeforeResends).
type emptyRequestBody struct{}

func (emptyRequestBody) Read([]byte) (int, error) { return 0, io.EOF }

func (emptyRequestBody) Close() error { return nil }

// requestInstallation is the installation whose token req carries, and whether req is on an
// installation's budget at all: a request with no token, or with the App's key, is not.
func (c *Client) requestInstallation(req *http.Request, call *restCall) (int64, bool) {
	token, found := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if !found || token == "" {
		return 0, false
	}
	if minted, ok := c.mintedToken(token); ok {
		return minted.installation, true
	}
	if call != nil && call.scope == c.appScope {
		return 0, false
	}
	return 0, true
}

type admittedKey struct{}

type graphQLHeldKey struct{}

func graphQLHeld(ctx context.Context) func() error {
	if held, ok := ctx.Value(graphQLHeldKey{}).(func() error); ok {
		return held
	}
	return func() error { return nil }
}

func (c *Client) buildREST() error {
	httpClient := *c.http
	base := accesslog.GitHubTransport(httpClient.Transport)
	apiBase := c.base + "/"
	origin, err := url.Parse(apiBase)
	if err != nil {
		return fmt.Errorf("parse GitHub API URL: %w", ShownErr(err))
	}
	c.apiOrigin = origin

	prefix := strings.TrimSuffix(origin.EscapedPath(), "/")
	var network http.RoundTripper = requestObserverTransport{client: c, base: base, prefix: prefix}
	if c.rate != nil {
		network = c.rate.ReceiptTransport(network)
	}
	var counted http.RoundTripper = roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		response, err := network.RoundTrip(req)
		if call, _ := req.Context().Value(restCallKey{}).(*restCall); call != nil && err == nil {
			c.readRESTAnswer(req, response, call)
		}
		return response, err
	})
	if c.rate != nil {
		counted = c.rate.CountingTransport(origin.String(), counted)
	}
	shared := roundtrip.Func(func(req *http.Request) (response *http.Response, err error) {
		call, _ := req.Context().Value(restCallKey{}).(*restCall)
		resource := restResource(strings.TrimPrefix(req.URL.EscapedPath(), prefix))
		frameCtx := req.Context()
		if call != nil {
			frameCtx = call.caller
		}
		refuse := func(err error) (*http.Response, error) {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			githubreads.NoteRefused(frameCtx)
			return nil, err
		}
		// admit reads the shared limits, and the App holds for an App call, before the call's first
		// trip, and answers the refusal of a call they hold or abort; nil where the call may go.
		admit := func() (*http.Response, error) {
			known := c.holdInLedger(call.view())
			held, read, admitted, abort := c.heldLimit(call.caller, call.scope, call.pastHold)
			// The call keeps its slot of the App holds (AppHolds) until GitHub answers its last
			// trip, redirects included, and the App holds have taken any refusal in that answer
			// (readRESTAnswer): the next App call that waits on it goes then, before the client
			// records the refusal below (recordRESTLimit). A call that hangs frees it by its own
			// deadline (appSlot).
			call.holdSlot(admitted.Release, c.appSlotBound)
			call.appRefused, call.confirm = admitted.Refused, admitted.Confirm
			if abort != nil {
				call.refused = &restPermitRefusal{abort}
				return refuse(call.refused)
			}
			if read {
				call.known = known
			}
			if held != nil {
				c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
				return refuse(held)
			}
			return nil, nil
		}
		if call != nil && call.bounded == nil {
			if response, err := admit(); err != nil {
				return response, err
			}
		}
		var sent bool
		var ticket *githubrate.Ticket
		permitCtx := req.Context()
		if call != nil && call.bounded != nil {
			permitCtx = call.bounded
		}
		if permit := restRequestPermit(permitCtx); permit != nil {
			var attempt RequestAttempt
			if minted, ok := c.mintedToken(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")); ok {
				attempt = RequestAttempt{Installation: minted.installation, Resource: githubrate.GraphQL}
			}
			held := graphQLHeld(req.Context())
			if call != nil {
				if attempt.Installation != 0 {
					attempt.Resource = resource
				}
				// A call admitted with no slot asks its admission again (AppAdmission.Confirm)
				// inside its permit, before the permit decides: a wait there for the slot, where the
				// process's view of the listener's hold is no longer current, comes before the
				// permit checks its deadline and its pace and takes a place, so the call goes out no
				// later than its turn and keeps no place it did not use. The check before the send
				// below then finds the slot taken or the view current, and waits only where the view
				// lapsed in between.
				confirmBeforeTurn := func() error {
					if call.bounded != nil || call.confirm == nil || !call.slot.renew() {
						return nil
					}
					again, held, err := c.confirmAppAdmission(call.caller, call.confirm)
					switch {
					case held != nil:
						call.slot.close()
						c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
						return &RateLimitError{Wait: held.Wait, Scope: call.scope, Held: true, Recorded: held.Recorded}
					case err != nil:
						call.slot.close()
						return err
					case again != nil:
						call.holdSlot(again.Release, c.appSlotBound)
						call.appRefused, call.confirm = again.Refused, again.Confirm
					}
					return nil
				}
				held = func() error {
					if err := confirmBeforeTurn(); err != nil {
						return err
					}
					held, _ := c.heldShared(call.caller, call.scope, call.pastHold)
					if held == nil {
						return nil
					}
					c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
					return held
				}
			}
			var done func(bool)
			var refused error
			done, ticket, refused = permit(permitCtx, attempt, held)
			if limited, ok := AsRateLimit(refused); ok && limited.Held {
				return refuse(refused)
			} else if refused != nil {
				refusal := &restPermitRefusal{refused}
				if call != nil {
					call.refused = refusal
				}
				return refuse(refusal)
			}
			defer func() { done(sent) }()
			if call != nil {
				if held := c.heldSince(call.view(), call.known); held != nil {
					c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
					return refuse(held)
				}
			}
		}
		if err := permitCtx.Err(); err != nil {
			return refuse(err)
		}
		var span *permitSpan
		if permit := restInstallationPermit(permitCtx); permit != nil {
			if installation, charged := c.requestInstallation(req, call); charged {
				span = newPermitSpan()
				take := func() error {
					span.shut()
					// A send net/http makes again of this request asks within the call's own
					// bound, set below before the first send goes; this goroutine sets it, and
					// net/http asks for the body again in the goroutine that called its RoundTrip.
					within := permitCtx
					if call != nil && call.bounded != nil {
						within = call.bounded
					}
					if err := within.Err(); err != nil {
						return err
					}
					asking, asked := context.WithTimeout(within, installationPermitSpan)
					err := permit(asking, installation)
					asked()
					if err != nil {
						refused := &restPermitRefusal{err}
						if call != nil {
							call.refused = refused
						}
						return refused
					}
					if err := within.Err(); err != nil {
						return err
					}
					span.open(installationPermitSpan)
					return nil
				}
				if err := take(); err != nil {
					span.shut()
					return refuse(err)
				}
				req = askedBeforeResends(req, take)
			}
		}
		if call == nil {
			if err := githubreads.Spend(req.Context()); err != nil {
				span.shut()
				return refuse(err)
			}
			githubreads.NoteSent(req.Context())
			if admitted, ok := req.Context().Value(admittedKey{}).(*atomic.Bool); ok {
				admitted.Store(true)
			}
			sent = true
			if ticket != nil {
				req = req.WithContext(githubrate.WithRepairTicket(req.Context(), ticket))
			}
			if span != nil {
				gated, stop := span.gate(req.Context())
				return roundTripWithin(counted, req.WithContext(gated), stop)
			}
			return counted.RoundTrip(req)
		}
		// A call whose slot its bound freed while it waited (a permit that answered late) does not
		// go out on that stale slot: another App call of the process may hold the slot now, or have
		// met a limit. It is admitted again, as a new call is: held by a limit read since, or it
		// takes the slot and waits for the call ahead, as any App call does while the App holds
		// cannot be read. That one read of the App holds and the shared limits more comes only
		// where the permit took longer than the call's deadline and LimitRecordTimeout.
		if call.bounded == nil && !call.slot.renew() {
			call.slot = nil
			if response, err := admit(); err != nil {
				span.shut()
				return response, err
			}
		}
		if call.bounded == nil {
			// A caller that ended while the call was admitted, or while its permit answered, gets
			// its call unsent, with no budget spent and no send noted; main's transport sent
			// nothing on an ended context either.
			if err := call.caller.Err(); err != nil {
				span.shut()
				return refuse(context.Cause(call.caller))
			}
		}
		// The App holds are asked again as the trip goes out, after the shared limits' read and the
		// permit, which may have kept the call waiting: a limit the process learned meanwhile holds
		// the trip, and a call admitted with no slot while the process's view of the listener's
		// hold was current takes the slot where that view no longer is (AppAdmission.Confirm). The
		// check reads only what the process keeps.
		//
		// The wait for the slot here ends by the permit's send-by (WithRESTSendBy): the permit
		// took its place before it, and a shared lookup's caller is detached, so the wait alone
		// would send the trip after the permit's deadline, in the next hour of the credential.
		sendBy, sendsBy := permitCtx.Value(restSendByKey{}).(restSendBy)
		if call.confirm != nil {
			confirmCtx := call.caller
			if call.bounded != nil {
				confirmCtx = call.bounded
			}
			stop := context.CancelFunc(func() {})
			if sendsBy {
				confirmCtx, stop = context.WithDeadlineCause(confirmCtx, sendBy.at, sendBy.cause)
			}
			again, held, err := c.confirmAppAdmission(confirmCtx, call.confirm)
			stop()
			switch {
			case held != nil:
				call.slot.close()
				span.shut()
				c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
				return refuse(&RateLimitError{Wait: held.Wait, Scope: call.scope, Held: true, Recorded: held.Recorded})
			case err != nil:
				call.slot.close()
				span.shut()
				call.refused = &restPermitRefusal{err}
				return refuse(call.refused)
			case again != nil:
				call.holdSlot(again.Release, c.appSlotBound)
				call.appRefused, call.confirm = again.Refused, again.Confirm
			}
		}
		if sendsBy && !time.Now().Before(sendBy.at) {
			call.slot.close()
			span.shut()
			call.refused = &restPermitRefusal{sendBy.cause}
			return refuse(call.refused)
		}
		if err := githubreads.Spend(call.caller); err != nil {
			span.shut()
			return refuse(err)
		}
		if call.bounded == nil {
			call.bounded, call.cancel = c.RequestDeadline.WithTimeout(clock.Real(), req.Context(), c.callTimeout())
			githubreads.NoteSent(call.caller)
		}
		call.answer = nil
		bounded := call.bounded
		if c.rate != nil && call.scope == c.appScope && req.Header.Get("Authorization") != "" && c.isAPIOrigin(req.URL) {
			bounded = githubrate.WithApp(bounded, c.rateApp)
		}
		bounded = githubrate.WithRepairTicket(bounded, ticket)
		if span != nil {
			gated, stop := span.gate(bounded)
			call.onClose(stop)
			bounded = gated
		}
		sent = true
		response, err = c.conditionalRoundTrip(call, counted, req.WithContext(bounded))
		// GitHub has answered this trip, and the App holds have taken a refusal it answered with
		// (readRESTAnswer): the call's last trip frees its slot here, before the shared limits'
		// record of the refusal, which takes up to LimitRecordTimeout and may fail, so the App call
		// queued behind it waits only for GitHub's answer (A1). A redirect the client follows keeps
		// the slot for the next trip; the call's end frees it again, which frees nothing then.
		if call.oneTrip || err != nil || response == nil || !followsRedirect(response) {
			call.slot.close()
		}
		if call.answer != nil && call.answer.limited != nil {
			noteFailure(call.caller, limitNoted(call.request.Method, call.request.URL.String(), call.answer.limited))
			c.recordRESTLimit(call.caller, call.scope, call.answer.limited, call.answer.primary)
		}
		return response, err
	})
	httpClient.Transport = roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" && !c.isAPIOrigin(req.URL) {
			req = req.Clone(req.Context())
			req.Header.Del("Authorization")
		}
		response, err := shared.RoundTrip(req)
		call, _ := req.Context().Value(restCallKey{}).(*restCall)
		if call == nil || err != nil || call.answer == nil && call.readErr == nil {
			return response, err
		}
		if call.readErr != nil {
			return nil, call.readErr
		}
		answer := call.answer
		if answer.limited == nil && (httpoutage.Is(answer.status) || answer.status == http.StatusUnauthorized) {
			noteFailure(call.caller, &failedAnswer[[]byte]{
				method: call.request.Method, target: call.request.URL.String(), status: answer.status, detail: answer.body,
			})
		}
		if call.oneTrip || followsRedirect(response) {
			return response, nil
		}
		call.terminal = true
		if answer.limited != nil {
			return nil, answer.limited
		}
		return nil, errRESTStatusHandled
	})
	c.http = &httpClient
	c.rest, err = github.NewClient(
		github.WithHTTPClient(c.http), github.WithURLs(&apiBase, nil), github.WithDisableRateLimitCheck(),
	)
	return err
}

// roundTripWithin sends req on base and calls end, which ends req's context, once the answer's body
// is closed, or at once where no answer came.
func roundTripWithin(base http.RoundTripper, req *http.Request, end context.CancelFunc) (*http.Response, error) {
	response, err := base.RoundTrip(req)
	if err != nil || response == nil || response.Body == nil {
		end()
		return response, err
	}
	response.Body = &endOnClose{ReadCloser: response.Body, end: end}
	return response, nil
}

type endOnClose struct {
	io.ReadCloser
	end context.CancelFunc
}

func (b *endOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.end()
	return err
}

// permitSpan is the send windows of one charged attempt. Each permit the attempt is granted opens
// the window of the send it lets go (open), InstallationPermitSpan long from the grant, and no
// window runs while a permit is asked for (shut), so a slow ask takes nothing from its send's
// window. A window that ends before net/http reports its send's headers written ends the attempt
// (ended); one whose send reported them ends nothing, so GitHub's answer keeps the call's own
// bound. net/http reports the headers once it has written them, so a send whose window ends
// between the two is ended and can still reach GitHub (WithRESTInstallationPermit).
type permitSpan struct {
	ended  context.Context
	end    context.CancelCauseFunc
	mu     sync.Mutex
	window *time.Timer
	opened uint64
	wrote  bool
}

func newPermitSpan() *permitSpan {
	ended, end := context.WithCancelCause(context.Background())
	return &permitSpan{ended: ended, end: end}
}

// open starts the window of the send a permit was just granted for, length long. It ends the
// attempt with context.DeadlineExceeded, which net/http answers as the send's error
// (context.Cause), so a page read takes the send's end for a timeout and asks again.
func (s *permitSpan) open(length time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened++
	window := s.opened
	s.wrote = false
	s.window = time.AfterFunc(length, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.opened == window && !s.wrote {
			s.end(context.DeadlineExceeded)
		}
	})
}

// shut stops the window that runs, where s and one exist.
func (s *permitSpan) shut() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened++
	if s.window != nil {
		s.window.Stop()
	}
}

// began records that net/http has written the headers of the open window's send.
func (s *permitSpan) began() {
	s.mu.Lock()
	s.wrote = true
	s.mu.Unlock()
}

// gate is ctx, ended also where a window of s ends before net/http reports the headers of its send
// written (httptrace.ClientTrace.WroteHeaders), so the answer of a send that reported them keeps
// ctx's own end. net/http reports them once it has written them, so a send whose window ends
// between the two is ended and can still reach GitHub (permitSpan). stop ends the gate and shuts s.
func (s *permitSpan) gate(ctx context.Context) (gated context.Context, stop context.CancelFunc) {
	gated, end := context.WithCancelCause(ctx)
	unhook := context.AfterFunc(s.ended, func() { end(context.Cause(s.ended)) })
	trace := &httptrace.ClientTrace{WroteHeaders: s.began}
	return httptrace.WithClientTrace(gated, trace), func() {
		unhook()
		end(nil)
		s.shut()
	}
}

func (c *Client) isAPIOrigin(u *url.URL) bool {
	origin := c.apiOrigin
	if u.Scheme == origin.Scheme && u.Host == origin.Host {
		return true
	}
	return strings.EqualFold(u.Scheme, origin.Scheme) &&
		strings.EqualFold(u.Hostname(), origin.Hostname()) && originPort(u) == originPort(origin)
}

func originPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch u.Scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

func followsRedirect(response *http.Response) bool {
	switch response.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return response.Header.Get("Location") != ""
	default:
		return false
	}
}

func (c *Client) readRESTAnswer(req *http.Request, response *http.Response, call *restCall) {
	path := strings.TrimPrefix(req.URL.EscapedPath(), strings.TrimSuffix(c.apiOrigin.EscapedPath(), "/"))
	limit := call.limit
	if req.Method == http.MethodPost && isMintPath(path) {
		limit = mintResponseLimit
	}
	if response.Body == nil {
		response.Body = http.NoBody
	}
	response.Body = &restBody{ReadCloser: response.Body, method: req.Method, path: path, limit: limit, left: limit}
	status := response.StatusCode
	if status/100 == 2 && status != http.StatusAccepted && (call.wantStatus == 0 || status == call.wantStatus) {
		return
	}
	if !call.oneTrip && c.http.CheckRedirect == nil && followsRedirect(response) {
		return
	}
	data, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	answer := &restAnswer{body: data, status: status, header: response.Header, complete: err == nil}
	answer.Reset(data)
	response.Body = answer
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		var kind githubrate.LimitKind
		answer.limited, kind = classifyLimitAt(status, response.Header, data, c.limitNow())
		answer.primary = kind == githubrate.PrimaryLimit
		if answer.limited != nil {
			answer.limited.Incomplete = !answer.complete || bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) && !json.Valid(data)
			// The App holds take the refusal as it comes, before the shared limits' record of it,
			// which may be slow or fail, so every other App call of the process holds at once.
			if call.appRefused != nil {
				call.appRefused(answer.limited)
			}
		}
	}
	if err != nil && answer.limited == nil {
		call.readErr = err
		if status/100 != 2 {
			call.readErr = &ResponseReadError{Status: status, err: err}
		}
		return
	}
	call.answer = answer
}

type restBody struct {
	io.ReadCloser
	method, path string
	limit, left  int64
}

func (r *restBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.left < 0 {
		return 0, &ResponseTooLargeError{Limit: r.limit, Endpoint: restEndpoint(r.method, r.path)}
	}
	if r.left < int64(len(p)) {
		p = p[:r.left+1]
	}
	n, err := r.ReadCloser.Read(p)
	if int64(n) > r.left {
		n = int(r.left)
		r.left = -1
		return n, &ResponseTooLargeError{Limit: r.limit, Endpoint: restEndpoint(r.method, r.path)}
	}
	r.left -= int64(n)
	if err != nil && err != io.EOF {
		err = &restReadError{err}
	}
	return n, err
}

type restReadError struct{ error }

func (e *restReadError) Unwrap() error { return e.error }

type noAnswerError struct {
	error
	callerEnded bool
}

func (e *noAnswerError) Unwrap() error { return e.error }

func (e *noAnswerError) FailureKind() githubreads.Kind {
	if e.callerEnded {
		return ""
	}
	return githubreads.NoAnswer
}

// NoAnswer reports whether a REST request failed before receiving a response or while reading
// a successful response body. It does not report status errors, body size limits or decode errors.
func NoAnswer(err error) bool {
	var noAnswer *noAnswerError
	return errors.As(err, &noAnswer)
}

func isMintPath(path string) bool {
	id, ok := strings.CutPrefix(path, "/app/installations/")
	id, suffix, more := strings.Cut(id, "/")
	return ok && more && id != "" && suffix == "access_tokens"
}

func restEndpoint(method, path string) string {
	if method == http.MethodPost && isMintPath(path) {
		return method + " " + mintEndpoint
	}
	parts := strings.Split(path, "/")
	start := 1
	if len(parts) > 3 && parts[1] == "repos" {
		parts[2], parts[3] = "{owner}", "{repo}"
		start = 4
	}
	for i := start; i+1 < len(parts); i++ {
		switch parts[i] {
		case "contents":
			parts = append(parts[:i+1], "{path}")
		case "installations", "deliveries", "pulls", "issues", "runs", "attempts", "jobs", "artifacts",
			"check-runs", "check-suites", "commits", "compare", "blobs", "trees", "heads", "branches", "workflows", "statuses":
			i++
			parts[i] = "{id}"
		}
	}
	return method + " " + strings.Join(parts, "/")
}

type holdView struct {
	scope       string
	pastPrimary bool
}

func (call *restCall) view() holdView {
	return holdView{scope: call.scope, pastPrimary: call.pastHold}
}

type rememberedHold struct {
	until, recorded time.Time
	inLedger        bool
}

func (c *Client) holdFor(wait time.Duration, inLedger bool) rememberedHold {
	now := c.limitNow()
	return rememberedHold{until: now.Add(wait), recorded: now, inLedger: inLedger}
}

func (c *Client) rememberHold(scope string, hold rememberedHold, restOnly bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, pastPrimary := range [...]bool{false, true} {
		if pastPrimary && restOnly {
			return
		}
		view, latest := holdView{scope: scope, pastPrimary: pastPrimary}, hold
		if known := c.holds[view]; known != nil && known.until.After(hold.until) {
			latest = *known
		}
		c.holds[view] = &latest
	}
}

func (c *Client) holdInLedger(view holdView) *rememberedHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	if hold := c.holds[view]; hold != nil && hold.inLedger {
		return hold
	}
	return nil
}

func (c *Client) heldSince(view holdView, known *rememberedHold) *RateLimitError {
	c.mu.Lock()
	hold := c.holds[view]
	c.mu.Unlock()
	if hold == nil || hold == known {
		return nil
	}
	wait := hold.until.Sub(c.limitNow())
	if wait <= 0 {
		return nil
	}
	return &RateLimitError{Wait: wait, Scope: view.scope, Held: true, Recorded: hold.recorded}
}

// heldLimit reads the shared limit on scope, after the App holds for an App call (AppHolds), and
// answers the call's admission (AppAdmission): the release of its slot of the App holds, where it
// took one, which the caller calls once GitHub's answer to the call is recorded, and where to hand
// a refusal GitHub answers the call with. It answers abort, and no admission, where the call's
// caller ended while it waited for the slot (ErrAppCallNotAdmitted): the call then sends nothing.
// A hold the App holds answer holds the call as one in the shared limits does. The read of the
// shared limits is main's one read.
func (c *Client) heldLimit(ctx context.Context, scope string, pastPrimary bool) (*RateLimitError, bool, AppAdmission, error) {
	if c.limits == nil || scope == "" {
		return nil, false, AppAdmission{}, nil
	}
	// The App holds come before the shared limits: a carry commits a limit to the shared limits
	// before it clears it from the listener's bucket, so a limit another process carries after
	// this read is in the shared limits read next, and the call is held.
	var admitted AppAdmission
	if scope == AppScope && c.appHolds != nil {
		var held *RateLimitError
		var abort error
		if admitted, held, abort = c.readAppHolds(ctx, scope); abort != nil || held != nil {
			return held, false, AppAdmission{}, abort
		}
	}
	held, read := c.heldShared(ctx, scope, pastPrimary)
	return held, read, admitted, nil
}

// heldShared reads the shared limit on scope alone, with no read of the App holds: main's heldLimit.
// A permit's second read of the holds once its turn has come (RequestPermit's held) reads this, so
// an App call that holds its slot of the App holds does not wait for that slot again; a slot its
// bound freed while the permit waited is taken again before the call goes out (appSlot.renew).
func (c *Client) heldShared(ctx context.Context, scope string, pastPrimary bool) (*RateLimitError, bool) {
	if c.limits == nil || scope == "" {
		return nil, false
	}
	read := Limits.Wait
	if pastPrimary {
		read = Limits.SharedWait
	}
	wait, recorded, err := c.limitWait(ctx, scope, read)
	if err != nil {
		slog.Warn("dispatch githubapp: the shared GitHub rate limit was not read; a permitted request still checks the client's known holds", "scope", scope, "error", err)
		return nil, false
	}
	if wait > 0 {
		c.rememberHold(scope, rememberedHold{until: c.limitNow().Add(wait), recorded: recorded, inLedger: true}, !pastPrimary)
		return &RateLimitError{Wait: wait, Scope: scope, Held: true, Recorded: recorded}, true
	}
	return nil, true
}

// readAppHolds reads the client's App holds and answers the admission they gave. They may wait for
// the slot of the App call ahead for as long as ctx allows; a cached lookup's shared fetch spends
// none of its budget on that wait, nor on the read (fetchBudget). A wait that the call's caller
// ended (ErrAppCallNotAdmitted) it answers as the call's abort: the call is not sent and spends
// nothing, and ends with its caller as main's did. A hold they answer (a *RateLimitError that is
// Held) it answers as held, and the call sends nothing. Any other failed read is logged, and the
// call goes out as the shared limits allow.
func (c *Client) readAppHolds(ctx context.Context, scope string) (AppAdmission, *RateLimitError, error) {
	if budget, _ := ctx.Value(fetchBudgetKey{}).(*fetchBudget); budget != nil {
		budget.pause()
		defer budget.resume()
	}
	admitted, err := c.appHolds(ctx)
	var held *RateLimitError
	switch {
	case errors.Is(err, ErrAppCallNotAdmitted):
	case errors.As(err, &held) && held.Held && held.Wait > 0:
		err = nil
	case err != nil:
		slog.Warn("dispatch githubapp: a pending App hold was not read; the call goes out as the shared GitHub rate limit allows", "scope", scope, "error", err)
		return admitted, nil, nil
	default:
		return admitted, nil, nil
	}
	if admitted.Release != nil {
		admitted.Release()
	}
	if held != nil {
		return AppAdmission{}, &RateLimitError{Wait: held.Wait, Scope: scope, Held: true, Recorded: held.Recorded}, nil
	}
	return AppAdmission{}, nil, err
}

// confirmAppAdmission asks an App call's admission again (AppAdmission.Confirm) immediately before
// a trip of the call goes out. It answers a new admission where the App holds gave one, with the
// slot taken; held where they hold the call (a *RateLimitError that is Held); and an error where
// the call must end unsent, such as a wait for the slot that ctx ended (ErrAppCallNotAdmitted). A
// cached lookup's shared fetch spends none of its budget on the check's wait (fetchBudget), as on
// the first read's (readAppHolds).
func (c *Client) confirmAppAdmission(ctx context.Context, confirm func(context.Context) (*AppAdmission, error)) (*AppAdmission, *RateLimitError, error) {
	if budget, _ := ctx.Value(fetchBudgetKey{}).(*fetchBudget); budget != nil {
		budget.pause()
		defer budget.resume()
	}
	again, err := confirm(ctx)
	var held *RateLimitError
	switch {
	case err == nil:
		return again, nil, nil
	case errors.As(err, &held) && held.Held:
		return nil, held, nil
	default:
		return nil, nil, err
	}
}

// appSlotBound answers how long an App call keeps its slot of the App holds (AppHolds) from now:
// the call's own deadline (RequestDeadline, callTimeout), and LimitRecordTimeout more; not bounded
// where the call's deadline is not. The call frees the slot as GitHub answers its last trip, and
// its trip ends by its deadline, so the bound frees only a slot whose call outlived both.
func (c *Client) appSlotBound() (time.Duration, bool) {
	span, bounded := c.RequestDeadline.Within(clock.Real(), c.callTimeout())
	return span + LimitRecordTimeout, bounded
}

// appSlot is a call's slot of the App holds (AppHolds): while the slot is held, no other App call
// of the process takes it. The call keeps it until GitHub answers its last trip or the call ends
// (close), and at most its bound from when it took it, renewed once as its request goes out
// (renew), so a call that hangs frees the slot by then. A call whose slot its bound freed before it
// went out never goes out on it: it is admitted again first (renew).
type appSlot struct {
	mu      sync.Mutex
	release func()
	bound   func() (time.Duration, bool)
	timer   *time.Timer
	expiry  time.Time
	freed   bool
}

// holdSlot keeps release, the call's slot of the App holds (AppHolds), until GitHub answers the
// call's last trip or the call ends (close), and at most bound from now. A nil release holds
// nothing.
func (call *restCall) holdSlot(release func(), bound func() (time.Duration, bool)) {
	if release == nil {
		return
	}
	slot := &appSlot{release: release, bound: bound}
	if span, bounded := bound(); bounded {
		slot.mu.Lock()
		slot.expiry = time.Now().Add(span)
		slot.timer = time.AfterFunc(span, slot.expire)
		slot.mu.Unlock()
	}
	call.slot = slot
}

// expire frees the slot once its bound has passed, unless the call renewed the bound meanwhile
// (renew), whose timer then fires again. A refusal GitHub answered the call with reached the App
// holds as it came (AppAdmission.Refused), so the bound hands nothing on.
func (s *appSlot) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.freed || time.Now().Before(s.expiry) {
		return
	}
	s.freed = true
	s.release()
}

// renew renews the slot's bound as the first trip of the call goes out, so it lasts through the
// request's own deadline (appSlotBound), and answers whether the call still holds it: false where
// its bound freed it first, and the call must be admitted again before it goes out. It decides
// under the slot's lock, so the bound frees a slot either before renew reads it or after the
// renewal. A call with no slot always holds what it has.
func (s *appSlot) renew() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.freed {
		return false
	}
	if s.timer != nil {
		if span, bounded := s.bound(); bounded {
			s.expiry = time.Now().Add(span)
			s.timer.Reset(span)
		}
	}
	return true
}

// close frees the slot as GitHub answers the call's last trip, and again as the call ends. It
// releases the slot even where it freed it already: the App holds free a slot only for the call
// that took it, so a late release frees nothing another call has taken since.
func (s *appSlot) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.freed = true
	s.release()
}

func (c *Client) countRefused(ctx context.Context, scope, authorization, resource string) {
	if report, _ := ctx.Value(requestReportKey{}).(func(RequestAnswer)); report != nil {
		report(RequestAnswer{AppID: c.app.ID, Refused: true, Rate: RateHeaders{Resource: resource, HasResource: resource != ""}})
	}
	if scope == c.appScope {
		ctx = githubrate.WithApp(ctx, c.rateApp)
	}
	c.rate.Refused(ctx, authorization, resource)
}

const (
	searchResource     = "search"
	codeSearchResource = "code_search"
)

func restResource(path string) string {
	switch {
	case strings.HasPrefix(path, "/search/code"):
		return codeSearchResource
	case strings.HasPrefix(path, "/search/"):
		return searchResource
	}
	return githubrate.Core
}

func (c *Client) recordRESTLimit(ctx context.Context, scope string, limited *RateLimitError, primary bool) {
	limited.appRESTLimit, limited.restPrimary = scope == AppScope, primary
	if c.limits == nil || scope == "" {
		return
	}
	c.rememberHold(scope, c.holdFor(limited.Wait, false), primary)
	record, cancel := c.limitRecordContext(ctx)
	defer cancel()
	write := c.limits.Record
	if primary {
		write = c.limits.RecordRESTPrimary
	}
	recorded, err := write(record, scope, limited.Wait, limitCause(!primary))
	if err != nil {
		slog.Error("dispatch githubapp: GitHub's rate limit was not recorded; other processes may ask GitHub inside it", "scope", scope, "wait", limited.Wait, "error", err)
		return
	}
	c.rememberHold(scope, c.holdFor(max(limited.Wait, recorded.Wait), true), recorded.RESTOnly)
	c.reportHold(recorded, 0)
}

func (c *Client) newRESTRequest(ctx context.Context, method, target, token string, options restOptions, body []byte) (*restCall, error) {
	call := &restCall{restOptions: options, caller: ctx}
	if call.limit == 0 && !call.raw {
		call.limit = responseLimit
	}
	req, err := c.rest.NewRequest(context.WithValue(ctx, restCallKey{}, call), method, target, nil)
	if err != nil {
		return nil, fmt.Errorf("build %s %s: %w", method, ShownBody(target), ShownErr(err))
	}
	if body != nil {
		req.ContentLength = int64(len(body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		req.Body, _ = req.GetBody()
		req.Header.Set("Content-Type", "application/json")
	}
	if c.isAPIOrigin(req.URL) {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if options.accept == "" {
		options.accept = mediaTypeJSON
	}
	req.Header.Set("Accept", options.accept)
	if options.etag != "" {
		req.Header.Set("If-None-Match", options.etag)
	}
	call.request = req
	return call, nil
}

func (call *restCall) close() {
	if call.cancel != nil {
		call.cancel()
	}
	call.slot.close()
}

// onClose has close call stop too.
func (call *restCall) onClose(stop context.CancelFunc) {
	prior := call.cancel
	if prior == nil {
		call.cancel = stop
		return
	}
	call.cancel = func() {
		stop()
		prior()
	}
}

func (c *Client) readREST(ctx context.Context, method, target, token string, options restOptions) ([]byte, int, http.Header, error) {
	body, status, header, _, err := c.readRESTResponse(ctx, method, target, token, options, nil)
	return body, status, header, err
}

func (c *Client) readRESTResponse(ctx context.Context, method, target, token string, options restOptions, payload []byte) ([]byte, int, http.Header, *github.Response, error) {
	call, err := c.newRESTRequest(ctx, method, target, token, options, payload)
	if err != nil {
		return nil, 0, nil, nil, err
	}
	defer call.close()
	var buffer bytes.Buffer
	response, err := c.rest.Do(call.request, &buffer)
	var httpResponse *http.Response
	if response != nil {
		httpResponse = response.Response
	}
	body, status, header, err := call.result(httpResponse, buffer.Bytes(), err)
	return body, status, header, response, err
}

func (call *restCall) result(response *http.Response, body []byte, err error) ([]byte, int, http.Header, error) {
	if call.refused != nil {
		return nil, 0, nil, call.refused
	}
	if answer := call.answer; answer != nil && (response != nil || call.terminal) {
		if answer.limited != nil && answer.limited.Incomplete {
			return nil, 0, nil, answer.limited
		}
		if answer.limited != nil && !call.raw {
			return answer.body, answer.status, answer.header, answer.limited
		}
		return answer.body, answer.status, answer.header, nil
	}
	if call.readErr != nil {
		err = call.readErr
	}
	if err != nil {
		if held, ok := AsRateLimit(err); ok && held.Held {
			noteFailure(call.caller, held)
			return nil, 0, nil, held
		}
		if !call.oneTrip && response == nil && (err == context.Canceled || err == context.DeadlineExceeded) {
			method := call.request.Method
			err = &url.Error{Op: method[:1] + strings.ToLower(method[1:]), URL: call.request.URL.String(), Err: err}
		}
		method, target := call.request.Method, ShownBody(call.request.URL.String())
		var tooLarge *ResponseTooLargeError
		var readErr *restReadError
		var incomplete *ResponseReadError
		var noAnswer bool
		switch {
		case errors.As(err, &incomplete):
			err = fmt.Errorf("read %s %s response: %w", method, target, ShownErr(incomplete))
		case errors.As(err, &tooLarge):
			err = fmt.Errorf("%s %s: %w", method, target, tooLarge)
		case errors.As(err, &readErr):
			err = fmt.Errorf("read %s %s response: %w", method, target, ShownErr(readErr.error))
			noAnswer = true
		default:
			_, transportError := err.(*url.Error)
			noAnswer = response == nil && (transportError || call.oneTrip)
			err = fmt.Errorf("%s %s: %w", method, target, ShownErr(err))
		}
		if noAnswer {
			err = &noAnswerError{error: err, callerEnded: call.caller.Err() != nil}
		}
		noteFailure(call.caller, err)
		return nil, 0, nil, err
	}
	return body, response.StatusCode, response.Header, nil
}

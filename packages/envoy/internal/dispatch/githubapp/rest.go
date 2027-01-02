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
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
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

// WithRESTRequestPermit asks for a permit before each REST transport attempt on ctx,
// including retries, redirects and token requests. A refused permit sends nothing, and the call
// answers the permit's error, also where the permit ended ctx: go-github answers an ended
// context's own error in place of the transport's.
func WithRESTRequestPermit(ctx context.Context, permit func(context.Context) error) context.Context {
	return context.WithValue(ctx, restRequestPermitKey{}, permit)
}

func restRequestPermit(ctx context.Context) func(context.Context) error {
	permit, _ := ctx.Value(restRequestPermitKey{}).(func(context.Context) error)
	return permit
}

type restTransport func(*http.Request) (*http.Response, error)

func (t restTransport) RoundTrip(req *http.Request) (*http.Response, error) { return t(req) }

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
	var counted http.RoundTripper = restTransport(func(req *http.Request) (*http.Response, error) {
		response, err := network.RoundTrip(req)
		if call, _ := req.Context().Value(restCallKey{}).(*restCall); call != nil && err == nil {
			c.readRESTAnswer(req, response, call)
		}
		return response, err
	})
	if c.rate != nil {
		counted = c.rate.CountingTransport(origin.String(), counted)
	}
	shared := restTransport(func(req *http.Request) (*http.Response, error) {
		call, _ := req.Context().Value(restCallKey{}).(*restCall)
		refuse := func(held *RateLimitError) (*http.Response, error) {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"),
				restResource(strings.TrimPrefix(req.URL.EscapedPath(), prefix)))
			return nil, held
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
				if req.Body != nil {
					_ = req.Body.Close()
				}
				call.refused = &restPermitRefusal{abort}
				return nil, call.refused
			}
			if read {
				call.known = known
			}
			if held != nil {
				return refuse(held)
			}
			return nil, nil
		}
		if call != nil && call.bounded == nil {
			if response, err := admit(); err != nil {
				return response, err
			}
		}
		permitCtx := req.Context()
		if call != nil && call.bounded != nil {
			permitCtx = call.bounded
		}
		if permit := restRequestPermit(permitCtx); permit != nil {
			if err := permit(permitCtx); err != nil {
				if req.Body != nil {
					_ = req.Body.Close()
				}
				refused := &restPermitRefusal{err}
				if call != nil {
					call.refused = refused
				}
				return nil, refused
			}
			if call != nil {
				if held := c.heldSince(call.view(), call.known); held != nil {
					return refuse(held)
				}
			}
		}
		if call == nil {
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
				return response, err
			}
		}
		if call.bounded == nil {
			// A caller that ended while the call was admitted, or while its permit answered, gets
			// its call unsent, with no budget spent and no send noted; main's transport sent
			// nothing on an ended context either.
			if err := call.caller.Err(); err != nil {
				if req.Body != nil {
					_ = req.Body.Close()
				}
				return nil, context.Cause(call.caller)
			}
		}
		// The App holds are asked again as the trip goes out, after the shared limits' read and the
		// permit, which may have kept the call waiting: a limit the process learned meanwhile holds
		// the trip, and a call admitted with no slot while the process's view of the listener's
		// hold was current takes the slot where that view no longer is (AppAdmission.Confirm). The
		// check reads only what the process keeps.
		if call.confirm != nil {
			confirmCtx := call.caller
			if call.bounded != nil {
				confirmCtx = call.bounded
			}
			again, held, err := c.confirmAppAdmission(confirmCtx, call.confirm)
			switch {
			case held != nil:
				call.slot.close()
				return refuse(&RateLimitError{Wait: held.Wait, Scope: call.scope, Held: true, Recorded: held.Recorded})
			case err != nil:
				call.slot.close()
				if req.Body != nil {
					_ = req.Body.Close()
				}
				call.refused = &restPermitRefusal{err}
				return nil, call.refused
			case again != nil:
				call.holdSlot(again.Release, c.appSlotBound)
				call.appRefused, call.confirm = again.Refused, again.Confirm
			}
		}
		if err := githubreads.Spend(call.caller); err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, err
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
		response, err := c.conditionalRoundTrip(call, counted, req.WithContext(bounded))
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
	httpClient.Transport = restTransport(func(req *http.Request) (*http.Response, error) {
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
	read := Limits.Wait
	if pastPrimary {
		read = Limits.SharedWait
	}
	wait, recorded, err := c.limitWait(ctx, scope, read)
	if err != nil {
		slog.Warn("dispatch githubapp: the shared GitHub rate limit was not read; a permitted request still checks the client's known holds", "scope", scope, "error", err)
		return nil, false, admitted, nil
	}
	if wait > 0 {
		c.rememberHold(scope, rememberedHold{until: c.limitNow().Add(wait), recorded: recorded, inLedger: true}, !pastPrimary)
		return &RateLimitError{Wait: wait, Scope: scope, Held: true, Recorded: recorded}, true, admitted, nil
	}
	return nil, true, admitted, nil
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

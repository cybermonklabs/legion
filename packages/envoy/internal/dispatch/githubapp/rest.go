package githubapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const (
	mintResponseLimit = 16 << 20
	mintEndpoint      = "/app/installations/{id}/access_tokens"
)

// restOptions defaults to a 1 MiB JSON read under scope. Raw readers leave a complete limit
// refusal in the status/body/headers unless they request the authenticated refusal as an error.
type restOptions struct {
	scope, accept, etag    string
	limit                  int64
	pastHold, raw, oneTrip bool
	returnLimit            bool
	wantStatus             int // A JSON destination decodes only this status when set.
}

type restCallKey struct{}

type restCall struct {
	restOptions
	caller  context.Context
	bounded context.Context
	cancel  context.CancelFunc
	request *http.Request
	// route is the route of the call's first request (githubrate.Route), which its hold is read
	// for and to which the counter credits the window its final answer names, whatever hop answered.
	route string

	answer        *restAnswer // An answer go-github does not pass to its destination.
	readErr       error
	terminal      bool
	authenticated bool // The answering hop was on the API origin and carried the call's credential.
}

type restAnswer struct {
	bytes.Reader
	body     []byte
	status   int
	header   http.Header
	limited  *RateLimitError
	complete bool
	// primary is whether limited is the REST primary limit (githubrate.PrimaryLimit), which
	// GitHub counts apart from GraphQL points (recordRESTLimit).
	primary bool
}

// QuotaBodySnapshot reports whether the buffered bytes ended at a real EOF.
func (a *restAnswer) QuotaBodySnapshot() ([]byte, bool) { return a.body, a.complete }
func (*restAnswer) Close() error                        { return nil }

// ResponseReadError preserves GitHub's non-2xx status when its body could not be read.
// The cause can be a ResponseTooLargeError or a read error such as io.ErrUnexpectedEOF.
// When the headers or bytes already read establish a limit, it also carries that rate error.
type ResponseReadError struct {
	Status int
	causes [2]error // The body read failure, then the rate error when the refusal named a limit.
}

func (e *ResponseReadError) Error() string {
	return fmt.Sprintf("GitHub answered %d: %v", e.Status, e.causes[0])
}

func (e *ResponseReadError) Unwrap() []error {
	if e.causes[1] != nil {
		return e.causes[:]
	}
	if e.causes[0] != nil {
		return e.causes[:1]
	}
	return nil
}

// errRESTStatusHandled stops go-github's own status handling. The REST transport has already
// read the answer and classified it, and raw readers need the complete body even on errors.
var errRESTStatusHandled = errors.New("dispatch handled the GitHub REST status")

type restPermitRefusal struct{ error }

func (e *restPermitRefusal) Unwrap() error { return e.error }

type restRequestPermitKey struct{}

// WithRESTRequestPermit asks for a permit before each REST transport attempt on ctx,
// including retries, redirects and token requests. A refused permit sends nothing.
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

	// From the network out: the access line's count (accesslog.GitHubTransport), which counts each
	// request the client hands to the network; the request observer and the native receipts, which
	// each record an answer when its headers arrive, before any body read; the limit classifier and
	// the body bound (readRESTAnswer); the rate counter, which reads the bounded answer they leave
	// (restAnswer.QuotaBodySnapshot); then, in shared, the attempt record, the shared hold and the App's mark
	// (githubrate.WithApp). Requests without a REST call (GraphQL and artifact storage) share the
	// access line's count, the observer, the receipts and the counter, and read their own answers.
	var network http.RoundTripper = requestObserverTransport{client: c, base: base, prefix: strings.TrimSuffix(origin.EscapedPath(), "/")}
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
		if call != nil && call.bounded == nil {
			call.route = githubrate.Route(req.Method, c.apiPath(req.URL))
			var held *RateLimitError
			if call.pastHold {
				held = c.heldSharedLimit(call.caller, call.scope)
			} else {
				held = c.heldRoute(call.caller, call.scope, call.route)
			}
			if held != nil {
				if req.Body != nil {
					_ = req.Body.Close()
				}
				return nil, held
			}
		}
		permitCtx := req.Context()
		if call != nil && call.bounded != nil {
			permitCtx = call.bounded
		}
		// A local refusal has no transport timing or GitHub attempt to record.
		if permit := restRequestPermit(permitCtx); permit != nil {
			if err := permit(permitCtx); err != nil {
				if req.Body != nil {
					_ = req.Body.Close()
				}
				return nil, &restPermitRefusal{err}
			}
		}
		if call == nil {
			return counted.RoundTrip(req)
		}
		if call.bounded == nil {
			call.bounded, call.cancel = c.requestDeadline.WithTimeout(clock.Real(), req.Context(), c.callTimeout())
			call.bounded = githubrate.WithRoute(call.bounded, call.route)
			githubreads.NoteSent(call.caller)
		}
		call.answer = nil // A redirect starts another round trip of the same call.
		bounded := call.bounded
		call.authenticated = req.Header.Get("Authorization") != "" && c.isAPIOrigin(req.URL)
		if c.rate != nil && call.scope == c.appScope && call.authenticated {
			// Mark each authenticated hop, not the whole call: a redirect outside the
			// API origin must not inherit App attribution after its credential is removed.
			bounded = githubrate.WithApp(bounded, c.rateApp)
		}
		response, err := counted.RoundTrip(req.WithContext(bounded))
		if call.answer != nil && call.answer.limited != nil {
			// Note the answer before the ledger write, which can outlive the caller.
			noteFailure(call.caller, limitNoted(call.request.Method, call.request.URL.String(), call.answer.limited))
			if call.authenticated {
				// An answer off the API origin holds none of GitHub's budgets.
				endpoint := restEndpoint(call.request.Method, c.apiPath(call.request.URL))
				c.recordRESTLimit(call.caller, call.scope, endpoint, call.answer.limited, call.answer.primary)
			}
		} else if incomplete, ok := call.readErr.(*ResponseReadError); ok {
			if limited, ok := incomplete.causes[1].(*RateLimitError); ok {
				c.recordRESTLimit(call.caller, call.scope, "", limited, false)
			}
		}
		return response, err
	})
	httpClient.Transport = restTransport(func(req *http.Request) (*http.Response, error) {
		// net/http can copy Authorization to another port or a subdomain. Check every
		// hop before the counter or network sees the credential.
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

// apiPath is u's escaped path below the API origin's own path: the path of a GitHub endpoint,
// whatever root the client was given.
func (c *Client) apiPath(u *url.URL) string {
	return strings.TrimPrefix(u.EscapedPath(), strings.TrimSuffix(c.apiOrigin.EscapedPath(), "/"))
}

func (c *Client) readRESTAnswer(req *http.Request, response *http.Response, call *restCall) {
	path := c.apiPath(req.URL)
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
		return // The SDK reads the successful body into its destination.
	}
	if !call.oneTrip && c.http.CheckRedirect == nil && followsRedirect(response) {
		return // net/http follows the redirect; the intermediate body is not an API answer.
	}
	data, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	answer := &restAnswer{body: data, status: status, header: response.Header, complete: err == nil}
	answer.Reset(data)
	response.Body = answer
	if err != nil {
		// The counter above reads this cut body, which can have lost GitHub's wording of a
		// secondary limit: it counts the call and learns no window from it.
		githubrate.Incomplete(req.Context())
		call.readErr = err
		if status/100 != 2 {
			incomplete := &ResponseReadError{Status: status, causes: [2]error{err}}
			if call.authenticated {
				if limited := rateLimitAt(status, response.Header, data, c.limitNow()); limited != nil {
					// A cut body can have lost the wording that distinguishes a shared secondary
					// limit from a primary window refusal.
					limited.resource, limited.reset = "", time.Time{}
					incomplete.causes[1] = limited
				}
			}
			call.readErr = incomplete
		}
		return
	}
	call.answer = answer
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		var kind githubrate.LimitKind
		answer.limited, kind = classifyLimitAt(status, response.Header, data, c.limitNow())
		answer.primary = kind == githubrate.PrimaryLimit
	}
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

type noAnswerError struct{ error }

func (e *noAnswerError) Unwrap() error { return e.error }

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

// restEndpoint leaves out the request's query and replaces IDs with a path placeholder.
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

// heldSharedLimit checks the exact scope's hold shared by REST and GraphQL. Neither a REST
// primary hold on that scope nor a hold on a REST window can stop these calls.
func (c *Client) heldSharedLimit(ctx context.Context, scope string) *RateLimitError {
	if c.limits == nil || scope == "" {
		return nil
	}
	limit, found, err := c.limitInForce(ctx, scope, true)
	if err != nil {
		slog.Warn("dispatch githubapp: the shared GitHub rate limit was not read; the request is sent", "scope", scope, "error", err)
	} else if found {
		return heldRateLimit(limit)
	}
	return nil
}

// heldRoute reads the scope's hold and all its windows' holds in one query and returns the
// latest-ending one that applies to route. The call is sent if the ledger read fails or if the
// client cannot place the route on any held window and the scope has no hold.
func (c *Client) heldRoute(ctx context.Context, scope, route string) *RateLimitError {
	if c.limits == nil || scope == "" {
		return nil
	}
	limits, err := c.limitsHeld(ctx, scope)
	if err != nil {
		slog.Warn("dispatch githubapp: the shared GitHub rate limit was not read; the request is sent", "scope", scope, "error", err)
		return nil
	}
	var held *limitstate.Limit
	for i := range limits {
		limit := &limits[i]
		if limit.Wait > 0 && c.routeHolds(scope, route, limit.Scope) && (held == nil || limit.Until.After(held.Until)) {
			held = limit
		}
	}
	if held == nil {
		return nil
	}
	return heldRateLimit(*held)
}

func heldRateLimit(row limitstate.Limit) *RateLimitError {
	return &RateLimitError{Wait: row.Wait, Until: row.Until, Scope: row.Scope, Held: true, Recorded: row.Recorded()}
}

// routeHolds is whether the row recorded under limitScope holds a call on route under scope:
// scope's own row holds every call, and the row of one of an installation's windows (WindowScope)
// only a call whose route last answered on that window (githubrate.Counter.MatchesWindow). A
// client with no Counter knows no route's window, so no window's row holds its calls.
func (c *Client) routeHolds(scope, route, limitScope string) bool {
	if limitScope == scope {
		return true
	}
	installation, ok := installationOfScope(scope)
	if !ok || c.rate == nil {
		return false
	}
	resource, reset, ok := windowOf(limitScope, scope)
	return ok && c.rate.MatchesWindow(installation, route, resource, reset)
}

// LimitScope is the scope the limit err carries is recorded under for a call budgeted under scope
// (recordRESTLimit): its window's (WindowScope) where err is GitHub's primary refusal of a call of
// an installation that names its window (rateLimitAt), and scope for every other error. A caller
// that classifies a raw read's answer itself (CheckRepositoryResponse), whose *RateLimitError
// carries no scope, names the limit it met by it.
func LimitScope(scope string, err error) string {
	limited, ok := AsRateLimit(err)
	if !ok || limited.resource == "" {
		return scope
	}
	if _, installation := installationOfScope(scope); !installation {
		return scope
	}
	return WindowScope(scope, limited.resource, limited.reset)
}

// recordRESTLimit records the limit GitHub answered a call of endpoint (restEndpoint) under scope
// with, in the shared ledger. A primary refusal of an installation's call that names its window is
// recorded under that window's scope (LimitScope), which limited then names, and writes one WARN
// line: it holds only the calls whose route last answered on that window, until the recorded hold
// ends. A primary refusal without a usable window holds REST at the exact scope, not GraphQL.
// Other refusals hold both transports. The log names the diagnostic endpoint, not a route key
// that may contain the original path.
func (c *Client) recordRESTLimit(ctx context.Context, scope, endpoint string, limited *RateLimitError, primary bool) {
	limitScope := LimitScope(scope, limited)
	limited.Scope = limitScope
	if c.limits == nil || limitScope == "" {
		return
	}
	// A limit GitHub answered is recorded even after its caller's context ends.
	record, cancel := c.limitRecordContext(ctx)
	defer cancel()
	write := c.limits.Record
	if primary {
		write = c.limits.RecordRESTPrimary
	}
	row, err := write(record, limitScope, limited.Wait)
	if err != nil {
		slog.Error("dispatch githubapp: GitHub's rate limit was not recorded; other processes may ask GitHub inside it", "scope", limitScope, "wait", limited.Wait, "error", err)
		return
	}
	limited.useRecordedLimit(row)
	if limitScope != scope {
		slog.Warn("dispatch githubapp: GitHub refused a call on one rate window; calls whose last answer named that window wait for the recorded hold to end",
			"scope", limitScope, "resource", limited.resource, "reset", limited.reset.Format(time.RFC3339), "wait", limited.Wait,
			"route", endpoint, "caller", githubrate.CallerOf(ctx))
	}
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
		// Keep the compact JSON already used for token mints. NewRequest's JSON encoder
		// would add a newline.
		req.ContentLength = int64(len(body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
		req.Body, _ = req.GetBody()
		req.Header.Set("Content-Type", "application/json")
	}
	// WithAuthToken replaces the transport of the shared HTTP client and binds it to one
	// fixed token. Both kinds of token rotate, so put the current bearer on the request.
	if token != "" && c.isAPIOrigin(req.URL) {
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
	var refused *restPermitRefusal
	if errors.As(err, &refused) {
		return nil, 0, nil, refused
	}
	if answer := call.answer; answer != nil && (response != nil || call.terminal) {
		if answer.limited != nil && (!call.raw || call.returnLimit && call.authenticated) {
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
		// go-github returns the bare context error when the caller has already ended.
		// Keep the same URL error shape as net/http for a canceled API request.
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
			noAnswer = response == nil && transportError
			err = fmt.Errorf("%s %s: %w", method, target, ShownErr(err))
		}
		if noAnswer {
			err = &noAnswerError{err}
		}
		noteFailure(call.caller, err)
		return nil, 0, nil, err
	}
	return body, response.StatusCode, response.Header, nil
}

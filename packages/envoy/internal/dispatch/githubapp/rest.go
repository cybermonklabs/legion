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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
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
	returnLimit            bool
	wantStatus             int
}

type restCallKey struct{}

type restCall struct {
	restOptions
	caller  context.Context
	bounded context.Context
	cancel  context.CancelFunc
	request *http.Request
	route   string

	refused       *restPermitRefusal
	answer        *restAnswer
	readErr       error
	terminal      bool
	replayed      bool
	authenticated bool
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
// The cause can be a ResponseTooLargeError or a read error such as io.ErrUnexpectedEOF.
// When the headers or bytes already read establish a limit, it also carries that rate error.
type ResponseReadError struct {
	Status int
	causes [2]error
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

var errRESTStatusHandled = errors.New("dispatch handled the GitHub REST status")

type restPermitRefusal struct{ error }

func (e *restPermitRefusal) Unwrap() error { return e.error }

type restRequestPermitKey struct{}

// WithRESTRequestPermit asks for a permit before each REST transport attempt on ctx,
// including retries, redirects and token requests, and before each send net/http makes again of
// a request it has sent: net/http asks the request for its body again before such a send, and a
// request goes down with a body whose GetBody asks the permit first (askedBeforeResends). A
// refused permit sends nothing, and the call answers the permit's error, also where the permit
// ended ctx: go-github answers an ended context's own error in place of the transport's.
func WithRESTRequestPermit(ctx context.Context, permit func(context.Context) error) context.Context {
	return context.WithValue(ctx, restRequestPermitKey{}, permit)
}

func restRequestPermit(ctx context.Context) func(context.Context) error {
	permit, _ := ctx.Value(restRequestPermitKey{}).(func(context.Context) error)
	return permit
}

// askedBeforeResends is req as the transport below it gets it, with each send of req again asked
// of take first. net/http asks a request for its body again (GetBody) before it sends the request
// again, and asks only a request that has a body: a request with none goes down with an empty one
// (emptyRequestBody), and a GetBody that answers take's refusal sends nothing. What HTTP/1 sends
// for the empty body depends on the method. A request of any method but POST, PUT and PATCH, a GET
// among them, carries it with the identity transfer encoding, so HTTP/1 sends neither
// Content-Length nor Transfer-Encoding, as for no body, and does not first read the body for up to
// 200 ms, after which it would send chunks. A POST, PUT or PATCH with no body goes with
// Transfer-Encoding: chunked and an empty last chunk, where net/http would send Content-Length: 0.
// HTTP/2 sends the empty body of any method as an empty last DATA frame. A body with no GetBody is
// not sent again once written, so such a req goes down as it is.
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
				resource, _, named := windowOf(held.Scope, call.scope)
				if !named {
					resource = restResource(c.apiPath(req.URL))
				}
				c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
				return nil, held
			}
		}
		permitCtx := req.Context()
		if call != nil && call.bounded != nil {
			permitCtx = call.bounded
		}
		if permit := restRequestPermit(permitCtx); permit != nil {
			take := func() error {
				if err := permit(permitCtx); err != nil {
					refused := &restPermitRefusal{err}
					if call != nil {
						call.refused = refused
					}
					return refused
				}
				return nil
			}
			if err := take(); err != nil {
				if req.Body != nil {
					_ = req.Body.Close()
				}
				return nil, err
			}
			req = askedBeforeResends(req, take)
		}
		if call == nil {
			return counted.RoundTrip(req)
		}
		if err := githubreads.Spend(call.caller); err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, err
		}
		if call.bounded == nil {
			call.bounded, call.cancel = c.requestDeadline.WithTimeout(clock.Real(), req.Context(), c.callTimeout())
			call.bounded = githubrate.WithRoute(call.bounded, call.route)
			githubreads.NoteSent(call.caller)
		}
		call.answer = nil
		bounded := call.bounded
		call.authenticated = req.Header.Get("Authorization") != "" && c.isAPIOrigin(req.URL)
		if c.rate != nil && call.scope == c.appScope && call.authenticated {
			bounded = githubrate.WithApp(bounded, c.rateApp)
		}
		response, err := c.conditionalRoundTrip(call, counted, req.WithContext(bounded))
		if call.answer != nil && call.answer.limited != nil {
			noteFailure(call.caller, limitNoted(call.request.Method, call.request.URL.String(), call.answer.limited))
			if call.authenticated {
				endpoint := restEndpoint(call.request.Method, c.apiPath(call.request.URL))
				c.recordRESTLimit(call.caller, call.scope, endpoint, call.answer.limited, call.answer.primary)
			}
		} else if incomplete, ok := call.readErr.(*ResponseReadError); ok {
			if limited, ok := incomplete.causes[1].(*RateLimitError); ok {
				endpoint := restEndpoint(call.request.Method, c.apiPath(call.request.URL))
				c.recordRESTLimit(call.caller, call.scope, endpoint, limited, limited.resource != "")
			}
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
	if err != nil {
		githubrate.Incomplete(req.Context())
		call.readErr = err
		if status/100 != 2 {
			incomplete := &ResponseReadError{Status: status, causes: [2]error{err}}
			if call.authenticated {
				if limited := rateLimitAt(status, response.Header, data, c.limitNow()); limited != nil {
					if !exhaustedWindow(response.Header) {
						limited.resource, limited.reset = "", time.Time{}
					}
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

func (c *Client) countRefused(ctx context.Context, scope, authorization, resource string) {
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

func exhaustedWindow(header http.Header) bool {
	if header.Get("X-RateLimit-Remaining") != "0" {
		return false
	}
	_, _, named := githubrate.NamedWindow(header)
	return named
}

func heldRateLimit(row limitstate.Limit) *RateLimitError {
	return &RateLimitError{Wait: row.Wait, Until: row.Until, Scope: row.Scope, Held: true, Recorded: row.Recorded()}
}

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

func (c *Client) recordRESTLimit(ctx context.Context, scope, endpoint string, limited *RateLimitError, primary bool) {
	limitScope := LimitScope(scope, limited)
	limited.Scope = limitScope
	if c.limits == nil || limitScope == "" {
		return
	}
	record, cancel := c.limitRecordContext(ctx)
	defer cancel()
	write := c.limits.Record
	if primary {
		write = c.limits.RecordRESTPrimary
	}
	row, err := write(record, limitScope, limited.Wait, limitCause(!primary))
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
	c.reportHold(row, 0)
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
	if call.refused != nil {
		return nil, 0, nil, call.refused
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

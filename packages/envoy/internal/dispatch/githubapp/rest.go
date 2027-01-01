package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	known   map[string]*rememberedHold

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
// When the headers or bytes already read establish a limit, the rate error wraps the read error.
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
			resource, _, named := windowOf(held.Scope, call.scope)
			if !named {
				resource = restResource(c.apiPath(req.URL))
			}
			c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
			return nil, held
		}
		if call != nil && call.bounded == nil {
			call.route = githubrate.Route(req.Method, c.apiPath(req.URL))
			known := c.holdInLedger(call.view())
			var held *RateLimitError
			var read bool
			if call.pastHold {
				held, read = c.heldSharedLimit(call.caller, call.scope)
			} else {
				held, read = c.heldRoute(call.caller, call.scope, call.route)
			}
			if read {
				call.known = known
			}
			if held != nil {
				return refuse(held)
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
				if held := c.heldSince(call.view(), call.route, call.known); held != nil {
					return refuse(held)
				}
			}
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
			call.bounded, call.cancel = c.RequestDeadline.WithTimeout(clock.Real(), req.Context(), c.callTimeout())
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
	}
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		var kind githubrate.LimitKind
		answer.limited, kind = classifyLimitAt(status, response.Header, data, c.limitNow())
		answer.primary = kind == githubrate.PrimaryLimit
		if answer.limited != nil {
			answer.limited.Incomplete = !answer.complete || bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) && !json.Valid(data)
			if answer.limited.Incomplete && !exhaustedWindow(response.Header) {
				answer.limited.resource, answer.limited.reset = "", time.Time{}
			}
			if err != nil {
				answer.limited.readErr = &ResponseReadError{Status: status, causes: [2]error{err}}
			}
		}
	}
	if err != nil && (answer.limited == nil || call.raw && !call.authenticated) {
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
	ledgerUntil     time.Time
}

func (c *Client) rememberHold(scope, limitScope string, hold rememberedHold, restOnly bool) {
	now := c.limitNow()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, pastPrimary := range [...]bool{false, true} {
		if pastPrimary && restOnly {
			break
		}
		view := holdView{scope: scope, pastPrimary: pastPrimary}
		holds := c.holds[view]
		if holds == nil {
			holds = make(map[string]*rememberedHold)
			c.holds[view] = holds
		}
		for key, known := range holds {
			if !known.until.After(now) {
				delete(holds, key)
			}
		}
		known := holds[limitScope]
		if known != nil && !hold.ledgerUntil.IsZero() &&
			hold.ledgerUntil.Equal(known.ledgerUntil) && hold.recorded.Equal(known.recorded) {
			continue
		}
		if known == nil || known.until.Before(hold.until) ||
			known.until.Equal(hold.until) && !hold.ledgerUntil.IsZero() && known.ledgerUntil.IsZero() {
			latest := hold
			holds[limitScope] = &latest
		}
	}
}

func (c *Client) rememberLedgerHold(scope string, row limitstate.Limit) {
	c.rememberHold(scope, row.Scope, rememberedHold{
		until: c.limitNow().Add(row.Wait), recorded: row.Recorded(), ledgerUntil: row.Until,
	}, row.RESTOnly)
}

func (c *Client) holdInLedger(view holdView) map[string]*rememberedHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	var known map[string]*rememberedHold
	for scope, hold := range c.holds[view] {
		if !hold.ledgerUntil.IsZero() {
			if known == nil {
				known = make(map[string]*rememberedHold)
			}
			known[scope] = hold
		}
	}
	return known
}

func (c *Client) heldSince(view holdView, route string, known map[string]*rememberedHold) *RateLimitError {
	c.mu.Lock()
	holds := maps.Clone(c.holds[view])
	c.mu.Unlock()
	now := c.limitNow()
	var latest *RateLimitError
	for scope, hold := range holds {
		if hold == known[scope] || !hold.until.After(now) || !c.routeHolds(view.scope, route, scope) {
			continue
		}
		if latest == nil || hold.until.After(latest.retryAt) {
			until := hold.ledgerUntil
			if until.IsZero() {
				until = hold.until
			}
			latest = &RateLimitError{
				Wait: hold.until.Sub(now), Until: until, Scope: scope, Held: true, Recorded: hold.recorded,
				retryAt: hold.until,
			}
		}
	}
	return latest
}

func (c *Client) heldSharedLimit(ctx context.Context, scope string) (*RateLimitError, bool) {
	if c.limits == nil || scope == "" {
		return nil, false
	}
	limit, found, err := c.limitInForce(ctx, scope, true)
	if err != nil {
		slog.Warn("dispatch githubapp: the shared GitHub rate limit was not read; a permitted request still checks the client's known holds", "scope", scope, "error", err)
		return nil, false
	}
	if found {
		c.rememberLedgerHold(scope, limit)
		return heldRateLimit(limit), true
	}
	return nil, true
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

func (c *Client) heldRoute(ctx context.Context, scope, route string) (*RateLimitError, bool) {
	if c.limits == nil || scope == "" {
		return nil, false
	}
	limits, err := c.limitsHeld(ctx, scope)
	if err != nil {
		slog.Warn("dispatch githubapp: the shared GitHub rate limit was not read; a permitted request still checks the client's known holds", "scope", scope, "error", err)
		return nil, false
	}
	var held *limitstate.Limit
	for i := range limits {
		limit := &limits[i]
		if limit.Wait > 0 && c.routeHolds(scope, route, limit.Scope) && (held == nil || limit.Until.After(held.Until)) {
			held = limit
		}
	}
	if held == nil {
		return nil, true
	}
	c.rememberLedgerHold(scope, *held)
	return heldRateLimit(*held), true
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

// routeHolds is whether the hold recorded under limitScope stops a call of route budgeted under
// scope. The installation's own hold stops every call of it. A hold on one of its windows stops a
// route whose last answer named that window (MatchesWindow), and every route this client cannot
// place on a window because no answer named one (LastWindow), as the installation's own hold would:
// such a call is held, not sent to learn its window.
func (c *Client) routeHolds(scope, route, limitScope string) bool {
	if limitScope == scope {
		return true
	}
	resource, reset, ok := windowOf(limitScope, scope)
	if !ok {
		return false
	}
	installation, ok := installationOfScope(scope)
	if !ok {
		return false
	}
	if c.rate == nil {
		return true
	}
	if _, _, placed := c.rate.LastWindow(installation, route); !placed {
		return true
	}
	return c.rate.MatchesWindow(installation, route, resource, reset)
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
	limited.appRESTLimit, limited.restPrimary = scope == AppScope, primary
	if c.limits == nil || limitScope == "" {
		return
	}
	now := c.limitNow()
	c.rememberHold(scope, limitScope, rememberedHold{until: now.Add(limited.Wait), recorded: now}, primary)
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
	c.rememberLedgerHold(scope, row)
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
		if answer.limited != nil && answer.limited.Incomplete && (!call.raw || call.authenticated) {
			return nil, 0, nil, answer.limited
		}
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

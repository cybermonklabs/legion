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
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// mintResponseLimit bounds the answer to an installation token's mint (githubrate.MintRoute).
const mintResponseLimit = 16 << 20

// restOptions defaults to a 1 MiB JSON read under scope. Raw readers leave a limit
// GitHub answers in the status/body/headers; a hold always returns an error.
type restOptions struct {
	scope, accept, etag    string
	limit                  int64
	pastHold, raw, oneTrip bool
	wantStatus             int // A JSON destination decodes only this status when set.
}

type restCallKey struct{}

type restCall struct {
	restOptions
	caller  context.Context
	bounded context.Context
	cancel  context.CancelFunc
	request *http.Request

	answer   *restAnswer // An answer go-github does not pass to its destination.
	readErr  error
	terminal bool
}

type restAnswer struct {
	bytes.Reader
	body    []byte
	status  int
	header  http.Header
	limited *RateLimitError
}

// Bytes gives the rate counter the bounded body without copying or consuming it.
func (a *restAnswer) Bytes() []byte { return a.body }
func (*restAnswer) Close() error    { return nil }

// ResponseReadError preserves GitHub's non-2xx status when its body could not be read.
// The cause can be a ResponseTooLargeError or a read error such as io.ErrUnexpectedEOF.
type ResponseReadError struct {
	Status int
	err    error
}

func (e *ResponseReadError) Error() string {
	return fmt.Sprintf("GitHub answered %d: %v", e.Status, e.err)
}

func (e *ResponseReadError) Unwrap() error { return e.err }

// errRESTStatusHandled stops go-github's own status handling. The REST transport has already
// read the answer and classified it, and raw readers need the complete body even on errors.
var errRESTStatusHandled = errors.New("dispatch handled the GitHub REST status")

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
	// (restAnswer.Bytes); then, in shared, the attempt record, the shared hold and the App's mark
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
		counted = c.rate.CountingTransport(counted)
	}
	shared := restTransport(func(req *http.Request) (*http.Response, error) {
		call, _ := req.Context().Value(restCallKey{}).(*restCall)
		if call == nil {
			return counted.RoundTrip(req)
		}
		if call.bounded == nil {
			if !call.pastHold {
				// A window's hold is read against the call's route, the key under which the Counter
				// noted the window its last answer named (githubrate.Counter.LastWindow).
				if held := c.heldLimit(call.caller, call.scope, githubrate.Route(req.Method, req.URL.EscapedPath())); held != nil {
					if req.Body != nil {
						_ = req.Body.Close()
					}
					return nil, held
				}
			}
			call.bounded, call.cancel = c.requestDeadline.WithTimeout(clock.Real(), req.Context(), c.callTimeout())
			githubreads.NoteSent(call.caller)
		}
		call.answer = nil // A redirect starts another round trip of the same call.
		bounded := call.bounded
		if c.rate != nil && call.scope == c.appScope && req.Header.Get("Authorization") != "" && c.isAPIOrigin(req.URL) {
			// Mark each authenticated hop, not the whole call: a redirect outside the
			// API origin must not inherit App attribution after its credential is removed.
			bounded = githubrate.WithApp(bounded, c.rateApp)
		}
		response, err := counted.RoundTrip(req.WithContext(bounded))
		if call.answer != nil && call.answer.limited != nil {
			// Note the answer before the ledger write, which can outlive the caller.
			noteFailure(call.caller, limitNoted(call.request.Method, call.request.URL.String(), call.answer.limited))
			c.recordRESTLimit(call.caller, call.scope, githubrate.Route(req.Method, req.URL.EscapedPath()), call.answer.header, call.answer.limited)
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

func (c *Client) readRESTAnswer(req *http.Request, response *http.Response, call *restCall) {
	path := strings.TrimPrefix(req.URL.EscapedPath(), strings.TrimSuffix(c.apiOrigin.EscapedPath(), "/"))
	limit := call.limit
	if req.Method == http.MethodPost && githubrate.Route(req.Method, path) == githubrate.MintRoute {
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
	answer := &restAnswer{body: data, status: status, header: response.Header}
	answer.Reset(data)
	response.Body = answer
	if err != nil {
		call.readErr = err
		if status/100 != 2 {
			call.readErr = &ResponseReadError{Status: status, err: err}
		}
		return
	}
	call.answer = answer
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		answer.limited = rateLimitAt(status, response.Header, data, c.limitNow())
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
		return 0, &ResponseTooLargeError{Limit: r.limit, Endpoint: githubrate.Route(r.method, r.path)}
	}
	if r.left < int64(len(p)) {
		p = p[:r.left+1]
	}
	n, err := r.ReadCloser.Read(p)
	if int64(n) > r.left {
		n = int(r.left)
		r.left = -1
		return n, &ResponseTooLargeError{Limit: r.limit, Endpoint: githubrate.Route(r.method, r.path)}
	}
	r.left -= int64(n)
	if err != nil && err != io.EOF {
		err = &restReadError{err}
	}
	return n, err
}

type restReadError struct{ error }

func (e *restReadError) Unwrap() error { return e.error }

// heldLimit is the limit of the shared ledger that holds a call on route under scope, nil where
// none does: a limit recorded under scope itself (an App's limit, a secondary limit, a refusal that
// named no window), or the limit of one of scope's windows (WindowScope) whose resource is the one
// the route's last answer named and whose reset lies within githubrate.ResetDrift of that answer's
// reset (githubrate.Counter.LastWindow). GitHub names the window an endpoint charges only in its
// answer, so a route whose last answer named another window, or that no answer of this process has
// named yet, is sent; if GitHub refuses it, its refusal is recorded and names the window, and the
// route is held from then on. The limits are read latest-ending first, and the first that holds is
// answered. A client with no Counter has no route memory and holds a call under every window of
// scope, as an installation's limit holds it; every Dispatch client has one. An empty route (a
// GraphQL query, send) is held by a limit recorded under scope itself alone: a REST window's refusal
// spent none of GitHub's GraphQL budget. A read of the ledger that fails warns and holds nothing.
func (c *Client) heldLimit(ctx context.Context, scope, route string) *RateLimitError {
	if c.limits == nil || scope == "" {
		return nil
	}
	limits, err := c.limitsHeld(ctx, scope)
	if err != nil {
		slog.Warn("dispatch githubapp: the shared GitHub rate limit was not read; the request is sent", "scope", scope, "error", err)
		return nil
	}
	var named string
	var namedReset time.Time
	var known bool
	if installation, ok := strings.CutPrefix(scope, "installation:"); ok && route != "" && c.rate != nil {
		named, namedReset, known = c.rate.LastWindow(installation, route)
	}
	for _, limit := range limits {
		if limit.Wait <= 0 {
			continue
		}
		if limit.Scope != scope {
			// A window's row holds the call only where the route's last answer named that window; a
			// client with no Counter knows no route's window and is held by every window of scope.
			resource, reset, window := windowOf(limit.Scope, scope)
			if !window || route == "" || c.rate != nil && (!known || resource != named || reset.Sub(namedReset).Abs() > githubrate.ResetDrift) {
				continue
			}
		}
		return &RateLimitError{Wait: limit.Wait, Scope: limit.Scope, Held: true, Recorded: limit.Recorded()}
	}
	return nil
}

// recordRESTLimit records the limit GitHub answered a call on route under scope with, in the
// shared ledger. A primary refusal of an installation's call that names its window
// (primaryWindow) is recorded under that window's scope (WindowScope), which limited then names,
// and writes one WARN line: it holds only the calls whose route's last answer named that window,
// until GitHub's wait ends, its Retry-After or the window's reset (rateLimitWait). Every other
// limit is recorded under scope, as it holds every call of scope.
func (c *Client) recordRESTLimit(ctx context.Context, scope, route string, header http.Header, limited *RateLimitError) {
	if c.limits == nil || scope == "" {
		return
	}
	at := scope
	resource, reset, window := "", time.Time{}, false
	if strings.HasPrefix(scope, "installation:") {
		resource, reset, window = primaryWindow(limited.Status, header, []byte(limited.Body))
	}
	if window {
		at = WindowScope(scope, resource, reset)
		limited.Scope = at
	}
	// A limit GitHub answered is recorded even after its caller's context ends.
	record, cancel := c.limitRecordContext(ctx)
	defer cancel()
	if err := c.limits.Record(record, at, limited.Wait); err != nil {
		slog.Error("dispatch githubapp: GitHub's rate limit was not recorded; other processes may ask GitHub inside it", "scope", at, "wait", limited.Wait, "error", err)
		return
	}
	if window {
		slog.Warn("dispatch githubapp: GitHub refused a call on one rate window; calls whose last answer named that window wait for its reset",
			"scope", at, "resource", resource, "reset", reset.UTC().Format(time.RFC3339), "wait", limited.Wait,
			"route", route, "caller", githubrate.CallerOf(ctx))
	}
}

// primaryWindow is the window a refusal of status with header and body names, where it is GitHub's
// primary limit of that window: a 403 or 429 with no requests remaining (X-RateLimit-Remaining 0),
// a resource (X-RateLimit-Resource) and a reset in epoch seconds (X-RateLimit-Reset), whose body
// does not name the secondary limit (githubrate.NamesSecondaryLimit), the rule
// githubrate.Counter's noteSecondary calls a refusal primary by. A secondary limit that happens to
// meet a spent counter names a resource and a reset too, and holds the whole installation, as
// GitHub shares it between the installation's calls. A resource holding "/" names no window: its
// WindowScope would be no scope windowOf reads back, so its row would hold no call at all.
func primaryWindow(status int, header http.Header, body []byte) (resource string, reset time.Time, ok bool) {
	if status != http.StatusForbidden && status != http.StatusTooManyRequests || header.Get("X-RateLimit-Remaining") != "0" {
		return "", time.Time{}, false
	}
	resource = header.Get("X-RateLimit-Resource")
	seconds, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if resource == "" || strings.Contains(resource, "/") || err != nil || seconds <= 0 || githubrate.NamesSecondaryLimit(body) {
		return "", time.Time{}, false
	}
	return resource, time.Unix(seconds, 0).UTC(), true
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
	if answer := call.answer; answer != nil && (response != nil || call.terminal) {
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
		switch {
		case errors.As(err, &incomplete):
			err = fmt.Errorf("read %s %s response: %w", method, target, ShownErr(incomplete))
		case errors.As(err, &tooLarge):
			err = fmt.Errorf("%s %s: %w", method, target, tooLarge)
		case errors.As(err, &readErr):
			err = fmt.Errorf("read %s %s response: %w", method, target, ShownErr(readErr.error))
		default:
			err = fmt.Errorf("%s %s: %w", method, target, ShownErr(err))
		}
		noteFailure(call.caller, err)
		return nil, 0, nil, err
	}
	return body, response.StatusCode, response.Header, nil
}

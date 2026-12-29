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
	wantStatus             int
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
// Each attempt's end is set before its first permit is asked for, InstallationPermitSpan after it or
// at the call's own end. Each ask for a permit first checks whether the attempt's context has
// recorded its end (Go's timer records it asynchronously; the ask does not read the clock itself),
// so a GetBody asked after that refuses the send again; a permit asked for before then can still be
// granted after the end. net/http checks the context only before it writes: HTTP/1 hands the
// request to its writer, which writes and flushes without checking again, and HTTP/2 checks under
// its write mutex and then encodes and flushes the headers. So a send can go after the end. The
// budget counts each permit for sends up to 120 s after its take read the database's clock, on a
// steady clock, or up to 60 s across an isolated forward step of up to a minute
// (delivery.TakeCommitPullRead); a later send can fall outside, and nothing enforces that bound.
func WithRESTInstallationPermit(ctx context.Context, permit func(ctx context.Context, installation int64) error) context.Context {
	return context.WithValue(ctx, restInstallationPermitKey{}, permit)
}

func restInstallationPermit(ctx context.Context) func(context.Context, int64) error {
	permit, _ := ctx.Value(restInstallationPermitKey{}).(func(context.Context, int64) error)
	return permit
}

// InstallationPermitSpan bounds how long one attempt (WithRESTInstallationPermit) asks for
// permits: a charged attempt ends this long after it began to ask for its first permit, or at the
// call's own end where that comes first, and asks for none once its context has recorded that end.
// A send net/http began before the end can still go after it. A budget that charges each permit to
// the minute it was taken in and counts it for two minutes more than an hour counts each send that
// goes within 120 s of its permit on a steady clock.
const InstallationPermitSpan = 50 * time.Second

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
		first := call != nil && call.bounded == nil
		refuse := func(held *RateLimitError) (*http.Response, error) {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"),
				restResource(strings.TrimPrefix(req.URL.EscapedPath(), prefix)))
			return nil, held
		}
		if first {
			known := c.holdInLedger(call.view())
			held, read := c.heldLimit(call.caller, call.scope, call.pastHold)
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
				if held := c.heldSince(call.view(), call.known); held != nil {
					return refuse(held)
				}
			}
		}
		var endSends context.CancelFunc
		if permit := restInstallationPermit(permitCtx); permit != nil {
			if installation, charged := c.requestInstallation(req, call); charged {
				if first {
					call.bounded, call.cancel = c.requestDeadline.WithTimeout(clock.Real(), req.Context(), c.callTimeout())
					permitCtx = call.bounded
				}
				sendCtx, cancel := context.WithTimeout(permitCtx, InstallationPermitSpan)
				if call != nil {
					call.bounded = sendCtx
					call.onClose(cancel)
				} else {
					req, endSends = req.WithContext(sendCtx), cancel
				}
				take := func() error {
					if err := sendCtx.Err(); err != nil {
						return err
					}
					if err := permit(sendCtx, installation); err != nil {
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
					if endSends != nil {
						endSends()
					}
					return nil, err
				}
				req = askedBeforeResends(req, take)
			}
		}
		if call == nil {
			if endSends != nil {
				return roundTripWithin(counted, req, endSends)
			}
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
		}
		if first {
			githubreads.NoteSent(call.caller)
		}
		call.answer = nil
		bounded := call.bounded
		if c.rate != nil && call.scope == c.appScope && req.Header.Get("Authorization") != "" && c.isAPIOrigin(req.URL) {
			bounded = githubrate.WithApp(bounded, c.rateApp)
		}
		response, err := c.conditionalRoundTrip(call, counted, req.WithContext(bounded))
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

func (c *Client) heldLimit(ctx context.Context, scope string, pastPrimary bool) (*RateLimitError, bool) {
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

func (c *Client) recordRESTLimit(ctx context.Context, scope string, limited *RateLimitError, primary bool) {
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

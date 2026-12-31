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
	"sync/atomic"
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
// attempt. That reading takes time: a permit whose pace or fence must hold up to the send leaves it
// out. The transport checks each admitted REST attempt against the holds this process has learned
// since its own reading, and sends it with no wait of its own. A refused attempt sends nothing. An
// admitted attempt may carry the CI repair's charge for it (githubrate.Counter.Admit), its ticket,
// nil for an unguarded attempt: the transport puts the ticket on that attempt's request context
// alone (githubrate.WithRepairTicket), so the Counter settles it as it counts the attempt's answer,
// and each redirect hop takes a permit and a ticket of its own. The transport calls done once for
// each admitted attempt, when the attempt has ended, after the Counter (WithRateCounter) counted its
// answer: sent is whether the attempt went out, and sample is what the Counter took from its answer
// into the window of the attempt's installation (githubrate.WithWindowSample), its zero value where
// the Counter took nothing or the attempt has no installation.
type RequestPermit func(ctx context.Context, attempt RequestAttempt, held func() error) (done func(sent bool, sample githubrate.WindowSample), ticket *githubrate.Ticket, err error)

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

type admittedKey struct{}

type graphQLHeldKey struct{}

func graphQLHeld(ctx context.Context) func() error {
	if held, ok := ctx.Value(graphQLHeldKey{}).(func() error); ok {
		return held
	}
	return func() error { return nil }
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
	shared := restTransport(func(req *http.Request) (response *http.Response, err error) {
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
		if call != nil && call.bounded == nil {
			known := c.holdInLedger(call.view())
			held, read := c.heldLimit(call.caller, call.scope, call.pastHold)
			if read {
				call.known = known
			}
			if held != nil {
				c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
				return refuse(held)
			}
		}
		var sent, wantSample bool
		var sample *githubrate.WindowSample
		var ticket *githubrate.Ticket
		sampled := func(ctx context.Context) context.Context {
			if wantSample {
				ctx, sample = githubrate.WithWindowSample(ctx)
			}
			return githubrate.WithRepairTicket(ctx, ticket)
		}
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
				held = func() error {
					held, _ := c.heldLimit(call.caller, call.scope, call.pastHold)
					if held == nil {
						return nil
					}
					c.countRefused(call.caller, call.scope, req.Header.Get("Authorization"), resource)
					return held
				}
			}
			var done func(bool, githubrate.WindowSample)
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
			wantSample = attempt.Installation != 0
			defer func() {
				var got githubrate.WindowSample
				if sample != nil {
					got = *sample
				}
				done(sent, got)
			}()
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
		if call == nil {
			if err := githubreads.Spend(req.Context()); err != nil {
				return refuse(err)
			}
			githubreads.NoteSent(req.Context())
			if admitted, ok := req.Context().Value(admittedKey{}).(*atomic.Bool); ok {
				admitted.Store(true)
			}
			sent = true
			if wantSample || ticket != nil {
				req = req.WithContext(sampled(req.Context()))
			}
			return counted.RoundTrip(req)
		}
		if err := githubreads.Spend(call.caller); err != nil {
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
		bounded = sampled(bounded)
		sent = true
		response, err = c.conditionalRoundTrip(call, counted, req.WithContext(bounded))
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

package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

type graphQLSlots interface {
	TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (release func(), err error)
}

// GraphQL posts query/variables to the API origin's /graphql endpoint with an installation token,
// returning GitHub's complete JSON response body (an `{data, errors}` envelope the caller
// decodes) when it fits within the response limit. If reading fails, it returns the received
// bytes, status and headers beside the error, so the native receipts keep any price GitHub sent
// without hiding the failed transfer.
//
// It is held by three of the shared rate limits. The token's own installation scope holds it with
// every limit recorded there but a REST call's primary limit, which GitHub counts apart from
// GraphQL points (Limits.SharedWait); the installation's GraphQL scope (`graphql:installation:<id>`)
// holds it as that installation's GraphQL budget, and GraphQLScope as the App's, which holds a
// limit no installation names and a secondary limit any installation's query met, for GitHub's own
// wait: a query sent while any of them is in force is not sent at all and answers a held
// *RateLimitError, and an answer GraphQLRateLimit reads as a GraphQL limit -- which the REST
// classifier cannot see, since GitHub answers one with HTTP 200 as readily as with 403 -- is
// recorded and returned as that error rather than as an answer. The caller therefore never has to
// tell a rate-limited 200 from a good one. A 403 or 429 whose status, headers or errors entries
// name a limit, and a 200 whose errors entries say the query was refused for a limit, are that
// limit, recorded under the same scope even when the body was cut off after what names it.
// A cut-off refusal returns the status and headers without the incomplete response bytes.
//
// Which scope that limit is recorded under is which of GitHub's two limits it is, and whose token
// met it (recordGraphQLLimit). The REST transport records a limit under the scope that sent the
// request; GraphQL decides which scope to hold after reading the answer.
//
// A held limit and a limit read in an answer are noted on the attempt ctx carries (githubreads),
// here and not by send, which notes no limit GitHub answers: GitHub answers a spent GraphQL
// budget with 200, which no reading of the status alone can see. The limit GraphQLRateLimit reads
// is noted once recordGraphQLLimit has recorded it, so the cause carries the wait every process
// now holds. At 200 the pacing error takes its wording from the provider's error entries or
// headers, never the query's data. A delivered answer can still ask Dispatch to wait, without being
// a quota refusal. The data can be a private repository's, and the server's log keeps
// the cause, so neither the note nor the error the
// caller is given carries it, however a loop wraps and notes that error. The caller is given the
// answer's body as the first result beside the error, and reads the data there if at all.
// Without Limits, the client still notes REST-shaped rate limits and records confirmed quota
// refusals if quota observation is enabled, without recording a shared hold.
func (c *Client) GraphQL(ctx context.Context, token string, query string, variables any) ([]byte, int, http.Header, error) {
	body, status, header, _, err := c.GraphQLTimed(ctx, token, query, variables, GraphQLTargeted)
	return body, status, header, err
}

// GraphQLLane selects a slot for an installation's read.
type GraphQLLane bool

const (
	// GraphQLTargeted is reserved for event repairs and other targeted reads.
	GraphQLTargeted GraphQLLane = false
	// GraphQLBulk is for census pages, searches and rollup batches.
	GraphQLBulk GraphQLLane = true
)

// GraphQLTimes separates time spent sending a request and reading its answer from slot acquisition.
type GraphQLTimes struct {
	GitHub time.Duration
	Wait   time.Duration
	Sent   bool
}

type graphQLAnswerContextKey struct{}

type graphQLAnswerHandoffKey struct{}

type graphQLAnswerHandoff struct {
	ctx context.Context
}

// WithGraphQLAnswerContext lets a request finish reading its answer on answerCtx after it passes admission.
func WithGraphQLAnswerContext(ctx, answerCtx context.Context) context.Context {
	return context.WithValue(ctx, graphQLAnswerContextKey{}, answerCtx)
}

// GraphQLTimed sends a query in lane and reports the request and slot times, including on errors.
func (c *Client) GraphQLTimed(ctx context.Context, token, query string, variables any, lane GraphQLLane) ([]byte, int, http.Header, GraphQLTimes, error) {
	return c.graphQLAs(ctx, InstallationCredential(token), query, variables, responseLimit, lane)
}

type graphQLRequest struct {
	Query     string `json:"query"`
	Variables any    `json:"variables"`
}

func (c *Client) graphQLAs(ctx context.Context, as Credential, query string, variables any, limit int64, lane GraphQLLane) ([]byte, int, http.Header, GraphQLTimes, error) {
	var times GraphQLTimes
	if c == nil {
		return nil, 0, nil, times, ErrNoAppKey
	}
	payload, err := json.Marshal(graphQLRequest{Query: query, Variables: variables})
	if err != nil {
		return nil, 0, nil, times, fmt.Errorf("encode GraphQL request: %w", err)
	}
	var installation string
	var installationID int64
	if as.user != 0 {
		installation = UserScope(as.user)
	} else if token, ok := c.mintedToken(as.token); ok {
		installationID = token.installation
		installation = InstallationScope(installationID)
	}
	graphQL := graphQLScope(installation)
	scopes := []string{GraphQLScope, graphQL}
	if as.user != 0 {
		scopes = []string{graphQL}
	}
	if held := c.heldGraphQL(ctx, scopes); held != nil {
		noteFailure(ctx, held)
		c.countRefused(ctx, held.Scope, "Bearer "+as.token, githubrate.GraphQL)
		return nil, 0, nil, times, held
	}
	if slots, ok := c.limits.(graphQLSlots); ok && installationID != 0 {
		waitCtx, cancel := c.RequestDeadline.WithTimeout(clock.Real(), ctx, c.callTimeout())
		began := c.RateLimitClock.Now()
		release, err := slots.TakeGraphQLSlot(waitCtx, installationID, bool(lane))
		times.Wait = c.RateLimitClock.Now().Sub(began)
		cancel()
		if err != nil {
			err = fmt.Errorf("wait for installation %d's GraphQL slot: %w", installationID, err)
			noteFailure(ctx, err)
			return nil, 0, nil, times, err
		}
		defer release()
		if err := ctx.Err(); err != nil {
			return nil, 0, nil, times, err
		}
		if held := c.heldGraphQL(ctx, scopes); held != nil {
			noteFailure(ctx, held)
			c.countRefused(ctx, held.Scope, "Bearer "+as.token, githubrate.GraphQL)
			return nil, 0, nil, times, held
		}
	}
	target := c.base + "/graphql"
	ctx, retainAnswer := c.rate.GraphQLBufferedReceipt(ctx)
	sending, notes := githubreads.Hold(ctx)
	body, status, header, err := c.send(sending, installation, scopes, target, c.bearer(as), payload, limit, &times)
	retainAnswer(body, err == nil)
	if err != nil {
		if limited, secondary := c.cutOffGraphQLLimit(status, header, body); limited != nil {
			notes.Drop()
			limited.Incomplete = true
			c.recordGraphQLLimit(ctx, installation, as.user != 0, limited, secondary)
			noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
			return nil, status, header, times, limited
		}
		notes.Keep()
		return body, status, header, times, err
	}
	notes.Keep()
	if c.limits == nil {
		if limited := rateLimitAt(status, header, body, c.limitNow()); limited != nil {
			noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
		}
		return body, status, header, times, nil
	}
	var limited *RateLimitError
	var secondary bool
	unfinished := bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) && !json.Valid(body)
	if unfinished {
		limited, secondary = c.cutOffGraphQLLimit(status, header, body)
	} else {
		limited, secondary = GraphQLRateLimit(status, header, body, c.limitNow())
	}
	if limited == nil {
		return body, status, header, times, nil
	}
	if unfinished {
		limited.Incomplete = true
		body = nil
	}
	c.recordGraphQLLimit(ctx, installation, as.user != 0, limited, secondary)
	noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
	return body, status, header, times, limited
}

func (c *Client) cutOffGraphQLLimit(status int, header http.Header, body []byte) (*RateLimitError, bool) {
	if c.limits == nil {
		return nil, false
	}
	evidence := readGraphQLLimitEvidence(status, body)
	refused := status == http.StatusForbidden || status == http.StatusTooManyRequests
	if !refused && evidence.kind == githubrate.NoLimit {
		return nil, false
	}
	return evidence.pacingLimit(status, header, body, c.limitNow())
}

func (c *Client) heldGraphQL(ctx context.Context, scopes []string) *RateLimitError {
	if c.limits == nil {
		return nil
	}
	for _, scope := range slices.Compact(scopes) {
		wait, recorded, err := c.limitWait(ctx, scope, Limits.Wait)
		switch {
		case err != nil:
			slog.Warn("dispatch githubapp: the shared GitHub GraphQL rate limit was not read; the query is sent", "scope", scope, "error", err)
		case wait > 0:
			return &RateLimitError{Wait: wait, Scope: scope, Held: true, Recorded: recorded}
		}
	}
	return nil
}

func (c *Client) recordGraphQLLimit(ctx context.Context, installation string, user bool, limited *RateLimitError, secondary bool) {
	record, cancel := c.limitRecordContext(ctx)
	defer cancel()
	if secondary && installation != "" {
		limited.Scope = installation
		c.rememberHold(installation, c.holdFor(limited.Wait, false), false)
		if !user {
			if limit, err := c.limits.Record(record, GraphQLScope, limited.Wait, githubrate.CauseSecondaryLimit); err != nil {
				slog.Error("dispatch githubapp: GitHub's secondary rate limit was not recorded for the App's queries; other processes may query inside it", "scope", GraphQLScope, "wait", limited.Wait, "error", err)
			} else {
				c.reportHold(limit, 0)
			}
		}
		struck, err := c.limits.Strike(record, installation, limited.Wait, githubrate.CauseSecondaryLimit)
		if err != nil {
			slog.Error("dispatch githubapp: GitHub's secondary rate limit was not recorded; other processes may ask GitHub inside it", "scope", installation, "wait", limited.Wait, "error", err)
			return
		}
		c.reportHold(struck, struck.Strikes)
		limited.Wait = max(limited.Wait, struck.Wait)
		c.rememberHold(installation, c.holdFor(limited.Wait, true), false)
		return
	}
	graphQL := graphQLScope(installation)
	limited.Scope = graphQL
	recorded, err := c.limits.Record(record, graphQL, limited.Wait, limitCause(secondary))
	if err != nil {
		slog.Error("dispatch githubapp: GitHub's GraphQL rate limit was not recorded; other processes may query inside it", "scope", graphQL, "wait", limited.Wait, "error", err)
		return
	}
	c.reportHold(recorded, 0)
}

func (c *Client) send(ctx context.Context, scope string, graphQLScopes []string, target, token string, body []byte, limit int64, times *GraphQLTimes) ([]byte, int, http.Header, error) {
	if held, _ := c.heldLimit(ctx, scope, true); held != nil {
		noteFailure(ctx, held)
		c.countRefused(ctx, scope, "Bearer "+token, githubrate.GraphQL)
		return nil, 0, nil, held
	}
	held := func() error {
		if held := c.heldGraphQL(ctx, graphQLScopes); held != nil {
			noteFailure(ctx, held)
			c.countRefused(ctx, held.Scope, "Bearer "+token, githubrate.GraphQL)
			return held
		}
		if held, _ := c.heldLimit(ctx, scope, true); held != nil {
			noteFailure(ctx, held)
			c.countRefused(ctx, scope, "Bearer "+token, githubrate.GraphQL)
			return held
		}
		return nil
	}
	const method = http.MethodPost
	var admitted atomic.Bool
	sendCtx := context.WithValue(context.WithValue(ctx, admittedKey{}, &admitted), graphQLHeldKey{}, held)
	bounded, cancel := c.RequestDeadline.WithTimeout(clock.Real(), sendCtx, c.callTimeout())
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, fmt.Errorf("build %s %s: %w", method, ShownBody(target), ShownErr(err))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", mediaTypeJSON)
	request.Header.Set("Content-Type", "application/json")
	if err := bounded.Err(); err != nil {
		return nil, 0, nil, err
	}
	if answer, ok := ctx.Value(graphQLAnswerContextKey{}).(context.Context); ok {
		answerCtx, cancelAnswer := c.RequestDeadline.WithTimeout(clock.Real(), context.WithoutCancel(bounded), c.callTimeout())
		defer cancelAnswer()
		stop := context.AfterFunc(answer, cancelAnswer)
		defer stop()
		if err := answer.Err(); err != nil {
			return nil, 0, nil, err
		}
		request = request.WithContext(context.WithValue(bounded, graphQLAnswerHandoffKey{}, graphQLAnswerHandoff{answerCtx}))
	}
	began := c.RateLimitClock.Now()
	response, err := c.http.Do(request)
	times.Sent = admitted.Load()
	if err != nil {
		times.GitHub = c.RateLimitClock.Now().Sub(began)
		err = fmt.Errorf("%s %s: %w", method, ShownBody(target), ShownErr(err))
		if times.Sent {
			noteFailure(ctx, githubreads.OfKind(githubreads.NoAnswer, err))
		}
		return nil, 0, nil, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	times.GitHub = c.RateLimitClock.Now().Sub(began)
	if err != nil {
		err = fmt.Errorf("read %s %s response: %w", method, ShownBody(target), ShownErr(err))
		noteFailure(ctx, githubreads.OfKind(githubreads.NoAnswer, err))
		return responseBody, response.StatusCode, response.Header, err
	}
	if int64(len(responseBody)) > limit {
		err := fmt.Errorf("%s %s: %w", method, ShownBody(target), &ResponseTooLargeError{Limit: limit, Endpoint: method + " /graphql"})
		noteFailure(ctx, err)
		return responseBody, response.StatusCode, response.Header, err
	}
	if status := response.StatusCode; status != http.StatusTooManyRequests && httpoutage.Is(status) || status == http.StatusUnauthorized {
		noteFailure(ctx, &failedAnswer[[]byte]{method: method, target: target, status: status, detail: responseBody})
	}
	return responseBody, response.StatusCode, response.Header, nil
}

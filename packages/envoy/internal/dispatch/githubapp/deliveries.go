package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/nettimeout"
)

// Delivery is one attempt GitHub recorded for the App's webhook
// (`GET /app/hook/deliveries`). A redelivery is a new attempt under the original GUID.
type Delivery struct {
	ID           int64     `json:"id"`
	GUID         string    `json:"guid"`
	DeliveredAt  time.Time `json:"delivered_at"`
	Redelivery   bool      `json:"redelivery"`
	Status       string    `json:"status"`
	StatusCode   int       `json:"status_code"`
	Event        string    `json:"event"`
	Action       string    `json:"action"`
	RepositoryID int64     `json:"repository_id"`
}

// DeliveryPage is one page of the App webhook's attempts, newest first, and the link of the page
// after it, empty at the last page.
type DeliveryPage struct {
	Attempts []Delivery
	Next     string
}

const deliveriesPath = "/app/hook/deliveries"

const deliveriesPerPage = 100

// ErrPageLink is a page link DeliveryPage does not follow: one it cannot parse, one that names
// anything but the deliveries listing at the client's own API origin, one that names no cursor, or
// one whose status filter GitHub does not take.
var ErrPageLink = errors.New("not a link to this API's webhook delivery listing")

// DeliveryStatus is the listing's status filter, GitHub's status query parameter: Failures,
// Successes, or the zero value for every attempt whatever its status.
type DeliveryStatus string

const (
	// Failures lists the attempts whose status code is from 400 to 599 (GitHub's status=failure).
	// GitHub documents no status code for an attempt that got no HTTP answer, and such an attempt
	// is in neither listing.
	Failures DeliveryStatus = "failure"
	// Successes lists the attempts whose status code is from 200 to 399 (GitHub's status=success).
	Successes DeliveryStatus = "success"
)

// DeliveryPage reads one page of up to 100 attempts the App webhook made, newest first, of status
// (DeliveryStatus). It reads the first page when link is empty, and otherwise the page at the
// cursor link names, as an earlier page's Next gave it, in the listing that link names: its status
// filter is the link's own, and status is not read. A caller may have kept the link since, and the
// page is read with the App's JWT, so a link that names anything but the deliveries listing at the
// client's API origin, names no cursor, or names a status filter GitHub does not take is refused as
// ErrPageLink before any request. The request is never the link itself: it is the listing's own
// path with the link's cursor and status filter, as every listing reads the page a Link names. Next
// is that request for the cursor of the next page GitHub's Link names. GitHub keeps three days of
// attempts. A rate-limited answer is a *RateLimitError, and any other answer but 200 a
// *StatusError, so a caller tells GitHub's refusal of a link from a failure of the network.
func (c *Client) DeliveryPage(ctx context.Context, status DeliveryStatus, link string) (DeliveryPage, error) {
	if c == nil {
		return DeliveryPage{}, ErrNoAppKey
	}
	target, q, err := c.pageTarget(deliveriesPath, deliveriesPerPage)
	if err != nil {
		return DeliveryPage{}, err
	}
	if link != "" {
		cursor, linked, err := c.deliveriesCursor(link)
		if err != nil {
			return DeliveryPage{}, err
		}
		q.Set("cursor", cursor)
		status = linked
	}
	if status != "" {
		q.Set("status", string(status))
	}
	target.RawQuery = q.Encode()
	jwt, err := c.appJWT()
	if err != nil {
		return DeliveryPage{}, err
	}
	body, code, _, response, err := c.readListPage(ctx, jwt, target.String(), restOptions{scope: c.appScope}, nil)
	if err != nil {
		return DeliveryPage{}, err
	}
	if code != http.StatusOK {
		return DeliveryPage{}, fmt.Errorf("GET %s: %w", ShownBody(target.String()), &StatusError{Status: code, Body: string(body)})
	}
	var page DeliveryPage
	next, err := c.checkPageRelation(response.Header, "next")
	if err != nil {
		return DeliveryPage{}, err
	}
	if next {
		if response.Cursor == "" {
			return DeliveryPage{}, errors.New("the next page link names no cursor")
		}
		q.Set("cursor", response.Cursor)
		target.RawQuery = q.Encode()
		page.Next = target.String()
	}
	if err := json.Unmarshal(body, &page.Attempts); err != nil {
		return DeliveryPage{}, fmt.Errorf("decode webhook deliveries: %w", ShownErr(err))
	}
	return page, nil
}

func (c *Client) deliveriesCursor(link string) (string, DeliveryStatus, error) {
	parsed, err := url.Parse(link)
	if err != nil || !c.isAPIOrigin(parsed) || parsed.Path != strings.TrimSuffix(c.apiOrigin.Path, "/")+deliveriesPath {
		return "", "", fmt.Errorf("%w: %q", ErrPageLink, ShownBody(link))
	}
	query := parsed.Query()
	cursor := query.Get("cursor")
	if cursor == "" {
		return "", "", fmt.Errorf("%w: %q names no cursor", ErrPageLink, ShownBody(link))
	}
	switch status := DeliveryStatus(query.Get("status")); status {
	case "", Failures, Successes:
		return cursor, status, nil
	default:
		return "", "", fmt.Errorf("%w: %q names a status filter GitHub does not take", ErrPageLink, ShownBody(link))
	}
}

// ErrNoDelivery is GitHub's 404 for a redelivery request: it no longer has the delivery (GitHub
// keeps a delivery three days), so no later request can succeed.
var ErrNoDelivery = errors.New("GitHub no longer has the delivery")

// Redeliver asks GitHub to attempt a recorded delivery again
// (`POST /app/hook/deliveries/{id}/attempts`). GitHub answers 202 and delivers asynchronously;
// the outcome appears in the listing as a new attempt under the delivery's GUID. A rate-limited
// answer is a *RateLimitError, a 404 is ErrNoDelivery, and any other answer but 202 a *StatusError,
// so a caller tells GitHub's refusal, which sends nothing, from a request whose answer was lost.
func (c *Client) Redeliver(ctx context.Context, deliveryID int64) error {
	if c == nil {
		return ErrNoAppKey
	}
	jwt, err := c.appJWT()
	if err != nil {
		return err
	}
	target := c.base + "/app/hook/deliveries/" + strconv.FormatInt(deliveryID, 10) + "/attempts"
	body, status, _, err := c.readREST(ctx, http.MethodPost, target, jwt, restOptions{scope: c.appScope})
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return fmt.Errorf("POST %s: status %d: %w", ShownBody(target), status, ErrNoDelivery)
	}
	if status != http.StatusAccepted {
		return fmt.Errorf("POST %s: %w", ShownBody(target), &StatusError{Status: status, Body: string(body)})
	}
	return nil
}

// RateLimitError reports a GitHub rate limit that refused or held a request. Until is the time the
// limit ends, and Wait is the remaining wait when that deadline was set. The deadline comes from
// the shared ledger when the client reads or records a hold there, otherwise from the clock used
// to classify the refusal. GitHub warns that requests made while limited may get the integration banned.
//
// Body is GitHub's refusal, the body it answered the request with, and the error's text carries
// it only at a status other than 2xx, as StatusText does: a 2xx body is the data the request asked
// for, which can be a private repository's, and the text reaches GET /healthz as a cause however a
// loop wraps it. At a 2xx the text carries wording in Body's place, whoever builds the error:
// GitHub's limit wording or headers, leaving Body empty there.
//
// Incomplete marks a refusal whose body GitHub cut off before its end. Body then holds only the
// bytes that arrived, which are never GitHub's whole refusal: the error's text and Message leave
// them out, and a reader that decides on Body or Status checks Incomplete first.
//
// A held error is a limit for Scope that the client read from the shared ledger or learned
// from GitHub while a request waited for its REST permit: the request was never sent, Status
// and Body are empty, Wait is the remaining hold, and Recorded identifies when it was learned.
//
// A held error's text names the limit by Scope and Recorded, never by Wait: a caller that keeps
// the text and compares it with the last one (the architecture importer's one sync_failed event
// per failure) reads one limit as one failure however much of it has passed, and a new or
// extended limit as a new failure. Anything that needs the remaining wait reads Wait.
type RateLimitError struct {
	Status       int
	Wait         time.Duration
	Until        time.Time
	Body         string
	Scope        string
	Held         bool
	Incomplete   bool
	Recorded     time.Time
	appRESTLimit bool
	restPrimary  bool
	wording      string
	resource     string
	reset        time.Time
	retryAt      time.Time
	readErr      error
}

// AppRESTLimit reports the classification of a refusal received from the authenticated REST API as the main App.
func (e *RateLimitError) AppRESTLimit() (primary, ok bool) {
	return e.restPrimary, e.appRESTLimit
}

// Unwrap returns the read error that ended an incomplete refusal.
func (e *RateLimitError) Unwrap() error { return e.readErr }

func (e *RateLimitError) useRecordedLimit(row limitstate.Limit) {
	e.Until = row.Until
	e.Wait = max(e.Wait, row.Wait)
}

// RetryAt preserves a deadline already measured on the client's clock.
// For a ledger read, it applies the ledger's remaining wait to now.
func (e *RateLimitError) RetryAt(now time.Time) time.Time {
	if !e.retryAt.IsZero() {
		return e.retryAt
	}
	return now.Add(e.Wait)
}

func (e *RateLimitError) Error() string {
	if e.Held {
		return fmt.Sprintf("GitHub rate limit on %s recorded at %s is in force; the request was not sent",
			e.Scope, e.Recorded.UTC().Format(time.RFC3339Nano))
	}
	if e.Status/100 == 2 {
		return withBody(limitAnswered(e.Status, e.Wait), e.wording)
	}
	if e.Incomplete {
		return fmt.Sprintf("%s; GitHub cut its body off after %d bytes", limitAnswered(e.Status, e.Wait), len(e.Body))
	}
	return withBody(limitAnswered(e.Status, e.Wait), e.Body)
}

func limitAnswered(status int, wait time.Duration) string {
	return fmt.Sprintf("rate-limited by GitHub (status %d), next request in %s", status, wait)
}

// Message is the `message` of Body, the JSON GitHub answers a refused request with, and "" for a
// body that is not JSON or names none, as a held error's empty Body does, and so does the empty
// Body of a 2xx GraphQL limit (responseMessage), and for an Incomplete error's cut-off bytes.
func (e *RateLimitError) Message() string {
	if e.Incomplete {
		return ""
	}
	return responseMessage([]byte(e.Body))
}

// RefusalLogFields is what a refusal's log line may name of the limit (apirefusal.LogFields): the
// status GitHub answered, the wait in milliseconds, the scope where one is named and whether a
// recorded limit held the request. Body is GitHub's words and stays out.
func (e *RateLimitError) RefusalLogFields() []any {
	fields := []any{"upstream_status", e.Status, "rate_limit_wait_ms", e.Wait.Milliseconds()}
	if e.Scope != "" {
		fields = append(fields, "rate_limit_scope", e.Scope)
	}
	return append(fields, "rate_limit_held", e.Held)
}

// AsRateLimit is errors.As(err, &limited) collapsed to one line: delivery's reconcile.go,
// github_prs.go and intake.go each repeated the same three-line var/errors.As idiom at every
// point a *RateLimitError must be told apart from every other per-item failure.
func AsRateLimit(err error) (*RateLimitError, bool) {
	var limited *RateLimitError
	ok := errors.As(err, &limited)
	return limited, ok
}

// RateLimit reads a GitHub REST rate limit and its wait against the wall clock.
// A Client uses its own clock instead.
func RateLimit(status int, header http.Header, body []byte) *RateLimitError {
	return rateLimitAt(status, header, body, time.Now())
}

func rateLimitAt(status int, header http.Header, body []byte, now time.Time) *RateLimitError {
	limited, _ := classifyLimitAt(status, header, body, now)
	return limited
}

func classifyLimitAt(status int, header http.Header, body []byte, now time.Time) (*RateLimitError, githubrate.LimitKind) {
	kind, wait := classifyLimit(status, header, body, now)
	if kind == githubrate.NoLimit {
		return nil, kind
	}
	limited := &RateLimitError{Status: status, Wait: wait, Until: now.Add(wait), Body: string(body)}
	if kind == githubrate.PrimaryLimit {
		limited.resource, limited.reset, _ = githubrate.NamedWindow(header)
	}
	return limited, kind
}

func classifyLimit(status int, header http.Header, body []byte, now time.Time) (githubrate.LimitKind, time.Duration) {
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		body = limitText(body)
	}
	return githubrate.ClassifyLimit(status, header, body, now)
}

func limitText(body []byte) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' && trimmed[0] != '[' {
		return body
	}
	reader := json.NewDecoder(bytes.NewReader(body))
	var text []byte
	for {
		token, err := reader.Token()
		var syntax *json.SyntaxError
		switch {
		case errors.As(err, &syntax):
			return body
		case err != nil:
			return append(text, unfinishedString(body[reader.InputOffset():])...)
		}
		if value, ok := token.(string); ok {
			text = append(append(text, value...), '\n')
		}
	}
}

func unfinishedString(rest []byte) []byte {
	rest = bytes.TrimLeft(rest, " \t\r\n:,")
	if len(rest) == 0 || rest[0] != '"' {
		return nil
	}
	partial := rest[1:]
	for cut := len(partial); cut >= 0 && cut >= len(partial)-6; cut-- {
		var text string
		if json.Unmarshal(append(append([]byte{'"'}, partial[:cut]...), '"'), &text) == nil {
			return []byte(text)
		}
	}
	return nil
}

// GraphQLRateLimit reads whether the response asks Dispatch to wait before the next query and
// whether that wait is secondary. A delivered answer can ask for a wait without being refused.
// A query past its installation's primary GraphQL budget is answered HTTP 200
// with an `errors` entry of type RATE_LIMITED and a null `data`, so a caller reading the status
// alone sees a good answer and a caller reading `data` alone sees an empty one. The request that
// spends the last point is answered with its data and `x-ratelimit-remaining: 0`. A secondary
// limit -- too many points a minute, too many queries at once -- is answered either 200 or 403,
// with a `retry-after` header, or with GitHub's wording about a secondary rate limit and no
// header at all. That wording comes in an `errors` entry, and at 403 in the REST-shaped body
// whose top-level `message` carries it, which GitHub answers a query with as readily as it
// answers a REST call with one.
//
// Every one of them is read here, at either status, and the wait is Retry-After's when GitHub
// gives one, else the time until x-ratelimit-reset when no requests remain, else the minute GitHub
// asks for when it gives neither (githubrate.LimitWait).
//
// githubrate.ClassifyLimit reads the answer first: it covers the two statuses GitHub answers a
// REST-style limit with, 403 and 429, and reads no limit at every other status, 200 among them.
// What it cannot see is a limit GitHub spells in the envelope alone -- the RATE_LIMITED
// entry, or the secondary wording with no header beside it -- so the error is built here for an
// answer it read as no limit that the query's own signals say is one. A header alone counts only at
// 200, the status GitHub answers the query itself with: at any other status GitHub is refusing
// the request rather than answering it, and the headers on that refusal say nothing about the
// budget. A limit read in a 200 has an empty Body and a text that carries GitHub's wording of
// the limit and nothing of the query's data.
//
// Nothing here is read from a repository's own data. The answer to a query is the data GitHub
// holds, and that data is the names people give their check runs and their pull requests: a body
// searched whole for GitHub's secondary-limit wording calls a perfectly good page of a
// repository that holds a check run of that name a rate limit, every pass, so the cursor never
// moves past that page and the heads behind it are never reconciled. GitHub's own envelope is
// the entries of `errors`, the top-level `message` of the REST-shaped body it refuses a request
// with, and the response headers, and those are the whole of what is read.
//
// secondary tells the two limits apart, which the caller records under different scopes
// (Client.GraphQL): GitHub budgets each installation's GraphQL points apart from its REST calls,
// while the secondary limits are shared between the two. GitHub's own wording in the envelope makes
// the limit secondary wherever the answer carries it, since GitHub writes that sentence for nothing
// else. Otherwise, for an answer githubrate.ClassifyLimit reads as a limit, its kind decides, as it
// does for the rate counter (githubrate.Counter), unless a RATE_LIMITED entry says the GraphQL
// budget is spent, which the classifier cannot read. For an answer it does not read, the two
// statements that the primary budget is spent, the RATE_LIMITED entry and no requests remaining,
// make it primary, and a `retry-after` at 200 makes it secondary.
func GraphQLRateLimit(status int, header http.Header, body []byte) (limited *RateLimitError, secondary bool) {
	return graphQLRateLimitAt(status, header, body, time.Now())
}

func graphQLRateLimitAt(status int, header http.Header, body []byte, now time.Time) (*RateLimitError, bool) {
	return readGraphQLLimitEvidence(status, body).pacingLimit(status, header, body, now)
}

func (e graphQLLimitEvidence) pacingLimit(status int, header http.Header, body []byte, now time.Time) (limited *RateLimitError, secondary bool) {
	spent, worded := e.kind == githubrate.PrimaryLimit, e.kind == githubrate.SecondaryLimit
	if kind, wait := classifyLimit(status, header, body, now); kind != githubrate.NoLimit {
		return &RateLimitError{Status: status, Wait: wait, Until: now.Add(wait), Body: string(body)}, worded || (kind == githubrate.SecondaryLimit && !spent)
	}
	exhausted := header.Get("X-Ratelimit-Remaining") == "0"
	retryAfter := header.Get("Retry-After") != ""
	if !spent && !worded && (status != http.StatusOK || (!exhausted && !retryAfter)) {
		return nil, false
	}
	wait := githubrate.LimitWait(header, now)
	limited = &RateLimitError{Status: status, Wait: wait, Until: now.Add(wait)}
	if status/100 == 2 {
		limited.wording = e.limitWording(header)
	} else {
		limited.Body = string(body)
	}
	switch {
	case worded:
		return limited, true
	case spent || exhausted:
		return limited, false
	default:
		return limited, true
	}
}

type graphQLLimitEvidence struct {
	kind    githubrate.LimitKind
	wording string
}

func readGraphQLLimitEvidence(status int, body []byte) graphQLLimitEvidence {
	keepWording := status/100 == 2
	if !bytes.Contains(body, []byte(githubrate.GraphQLRateLimitedType)) && !githubrate.NamesSecondaryLimit(body) && !bytes.Contains(body, []byte(`\u`)) {
		return graphQLLimitEvidence{}
	}
	var envelope struct {
		Message string              `json:"message"`
		Errors  []graphQLErrorEntry `json:"errors"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		if (status == http.StatusForbidden || status == http.StatusTooManyRequests) && githubrate.NamesSecondaryLimit(limitText(body)) {
			return graphQLLimitEvidence{kind: githubrate.SecondaryLimit}
		}
		envelope.Message, envelope.Errors = cutOffGraphQLEnvelope(body)
		if envelope.Message == "" && len(envelope.Errors) == 0 {
			return graphQLLimitEvidence{}
		}
	}
	var evidence graphQLLimitEvidence
	var parts []string
	if githubrate.NamesSecondaryLimit([]byte(envelope.Message)) {
		evidence.kind = githubrate.SecondaryLimit
		if keepWording {
			parts = append(parts, envelope.Message)
		}
	}
	for _, entry := range envelope.Errors {
		kind := githubrate.ClassifyGraphQLError(entry.Type, entry.Message)
		if kind == githubrate.SecondaryLimit || evidence.kind == githubrate.NoLimit {
			evidence.kind = kind
		}
		if !keepWording || kind == githubrate.NoLimit {
			continue
		}
		switch {
		case entry.Type != "" && entry.Message != "":
			parts = append(parts, entry.Type+": "+entry.Message)
		case entry.Type != "":
			parts = append(parts, entry.Type)
		default:
			parts = append(parts, entry.Message)
		}
	}
	evidence.wording = strings.Join(parts, "; ")
	return evidence
}

type graphQLErrorEntry struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

func cutOffGraphQLEnvelope(body []byte) (message string, entries []graphQLErrorEntry) {
	reader := json.NewDecoder(bytes.NewReader(body))
	if open, err := reader.Token(); err != nil || open != json.Delim('{') {
		return "", nil
	}
	for {
		key, err := reader.Token()
		name, named := key.(string)
		if err != nil || !named {
			return message, entries
		}
		if name != "errors" {
			var member json.RawMessage
			if err := reader.Decode(&member); err != nil {
				return message, entries
			}
			var text string
			if name == "message" && json.Unmarshal(member, &text) == nil {
				message = text
			}
			continue
		}
		if open, err := reader.Token(); err != nil || open != json.Delim('[') {
			return message, entries
		}
		for reader.More() {
			entry, whole := cutOffGraphQLEntry(reader)
			if whole || entry != (graphQLErrorEntry{}) {
				entries = append(entries, entry)
			}
			if !whole {
				return message, entries
			}
		}
		if closed, err := reader.Token(); err != nil || closed != json.Delim(']') {
			return message, entries
		}
	}
}

func cutOffGraphQLEntry(reader *json.Decoder) (graphQLErrorEntry, bool) {
	var entry graphQLErrorEntry
	if open, err := reader.Token(); err != nil || open != json.Delim('{') {
		return entry, false
	}
	for reader.More() {
		key, err := reader.Token()
		if err != nil {
			return entry, false
		}
		var value json.RawMessage
		if err := reader.Decode(&value); err != nil {
			return entry, false
		}
		var text string
		if json.Unmarshal(value, &text) != nil {
			continue
		}
		switch key {
		case "type":
			entry.Type = text
		case "message":
			entry.Message = text
		}
	}
	_, err := reader.Token()
	return entry, err == nil
}

func (e graphQLLimitEvidence) limitWording(header http.Header) string {
	if e.wording != "" {
		return e.wording
	}
	var parts []string
	for _, name := range limitHeaders {
		if value := header.Get(name); value != "" {
			parts = append(parts, name+": "+value)
		}
	}
	return strings.Join(parts, "; ")
}

var limitHeaders = []string{"X-RateLimit-Remaining", "X-RateLimit-Reset", "Retry-After"}

func (c *Client) limitNow() time.Time {
	return c.limitClock.Now()
}

// StatusError is GitHub answering a request with a status other than 200 that is no rate limit
// (CheckResponse): the status, and the whole body GitHub answered. Its text is StatusText's, which
// leaves out the body of an answer at a 2xx status and shows any other body as ShownBody does.
type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return StatusText(e.Status, e.Body)
}

// Message is the `message` of Body, the JSON GitHub answers a refused request with, and "" for a
// body that is not JSON or names none (responseMessage).
func (e *StatusError) Message() string {
	return responseMessage([]byte(e.Body))
}

// RefusalLogFields is the status GitHub answered, the one field a refusal's log line holds of
// this error, and never GitHub's body.
func (e *StatusError) RefusalLogFields() []any {
	return []any{"upstream_status", e.Status}
}

const shownBodyRunes = 512

// ShownBody is body, text GitHub gave, as a line or an error shows it: whole where it is at most
// shownBodyRunes runes long, and otherwise its first shownBodyRunes runes and `… (<n> bytes)`, n
// the length of the whole body. A line that logs an error writes the error's text whole, and a
// body may be as long as its call's bound (1 MiB by responseLimit, 16 MiB for a token mint or a
// polled read), which put 1,048,697 bytes into one field of a WARN line. So the errors of this
// package cut each text of GitHub's once, where it enters an error, and n is the size of the text
// that was cut:
//
//   - A refusal's body is cut alone, with the body's size. Every error of this package whose text
//     holds a body GitHub answered holds it as this shows it (withBody). A reader that finds the
//     body at the end of such a text (ErrorText) finds it as this shows it.
//   - A value an answer could not decode, in a time parse error or a JSON type error, is cut
//     alone, with the value's size. The error still names the layout, or the field and the type
//     (ShownErr). The reason of a time parse error quotes the text after a valid time, and it is
//     cut alone too, with the reason's size.
//   - A transport error of send cuts its URL, with the URL's size, and its cause (ShownErr). A
//     line the cause quotes is cut with the cause's text, with the size of the cause's text.
//   - Any other error that quotes GitHub's text, such as a bucket error that quotes a key
//     (redeliver's bucketErr), is cut whole, with the size of its text (ShownErr).
//   - A request target or a rejected pagination link is cut alone, with its size.
//   - A time parse error, a JSON type error or a transport error whose text is still longer than
//     shownErrMost (4,414 bytes) after the cuts above is cut whole, with the size of that text
//     (ShownErr).
//
// It reads at most shownBodyRunes × 4 bytes of body, the most that many runes take, and never
// splits a rune. A byte that is no UTF-8 counts as one rune.
func ShownBody[Body ~string | ~[]byte](body Body) string {
	head := string(body[:min(len(body), shownBodyRunes*utf8.UTFMax)])
	runes := 0
	for at := range head {
		if runes == shownBodyRunes {
			return fmt.Sprintf("%s… (%d bytes)", head[:at], len(body))
		}
		runes++
	}
	if len(head) < len(body) {
		return fmt.Sprintf("%s… (%d bytes)", head, len(body))
	}
	return head
}

const shownErrMost = 2*(shownBodyRunes*utf8.UTFMax+len("… (9223372036854775807 bytes)")) + 256

// ShownErr is err as the errors of this package show it, cut once where it enters such an error,
// and nil for nil. The text of its answer is never longer than shownErrMost. ShownErr is err
// itself where ShownBody shows each text in err whole and err's text is at most shownErrMost, so
// err keeps its own type and every method a caller type-asserts, such as net.Error's Timeout.
// Otherwise it cuts the text of GitHub's that err holds as ShownBody shows it. Three types hold
// that text in a field of its own, and ShownErr cuts that field alone and keeps the type, so
// errors.As reaches the answer as it reaches err. ShownErr reads the type of err itself (a type
// switch), not of the errors that err wraps:
//
//   - A *url.Error, the transport error of send's request, has the text `<Op> "<URL>": <cause>`.
//     ShownErr answers a new *url.Error with the same Op, the URL as ShownBody shows it, with the
//     URL's size, and the cause (Err) as ShownErr shows it. So a long URL never pushes the cause
//     out of the text. A cause that quotes a long line of an answer (net/http's `malformed MIME
//     header`) is cut with the cause's text, with the size of the cause's text.
//   - A *time.ParseError is a time in an answer that JSON could not decode. ShownErr answers a
//     copy whose Value, ValueElem and Message are as ShownBody shows them, each with its own
//     size. Message is the reason. For a valid time with text after it, the reason quotes that
//     text (`: extra text: "<text>"`). Layout and LayoutElem stay, so the error still names the
//     layout and the reason. Package time quotes each value in the error's text and writes each
//     byte past ASCII as \xNN, so the `…` of the cut shows as \xe2\x80\xa6 there.
//   - A *json.UnmarshalTypeError is a value in an answer that its Go type cannot take. Its Value
//     is the JSON kind of the value ("number"), and after a space the literal the decode copies
//     where it copies one (a number past the range of int64). ShownErr answers a copy whose
//     literal is as ShownBody shows it, with the literal's size. A Value with no space is cut
//     whole. Field, Struct, Type, Offset and Err stay, so the error still names the field and the
//     type.
//
// Any other error is cut whole: ShownErr answers an error whose text is err's text as ShownBody
// shows it, with the size of err's text, and whose Unwrap is err, so errors.Is and errors.As still
// reach err (shownError). Go's own words take part of the shownBodyRunes runes there.
//
// An error of the three types is cut whole too where its text is longer than shownErrMost after
// ShownErr cuts its fields. ShownErr then answers an error whose text is that text as ShownBody
// shows it, with the size of that text, and whose Unwrap is err (shownError). So errors.Is and
// errors.As still reach err, and Timeout and Temporary still answer through err's chain. A field
// that ShownErr keeps can make such a text, for example a url.Error's Op, a time.ParseError's
// Layout, or a json.UnmarshalTypeError's Struct, Field or Err. A cut field can make one too where
// package time writes it past ASCII: each such byte takes four bytes in time's quotes, so a
// time.ParseError whose Value and ValueElem are cut to 512 runes of four bytes is about 16,500
// bytes long.
//
// The package cuts with it the error of every JSON decode of an answer GitHub gave whose error it
// returns, the error of send's request, and the error of send's read of the answer. Another
// package cuts with it an error whose text quotes GitHub's text (redeliver's bucketErr, for a
// bucket error that quotes a key).
func ShownErr(err error) error {
	shown, _ := shownErr(err)
	return shown
}

func shownErr(err error) (shown error, cut bool) {
	shown = err
	switch e := err.(type) {
	case nil:
		return nil, false
	case *url.Error:
		cause, causeCut := shownErr(e.Err)
		if target := ShownBody(e.URL); causeCut || target != e.URL {
			shown, cut = &url.Error{Op: e.Op, URL: target, Err: cause}, true
		}
	case *time.ParseError:
		value, valueElem, message := ShownBody(e.Value), ShownBody(e.ValueElem), ShownBody(e.Message)
		if value != e.Value || valueElem != e.ValueElem || message != e.Message {
			c := *e
			c.Value, c.ValueElem, c.Message = value, valueElem, message
			shown, cut = &c, true
		}
	case *json.UnmarshalTypeError:
		at := strings.IndexByte(e.Value, ' ') + 1
		if literal := ShownBody(e.Value[at:]); literal != e.Value[at:] {
			c := *e
			c.Value = e.Value[:at] + literal
			shown, cut = &c, true
		}
	default:
		text := err.Error()
		if cutText := ShownBody(text); cutText != text {
			return &shownError{err: err, text: cutText}, true
		}
		return err, false
	}
	if text := shown.Error(); len(text) > shownErrMost {
		return &shownError{err: err, text: ShownBody(text)}, true
	}
	return shown, cut
}

type shownError struct {
	err  error
	text string
}

func (e *shownError) Error() string { return e.text }

func (e *shownError) Unwrap() error { return e.err }

// Timeout is whether any error in err's chain has a Timeout method that answers true
// (nettimeout.InChain), in either shape net/http gives a read that timed out. So a cut error
// answers net.Error's Timeout even where a *url.Error sits above a read-loop-wrapped timeout, and
// a url.Error whose Err is a cut error also answers it (url.Error's Timeout asks only its Err, by
// a type assertion, and does not read the chain).
func (e *shownError) Timeout() bool {
	return nettimeout.InChain(e.err)
}

// Temporary is what the first error in err's chain that has a Temporary method answers, and false
// where no error in the chain has one, so a url.Error whose Err is a cut error still answers
// Temporary.
func (e *shownError) Temporary() bool {
	var temporary interface{ Temporary() bool }
	return errors.As(e.err, &temporary) && temporary.Temporary()
}

// StatusText is the text of an answer GitHub gave with status and body that its reader takes as
// a failure: `status <n>: <body>`, or `status <n>` alone for an answer with no body (withBody)
// and for every answer at a 2xx status, whatever its body. A 2xx body is the data the request
// asked for, not GitHub's refusal of it -- the token mint expects 201, so a 200 there would carry
// an installation token -- and a loop notes such a text as its cause, which GET /healthz serves
// with no credential. The status alone says what went wrong, an answer other than the one its
// reader expected, so no marker stands in for the body, and every text that carries no body has
// the one shape. Every error of this package that words such an answer words it so, and so does
// any other package's (cmd/dispatch's merge-state query, mergebotgithub's land writes).
func StatusText[Body string | []byte](status int, body Body) string {
	head := "status " + strconv.Itoa(status)
	if status/100 == 2 {
		return head
	}
	return withBody(head, body)
}

func withBody[Body string | []byte](head string, body Body) string {
	if len(body) == 0 {
		return head
	}
	return head + ": " + ShownBody(body)
}

// CheckResponse turns a raw response into a *RateLimitError or *StatusError when
// GitHub returns a status other than 200. It reads rate-limit waits against time.Now.
func CheckResponse(status int, header http.Header, body []byte) error {
	if limited := RateLimit(status, header, body); limited != nil {
		return limited
	}
	return checkStatus(status, body)
}

func checkStatus(status int, body []byte) error {
	if status == http.StatusOK {
		return nil
	}
	return &StatusError{Status: status, Body: string(body)}
}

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
	"github.com/sjawhar/envoy/internal/nettimeout"
)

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

type DeliveryPage struct {
	Attempts []Delivery
	Next     string
}

const deliveriesPath = "/app/hook/deliveries"

const deliveriesPerPage = 100

var ErrPageLink = errors.New("not a link to this API's webhook delivery listing")

func (c *Client) DeliveryPage(ctx context.Context, link string) (DeliveryPage, error) {
	if c == nil {
		return DeliveryPage{}, ErrNoAppKey
	}
	target, q, err := c.pageTarget(deliveriesPath, deliveriesPerPage)
	if err != nil {
		return DeliveryPage{}, err
	}
	if link != "" {
		cursor, err := c.deliveriesCursor(link)
		if err != nil {
			return DeliveryPage{}, err
		}
		q.Set("cursor", cursor)
	}
	target.RawQuery = q.Encode()
	jwt, err := c.appJWT()
	if err != nil {
		return DeliveryPage{}, err
	}
	body, status, _, response, err := c.readListPage(ctx, jwt, target.String(), restOptions{scope: c.appScope}, nil)
	if err != nil {
		return DeliveryPage{}, err
	}
	if status != http.StatusOK {
		return DeliveryPage{}, fmt.Errorf("GET %s: %w", ShownBody(target.String()), &StatusError{Status: status, Body: string(body)})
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

func (c *Client) deliveriesCursor(link string) (string, error) {
	parsed, err := url.Parse(link)
	if err != nil || !c.isAPIOrigin(parsed) || parsed.Path != strings.TrimSuffix(c.apiOrigin.Path, "/")+deliveriesPath {
		return "", fmt.Errorf("%w: %q", ErrPageLink, ShownBody(link))
	}
	cursor := parsed.Query().Get("cursor")
	if cursor == "" {
		return "", fmt.Errorf("%w: %q names no cursor", ErrPageLink, ShownBody(link))
	}
	return cursor, nil
}

var ErrNoDelivery = errors.New("GitHub no longer has the delivery")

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
		return fmt.Errorf("POST %s: %s", ShownBody(target), StatusText(status, body))
	}
	return nil
}

type RateLimitError struct {
	Status   int
	Wait     time.Duration
	Body     string
	Scope    string
	Held     bool
	Recorded time.Time
	wording  string
}

func (e *RateLimitError) Error() string {
	if e.Held {
		return fmt.Sprintf("GitHub rate limit on %s recorded at %s is in force; the request was not sent",
			e.Scope, e.Recorded.UTC().Format(time.RFC3339Nano))
	}
	if e.Status/100 == 2 {
		return withBody(limitAnswered(e.Status, e.Wait), e.wording)
	}
	return withBody(limitAnswered(e.Status, e.Wait), e.Body)
}

func limitAnswered(status int, wait time.Duration) string {
	return fmt.Sprintf("rate-limited by GitHub (status %d), next request in %s", status, wait)
}

func (e *RateLimitError) Message() string {
	return responseMessage([]byte(e.Body))
}

func AsRateLimit(err error) (*RateLimitError, bool) {
	var limited *RateLimitError
	ok := errors.As(err, &limited)
	return limited, ok
}

func RateLimit(status int, header http.Header, body []byte) *RateLimitError {
	return rateLimitAt(status, header, body, time.Now())
}

func rateLimitAt(status int, header http.Header, body []byte, now time.Time) *RateLimitError {
	limited, _ := classifyLimitAt(status, header, body, now)
	return limited
}

func classifyLimitAt(status int, header http.Header, body []byte, now time.Time) (*RateLimitError, githubrate.LimitKind) {
	kind, wait := githubrate.ClassifyLimit(status, header, body, now)
	if kind == githubrate.NoLimit {
		return nil, kind
	}
	return &RateLimitError{Status: status, Wait: wait, Body: string(body)}, kind
}

func GraphQLRateLimit(status int, header http.Header, body []byte) (limited *RateLimitError, secondary bool) {
	return graphQLRateLimitAt(status, header, body, time.Now())
}

func graphQLRateLimitAt(status int, header http.Header, body []byte, now time.Time) (*RateLimitError, bool) {
	return readGraphQLLimitEvidence(body, status/100 == 2).pacingLimit(status, header, body, now)
}

func (e graphQLLimitEvidence) pacingLimit(status int, header http.Header, body []byte, now time.Time) (limited *RateLimitError, secondary bool) {
	spent, worded := e.kind == githubrate.PrimaryLimit, e.kind == githubrate.SecondaryLimit
	if kind, wait := githubrate.ClassifyLimit(status, header, body, now); kind != githubrate.NoLimit {
		return &RateLimitError{Status: status, Wait: wait, Body: string(body)}, worded || (kind == githubrate.SecondaryLimit && !spent)
	}
	exhausted := header.Get("X-Ratelimit-Remaining") == "0"
	retryAfter := header.Get("Retry-After") != ""
	if !spent && !worded && (status != http.StatusOK || (!exhausted && !retryAfter)) {
		return nil, false
	}
	limited = &RateLimitError{Status: status, Wait: githubrate.LimitWait(header, now)}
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

func readGraphQLLimitEvidence(body []byte, keepWording bool) graphQLLimitEvidence {
	if !bytes.Contains(body, []byte(githubrate.GraphQLRateLimitedType)) && !githubrate.NamesSecondaryLimit(body) {
		return graphQLLimitEvidence{}
	}
	var envelope struct {
		Message string `json:"message"`
		Errors  []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return graphQLLimitEvidence{}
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

type StatusError struct {
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return StatusText(e.Status, e.Body)
}

func (e *StatusError) Message() string {
	return responseMessage([]byte(e.Body))
}

const shownBodyRunes = 512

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

func (e *shownError) Timeout() bool {
	return nettimeout.InChain(e.err)
}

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

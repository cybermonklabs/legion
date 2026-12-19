package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/serverwait"
)

const (
	// apiVersion is the REST API version each call names.
	apiVersion = "2022-11-28"
	// requestTimeout bounds one call, its answer read whole.
	requestTimeout = 30 * time.Second
	// responseLimit is the longest answer a call reads: a page of 100 check runs with their
	// output is about 300 KB.
	responseLimit = 8 << 20
	// nextLinkLimit is the longest next page link the client follows.
	nextLinkLimit = 2048
	// limitedTries is how many times one call is sent while GitHub answers it a rate limit, each
	// after the wait GitHub names.
	limitedTries = 3
	// proxyCodeHeader names the code of an answer Cipher's proxy wrote itself, a refusal of the
	// proxy's rather than GitHub's answer.
	proxyCodeHeader = "Cipher-Proxy-Code"
)

// Answer is GitHub's answer to one call: its status, its headers and its body read whole.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// LimitedError is a call not made, or refused, for a rate limit: no call of its credential goes to
// GitHub before Until. Status is GitHub's status where GitHub answered the limit, 0 where the App's
// backoff (sweep.AppBackoffKey) held the call unsent.
type LimitedError struct {
	Until  time.Time
	Status int
}

func (e *LimitedError) Error() string {
	if e.Status == 0 {
		return "the App's backoff holds every call of the App's token until " + e.Until.Format(time.RFC3339)
	}
	return fmt.Sprintf("GitHub rate-limited the call (status %d) until %s", e.Status, e.Until.Format(time.RFC3339))
}

// ClientConfig is one caller's GitHub REST client.
type ClientConfig struct {
	// Transport sends each call: a Recorder's transport over the transport of the caller's grant.
	Transport http.RoundTripper
	// APIBase is GitHub's API base, https://api.github.com in production; each Link page is
	// followed only on its origin.
	APIBase string
	// Clock is the clock each wait for a limit is slept on; the wall clock where nil.
	Clock clock.Clock
}

// Client is one caller's GitHub REST client: each call through its transport, each list to its
// last page, and no call of an account's credential before the end of a limit GitHub named for it.
type Client struct {
	http  *http.Client
	base  *url.URL
	clock clock.Clock

	mu sync.Mutex
	// holds is the moment before which no call goes out for each account, "" for the App's.
	holds map[string]time.Time
}

// NewClient is the client config describes.
func NewClient(config ClientConfig) (*Client, error) {
	base, err := url.Parse(strings.TrimRight(config.APIBase, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("intake github: the API base %q is no absolute URL", config.APIBase)
	}
	if config.Transport == nil {
		return nil, errors.New("intake github: no transport")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	return &Client{
		http:  &http.Client{Transport: config.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		base:  base,
		clock: config.Clock,
		holds: map[string]time.Time{},
	}, nil
}

// Get sends one GET of path, which may carry a query, under template for account's installation
// ("" for a call of the App's token), and answers GitHub's answer whatever its status. It waits
// out a limit GitHub named for account before it sends, and sends again after one GitHub answers
// it, at most limitedTries times, answering a *LimitedError past that.
func (c *Client) Get(ctx context.Context, template, account, path string) (Answer, error) {
	return c.get(ctx, template, account, c.base.String()+path)
}

// Pages reads path's list page by page, each by the Link header's rel="next" target, to its last
// page, handing each page's answer to page. A page answered anything but 200 ends the read with
// its status.
func (c *Client) Pages(ctx context.Context, template, account, path string, page func(Answer) error) error {
	target := c.base.String() + path
	for target != "" {
		answer, err := c.get(ctx, template, account, target)
		if err != nil {
			return err
		}
		if answer.Status != http.StatusOK {
			return &StatusError{Status: answer.Status, Message: responseMessage(answer.Body)}
		}
		next, err := c.nextPage(answer.Header.Get("Link"))
		if err != nil {
			return err
		}
		if err := page(answer); err != nil {
			return err
		}
		target = next
	}
	return nil
}

// StatusError is a page GitHub answered with a status other than 200.
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("GitHub answered %d: %s", e.Status, e.Message)
}

func (c *Client) get(ctx context.Context, template, account, target string) (Answer, error) {
	for try := 1; ; try++ {
		if err := c.waitHold(ctx, account); err != nil {
			return Answer{}, err
		}
		answer, err := c.send(WithRoute(ctx, template, account), target)
		var limited *LimitedError
		if errors.As(err, &limited) {
			c.hold(account, limited.Until)
			if try >= limitedTries {
				return Answer{}, err
			}
			continue
		}
		if err != nil {
			return Answer{}, err
		}
		until, isLimit := LimitOf(answer.Status, answer.Header, answer.Body, c.clock.Now())
		c.hold(account, until)
		if !isLimit {
			return answer, nil
		}
		if try >= limitedTries {
			return Answer{}, &LimitedError{Until: until, Status: answer.Status}
		}
	}
}

// send is one GET of target, its answer read whole.
func (c *Client) send(ctx context.Context, target string) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Answer{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := c.http.Do(request)
	if err != nil {
		return Answer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
	if err != nil {
		return Answer{}, fmt.Errorf("intake github: read the answer to GET %s: %w", request.URL.Path, err)
	}
	if len(body) > responseLimit {
		return Answer{}, fmt.Errorf("intake github: the answer to GET %s is longer than %d bytes", request.URL.Path, responseLimit)
	}
	return Answer{Status: response.StatusCode, Header: response.Header, Body: body}, nil
}

// waitHold sleeps until the limit held for account ends, on the client's clock.
func (c *Client) waitHold(ctx context.Context, account string) error {
	c.mu.Lock()
	until := c.holds[account]
	c.mu.Unlock()
	if wait := until.Sub(c.clock.Now()); wait > 0 {
		return c.clock.Sleep(ctx, wait)
	}
	return nil
}

// hold holds account's calls until until, unless they are held until later already.
func (c *Client) hold(account string, until time.Time) {
	if until.IsZero() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if until.After(c.holds[account]) {
		c.holds[account] = until
	}
}

// LimitOf reads a rate limit in GitHub's answer, as GitHub's REST rate-limit page describes one: a
// 429, or a 403 with a Retry-After, no request left, or a message that names a rate limit, a
// secondary limit's among them. The wait is Retry-After's, else the time until X-RateLimit-Reset
// when no request is left (serverwait.Read), else the minute GitHub asks for. An answer that is no
// limit but leaves no request before its reset holds the calls after it until then too, with
// limited false. An answer Cipher's proxy wrote itself (Cipher-Proxy-Code) is the proxy's refusal
// and no limit of GitHub's.
func LimitOf(status int, header http.Header, body []byte, now time.Time) (until time.Time, limited bool) {
	if header.Get(proxyCodeHeader) != "" {
		return time.Time{}, false
	}
	wait, named := serverwait.Read(header, now)
	switch {
	case status == http.StatusTooManyRequests,
		status == http.StatusForbidden && (named || header.Get("X-RateLimit-Remaining") == "0" ||
			strings.Contains(strings.ToLower(responseMessage(body)), "rate limit")):
		if !named || wait <= 0 {
			wait = time.Minute
		}
		return now.Add(wait), true
	case named && wait > 0 && header.Get("X-RateLimit-Remaining") == "0":
		return now.Add(wait), false
	}
	return time.Time{}, false
}

// responseMessage is the message of the JSON body GitHub refuses a request with, and "" for a body
// that names none.
func responseMessage(body []byte) string {
	var refusal struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &refusal) != nil {
		return ""
	}
	return refusal.Message
}

// nextPage is the rel="next" target of a Link header, "" where it names none. A target off the
// API base's origin is refused, since the next page is fetched with the grant's credential, and so
// is one longer than nextLinkLimit.
func (c *Client) nextPage(header string) (string, error) {
	for part := range strings.SplitSeq(header, ",") {
		link, params, found := strings.Cut(strings.TrimSpace(part), ";")
		if !found || !strings.HasPrefix(link, "<") || !strings.HasSuffix(link, ">") {
			continue
		}
		next := false
		for param := range strings.SplitSeq(params, ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(param), "=")
			if name == "rel" && strings.Contains(" "+strings.Trim(value, `"`)+" ", " next ") {
				next = true
			}
		}
		if !next {
			continue
		}
		target := link[1 : len(link)-1]
		if len(target) > nextLinkLimit {
			return "", fmt.Errorf("intake github: the next page link is longer than %d bytes", nextLinkLimit)
		}
		parsed, err := url.Parse(target)
		if err != nil || parsed.Scheme != c.base.Scheme || parsed.Host != c.base.Host {
			return "", errors.New("intake github: the next page link is off the API's origin")
		}
		return target, nil
	}
	return "", nil
}

package sweep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// The sweep's calls of GitHub's REST API: the two operations of an App's webhook deliveries,
// GET /app/hook/deliveries and POST /app/hook/deliveries/<id>/attempts, alone.
const (
	// apiVersion is the REST API version each call names.
	apiVersion = "2022-11-28"
	// perPage is how many deliveries a page of the listing asks for, GitHub's most.
	perPage = 100
	// requestTimeout bounds one call, its answer read whole.
	requestTimeout = 20 * time.Second
	// responseLimit is the longest answer a call reads.
	responseLimit = 1 << 20
	// nextLinkLimit is the longest next page link the listing follows.
	nextLinkLimit = 2048
	// cipherCodeHeader names the code of an answer Cipher's proxy wrote itself, a refusal of the
	// proxy's rather than GitHub's answer (APP_TOKEN_REFUSED, for one).
	cipherCodeHeader = "Cipher-Proxy-Code"
)

// answer is GitHub's answer to one call: its status, its headers and its body.
type answer struct {
	status int
	header http.Header
	body   []byte
}

// limitedError is a call not made, or refused, for a rate limit: no call of the App's token goes
// to GitHub before until.
type limitedError struct {
	until  time.Time
	status int
}

func (e *limitedError) Error() string {
	if e.status == 0 {
		return "the App's backoff holds every call until " + e.until.Format(time.RFC3339)
	}
	return fmt.Sprintf("GitHub rate-limited the App (status %d) until %s", e.status, e.until.Format(time.RFC3339))
}

func asLimited(err error) (*limitedError, bool) {
	var limited *limitedError
	return limited, errors.As(err, &limited)
}

// call sends one request of the sweep, unless the App's backoff holds it, and answers GitHub's
// answer. An answer that is a rate limit, or that leaves no request before its reset, holds the
// App's backoff for every caller of the App's token (AppBackoffKey); a rate limit is a
// *limitedError.
func (s *Sweeper) call(ctx context.Context, method, target string) (answer, error) {
	until, err := s.appBackoff()
	if err != nil {
		return answer{}, err
	}
	if s.config.Clock.Now().Before(until) {
		return answer{}, &limitedError{until: until}
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return answer{}, err
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", apiVersion)
	response, err := s.client.Do(request)
	if err != nil {
		return answer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, responseLimit+1))
	if err != nil {
		return answer{}, fmt.Errorf("read the answer to %s %s: %w", method, request.URL.Path, err)
	}
	if len(body) > responseLimit {
		return answer{}, fmt.Errorf("the answer to %s %s is longer than %d bytes", method, request.URL.Path, responseLimit)
	}
	hold, limited := limitOf(response.StatusCode, response.Header, body, s.config.Clock.Now())
	if !hold.IsZero() {
		if err := s.holdAppBackoff(hold); err != nil {
			s.logger.Error("intake sweep: the App's backoff not written; a caller of the App's token may call GitHub before it ends",
				"until", hold.Format(time.RFC3339), "error", err.Error())
		}
	}
	if limited {
		s.logger.Warn("intake sweep rate-limited by GitHub", "method", method, "path", request.URL.Path,
			"status", response.StatusCode, "until", hold.Format(time.RFC3339), "message", shown(responseMessage(body)))
		return answer{}, &limitedError{until: hold, status: response.StatusCode}
	}
	return answer{status: response.StatusCode, header: response.Header, body: body}, nil
}

// limitOf reads a rate limit in GitHub's answer, as GitHub's REST rate-limit page describes one:
// a 429, or a 403 with a Retry-After, no request left, or a message that names a rate limit. The
// wait is Retry-After's, else the time until X-RateLimit-Reset when no request is left
// (serverwait.Read), else the minute GitHub asks for. An answer that is no limit but leaves no
// request before its reset holds the calls after it until then too. An answer Cipher's proxy wrote
// itself (cipherCodeHeader) is the proxy's refusal and no limit of GitHub's.
func limitOf(status int, header http.Header, body []byte, now time.Time) (until time.Time, limited bool) {
	if header.Get(cipherCodeHeader) != "" {
		return time.Time{}, false
	}
	wait, named := serverwait.Read(header, now)
	switch {
	case status == http.StatusTooManyRequests,
		status == http.StatusForbidden && (named || strings.Contains(strings.ToLower(responseMessage(body)), "rate limit")):
		if !named {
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

// list reads the hook's deliveries, newest first, page by page by the Link header's next page,
// down to the first older than since, and every page where since is zero.
func (s *Sweeper) list(ctx context.Context, since time.Time) ([]delivery, error) {
	target := fmt.Sprintf("%s/app/hook/deliveries?per_page=%d", s.apiBase(), perPage)
	var listed []delivery
	for target != "" {
		page, err := s.call(ctx, http.MethodGet, target)
		if err != nil {
			return nil, err
		}
		if page.status != http.StatusOK {
			return nil, fmt.Errorf("intake sweep: list the hook's deliveries: status %d: %s", page.status, shown(responseMessage(page.body)))
		}
		next, err := s.nextPage(page.header.Get("Link"))
		if err != nil {
			return nil, err
		}
		var deliveries []delivery
		if err := json.Unmarshal(page.body, &deliveries); err != nil {
			return nil, fmt.Errorf("intake sweep: decode the hook's deliveries: %w", err)
		}
		for _, d := range deliveries {
			if !since.IsZero() && d.DeliveredAt.Before(since) {
				return listed, nil
			}
			listed = append(listed, d)
		}
		target = next
	}
	return listed, nil
}

// nextPage is the rel="next" target of a Link header, "" where it names none. A target off the
// API base's origin is refused, since the next page is fetched with the App's token, and so is
// one longer than nextLinkLimit.
func (s *Sweeper) nextPage(header string) (string, error) {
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
			return "", fmt.Errorf("intake sweep: the next page link is longer than %d bytes", nextLinkLimit)
		}
		parsed, err := url.Parse(target)
		base, baseErr := url.Parse(s.config.APIBase)
		if err != nil || baseErr != nil || parsed.Scheme != base.Scheme || parsed.Host != base.Host {
			return "", fmt.Errorf("intake sweep: the next page link %s is off the API's origin", shown(target))
		}
		return target, nil
	}
	return "", nil
}

// appBackoffValue is the value of AppBackoffKey.
type appBackoffValue struct {
	Until time.Time `json:"until"`
}

// appBackoff is the moment the App's backoff holds every call of the App's token until, zero for
// none. A value that does not decode reads as none, logged, and the next limit writes over it.
func (s *Sweeper) appBackoff() (time.Time, error) {
	entry, err := s.config.State.Get(AppBackoffKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("intake sweep: read %s: %w", AppBackoffKey, err)
	}
	var held appBackoffValue
	if err := json.Unmarshal(entry.Value(), &held); err != nil {
		s.logger.Warn("intake sweep: the App's backoff does not read; read as none", "key", AppBackoffKey, "error", err.Error())
		return time.Time{}, nil
	}
	return held.Until, nil
}

// holdAppBackoff holds the App's backoff until until, unless it holds until a later moment
// already, by compare-and-swap, so it never shortens a backoff another caller wrote.
func (s *Sweeper) holdAppBackoff(until time.Time) error {
	data, err := json.Marshal(appBackoffValue{Until: until.UTC()})
	if err != nil {
		return err
	}
	for range 3 {
		var revision uint64
		entry, err := s.config.State.Get(AppBackoffKey)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return err
		default:
			var held appBackoffValue
			if json.Unmarshal(entry.Value(), &held) == nil && !held.Until.Before(until) {
				return nil
			}
			revision = entry.Revision()
		}
		if revision == 0 {
			_, err = s.config.State.Create(AppBackoffKey, data)
		} else {
			_, err = s.config.State.Update(AppBackoffKey, data, revision)
		}
		if !bus.IsCASConflict(err) {
			return err
		}
	}
	return fmt.Errorf("lost three compare-and-swaps of %s to other writers", AppBackoffKey)
}

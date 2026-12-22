package githubapp

import (
	"cmp"
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// RequestAnswer is one GitHub HTTP attempt. Answer is the HTTP status, or zero if the transport
// returned no response. Installation is the installation ID, or zero if unknown. AppID is the
// numeric ID of the App whose client sent the attempt, as its configuration names it (zero where it
// names none), and Rate is what the answer's rate-limit headers said, every one absent for an
// attempt with no answer. Every field is a fixed scalar: no header, query or body text.
type RequestAnswer struct {
	Method, PathTemplate string
	Installation         int64
	Answer               int
	AppID                int64
	Rate                 RateHeaders
}

// RateHeaders is what GitHub's X-RateLimit-* headers said of one answer: the budget it was charged
// to (Resource, such as core), that budget's size (Limit), what it had left and had used, and when
// it resets (Reset, in epoch seconds). Each Has field says its header was there and read. A header
// that is absent, or that holds no count (for Resource, no budget's name), leaves its field zero
// and its Has field false, so an answer that named no remaining count never reads as one with none
// left.
type RateHeaders struct {
	Resource                                               string
	Limit, Remaining, Used, Reset                          int64
	HasResource, HasLimit, HasRemaining, HasUsed, HasReset bool
}

// rateResourceName is the shape of a budget's name GitHub's X-RateLimit-Resource carries (core,
// graphql, search, integration_manifest): the one header text a RequestAnswer keeps.
var rateResourceName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// rateHeadersOf reads the X-RateLimit-* headers of header.
func rateHeadersOf(header http.Header) RateHeaders {
	var rate RateHeaders
	if resource := header.Get("X-RateLimit-Resource"); rateResourceName.MatchString(resource) {
		rate.Resource, rate.HasResource = resource, true
	}
	rate.Limit, rate.HasLimit = rateCount(header, "X-RateLimit-Limit")
	rate.Remaining, rate.HasRemaining = rateCount(header, "X-RateLimit-Remaining")
	rate.Used, rate.HasUsed = rateCount(header, "X-RateLimit-Used")
	rate.Reset, rate.HasReset = rateCount(header, "X-RateLimit-Reset")
	return rate
}

// rateCount is the non-negative whole number header's name carries, and whether it carries one.
func rateCount(header http.Header, name string) (int64, bool) {
	value, err := strconv.ParseInt(strings.TrimSpace(header.Get(name)), 10, 64)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

type requestObserverKey struct{}

// WithRequestObserver reports each HTTP attempt made on ctx, including retries, redirects,
// App installation lookups and token mints. No callback runs for a request held before sending.
// The callback can run on a shared cache fetch's goroutine.
func WithRequestObserver(ctx context.Context, observe func(RequestAnswer)) context.Context {
	return context.WithValue(ctx, requestObserverKey{}, observe)
}

type requestObserverTransport struct {
	client *Client
	base   http.RoundTripper
	prefix string
}

func (t requestObserverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	observe, _ := req.Context().Value(requestObserverKey{}).(func(RequestAnswer))
	if observe == nil {
		return t.base.RoundTrip(req)
	}
	route := strings.TrimPrefix(req.URL.EscapedPath(), t.prefix)
	template, installation := requestEndpoint(route)
	if installation == 0 {
		// Resolve before sending: a later mint can prune the token while this request runs.
		token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		minted, _ := t.client.mintedToken(token)
		installation = minted.installation
	}
	response, err := t.base.RoundTrip(req)
	answer := RequestAnswer{Method: req.Method, PathTemplate: template, Installation: installation, AppID: t.client.app.ID}
	if response != nil {
		answer.Answer = response.StatusCode
		answer.Rate = rateHeadersOf(response.Header)
	}
	observe(answer)
	return response, err
}

// requestEndpoint recognizes the merge window's and the merge-group cancel's routes by their fixed
// segments. No object names or query strings enter the template. A new or redirected route still
// counts, without logging arbitrary path text. For an App-authenticated route by installation ID,
// the path supplies it.
func requestEndpoint(route string) (template string, installation int64) {
	switch route {
	case "/app", "/graphql", "/app/installations", "/installation/repositories":
		return route, 0
	}
	if rest, ok := strings.CutPrefix(route, "/app/installations/"); ok {
		id, suffix, _ := strings.Cut(rest, "/")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n > 0 {
			switch suffix {
			case "access_tokens":
				return "/app/installations/{installation}/access_tokens", n
			case "":
				return "/app/installations/{installation}", n
			}
		}
	}
	if rest, ok := strings.CutPrefix(route, "/repos/"); ok {
		const repo = "/repos/{owner}/{repo}"
		_, rest, _ = strings.Cut(rest, "/")
		_, rest, _ = strings.Cut(rest, "/")
		switch {
		case rest == "":
			return repo, 0
		case rest == "check-runs":
			return repo + "/check-runs", 0
		case strings.HasPrefix(rest, "check-runs/"):
			_, suffix, _ := strings.Cut(strings.TrimPrefix(rest, "check-runs/"), "/")
			if suffix == "" {
				return repo + "/check-runs/{id}", 0
			}
		case strings.HasPrefix(rest, "commits/"):
			_, suffix, _ := strings.Cut(strings.TrimPrefix(rest, "commits/"), "/")
			if suffix == "check-runs" {
				return repo + "/commits/{ref}/check-runs", 0
			}
		case rest == "installation":
			return repo + "/installation", 0
		case strings.HasPrefix(rest, "rules/branches/"):
			return repo + "/rules/branches/{branch}", 0
		case strings.HasPrefix(rest, "pulls/"):
			_, suffix, _ := strings.Cut(strings.TrimPrefix(rest, "pulls/"), "/")
			switch suffix {
			case "commits":
				return repo + "/pulls/{number}/commits", 0
			case "":
				return repo + "/pulls/{number}", 0
			}
		case strings.HasPrefix(rest, "actions/workflows/"):
			workflow, suffix, more := strings.Cut(strings.TrimPrefix(rest, "actions/workflows/"), "/")
			if workflow != "" {
				switch {
				case !more:
					return repo + "/actions/workflows/{workflow}", 0
				case suffix == "runs":
					return repo + "/actions/workflows/{workflow}/runs", 0
				}
			}
		case strings.HasPrefix(rest, "actions/runs/"):
			id, suffix, _ := strings.Cut(strings.TrimPrefix(rest, "actions/runs/"), "/")
			switch {
			case id == "":
			case suffix == "":
				return repo + "/actions/runs/{id}", 0
			case suffix == "force-cancel":
				return repo + "/actions/runs/{id}/force-cancel", 0
			}
		case strings.HasPrefix(rest, "git/ref/heads/") && rest != "git/ref/heads/":
			return repo + "/git/ref/heads/{branch}", 0
		case strings.HasPrefix(rest, "compare/") && rest != "compare/":
			return repo + "/compare/{range}", 0
		}
	}
	return "/{other}", 0
}

// RequestCounter counts HTTP attempts by endpoint, repository, installation and answer.
// Its zero value is ready for use. Shared cache fetches can report from another goroutine.
type RequestCounter struct {
	mu       sync.Mutex
	requests map[requestKey]int
}

// requestKey is what one count is kept under: the fields RequestCount names, and no other field of
// the RequestAnswer counted, so that the rate-limit headers, which change from one answer to the
// next, never split one endpoint's count.
type requestKey struct {
	repository, method, pathTemplate string
	installation                     int64
	answer                           int
}

// RequestCount is one endpoint's count in a merge-window pass log.
type RequestCount struct {
	Endpoint     string `json:"endpoint"`
	Repository   string `json:"repository"`
	Installation string `json:"installation"`
	Answer       int    `json:"answer"`
	Count        int    `json:"count"`
}

// Observe counts requests on ctx under repository, using the configured spelling.
func (counter *RequestCounter) Observe(ctx context.Context, repository string) context.Context {
	return WithRequestObserver(ctx, func(answer RequestAnswer) {
		key := requestKey{
			repository: repository, method: answer.Method, pathTemplate: answer.PathTemplate,
			installation: answer.Installation, answer: answer.Answer,
		}
		counter.mu.Lock()
		defer counter.mu.Unlock()
		if counter.requests == nil {
			counter.requests = make(map[requestKey]int)
		}
		counter.requests[key]++
	})
}

// Counts returns a sorted snapshot for a pass log, with unknown installations left empty.
func (counter *RequestCounter) Counts() []RequestCount {
	counter.mu.Lock()
	counts := make([]RequestCount, 0, len(counter.requests))
	for key, count := range counter.requests {
		var installation string
		if key.installation != 0 {
			installation = strconv.FormatInt(key.installation, 10)
		}
		counts = append(counts, RequestCount{
			Endpoint: key.method + " " + key.pathTemplate, Repository: key.repository,
			Installation: installation, Answer: key.answer, Count: count,
		})
	}
	counter.mu.Unlock()
	slices.SortFunc(counts, func(a, b RequestCount) int {
		return cmp.Or(cmp.Compare(a.Endpoint, b.Endpoint), cmp.Compare(a.Repository, b.Repository),
			cmp.Compare(a.Installation, b.Installation), cmp.Compare(a.Answer, b.Answer))
	})
	return counts
}

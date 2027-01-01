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
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

type RequestAnswer struct {
	Method, PathTemplate string
	Installation         int64
	Answer               int
	AppID                int64
	Rate                 RateHeaders
	// Took is how long the request took to answer or fail; zero for a refused call.
	Took time.Duration
	// Unanswered is how a request GitHub did not answer ended, as the rate counter's native
	// receipts name it (githubrate.UnansweredOutcome): timeout, canceled or transport; empty where
	// GitHub answered and for a refused call.
	Unanswered string
	// Refused is a call the client refused under a held limit and never sent (a request report
	// alone receives these; see WithRequestReport); Rate.Resource names the limit's resource.
	Refused bool
	// OtherOrigin is a trip to an origin other than the client's GitHub API origin, a redirect's
	// target, which carries no bearer: the client strips Authorization off another origin.
	OtherOrigin bool
	// AppBearer is a trip to the client's GitHub API origin, of a call in the App's scope, that
	// carried a bearer, the App's: the trips the client counts under the App on its rate counter
	// (githubrate.WithApp, rest.go), as main's client counted them. False for a trip to another
	// origin, for a trip of no REST call (restCall) and for a refused call.
	AppBearer bool
}

type RateHeaders struct {
	Resource                                               string
	Limit, Remaining, Used, Reset                          int64
	HasResource, HasLimit, HasRemaining, HasUsed, HasReset bool
}

var rateResourceName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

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

func rateCount(header http.Header, name string) (int64, bool) {
	value, err := strconv.ParseInt(strings.TrimSpace(header.Get(name)), 10, 64)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

type requestObserverKey struct{}

func WithRequestObserver(ctx context.Context, observe func(RequestAnswer)) context.Context {
	return context.WithValue(ctx, requestObserverKey{}, observe)
}

type requestReportKey struct{}

// WithRequestReport hands report each answer GitHub gives a request sent with ctx, as
// WithRequestObserver hands its observer, beside that observer: a later WithRequestObserver on a
// context derived from ctx replaces the observer and keeps report. It also hands report each call
// the client refuses under a held limit (RequestAnswer.Refused), as the client counts it on its
// rate counter. The listener's webhook redelivery sweep collects its calls for Dispatch's GitHub
// rate counter by it while its passes watch the App's budget by their own observers.
func WithRequestReport(ctx context.Context, report func(RequestAnswer)) context.Context {
	return context.WithValue(ctx, requestReportKey{}, report)
}

type requestObserverTransport struct {
	client *Client
	base   http.RoundTripper
	prefix string
}

func (t requestObserverTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	observe, _ := req.Context().Value(requestObserverKey{}).(func(RequestAnswer))
	report, _ := req.Context().Value(requestReportKey{}).(func(RequestAnswer))
	if observe == nil && report == nil {
		return t.base.RoundTrip(req)
	}
	route := strings.TrimPrefix(req.URL.EscapedPath(), t.prefix)
	template, installation := requestEndpoint(route)
	if installation == 0 {
		token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		minted, _ := t.client.mintedToken(token)
		installation = minted.installation
	}
	call, _ := req.Context().Value(restCallKey{}).(*restCall)
	otherOrigin := !t.client.isAPIOrigin(req.URL)
	appBearer := !otherOrigin && call != nil && call.scope == t.client.appScope && req.Header.Get("Authorization") != ""
	sent := time.Now()
	response, err := t.base.RoundTrip(req)
	answer := RequestAnswer{Method: req.Method, PathTemplate: template, Installation: installation, AppID: t.client.app.ID, Took: time.Since(sent),
		OtherOrigin: otherOrigin, AppBearer: appBearer}
	if response != nil {
		answer.Answer = response.StatusCode
		answer.Rate = rateHeadersOf(response.Header)
	} else if err != nil {
		answer.Unanswered = githubrate.UnansweredOutcome(err)
	}
	if observe != nil {
		observe(answer)
	}
	if report != nil {
		report(answer)
	}
	return response, err
}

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

type RequestCounter struct {
	mu       sync.Mutex
	requests map[requestKey]int
}

type requestKey struct {
	repository, method, pathTemplate string
	installation                     int64
	answer                           int
}

type RequestCount struct {
	Endpoint     string `json:"endpoint"`
	Repository   string `json:"repository"`
	Installation string `json:"installation"`
	Answer       int    `json:"answer"`
	Count        int    `json:"count"`
}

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

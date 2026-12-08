package githubapp

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// RequestAnswer is one GitHub HTTP attempt. Answer is the HTTP status, or zero if the transport
// returned no response. Installation is the installation ID, or zero if unknown.
type RequestAnswer struct {
	Method, PathTemplate string
	Installation         int64
	Answer               int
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
	answer := 0
	if response != nil {
		answer = response.StatusCode
	}
	observe(RequestAnswer{Method: req.Method, PathTemplate: template, Installation: installation, Answer: answer})
	return response, err
}

// requestEndpoint recognizes merge-window routes by their fixed segments. No object names or
// query strings enter the template. A new or redirected route still counts, without logging
// arbitrary path text. For an App-authenticated route by installation ID, the path supplies it.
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

type requestKey struct {
	repository string
	RequestAnswer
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
		counter.mu.Lock()
		defer counter.mu.Unlock()
		if counter.requests == nil {
			counter.requests = make(map[requestKey]int)
		}
		counter.requests[requestKey{repository: repository, RequestAnswer: answer}]++
	})
}

// Counts returns a sorted snapshot for a pass log, with unknown installations left empty.
func (counter *RequestCounter) Counts() []RequestCount {
	counter.mu.Lock()
	counts := make([]RequestCount, 0, len(counter.requests))
	for key, count := range counter.requests {
		var installation string
		if key.Installation != 0 {
			installation = strconv.FormatInt(key.Installation, 10)
		}
		counts = append(counts, RequestCount{
			Endpoint: key.Method + " " + key.PathTemplate, Repository: key.repository,
			Installation: installation, Answer: key.Answer, Count: count,
		})
	}
	counter.mu.Unlock()
	slices.SortFunc(counts, func(a, b RequestCount) int {
		return cmp.Or(cmp.Compare(a.Endpoint, b.Endpoint), cmp.Compare(a.Repository, b.Repository),
			cmp.Compare(a.Installation, b.Installation), cmp.Compare(a.Answer, b.Answer))
	})
	return counts
}

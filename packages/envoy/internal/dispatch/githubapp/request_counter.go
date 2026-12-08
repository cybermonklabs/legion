package githubapp

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"sync"
)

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

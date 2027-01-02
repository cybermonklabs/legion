package githubfake

import (
	"context"
	"net/http"
)

type afterAnswerKey struct{}

func init() {
	for i := range routes {
		build := routes[i].answer
		routes[i].answer = func(c *call) answer {
			result := build(c)
			if ready, ok := c.request.Context().Value(afterAnswerKey{}).(func()); ok {
				ready()
			}
			return result
		}
	}
}

// AfterAnswerForTest marks a request's construction boundary without changing shared routes during parallel tests.
func AfterAnswerForTest(request *http.Request, ready func()) *http.Request {
	return request.WithContext(context.WithValue(request.Context(), afterAnswerKey{}, ready))
}

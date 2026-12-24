package githubapp

import (
	"net/http"
	"time"
)

func RateLimitAt(status int, header http.Header, body []byte, now time.Time) *RateLimitError {
	return rateLimitAt(status, header, body, now)
}

func GraphQLRateLimitAt(status int, header http.Header, body []byte, now time.Time) (*RateLimitError, bool) {
	return graphQLRateLimitAt(status, header, body, now)
}

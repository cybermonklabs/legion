package githubapp

import (
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func RateLimitAt(status int, header http.Header, body []byte, now time.Time) *RateLimitError {
	return rateLimitAt(status, header, body, now)
}

func GraphQLInstallationScope(id int64) string { return graphQLScope(InstallationScope(id)) }

func GraphQLUserScope(id int64) string { return graphQLScope(UserScope(id)) }

func WithRateLimitClock(c clock.Clock) Option {
	return func(client *Client) { client.RateLimitClock = c }
}

func WithRequestDeadline(deadline clock.Deadline) Option {
	return func(client *Client) { client.RequestDeadline = deadline }
}

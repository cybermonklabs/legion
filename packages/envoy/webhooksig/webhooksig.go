package webhooksig

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/verify"
)

func Github(secret string, body []byte, signature string) bool {
	return verify.Github(secret, body, signature)
}

func GithubSignature(secret string, body []byte) string {
	return verify.GithubSignature(secret, body)
}

func Slack(secret string, body []byte, timestamp string, signature string, now time.Time) bool {
	return verify.Slack(secret, body, timestamp, signature, now)
}

func SlackSignature(secret, timestamp string, body []byte) string {
	return verify.SlackSignature(secret, timestamp, body)
}

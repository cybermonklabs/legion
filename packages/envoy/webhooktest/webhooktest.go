// Package webhooktest publishes the listener's GitHub webhook handler (internal/webhook) for the
// tests of code outside Envoy's tree that GitHub's deliveries reach through the listener, such as
// Dispatch's redelivery sweep, which asks GitHub to send a failed delivery to the listener again.
// It holds only aliases of internal/webhook's types and forwarders of its handler and of two of
// the handler's options, so internal/webhook stays the one place each is described and changed. It
// is a package of its own, outside internal/, so that Dispatch's tests reach the handler without
// importing Envoy's internal/webhook.
package webhooktest

import (
	"context"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
)

// Publisher is internal/webhook.Publisher: what the handler publishes a delivery's envelope
// through, a bus client in the listener.
type Publisher = webhook.Publisher

// CIRecorder is internal/webhook.CIRecorder: where the handler records a delivery's CI
// observation.
type CIRecorder = webhook.CIRecorder

// GitHubOption is internal/webhook.GitHubOption: an option of the GitHub handler.
type GitHubOption = webhook.GitHubOption

// WithCICopies forwards to internal/webhook.WithCICopies: on turns on the dedicated CI copy and
// receipt streams, epoch reads their cached stream identity and refresh runs when a copy's publish
// fails.
func WithCICopies(on bool, epoch func() int64, refresh func(context.Context)) GitHubOption {
	return webhook.WithCICopies(on, epoch, refresh)
}

// WithStatusApp forwards to internal/webhook.WithStatusApp: the App whose commit statuses the
// handler records and copies.
func WithStatusApp(appID string) GitHubOption {
	return webhook.WithStatusApp(appID)
}

// GitHubHandler forwards to internal/webhook.GitHubHandler with a body budget of the size a
// listener holds when its deployment sets none (bodybudget.DefaultBodyBudget).
func GitHubHandler(secret, mentionTrigger, verdictAppID string, publisher Publisher, ci CIRecorder, opts ...GitHubOption) http.HandlerFunc {
	return webhook.GitHubHandler(secret, mentionTrigger, verdictAppID, publisher, ci, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), opts...)
}

// Package webhooktest publishes the listener's GitHub webhook handler (internal/webhook) for the
// tests of code outside Envoy's tree that GitHub's deliveries reach through the listener, such as
// Dispatch's redelivery sweep, which asks GitHub to send a failed delivery to the listener again.
// It holds only aliases of internal/webhook's types and forwarders of its handler and of three of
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
// receipt streams, epoch reads their cached stream identity, and read asks the copy stream's
// leader for its identity (0 when there is no stream), after each copy's acknowledgement and
// after a failed copy publish.
func WithCICopies(on bool, epoch func() int64, read func(context.Context) (int64, error)) GitHubOption {
	return webhook.WithCICopies(on, epoch, read)
}

// WithStatusApp forwards to internal/webhook.WithStatusApp: the App whose commit statuses the
// handler records and copies.
func WithStatusApp(appID string) GitHubOption {
	return webhook.WithStatusApp(appID)
}

// WithBodies forwards to internal/webhook.WithBodies: on gives a delivery's envelope the body that GitHub sent.
func WithBodies(on bool) GitHubOption {
	return webhook.WithBodies(on)
}

// GitHubHandler forwards to internal/webhook.GitHubHandler with a body budget of the size a
// listener holds when its deployment sets none (bodybudget.DefaultBodyBudget).
func GitHubHandler(secret, mentionTrigger, verdictAppID string, publisher Publisher, ci CIRecorder, opts ...GitHubOption) http.HandlerFunc {
	return webhook.GitHubHandler(secret, mentionTrigger, verdictAppID, publisher, ci, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), opts...)
}

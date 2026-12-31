package delivery

import (
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// WebhookProjectionMetric is the histogram of the time from a GitHub webhook's store in the stream
// to the commit of a write made of it, by the webhook's kind (event) and the write (projection): a
// pull request's head row (head), or the mark that its issues' check states are owed
// (check_states_owed).
const WebhookProjectionMetric = "envoy_dispatch_webhook_projection_seconds"

const (
	projectionHead            = "head"
	projectionCheckStatesOwed = "check_states_owed"
	ciProjectionEvent         = "ci"
)

// ProjectionTimer observes WebhookProjectionMetric for both intakes, and a nil one observes nothing.
type ProjectionTimer struct {
	histogram *metrics.Histogram
}

// NewProjectionTimer registers WebhookProjectionMetric on registry, with metrics.LimitBuckets.
func NewProjectionTimer(registry *metrics.Registry) *ProjectionTimer {
	return &ProjectionTimer{histogram: registry.NewHistogram(WebhookProjectionMetric,
		"The time from a GitHub webhook's store in the stream to the commit of a write made of it, by the webhook's kind (event; ci is every kind of the CI intake) and the write (projection): head, a pull request's head row, or check_states_owed, the mark that its issues' check states are owed, counted even where it marks none",
		metrics.LimitBuckets)}
}

func (t *ProjectionTimer) committed(event, projection string, stored, at time.Time) {
	if t == nil || stored.IsZero() {
		return
	}
	t.histogram.Observe(max(at.Sub(stored), 0).Seconds(),
		[2]string{"event", event}, [2]string{"projection", projection})
}

type webhookKey struct{}

type timedWebhook struct {
	timer  *ProjectionTimer
	event  string
	stored time.Time
}

func withWebhook(ctx context.Context, hook timedWebhook) context.Context {
	return context.WithValue(ctx, webhookKey{}, hook)
}

func withWebhookEvent(ctx context.Context, event string) context.Context {
	hook, ok := ctx.Value(webhookKey{}).(timedWebhook)
	if !ok {
		return ctx
	}
	hook.event = event
	return withWebhook(ctx, hook)
}

func projectionCommitted(ctx context.Context, projection string, at time.Time) {
	if hook, ok := ctx.Value(webhookKey{}).(timedWebhook); ok {
		hook.timer.committed(hook.event, projection, hook.stored, at)
	}
}

func oldestOwing(raws []cievents.Raw, results []cievents.Result) time.Time {
	var oldest time.Time
	for i, result := range results {
		if result.Replay || result.Repair != nil || result.Kind == contracts.GitHubCIReceiptKind || !slices.ContainsFunc(result.Applied, owesCheckStates) {
			continue
		}
		if stored := raws[i].PublishedAt; oldest.IsZero() || stored.Before(oldest) {
			oldest = stored
		}
	}
	return oldest
}

func owesCheckStates(applied cievents.Applied) bool {
	return applied.Changed && applied.Repo != "" && applied.SHA != ""
}

package delivery

import (
	"context"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/metrics"
)

// WebhookProjectionMetric is the histogram of the time from a GitHub webhook's store in the stream
// to the commit of each projection write the intake made of it, by the envelope's kind (event) and
// the write (projection).
const WebhookProjectionMetric = "envoy_dispatch_webhook_projection_seconds"

// The projection label of each write of the intake a webhook's sample is observed for: each one a
// write that committed something of the message's projection, but for the check states' mark
// (check_states_owe_pull_request), whose statement answers nothing of what it marked, so each of
// its commits is a sample. The freshness stamp every handled message writes (RecordEventAt) and
// the architecture import a push is handed to (PushImports) are no projection of the webhook, and
// have none.
const (
	projectionHead              = "head"
	projectionAttributionForget = "attribution_forget"
	projectionPullRequestDelete = "pull_request_delete"
	projectionPullRequest       = "pull_request"
	projectionRun               = "run"
	projectionRunJobs           = "run_jobs"
	projectionDeployedEvents    = "deployed_events"
	projectionProductionDeploys = "production_deploys"
	projectionWindowFacts       = "window_facts"
	projectionClosedHeadsUnread = "closed_heads_unread"
	projectionCheckStatesOwed   = "check_states_owed"
	projectionMergedHeadCI      = "merged_head_ci"
	projectionCIResultsRun      = "ci_results_run"
	projectionMergeGroupCancel  = "merge_group_cancel"
	projectionGitHubAuthority   = "github_authority"
	projectionWindowEvents      = "window_events"
)

// projectionEvents is every envelope kind WebhookProjectionMetric's event label names; any other
// kind is otherProjectionEvent, so a kind a later listener relays adds no series.
var projectionEvents = map[string]bool{"pr": true, "workflow": true, "push": true, "review": true, "checks": true, "merge_group": true}

const otherProjectionEvent = "other"

// ProjectionTimer observes WebhookProjectionMetric for the intake (Intake.projections), and a nil
// one observes nothing.
type ProjectionTimer struct {
	histogram *metrics.Histogram
}

// NewProjectionTimer registers WebhookProjectionMetric on registry, with metrics.LimitBuckets.
func NewProjectionTimer(registry *metrics.Registry) *ProjectionTimer {
	return &ProjectionTimer{histogram: registry.NewHistogram(WebhookProjectionMetric,
		"The time from a GitHub webhook's store in the stream to the commit of each projection write the delivery intake made of it, by the envelope's kind (event) and the write (projection)",
		metrics.LimitBuckets)}
}

// messageStoredKey carries a message's store time (withMessageStored) and projectionsKey the
// observer of its projection writes (Intake.projectionsFor) on the message's context.
type (
	messageStoredKey struct{}
	projectionsKey   struct{}
)

// messageProjections observes the projection writes of one message: its kind's label and its store
// time, the start of each sample.
type messageProjections struct {
	timer  *ProjectionTimer
	event  string
	stored time.Time
}

// messageStored is the time the stream stored msg, from its JetStream metadata, and false for a
// message that carries none, which no sample can start from.
func messageStored(msg *natsgo.Msg) (time.Time, bool) {
	if msg == nil {
		return time.Time{}, false
	}
	meta, err := msg.Metadata()
	if err != nil {
		return time.Time{}, false
	}
	return meta.Timestamp, true
}

// withMessageStored puts stored, the time the stream stored the message ctx handles, on ctx, for
// the observer route installs once it has read the envelope's kind (projectionsFor).
func withMessageStored(ctx context.Context, stored time.Time) context.Context {
	return context.WithValue(ctx, messageStoredKey{}, stored)
}

// projectionsFor is ctx with the observer of the projection writes of a message of kind, when the
// intake has a timer and ctx carries the message's store time (withMessageStored), and ctx as it is
// otherwise: a write under it observes nothing.
func (in *Intake) projectionsFor(ctx context.Context, kind string) context.Context {
	stored, ok := ctx.Value(messageStoredKey{}).(time.Time)
	if in.projections == nil || !ok {
		return ctx
	}
	event := kind
	if !projectionEvents[event] {
		event = otherProjectionEvent
	}
	return context.WithValue(ctx, projectionsKey{}, &messageProjections{timer: in.projections, event: event, stored: stored})
}

// projectionCommitted observes one sample of projection, a write of the message ctx handles that
// committed at at - the time the write passes to events.Broker.Publish where it publishes, read on
// the line after its commit returned, so work it does after the commit is charged to no sample.
// Under a context with no observer, every writer outside the intake's, it observes nothing.
func projectionCommitted(ctx context.Context, projection string, at time.Time) {
	observer, ok := ctx.Value(projectionsKey{}).(*messageProjections)
	if !ok {
		return
	}
	observer.timer.histogram.Observe(max(at.Sub(observer.stored), 0).Seconds(),
		[2]string{"event", observer.event}, [2]string{"projection", projection})
}

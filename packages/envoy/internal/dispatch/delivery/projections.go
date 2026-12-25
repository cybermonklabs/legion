package delivery

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// WebhookProjectionMetric is the histogram of the time from a GitHub webhook's store in the stream
// to the commit of each projection write the intake made of it, by the envelope's kind (event) and
// the write (projection).
const WebhookProjectionMetric = "envoy_dispatch_webhook_projection_seconds"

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

type (
	messageStoredKey struct{}
	projectionsKey   struct{}
)

type messageProjections struct {
	timer  *ProjectionTimer
	event  string
	stored time.Time
}

func withMessageStored(ctx context.Context, stored time.Time) context.Context {
	return context.WithValue(ctx, messageStoredKey{}, stored)
}

func (in *Intake) projectionsFor(ctx context.Context, kind string) context.Context {
	stored, ok := ctx.Value(messageStoredKey{}).(time.Time)
	if !ok {
		return ctx
	}
	return in.projections.forMessage(ctx, kind, stored)
}

func (timer *ProjectionTimer) forMessage(ctx context.Context, kind string, stored time.Time) context.Context {
	if timer == nil || stored.IsZero() {
		return ctx
	}
	event := kind
	if !projectionEvents[event] {
		event = otherProjectionEvent
	}
	return context.WithValue(ctx, projectionsKey{}, &messageProjections{timer: timer, event: event, stored: stored})
}

type pendingProjection struct {
	observer   *messageProjections
	projection string
}

var projectionCommits = store.NewCommitHook("webhook projection samples", func(_ context.Context, _ *pgx.Conn, pending []pendingProjection) error {
	at := time.Now()
	for _, sample := range pending {
		sample.observer.committed(sample.projection, at)
	}
	return nil
})

func projectionWritten(ctx context.Context, db any, projection string) {
	observer, ok := ctx.Value(projectionsKey{}).(*messageProjections)
	if !ok {
		return
	}
	if tx, ok := db.(pgx.Tx); ok {
		projectionCommits.Add(tx.Conn(), pendingProjection{observer: observer, projection: projection})
		return
	}
	observer.committed(projection, time.Now())
}

func projectionCommitted(ctx context.Context, projection string, at time.Time) {
	observer, ok := ctx.Value(projectionsKey{}).(*messageProjections)
	if !ok {
		return
	}
	observer.committed(projection, at)
}

func (observer *messageProjections) committed(projection string, at time.Time) {
	observer.timer.histogram.Observe(max(at.Sub(observer.stored), 0).Seconds(),
		[2]string{"event", observer.event}, [2]string{"projection", projection})
}

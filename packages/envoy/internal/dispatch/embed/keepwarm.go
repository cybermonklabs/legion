package embed

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// keepWarmText is the query a keep-warm call embeds: short and fixed, so each call costs a few
// tokens and says what it is in Azure's own logs. INFRA-8556's idle bench (azbench) primes and
// keeps its deployments warm with the same text.
const keepWarmText = "keep warm"

// KeepWarmClock is the clock KeepWarm waits on: a narrowing of clock.Clock (internal/clock), so
// clock.Real() and a test's clocktest.Fake each fit it.
type KeepWarmClock interface {
	Now() time.Time
	NewTimerAt(at time.Time) clock.Timer
}

// KeepWarm sends keepWarmText, embedded as a query, through target whenever the endpoint host it
// calls has had no call from this process for interval, until ctx ends. Its calls are calls of the
// host like any other, so each restarts the interval, and any other call to the host, a search's,
// the embedding queue's, or one to another deployment of the host, holds the next keep-warm call
// off until the host has been idle for interval again. target is an AzureClient because only it
// keeps a record of its host's calls (endpointActivity). KeepWarm returns at once where target is
// nil or interval is not positive. A call that fails is logged on log, and the next attempt waits
// a full interval after it ends, even when a sign-in failure posted no call to the host.
//
// Production's query embeddings were slower the longer the pod had made none: 30-33% were in the
// slow group, near 853 ms, after under 3 s, 46% after 10-20 s and 70% after 40-90 s. Which target
// is warmed is the arm of INFRA-8556's idle bench: the deployment a query's first call goes to
// (warm-same), or the other deployment of the same host and model (warm-other), whose calls keep
// the connection and the account's gateway busy while the first deployment idles.
func KeepWarm(ctx context.Context, c KeepWarmClock, interval time.Duration, target *AzureClient, log *slog.Logger) {
	if target == nil || interval <= 0 {
		return
	}
	lastAttemptEnd := c.Now()
	for {
		// due is interval after the host's last call ended, or after the last attempt ended where
		// that is later. Before the first attempt, the loop's start takes its place. A sign-in
		// failure posts no call and leaves the host's idle record unchanged, but still holds the
		// next attempt off for an interval. While another call is in flight, the loop looks again
		// in interval from now.
		last, quiet := target.activity.quiet()
		if last.Before(lastAttemptEnd) {
			last = lastAttemptEnd
		}
		due := last.Add(interval)
		if quiet && !c.Now().Before(due) {
			if _, err := target.Embed(ctx, []string{keepWarmText}, InputQuery); err != nil && ctx.Err() == nil {
				log.Warn("dispatch: a keep-warm call to the embedder failed", "identity", target.Identity(), "error", err)
			}
			lastAttemptEnd = c.Now()
			continue
		}
		if !quiet {
			due = c.Now().Add(interval)
		}
		timer := c.NewTimerAt(due)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
	}
}

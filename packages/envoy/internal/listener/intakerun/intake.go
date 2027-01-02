// Package intakerun takes the webhook deliveries that the cloud intake queued, and hands each one to the
// listener's own webhook routes. The reader itself is internal/intake/reader.
package intakerun

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/reader"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/webhook"
)

const (
	intakeReadCI       = "ENVOY_INTAKE_READ_CI"
	intakeReadOther    = "ENVOY_INTAKE_READ_OTHER"
	intakeFailed       = "ENVOY_INTAKE_FAILED"
	intakePubSubRegion = "ENVOY_INTAKE_PUBSUB_REGION"
	intakeInHandCI     = "ENVOY_INTAKE_IN_HAND_CI"
	intakeInHandOther  = "ENVOY_INTAKE_IN_HAND_OTHER"
	intakeFailureLimit = "ENVOY_INTAKE_FAILURE_LIMIT"
	intakeSetAside     = "ENVOY_INTAKE_SET_ASIDE"
)

// Settings are the ENVOY_INTAKE_* settings.
type Settings struct {
	ci, other, failed     string
	pubSubRegion          string
	ciInHand, otherInHand int
	failureLimit          time.Duration
	setAside              []string
}

// Enabled is whether any queue is named. ReadSettings then refuses settings that do not name them all.
func (s Settings) Enabled() bool { return s.ci != "" || s.other != "" || s.failed != "" }

// ReadSettings reads the settings and checks their values. Its errors name the setting at fault.
func ReadSettings(lookupEnv func(string) (string, bool)) (Settings, error) {
	getenv := func(name string) string {
		value, _ := lookupEnv(name)
		return value
	}
	cfg := Settings{
		ci: getenv(intakeReadCI), other: getenv(intakeReadOther), failed: getenv(intakeFailed),
		pubSubRegion: getenv(intakePubSubRegion),
		ciInHand:     8, otherInHand: 4,
		failureLimit: reader.DefaultFailureLimit,
	}
	if raw, set := lookupEnv(intakeFailureLimit); set {
		limit, err := time.ParseDuration(raw)
		if err != nil || limit <= 0 {
			return Settings{}, fmt.Errorf("%s must be a positive duration", intakeFailureLimit)
		}
		cfg.failureLimit = limit
	}
	if !cfg.Enabled() {
		return cfg, nil
	}
	for _, entry := range []struct {
		name    string
		address *string
	}{
		{intakeReadCI, &cfg.ci}, {intakeReadOther, &cfg.other}, {intakeFailed, &cfg.failed},
	} {
		if err := queue.ValidateAddress(*entry.address); err != nil {
			return Settings{}, fmt.Errorf("%s must name a queue: %w", entry.name, err)
		}
		scheme, resource, _ := strings.Cut(*entry.address, "://")
		*entry.address = strings.ToLower(scheme) + "://" + resource
	}
	if cfg.ci == cfg.other || cfg.ci == cfg.failed || cfg.other == cfg.failed {
		return Settings{}, fmt.Errorf("%s, %s and %s must name separate queues", intakeReadCI, intakeReadOther, intakeFailed)
	}
	for _, entry := range []struct {
		name  string
		bound *int
	}{
		{intakeInHandCI, &cfg.ciInHand}, {intakeInHandOther, &cfg.otherInHand},
	} {
		if raw := getenv(entry.name); raw != "" {
			bound, err := strconv.Atoi(raw)
			if err != nil || bound < 1 {
				return Settings{}, fmt.Errorf("%s must be a positive integer", entry.name)
			}
			*entry.bound = bound
		}
	}
	cfg.setAside = strings.FieldsFunc(getenv(intakeSetAside), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	return cfg, nil
}

// Start opens the queues and reads them until ctx or the returned stop ends the reading. The channel
// closes when the last delivery is settled and the queues are closed. Where the settings name no queue,
// stop and the channel are nil.
func Start(ctx context.Context, settings Settings, routes http.Handler, webhooks *webhook.WebhookConfig, met *metrics.Registry, log *slog.Logger) (context.CancelFunc, <-chan struct{}, error) {
	if !settings.Enabled() {
		return nil, nil, nil
	}
	var githubSecret, slackSecret string
	if webhooks.GitHub != nil {
		githubSecret = webhooks.GitHub.Secret
	}
	if webhooks.Slack != nil {
		slackSecret = webhooks.Slack.Secret
	}
	openCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var ci, other, failed queue.Queue
	var closers []io.Closer
	closeQueues := func() {
		for _, q := range closers {
			if err := q.Close(); err != nil {
				log.Warn("intake queue did not close")
			}
		}
	}
	for _, entry := range []struct {
		name, address, region string
		dst                   *queue.Queue
	}{
		{intakeReadCI, settings.ci, settings.pubSubRegion, &ci},
		{intakeReadOther, settings.other, settings.pubSubRegion, &other},
		{intakeFailed, settings.failed, "", &failed},
	} {
		q, err := queue.OpenInRegion(openCtx, entry.address, entry.region)
		if err != nil {
			closeQueues()
			return nil, nil, fmt.Errorf("open %s: %w", entry.name, err)
		}
		*entry.dst = q
		if closer, ok := q.(io.Closer); ok {
			closers = append(closers, closer)
		}
	}
	warned := met.NewCounter("envoy_intake_failed_for_an_hour_total", "Intake warnings after an hour of retryable failures")
	warned.Declare([2]string{"lane", string(delivery.LaneCI)})
	warned.Declare([2]string{"lane", string(delivery.LaneOther)})
	work := reader.New(reader.Config{
		Handler: routes, GitHubSecret: githubSecret, SlackSecret: slackSecret,
		CI: reader.Lane{Queue: ci, InHand: settings.ciInHand}, Other: reader.Lane{Queue: other, InHand: settings.otherInHand},
		Failed: failed, SetAside: settings.setAside, FailureLimit: settings.failureLimit, Logger: log,
		OnHourFailed: func(lane delivery.Lane) { warned.Inc([2]string{"lane", string(lane)}) },
	})
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer closeQueues()
		work.Run(ctx)
	}()
	return stop, done, nil
}

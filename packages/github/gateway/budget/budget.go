// Package budget counts the gateway's calls to GitHub by the rate-limit counter each one moves, read
// from the headers GitHub answers with. An installation runs two core counters at once, each on its
// own hour, so a counter's window is named by its resource and its reset, and a metric labels it by
// the reset's minute of the hour, which bounds that label at 60 values.
package budget

import (
	"cmp"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// Receipt is one request the gateway made to GitHub, with the counter GitHub said it moved.
type Receipt struct {
	Installation int64
	// Resource, Reset, Used, Remaining and Limit are GitHub's X-RateLimit-* headers (ReceiptOf);
	// Resource "" when the answer carried none.
	Resource               string
	Reset                  int64
	Used, Remaining, Limit int
	Status                 int
	// Charged is set by Upstream: an answer is charged unless it is a 304 or the request was made on
	// the App's JWT, whose counter is the App's own.
	Charged bool
	JWT     bool
	Source  gatewaywire.Source
	// CallerKind, Caller, Profile, Grant and Claim name whom the request was made for; Route is the
	// route's template, never the path, so a label stays bounded.
	CallerKind, Caller, Profile, Grant, Claim, Route, Method string
	Followers                                                int // callers whose identical requests this one answered
	Duration                                                 time.Duration
}

// Window is what GitHub last said of one counter of one installation.
type Window struct {
	Installation int64
	Resource     string
	Reset        int64
	Used, Limit  int
}

// dropAfter is how long past its reset a window is kept: answers already on their way still name it.
const dropAfter = 60

type windowKey struct {
	installation int64
	resource     string
	reset        int64
}

// series is the label set a window is exported under; a counter's next window shares its last's.
type series struct {
	installation int64
	resource     string
	minute       int
}

func (k windowKey) series() series {
	return series{k.installation, k.resource, time.Unix(k.reset, 0).UTC().Minute()}
}

func (s series) labels() []string {
	return []string{strconv.FormatInt(s.installation, 10), s.resource, strconv.Itoa(s.minute)}
}

// Budget holds each installation's live windows and the gateway's metrics.
type Budget struct {
	log     *slog.Logger
	now     func() time.Time
	metrics *metrics

	mu      sync.Mutex
	windows map[windowKey]*Window
}

// New registers the gateway's metrics with reg (none when reg is nil) and writes each receipt's line
// to log.
func New(reg prometheus.Registerer, log *slog.Logger, now func() time.Time) *Budget {
	return &Budget{log: log, now: now, metrics: newMetrics(reg), windows: map[windowKey]*Window{}}
}

// Upstream records one request the gateway made to GitHub: its line, its count and its counter's
// window. A window whose reset passed more than a minute ago is dropped here, not by a timer.
func (b *Budget) Upstream(r Receipt) {
	r.Charged = r.Status != http.StatusNotModified && !r.JWT
	b.log.Info("github gateway: a call to GitHub",
		slog.Int64("installation", r.Installation), slog.String("resource", r.Resource), slog.Int64("reset", r.Reset),
		slog.Int("used", r.Used), slog.Int("remaining", r.Remaining), slog.Int("limit", r.Limit),
		slog.Int("status", r.Status), slog.Bool("charged", r.Charged), slog.Bool("jwt", r.JWT),
		slog.String("source", string(r.Source)), slog.String("caller_kind", r.CallerKind), slog.String("caller", r.Caller),
		slog.String("profile", r.Profile), slog.String("grant", r.Grant), slog.String("claim", r.Claim),
		slog.String("route", r.Route), slog.String("method", r.Method), slog.Int("followers", r.Followers),
		slog.Duration("duration", r.Duration))

	known := r.Resource != "" && r.Reset != 0
	resource, minute := "unknown", "unknown"
	if known {
		key := windowKey{r.Installation, r.Resource, r.Reset}
		resource, minute = r.Resource, strconv.Itoa(key.series().minute)
	}
	b.metrics.upstream.WithLabelValues(strconv.FormatInt(r.Installation, 10), resource, minute,
		r.Route, r.CallerKind, r.Profile, strconv.FormatBool(r.Charged)).Inc()

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now().Unix()
	changed := map[series]bool{}
	for key := range b.windows {
		if now-key.reset > dropAfter {
			delete(b.windows, key)
			changed[key.series()] = true
		}
	}
	if known && !r.JWT && now-r.Reset <= dropAfter {
		key := windowKey{r.Installation, r.Resource, r.Reset}
		window, ok := b.windows[key]
		if !ok {
			window = &Window{Installation: r.Installation, Resource: r.Resource, Reset: r.Reset}
			b.windows[key] = window
		}
		window.Used, window.Limit = max(window.Used, r.Used), r.Limit
		changed[key.series()] = true
	}
	for s := range changed {
		b.export(s)
	}
}

// export sets s's gauges from the window of s with the latest reset, or removes them when s has none.
func (b *Budget) export(s series) {
	var latest *Window
	for key, window := range b.windows {
		if key.series() == s && (latest == nil || window.Reset > latest.Reset) {
			latest = window
		}
	}
	labels := s.labels()
	if latest == nil {
		b.metrics.used.DeleteLabelValues(labels...)
		b.metrics.limit.DeleteLabelValues(labels...)
		return
	}
	b.metrics.used.WithLabelValues(labels...).Set(float64(latest.Used))
	b.metrics.limit.WithLabelValues(labels...).Set(float64(latest.Limit))
}

// Answered counts one answer the gateway gave a caller, by where it came from.
func (b *Budget) Answered(route, source, callerKind, profile, statusClass string, installation int64) {
	b.metrics.answers.WithLabelValues(strconv.FormatInt(installation, 10), route, source, callerKind, profile, statusClass).Inc()
}

// Merged counts one caller answered by another caller's identical request.
func (b *Budget) Merged(route string) { b.metrics.merged.WithLabelValues(route).Inc() }

// Refused counts one refusal the gateway made itself, by its code.
func (b *Budget) Refused(code string) { b.metrics.refusals.WithLabelValues(code).Inc() }

// Minted counts one token minted, by kind: "installation" or "scoped".
func (b *Budget) Minted(kind string) { b.metrics.mints.WithLabelValues(kind).Inc() }

// Degraded says whether part (such as "database") is unreachable.
func (b *Budget) Degraded(part string, on bool) {
	value := 0.0
	if on {
		value = 1
	}
	b.metrics.degraded.WithLabelValues(part).Set(value)
}

// Windows answers the live windows, by installation, resource and reset.
func (b *Budget) Windows() []Window {
	b.mu.Lock()
	defer b.mu.Unlock()
	windows := make([]Window, 0, len(b.windows))
	for _, window := range b.windows {
		windows = append(windows, *window)
	}
	slices.SortFunc(windows, func(x, y Window) int {
		return cmp.Or(cmp.Compare(x.Installation, y.Installation), cmp.Compare(x.Resource, y.Resource), cmp.Compare(x.Reset, y.Reset))
	})
	return windows
}

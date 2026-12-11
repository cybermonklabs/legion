package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/sweep"
)

// StateReader reads one key of envoy_intake_state, as bus.KeyValue's Get does.
type StateReader interface {
	Get(key string) (nats.KeyValueEntry, error)
}

// RecorderConfig is what a Recorder writes its lines and counts with.
type RecorderConfig struct {
	// AppID is the configured App's id (the hook list's app_id), which each line names; "" names
	// it unknown.
	AppID string
	// Installations is the hook list's installations: each account's login, as GitHub spells it,
	// to its installation id, from which an installation token's call takes its installation.
	Installations map[string]string
	// State is envoy_intake_state, whose sweep.AppBackoffKey each call made with the App's JSON
	// Web Token reads first; nil reads none.
	State StateReader
	// Clock is the clock the App's backoff and the readings are read on; the wall clock where nil.
	Clock clock.Clock
	// Logger takes the lines, each one JSON line; slog.Default where nil.
	Logger *slog.Logger
	// Metrics counts each call; nil counts none.
	Metrics *Metrics
	// Process names this process in each reading (os.Hostname).
	Process string
}

// readingEvery is how often the github_rate_reading line of one installation is written at most,
// besides the reading in the last minute before its reset.
const readingEvery = 5 * time.Minute

// readingProgram is the program each github_rate_reading line names.
const readingProgram = "intake-processor"

// Recorder is the transport each GitHub call of the processor goes through (Transport): it logs
// the call's line, counts it, keeps the processor's own calls by installation and caller, and
// writes each installation's reading.
type Recorder struct {
	config        RecorderConfig
	installations map[string]string

	mu sync.Mutex
	// own is the processor's own calls by installation and then caller since it started, which
	// each reading carries (githubrate.Bucket.Own).
	own map[string]map[string]int
	// readAt is when each installation's last reading was written.
	readAt map[string]time.Time
}

// NewRecorder is the Recorder config describes.
func NewRecorder(config RecorderConfig) *Recorder {
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	installations := make(map[string]string, len(config.Installations))
	for account, installation := range config.Installations {
		installations[strings.ToLower(account)] = installation
	}
	return &Recorder{config: config, installations: installations, own: map[string]map[string]int{}, readAt: map[string]time.Time{}}
}

// Own is the processor's own calls on installation by caller, as the next reading names them.
func (r *Recorder) Own(installation string) map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.own[installation])
}

// Transport is base with each call recorded as one of call's under auth: base is the transport of
// the caller's grant, Cipher's proxy under its profile entry.
func (r *Recorder) Transport(base http.RoundTripper, call, auth string) http.RoundTripper {
	return &recordedTransport{recorder: r, base: base, call: call, auth: auth}
}

// routeKey carries a call's route (WithRoute).
type routeKey struct{}

// route is a call's template and the account its installation is taken from.
type route struct{ template, account string }

// WithRoute is ctx naming its call's template, the route with each id replaced by its name, and
// the account whose installation the call goes under, for a call whose path does not name them
// (a Link page's /repositories/<id>/... among them).
func WithRoute(ctx context.Context, template, account string) context.Context {
	return context.WithValue(ctx, routeKey{}, route{template: template, account: account})
}

// recordedTransport is one caller's transport (Recorder.Transport).
type recordedTransport struct {
	recorder   *Recorder
	base       http.RoundTripper
	call, auth string
}

func (t *recordedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r := t.recorder
	if t.auth == AuthAppJWT && r.config.State != nil {
		until, err := r.appBackoff()
		if err != nil {
			closeBody(request)
			return nil, err
		}
		if r.config.Clock.Now().Before(until) {
			closeBody(request)
			return nil, &LimitedError{Until: until}
		}
	}
	named, _ := request.Context().Value(routeKey{}).(route)
	template, account := named.template, named.account
	if template == "" {
		template = Template(request.URL.Path)
	}
	if account == "" {
		account = pathAccount(request.URL.Path)
	}
	installation := ""
	if t.auth == AuthInstallationToken {
		installation = r.installations[strings.ToLower(account)]
	}
	response, err := t.base.RoundTrip(request)
	if errors.Is(err, cipherclient.ErrNoGrant) {
		// Nothing was sent: no grant was live, so no call reached GitHub.
		return nil, err
	}
	var header http.Header
	status := 0
	if err == nil {
		header, status = response.Header, response.StatusCode
	}
	r.record(request.Context(), t.call, t.auth, installation, account, request.Method, template, status, header)
	return response, err
}

// closeBody closes a request's body that is not sent, as a RoundTripper must.
func closeBody(request *http.Request) {
	if request.Body != nil {
		_ = request.Body.Close()
	}
}

// record logs one call's line, counts it and, for an installation's call, writes the
// installation's reading when one is due. status is 0 for a call that got no answer.
func (r *Recorder) record(ctx context.Context, call, auth, installation, account, method, template string, status int, header http.Header) {
	answer := Unknown
	if status != 0 {
		answer = strconv.Itoa(status)
	}
	r.config.Logger.LogAttrs(ctx, slog.LevelInfo, CallLine,
		slog.Any("app_id", number(r.config.AppID)),
		slog.Any("installation", number(installation)),
		slog.String("auth", auth),
		slog.String("call", call),
		slog.String("method", method),
		slog.String("template", template),
		slog.Any("answer", number(answer)),
		slog.Any("rate_resource", text(header.Get("X-RateLimit-Resource"))),
		slog.Any("rate_limit", number(header.Get("X-RateLimit-Limit"))),
		slog.Any("rate_remaining", number(header.Get("X-RateLimit-Remaining"))),
		slog.Any("rate_used", number(header.Get("X-RateLimit-Used"))),
		slog.Any("rate_reset", number(header.Get("X-RateLimit-Reset"))))
	if r.config.Metrics != nil {
		r.config.Metrics.calls.Inc([2]string{"call", call}, [2]string{"answer", answer})
	}
	if installation == "" {
		return
	}
	now := r.config.Clock.Now()
	r.mu.Lock()
	if r.own[installation] == nil {
		r.own[installation] = map[string]int{}
	}
	r.own[installation][call]++
	bucket, err := githubrate.CoreBucket(header)
	if err != nil || !r.readingDue(installation, now, bucket.Reset) {
		r.mu.Unlock()
		return
	}
	r.readAt[installation] = now
	bucket.Own = maps.Clone(r.own[installation])
	r.mu.Unlock()
	githubrate.Write(r.config.Logger, githubrate.Reading{
		Program:        readingProgram,
		Process:        r.config.Process,
		AppID:          r.config.AppID,
		Owner:          account,
		InstallationID: installation,
		Installations:  len(r.installations),
		BeforeReset:    githubrate.InLastMinute(now, bucket.Reset),
		Core:           bucket,
	})
}

// readingDue reports whether installation's reading is due at now: its first, one readingEvery
// after the last, and the one in the last minute before reset. The caller holds r.mu.
func (r *Recorder) readingDue(installation string, now, reset time.Time) bool {
	last, read := r.readAt[installation]
	return !read || now.Sub(last) >= readingEvery ||
		(githubrate.InLastMinute(now, reset) && !githubrate.InLastMinute(last, reset))
}

// number is value as a line writes a field GitHub or the hook list gives as a whole number: the
// number, or "unknown" where it is absent or not a whole number, never zero in its place.
func number(value string) any {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return Unknown
	}
	return n
}

// text is value, or "unknown" where it is absent.
func text(value string) string {
	if value == "" {
		return Unknown
	}
	return value
}

// appBackoffValue is the value of sweep.AppBackoffKey as the sweep writes it.
type appBackoffValue struct {
	Until time.Time `json:"until"`
}

// appBackoff is the moment the App's backoff holds every call of the App's token until, zero for
// none. A value that does not decode reads as none, logged, and the sweep's next limit writes
// over it.
func (r *Recorder) appBackoff() (time.Time, error) {
	entry, err := r.config.State.Get(sweep.AppBackoffKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("intake github: read %s: %w", sweep.AppBackoffKey, err)
	}
	var held appBackoffValue
	if err := json.Unmarshal(entry.Value(), &held); err != nil {
		r.config.Logger.Warn("intake github: the App's backoff does not read; read as none", "key", sweep.AppBackoffKey, "error", err.Error())
		return time.Time{}, nil
	}
	return held.Until, nil
}

// templates are the routes the processor calls, each id by its name.
var templates = [][]string{
	{"repos", "{owner}", "{repo}"},
	{"repos", "{owner}", "{repo}", "commits", "{ref}", "check-runs"},
	{"repos", "{owner}", "{repo}", "commits", "{ref}", "check-suites"},
	{"repos", "{owner}", "{repo}", "commits", "{ref}", "status"},
	{"repos", "{owner}", "{repo}", "commits", "{ref}", "statuses"},
	{"repos", "{owner}", "{repo}", "check-suites", "{check_suite_id}", "check-runs"},
	{"repos", "{owner}", "{repo}", "pulls"},
	{"repos", "{owner}", "{repo}", "pulls", "{pull_number}"},
	{"repos", "{owner}", "{repo}", "actions", "runs"},
	{"repos", "{owner}", "{repo}", "actions", "runs", "{run_id}"},
	{"repos", "{owner}", "{repo}", "actions", "runs", "{run_id}", "attempts", "{attempt_number}", "jobs"},
	{"repositories", "{repository_id}", "commits", "{ref}", "check-runs"},
	{"repositories", "{repository_id}", "commits", "{ref}", "check-suites"},
	{"repositories", "{repository_id}", "commits", "{ref}", "status"},
	{"repositories", "{repository_id}", "commits", "{ref}", "statuses"},
	{"repositories", "{repository_id}", "pulls"},
	{"app", "hook", "deliveries"},
	{"app", "hook", "deliveries", "{delivery_id}"},
	{"app", "hook", "deliveries", "{delivery_id}", "attempts"},
}

// Template is path's route with each id replaced by its name, as a line writes it, from the routes
// the processor calls; "unknown" for a path of none of them.
func Template(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	for _, template := range templates {
		if len(template) != len(segments) {
			continue
		}
		matched := true
		for i, part := range template {
			if !strings.HasPrefix(part, "{") && part != segments[i] {
				matched = false
				break
			}
		}
		if matched {
			return "/" + strings.Join(template, "/")
		}
	}
	return Unknown
}

// pathAccount is the account a /repos/<owner>/... path names, "" for any other path.
func pathAccount(path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if len(segments) >= 2 && segments[0] == "repos" {
		return segments[1]
	}
	return ""
}

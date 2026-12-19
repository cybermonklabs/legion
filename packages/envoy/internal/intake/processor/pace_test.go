//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// paceTransport stands in for the App grant's transport, not its real proxy,
// which at this head refuses redelivery POSTs (INFRA-8403).
type paceTransport func(*http.Request) (*http.Response, error)

func (f paceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var paceRedeliveryPath = regexp.MustCompile(`^/app/hook/deliveries/[0-9]+/attempts$`)

type processorSecond struct {
	reads, reconcile, lists, posts int
}

// The real processor runs all three callers against one fake GitHub. There is
// enough work to exhaust every caller's pace for several seconds. GitHub answers
// immediately: the processor itself must leave a second between the listing
// GET and the first POST. Every HTTP request is counted at GitHub, and the fake
// clock moves only after all paced callers wait.
func TestTheProcessorSendsAtMostThirteenRequestsASecond(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	warm := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	clk := clocktest.New(warm)
	start := warm.Add(time.Second)
	var working atomic.Bool
	var mu sync.Mutex
	var received []proctest.Received
	var admitted, refused []string
	var failures []map[string]any
	for i := range 20 {
		failures = append(failures, map[string]any{
			"id": 8100000 + i, "guid": fmt.Sprintf("a1d2c3e4-0000-4000-8000-%012d", i),
			"delivered_at": warm.Add(-time.Minute).Format(time.RFC3339), "redelivery": false,
			"status": "Invalid HTTP Response: 503", "status_code": 503,
			"event": "workflow_run", "action": "completed", "repository_id": 456,
		})
	}
	page, err := json.Marshal(failures)
	require.NoError(t, err)
	linkNext := func(w http.ResponseWriter, r *http.Request, pages int) {
		at, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if max(1, at) < pages {
			query := r.URL.Query()
			query.Set("page", strconv.Itoa(max(1, at)+1))
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?%s>; rel="next"`, r.Host, r.URL.Path, query.Encode()))
		}
	}
	fake := githubtest.Serve(t, githubtest.Spec{
		Record: func(r *http.Request) {
			mu.Lock()
			received = append(received, proctest.Received{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, At: clk.Now()})
			mu.Unlock()
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
				if r.URL.Path == "/repos/acme/reconcile/pulls" {
					linkNext(w, r, 30)
				}
				_, _ = io.WriteString(w, `[]`)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/reads/commits/"):
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					linkNext(w, r, 80)
					_, _ = io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
				case strings.HasSuffix(r.URL.Path, "/check-suites"):
					_, _ = io.WriteString(w, `{"total_count":0,"check_suites":[]}`)
				case strings.HasSuffix(r.URL.Path, "/statuses"):
					_, _ = io.WriteString(w, `[]`)
				default:
					githubtest.Unexpected(t, w, r)
				}
			case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
				_, _ = w.Write(page)
			case r.Method == http.MethodPost && paceRedeliveryPath.MatchString(r.URL.Path):
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, `{}`)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	// As in internal/intake/sweep's stand-in, only the App's two delivery
	// operations reach GitHub, and every admitted or refused call is recorded.
	app := paceTransport(func(r *http.Request) (*http.Response, error) {
		allowed := r.URL.RawPath == "" && (r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries" ||
			r.Method == http.MethodPost && paceRedeliveryPath.MatchString(r.URL.Path))
		mu.Lock()
		if allowed {
			admitted = append(admitted, r.Method+" "+r.URL.Path)
		} else {
			refused = append(refused, r.Method+" "+r.URL.Path)
		}
		mu.Unlock()
		if !allowed {
			return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"Cipher-Proxy-Code": {"APP_TOKEN_REFUSED"}},
				Body: io.NopCloser(strings.NewReader("App token refused")), Request: r}, nil
		}
		return fake.Client().Transport.RoundTrip(r)
	})
	p := rig.NewProcessor(t, proctest.ProcessorSetup{
		Clock: clk, Fold: true, GitHub: app, ReadGitHub: fake.Client().Transport, GitHubAPI: fake.URL,
		Installations: map[string]string{"acme": "1"},
		Covered: func(context.Context) ([]string, error) {
			if !working.Load() {
				return []string{"acme/reads"}, nil
			}
			return []string{"acme/reads", "acme/reconcile"}, nil
		},
	})
	// Establish coverage before queuing the reads. These two warm-up requests
	// precede the measured seconds and use the same production reconcile.
	p.Reconciler().Pass(t.Context())
	require.True(t, p.Reconciler().Covers("acme", "reads"))
	ci, err := rig.JS.KeyValue(bus.CIStateBucket)
	require.NoError(t, err)
	// One request with eighty pages leaves the reads continuously backlogged,
	// with exactly one paced read waiting beside the reconcile and sweep.
	const sha = "abcdef1234567890abcdef1234567890abcdef12"
	body, err := json.Marshal(map[string]any{"kind": "read", "owner": "acme", "repo": "reads", "number": "1", "sha": sha, "generation": 1})
	require.NoError(t, err)
	_, err = ci.Put("read."+cistore.Key("acme", "reads", "1", sha), body)
	require.NoError(t, err)
	redelivery, err := rig.JS.KeyValue(bus.WebhookRedeliveryBucket)
	require.NoError(t, err)
	_, err = redelivery.Put(handover.MarkerKey, []byte(`{"replica":"dispatch-example","at":"2026-12-10T09:00:00Z"}`))
	require.NoError(t, err)
	working.Store(true)
	clk.Set(start)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = p.Run(ctx)
	}()
	stop := func() {
		cancel()
		testwait.Receive(t, "the paced processor's run to end", done)
		require.NoError(t, runErr)
	}
	defer stop()

	counts := func() map[int64]processorSecond {
		mu.Lock()
		defer mu.Unlock()
		bySecond := map[int64]processorSecond{}
		for _, call := range received {
			if call.At.Before(start) {
				continue
			}
			second := call.At.Unix()
			count := bySecond[second]
			switch {
			case strings.Contains(call.Path, "/commits/"):
				count.reads++
			case strings.HasSuffix(call.Path, "/pulls"):
				count.reconcile++
			case call.Method == http.MethodPost:
				count.posts++
			default:
				count.lists++
			}
			bySecond[second] = count
		}
		return bySecond
	}
	check := func() {
		t.Helper()
		for second, count := range counts() {
			require.LessOrEqual(t, count.reads, 10, "reads exceeded 10/s in second %d: %+v", second, count)
			require.LessOrEqual(t, count.reconcile, 2, "reconcile exceeded 2/s in second %d: %+v", second, count)
			require.LessOrEqual(t, count.posts, 1, "sweep exceeded 1 redelivery/s in second %d: %+v", second, count)
			require.LessOrEqual(t, count.reads+count.reconcile+count.lists+count.posts, 13, "processor exceeded 13/s in second %d: %+v", second, count)
		}
	}
	for clk.Now().Before(start.Add(4 * time.Second)) {
		second := clk.Now().Unix()
		first := second == start.Unix()
		testwait.Until(t, "all three callers to reach GitHub in this second", func() (processorSecond, bool) {
			count := counts()[second]
			return count, count.reads >= 10 && count.reconcile >= 2 && (first && count.lists >= 1 || !first && count.posts >= 1)
		})
		// The one read, the reconcile, the sweep and the summary tick must
		// all have armed their next waits before the clock moves.
		armed := clk.AwaitArmedWhere(t, "every active caller's next paced request", func(armed []time.Time) bool {
			n := 0
			for _, at := range armed {
				if !at.After(clk.Now().Add(time.Second)) {
					n++
				}
			}
			return n >= 4
		})
		check()
		if !armed[0].Before(start.Add(4 * time.Second)) {
			break
		}
		clk.Set(armed[0])
	}
	// Join before the last count: no in-flight request may escape the bounds.
	stop()
	check()
	bySecond := counts()
	for offset := int64(1); offset <= 3; offset++ {
		count := bySecond[start.Unix()+offset]
		require.Equal(t, processorSecond{reads: 10, reconcile: 2, posts: 1}, count, "the three callers did not work together in second %d", offset)
		t.Logf("second %d: reads=%d reconcile=%d redeliveries=%d total=%d", offset, count.reads, count.reconcile, count.posts, count.reads+count.reconcile+count.posts)
	}
	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, refused, "the App stand-in refused calls")
	posts := 0
	for _, call := range received {
		if call.Method == http.MethodPost {
			posts++
		}
	}
	require.Positive(t, posts, "no redelivery POST reached GitHub")
	require.Len(t, admitted, posts+1, "an admitted App call did not reach GitHub")
}

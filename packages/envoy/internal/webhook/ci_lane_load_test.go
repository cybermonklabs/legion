package webhook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// ciLaneLoadEnv names the duration of each phase of the CI lane's intake run
// (TestTheCILaneTakesRecordedWorkflowJobsAtOneAndTenTimesTodaysRate), as time.ParseDuration reads
// it. Unset, the run is skipped: its two phases take minutes of a machine's CPUs, so it runs as a
// Job in the builds namespace and not in a pull request's unit run.
const ciLaneLoadEnv = "ENVOY_CI_LANE_LOAD"

// todaysWorkflowJobRate is today's mean rate of workflow_job deliveries, a second: 7,518,671
// deliveries per 72 hours in the census model of the CI lane's design.
const todaysWorkflowJobRate = 7_518_671.0 / (72 * 3600)

// githubAnswerWait is how long GitHub waits for a webhook's answer before it counts the delivery
// failed.
const githubAnswerWait = 10 * time.Second

// recordedWorkflowJobBodies are the four recorded workflow_job examples, each compacted as GitHub
// sends a body.
func recordedWorkflowJobBodies(t *testing.T) [][]byte {
	t.Helper()
	var bodies [][]byte
	for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
		indented, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", "workflow_job-"+action+".json"))
		if err != nil {
			t.Fatalf("read the recorded workflow_job %s: %v", action, err)
		}
		var body bytes.Buffer
		if err := json.Compact(&body, indented); err != nil {
			t.Fatalf("compact the recorded workflow_job %s: %v", action, err)
		}
		bodies = append(bodies, body.Bytes())
	}
	return bodies
}

// loadPhase is what one phase of the run scheduled, sent and was answered: scheduled is the
// arrivals its rate makes over its duration, sent those posted on time, and missed those that
// found every slot taken or that the sender reached more than loadLateness after they came due.
type loadPhase struct {
	rate      float64
	took      time.Duration
	scheduled int
	sent      int
	missed    int
	answered  map[int]int
	waits     []time.Duration
}

// loadLateness is how far past its due time an arrival may be posted and still count as sent at
// the rate: a sender further behind would post a burst that is no load at the requested rate.
const loadLateness = 100 * time.Millisecond

// loadRateTolerance is how far below the requested rate a phase's achieved rate, its sent
// deliveries over its duration, may fall.
const loadRateTolerance = 0.01

// sendWorkflowJobs posts to url at rate a second for d, each delivery a fresh GUID with the next of
// bodies, signed with s as GitHub signs it, with at most slots in flight, and returns what it
// scheduled, sent and was answered. Counting from 1, the k-th arrival is due k/rate after the
// start; one that finds every slot taken, or that the sender reaches more than loadLateness after
// it came due, is missed rather than waited for, so a slow listener shows as missed load.
func sendWorkflowJobs(t *testing.T, client *http.Client, url string, bodies [][]byte, rate float64, d time.Duration, slots int) loadPhase {
	t.Helper()
	var mu sync.Mutex
	phase := loadPhase{rate: rate, scheduled: int(rate * d.Seconds()), answered: map[int]int{}}
	var wg sync.WaitGroup
	inFlight := make(chan struct{}, slots)
	start := time.Now()
	dueAt := func(n int) time.Time { return start.Add(time.Duration(float64(n+1) / rate * float64(time.Second))) }
	for n := range phase.scheduled {
		time.Sleep(time.Until(dueAt(n)))
		if time.Since(dueAt(n)) > loadLateness {
			phase.missed++
			continue
		}
		select {
		case inFlight <- struct{}{}:
		default:
			phase.missed++
			continue
		}
		body := bodies[n%len(bodies)]
		phase.sent++
		wg.Go(func() {
			defer func() { <-inFlight }()
			req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			req.Header.Set("X-GitHub-Delivery", uuid.NewString())
			req.Header.Set("X-GitHub-Event", contracts.GithubWorkflowJob)
			req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
			sent := time.Now()
			status := 0
			if resp, err := client.Do(req); err == nil {
				status = resp.StatusCode
				_ = resp.Body.Close()
			}
			wait := time.Since(sent)
			mu.Lock()
			phase.answered[status]++
			phase.waits = append(phase.waits, wait)
			mu.Unlock()
		})
	}
	phase.took = time.Since(start)
	wg.Wait()
	return phase
}

// loadFailures is why phase, run for d, is no evidence that the lane takes its rate, one line each,
// or none: it sent nothing; it sent fewer deliveries than its schedule held; its achieved rate fell
// more than loadRateTolerance below the requested one; a delivery was answered other than 200; or
// an answer took answerWait or longer, which the run sets to githubAnswerWait, at which GitHub
// counts the delivery failed.
func loadFailures(phase loadPhase, d, answerWait time.Duration) []string {
	var failures []string
	achieved := float64(phase.sent) / d.Seconds()
	switch {
	case phase.sent == 0:
		failures = append(failures, fmt.Sprintf("sent nothing of %d scheduled", phase.scheduled))
	case phase.sent < phase.scheduled:
		failures = append(failures, fmt.Sprintf("sent %d of %d scheduled, %d missed (%.2f a second of %.2f)", phase.sent, phase.scheduled, phase.missed, achieved, phase.rate))
	}
	if phase.sent > 0 && achieved < phase.rate*(1-loadRateTolerance) {
		failures = append(failures, fmt.Sprintf("achieved %.2f a second, below %.2f less %.0f%%", achieved, phase.rate, loadRateTolerance*100))
	}
	if phase.answered[http.StatusOK] != phase.sent {
		failures = append(failures, fmt.Sprintf("answered %v of %d deliveries, want each 200", phase.answered, phase.sent))
	}
	late := 0
	for _, wait := range phase.waits {
		if wait >= answerWait {
			late++
		}
	}
	if late > 0 {
		failures = append(failures, fmt.Sprintf("%d answers took %s or longer, when GitHub counts a delivery failed", late, answerWait))
	}
	return failures
}

// quantile is the q-quantile of waits, which it sorts.
func quantile(waits []time.Duration, q float64) time.Duration {
	if len(waits) == 0 {
		return 0
	}
	slices.Sort(waits)
	return waits[min(len(waits)-1, int(q*float64(len(waits))))]
}

// loadStandIn is a listener stand-in for the load checks' own controls: it answers each POST 200,
// the first after first, the rest after each.
func loadStandIn(t *testing.T, first, each time.Duration) string {
	t.Helper()
	var served atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if served.Add(1) == 1 {
			time.Sleep(first)
		} else {
			time.Sleep(each)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// The load run's own checks fail a phase that is no evidence of its rate, each against a stand-in
// listener: a phase too short to hold one arrival sends nothing; one slot and a stand-in that takes
// 100 ms an answer send fewer deliveries than 50 a second schedules; 1.9 a second over one second
// schedules one, an achieved 1 a second; and, with the answer wait at 100 ms in place of GitHub's
// 10 s so the row takes milliseconds, a stand-in that takes 200 ms over one answer reaches it,
// which the client's own bound at that wait turns into an unanswered delivery. A fast stand-in at
// 50 a second passes, so the checks are not failing every phase.
func TestTheLoadChecksFailAPhaseThatIsNoEvidenceOfItsRate(t *testing.T) {
	t.Parallel()
	bodies := [][]byte{[]byte(`{}`)}
	for _, row := range []struct {
		name        string
		rate        float64
		d           time.Duration
		slots       int
		first, each time.Duration
		answerWait  time.Duration
		want        string
	}{
		{"control: a fast stand-in at 50 a second", 50, 300 * time.Millisecond, 64, 0, 0, githubAnswerWait, ""},
		{"empty load", 1, 500 * time.Millisecond, 64, 0, 0, githubAnswerWait, "sent nothing of 0 scheduled"},
		{"under the rate: one slot, 100 ms an answer", 50, 300 * time.Millisecond, 1, 100 * time.Millisecond, 100 * time.Millisecond, githubAnswerWait, "of 15 scheduled, "},
		{"under the rate by rounding", 1.9, time.Second, 64, 0, 0, githubAnswerWait, "achieved 1.00 a second, below 1.90"},
		{"one answer past the answer wait", 20, 500 * time.Millisecond, 64, 200 * time.Millisecond, 0, 100 * time.Millisecond, "answers took 100ms or longer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := loadStandIn(t, row.first, row.each)
			client := &http.Client{Timeout: row.answerWait}
			phase := sendWorkflowJobs(t, client, url, bodies, row.rate, row.d, row.slots)
			failures := strings.Join(loadFailures(phase, row.d, row.answerWait), "; ")
			if row.want == "" && failures != "" {
				t.Fatalf("a healthy phase failed: %s", failures)
			}
			if row.want != "" && !strings.Contains(failures, row.want) {
				t.Fatalf("the phase failed with %q, want a failure naming %q", failures, row.want)
			}
		})
	}
}

// The CI lane's intake, at today's rate of workflow_job deliveries and at ten times it, on a
// three-server hub whose CI events stream the topology provisioning made as production's: each
// phase sends the four recorded examples, each under a fresh delivery, at its rate for the run's
// duration, with a signed push beside them every second. Each phase must send every arrival its
// schedule holds, at an achieved rate within 1% of the requested one (loadFailures), and each
// delivery is answered 200 in under GitHub's 10 s, which the client's own 10 s bound enforces; the
// CI stream stores each once and refuses none, and the notification stream stores every push. The
// run logs each phase's rate, answer times (p50, p99 and the largest), stored bytes and the
// process's heap, for the ask that subscribes the App.
//
// It runs as a Job in the builds namespace, from packages/envoy:
//
//	ENVOY_CI_LANE_LOAD=5m go test -count=1 -timeout 40m -v -run '^TestTheCILaneTakesRecordedWorkflowJobsAtOneAndTenTimesTodaysRate$' ./internal/webhook
func TestTheCILaneTakesRecordedWorkflowJobsAtOneAndTenTimesTodaysRate(t *testing.T) {
	setting := os.Getenv(ciLaneLoadEnv)
	if setting == "" {
		t.Skipf("%s is unset: this run takes minutes of a machine's CPUs and runs as a builds Job", ciLaneLoadEnv)
	}
	d, err := time.ParseDuration(setting)
	if err != nil || d <= 0 {
		t.Fatalf("%s=%q is no positive duration", ciLaneLoadEnv, setting)
	}
	cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
	client, err := connectOwningStream(t, cluster.URLs(), bus.WithReplicas(3), bus.WithStreamMaxBytes(8<<30))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	stores, err := topology.Provision(topology.Declared(), []string{topology.CIEventsStream})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reconcile.Apply(testwait.Context(t), client.Conn, stores, reconcile.FixedNames); err != nil {
		t.Fatalf("provision the declared stores: %v", err)
	}
	js := cluster.JetStream(t)
	testnats.AwaitSettledStream(t, js, topology.CIEventsStream)

	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil), WithCILane(client, registry.NewCounter("ci_lane", "load")))
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	httpClient := &http.Client{Timeout: githubAnswerWait, Transport: &http.Transport{MaxIdleConnsPerHost: 1024}}
	bodies := recordedWorkflowJobBodies(t)

	for _, times := range []float64{1, 10} {
		rate := times * todaysWorkflowJobRate
		before, err := js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			t.Fatal(err)
		}
		pushes, pushed := make(chan struct{}), map[int]int{}
		go func() {
			defer close(pushes)
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for i := range int(d / time.Second) {
				<-ticker.C
				push := []byte(fmt.Sprintf(`{"ref":"refs/heads/load-%g-%d","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"}}`, times, i))
				req, _ := http.NewRequest(http.MethodPost, server.URL, bytes.NewReader(push))
				req.Header.Set("X-GitHub-Delivery", id.New())
				req.Header.Set("X-GitHub-Event", "push")
				req.Header.Set("X-Hub-Signature-256", githubSign("s", push))
				status := 0
				if resp, err := httpClient.Do(req); err == nil {
					status = resp.StatusCode
					_ = resp.Body.Close()
				}
				pushed[status]++
			}
		}()
		phase := sendWorkflowJobs(t, httpClient, server.URL, bodies, rate, d, 1024)
		<-pushes
		after, err := js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			t.Fatal(err)
		}
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		stored := after.State.Msgs - before.State.Msgs
		t.Logf("%gx: %d of %d scheduled deliveries sent in %s (%.1f a second, target %.1f), %d missed; answers %v; answer time p50 %s, p99 %s, max %s; the CI stream stored %d messages, %d bytes (%d in all); pushes answered %v; heap in use %d MiB",
			times, phase.sent, phase.scheduled, phase.took.Round(time.Millisecond), float64(phase.sent)/d.Seconds(), rate, phase.missed, phase.answered,
			quantile(phase.waits, 0.5), quantile(phase.waits, 0.99), quantile(phase.waits, 1), stored, after.State.Bytes-before.State.Bytes, after.State.Bytes, pushed, memory.HeapInuse>>20)
		for _, failure := range loadFailures(phase, d, githubAnswerWait) {
			t.Errorf("%gx: %s", times, failure)
		}
		if stored != uint64(phase.sent) {
			t.Errorf("%gx: the CI stream stored %d messages for %d deliveries, want one each", times, stored, phase.sent)
		}
		if pushed[http.StatusOK] != int(d/time.Second) {
			t.Errorf("%gx: the pushes beside the lane were answered %v, want each 200", times, pushed)
		}
	}
	text := scraped(registry)
	for _, result := range []string{"full", "refused", "failed"} {
		if line := fmt.Sprintf(`ci_lane{result=%q} 0`, result); !strings.Contains(text, line) {
			t.Errorf("the metrics read\n%s\nwant a line %s", text, line)
		}
	}
}

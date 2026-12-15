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
	"testing"
	"time"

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
// deliveries per 72 hours in INFRA-8514's census model, as
// dispatch://INFRA-7052/comment/6f32fb7a-38f8-4b67-b5c8-f10d91175e6e states it.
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

// loadPhase is what one phase of the run sent and was answered.
type loadPhase struct {
	sent     int
	answered map[int]int
	waits    []time.Duration
}

// send posts to url, at rate a second for d, each delivery a fresh GUID with the next of bodies,
// signed with s as GitHub signs it, with at most 1,024 in flight, and returns what it was answered.
func sendWorkflowJobs(t *testing.T, client *http.Client, url string, bodies [][]byte, rate float64, d time.Duration) loadPhase {
	t.Helper()
	var mu sync.Mutex
	phase := loadPhase{answered: map[int]int{}}
	var wg sync.WaitGroup
	inFlight := make(chan struct{}, 1024)
	ticker := time.NewTicker(time.Duration(float64(time.Second) / rate))
	defer ticker.Stop()
	end := time.After(d)
	for i := 0; ; i++ {
		select {
		case <-end:
			wg.Wait()
			return phase
		case <-ticker.C:
		}
		body := bodies[i%len(bodies)]
		inFlight <- struct{}{}
		wg.Add(1)
		phase.sent++
		go func() {
			defer wg.Done()
			defer func() { <-inFlight }()
			req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			req.Header.Set("X-GitHub-Delivery", id.New())
			req.Header.Set("X-GitHub-Event", contracts.GithubWorkflowJob)
			req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
			start := time.Now()
			status := 0
			if resp, err := client.Do(req); err == nil {
				status = resp.StatusCode
				_ = resp.Body.Close()
			}
			wait := time.Since(start)
			mu.Lock()
			phase.answered[status]++
			phase.waits = append(phase.waits, wait)
			mu.Unlock()
		}()
	}
}

// quantile is the q-quantile of waits, which it sorts.
func quantile(waits []time.Duration, q float64) time.Duration {
	if len(waits) == 0 {
		return 0
	}
	slices.Sort(waits)
	return waits[min(len(waits)-1, int(q*float64(len(waits))))]
}

// The CI lane's intake, at today's rate of workflow_job deliveries and at ten times it, on a
// three-server hub whose CI events stream the topology provisioning made as production's: each
// phase sends the four recorded examples, each under a fresh delivery, for the run's duration, with
// a signed push beside them every second. Each delivery is answered 200 within GitHub's 10 s, the
// CI stream stores each once and refuses none, and the notification stream stores every push. The
// run logs each phase's rate, answer times, stored bytes and the process's heap, for the ask that
// subscribes the App.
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
	if _, _, err := reconcile.Apply(testwait.Context(t), client.Conn, topology.Declared(), reconcile.FixedNames); err != nil {
		t.Fatalf("provision the declared stores: %v", err)
	}
	js := cluster.JetStream(t)
	testnats.AwaitSettledStream(t, js, topology.CIEventsStream)

	registry := metrics.New()
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{}, NewBodyBudget(DefaultBodyBudget, nil), WithCILane(client, registry.NewCounter("ci_lane", "load")))
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	httpClient := &http.Client{Timeout: 2 * githubAnswerWait, Transport: &http.Transport{MaxIdleConnsPerHost: 1024}}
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
		started := time.Now()
		phase := sendWorkflowJobs(t, httpClient, server.URL, bodies, rate, d)
		took := time.Since(started)
		<-pushes
		after, err := js.StreamInfo(topology.CIEventsStream)
		if err != nil {
			t.Fatal(err)
		}
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		stored := after.State.Msgs - before.State.Msgs
		t.Logf("%gx: %d deliveries in %s (%.1f a second, target %.1f); answers %v; answer time p50 %s, p99 %s, max %s; the CI stream stored %d messages, %d bytes (%d in all); pushes answered %v; heap in use %d MiB",
			times, phase.sent, took.Round(time.Millisecond), float64(phase.sent)/took.Seconds(), rate, phase.answered,
			quantile(phase.waits, 0.5), quantile(phase.waits, 0.99), quantile(phase.waits, 1), stored, after.State.Bytes-before.State.Bytes, after.State.Bytes, pushed, memory.HeapInuse>>20)
		if phase.answered[http.StatusOK] != phase.sent {
			t.Errorf("%gx: answered %v of %d deliveries, want each 200", times, phase.answered, phase.sent)
		}
		if p99 := quantile(phase.waits, 0.99); p99 >= githubAnswerWait {
			t.Errorf("%gx: the answer time's 99th percentile is %s, not under GitHub's %s", times, p99, githubAnswerWait)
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

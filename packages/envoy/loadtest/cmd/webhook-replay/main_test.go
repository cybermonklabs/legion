package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

// receiver is a test listener: it answers each delivery whose signature holds under secret with
// status after delay, every other 401, and keeps the delivery ids by event.
type receiver struct {
	secret string
	status int
	delay  time.Duration
	mu     sync.Mutex
	ids    map[string][]string
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	if !verify.Github(r.secret, body, req.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	time.Sleep(r.delay)
	r.mu.Lock()
	r.ids[req.Header.Get("X-GitHub-Event")] = append(r.ids[req.Header.Get("X-GitHub-Event")], req.Header.Get("X-GitHub-Delivery"))
	r.mu.Unlock()
	w.WriteHeader(r.status)
}

// replayInputs writes a secret file, one recorded workflow_job body and a corpus of one GitHub push
// beside a Slack delivery and a large one, which the replay leaves out.
func replayInputs(t *testing.T, secret string) (secretFile, jobs, corpus string) {
	t.Helper()
	dir := t.TempDir()
	secretFile = filepath.Join(dir, "secret")
	jobs = filepath.Join(dir, "jobs")
	corpus = filepath.Join(dir, "corpus")
	for path, data := range map[string]string{
		secretFile: secret + "\n",
		filepath.Join(jobs, "workflow_job-queued.json"): "{\n  \"action\": \"queued\"\n}\n",
		filepath.Join(corpus, "bodies", "1.json"):       `{"ref":"refs/heads/main"}`,
		filepath.Join(corpus, "bodies", "2.json"):       `{"type":"event_callback"}`,
		filepath.Join(corpus, "deliveries.jsonl"): `{"route":"github","event":"push","body":"bodies/1.json","headers":{"X-GitHub-Event":"push","X-GitHub-Delivery":"corpus-id","X-Hub-Signature-256":"sha256=stale"}}
{"route":"slack","event":"event_callback","body":"bodies/2.json","headers":{}}
{"route":"github","event":"check_run","large":true,"body":"bodies/1.json","headers":{"X-GitHub-Event":"check_run"}}
`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return secretFile, jobs, corpus
}

// The replay sends the corpus's GitHub deliveries and the recorded workflow_job bodies, each under
// a delivery id of its own and signed again with the listener's secret, so the listener takes every
// one; with -redeliver-every 1 each workflow_job goes again under its own id, so each job id reaches
// the listener exactly twice, whatever other sends land between the two. It leaves out the corpus's
// Slack and large deliveries, reports each event's 2xx count and exits 0, and it never prints the
// secret.
func TestTheReplaySignsEachDeliveryAgainUnderAnIDOfItsOwn(t *testing.T) {
	t.Parallel()
	const secret = "listener-secret"
	listener := &receiver{secret: secret, status: http.StatusOK, ids: map[string][]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	secretFile, jobs, corpus := replayInputs(t, secret)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"-url", server.URL + "/webhook/github", "-secret-file", secretFile, "-duration", "300ms",
		"-corpus", corpus, "-corpus-rate", "50", "-jobs", jobs, "-job-rate", "50", "-redeliver-every", "1",
	}, &stdout, &stderr, server.Client())
	if code != 0 {
		t.Fatalf("exit %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	listener.mu.Lock()
	defer listener.mu.Unlock()
	// 50 a second over 300 ms schedules 15 arrivals in each class, and an exit 0 says each was sent.
	pushes, jobIDs := listener.ids["push"], listener.ids["workflow_job"]
	if len(pushes) != 15 || len(jobIDs) != 30 || len(listener.ids) != 2 {
		t.Fatalf("the listener took %d pushes and %d workflow_jobs (%v), want 15 pushes and 30 workflow_jobs alone, each job twice", len(pushes), len(jobIDs), listener.ids)
	}
	seen := map[string]int{}
	for _, id := range append(pushes, jobIDs...) {
		if id == "corpus-id" || len(id) != 36 {
			t.Fatalf("a delivery came under id %q, want a new UUID", id)
		}
		seen[id]++
	}
	for _, id := range jobIDs {
		if seen[id] != 2 {
			t.Fatalf("workflow_job id %s reached the listener %d times, want twice: its send and its redelivery under the same id", id, seen[id])
		}
	}
	for _, id := range pushes {
		if seen[id] != 1 {
			t.Fatalf("push id %s was sent %d times, want once", id, seen[id])
		}
	}
	if !strings.Contains(stdout.String(), "workflow_job\t200\t") || !strings.Contains(stdout.String(), "push\t200\t") {
		t.Errorf("the report reads\n%s\nwant a 200 line for push and for workflow_job", stdout.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), secret) {
		t.Error("the replay printed the secret")
	}
}

// A listener that answers non-2xx, here a refusal of the signature under a wrong secret, makes the
// replay report those answers and exit 1; a missing input is a usage error, exit 2.
func TestTheReplayExitsOneOnANon2xxAnswerAndTwoOnAUsageError(t *testing.T) {
	t.Parallel()
	listener := &receiver{secret: "another-secret", status: http.StatusOK, ids: map[string][]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	secretFile, jobs, _ := replayInputs(t, "listener-secret")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"-url", server.URL, "-secret-file", secretFile, "-duration", "200ms", "-jobs", jobs, "-job-rate", "20"},
		&stdout, &stderr, server.Client()); code != 1 || !strings.Contains(stdout.String(), "workflow_job\t401\t") {
		t.Fatalf("exit %d with report\n%s\nwant 1 and the 401s reported", code, stdout.String())
	}
	if code := run(context.Background(), []string{"-url", server.URL, "-secret-file", secretFile, "-duration", "1s"},
		io.Discard, &stderr, server.Client()); code != 2 || !strings.Contains(stderr.String(), "name -corpus, -jobs or both") {
		t.Fatalf("exit %d, stderr %q; want 2 naming the missing input", code, stderr.String())
	}
}

// A run that sends nothing proves no load, whatever its answers: a run too short for one arrival
// at its rate exits 1 and says the class sent nothing.
func TestAReplayThatSendsNothingFails(t *testing.T) {
	t.Parallel()
	listener := &receiver{secret: "listener-secret", status: http.StatusOK, ids: map[string][]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	secretFile, jobs, _ := replayInputs(t, "listener-secret")
	var stdout bytes.Buffer
	code := run(context.Background(), []string{"-url", server.URL, "-secret-file", secretFile, "-duration", "50ms", "-jobs", jobs, "-job-rate", "1"},
		&stdout, io.Discard, server.Client())
	if code != 1 || !strings.Contains(stdout.String(), "incomplete: workflow_job sent nothing") {
		t.Fatalf("exit %d with report\n%s\nwant 1 and the class named as sending nothing", code, stdout.String())
	}
}

// Each class is held to its rate: an arrival its schedule asks for that finds every send slot taken
// is counted missed rather than waited for, and a run whose classes issued fewer sends than their
// schedules asked for exits 1, naming the class, the counts and both rates, even when every send
// it made was answered 2xx. Here one slot and a listener that takes 100 ms an answer hold the
// workflow_jobs well below 50 a second.
func TestAReplayBelowItsRateFails(t *testing.T) {
	t.Parallel()
	listener := &receiver{secret: "listener-secret", status: http.StatusOK, delay: 100 * time.Millisecond, ids: map[string][]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	secretFile, jobs, _ := replayInputs(t, "listener-secret")
	var stdout bytes.Buffer
	code := run(context.Background(), []string{"-url", server.URL, "-secret-file", secretFile, "-duration", "300ms", "-jobs", jobs, "-job-rate", "50", "-concurrency", "1"},
		&stdout, io.Discard, server.Client())
	if code != 1 || !strings.Contains(stdout.String(), "incomplete: workflow_job issued ") || !strings.Contains(stdout.String(), "of 15 scheduled") {
		t.Fatalf("exit %d with report\n%s\nwant 1 and the workflow_jobs named as below their 15 scheduled sends", code, stdout.String())
	}
	listener.mu.Lock()
	defer listener.mu.Unlock()
	if taken := len(listener.ids["workflow_job"]); taken == 0 || taken >= 15 {
		t.Fatalf("the listener took %d workflow_jobs, want some and fewer than the 15 scheduled", taken)
	}
}

// A run too short to hold its rate in whole arrivals fails, though it issued every arrival its
// rounded-down schedule held: 1.9 a second over one second schedules one, an achieved 1 a second.
func TestAReplayBelowItsRateByRoundingFails(t *testing.T) {
	t.Parallel()
	listener := &receiver{secret: "listener-secret", status: http.StatusOK, ids: map[string][]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	secretFile, jobs, _ := replayInputs(t, "listener-secret")
	var stdout bytes.Buffer
	code := run(context.Background(), []string{"-url", server.URL, "-secret-file", secretFile, "-duration", "1s", "-jobs", jobs, "-job-rate", "1.9"},
		&stdout, io.Discard, server.Client())
	if code != 1 || !strings.Contains(stdout.String(), "incomplete: workflow_job achieved 1.00/s, below 1.90/s") {
		t.Fatalf("exit %d with report\n%s\nwant 1 and the class named as below its rate", code, stdout.String())
	}
}

// An arrival the replay reaches more than lateTolerance after it came due is missed, not sent: a
// replay that stalled would otherwise send its backlog as one burst and count it as load at the
// rate. Here the run's whole second came due before send began, so only the arrival due at its end
// is on time.
func TestALateArrivalIsMissedNotSent(t *testing.T) {
	t.Parallel()
	listener := &receiver{secret: "listener-secret", status: http.StatusOK, ids: map[string][]string{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	r := replay{url: server.URL, secret: "listener-secret", client: server.Client(), slots: make(chan struct{}, 32)}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	count := r.send(ctx, "workflow_job", []delivery{{event: "workflow_job", body: []byte(`{}`)}}, 10, 0, time.Second)
	r.inflight.Wait()
	if count.scheduled != 10 || count.issued > 1 || count.missed < 9 {
		t.Fatalf("send counted %+v, want 10 scheduled, at most 1 issued and the rest missed as late", count)
	}
}

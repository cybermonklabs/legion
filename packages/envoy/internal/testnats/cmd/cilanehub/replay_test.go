package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

const testSecret = "replay-test-secret"

// writeBodies writes one body per action into dir as <event>-<n>.json, each naming its action, and
// returns dir.
func writeBodies(t *testing.T, dir, event string, actions ...string) string {
	t.Helper()
	for i, action := range actions {
		body := fmt.Sprintf(`{"action": %q, "n": %d}`, action, i)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%02d.json", event, i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// secretFile writes the webhook secret the replay signs with and returns its path.
func secretFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(testSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// post is one request the recording listener took: its event and delivery id, when it arrived,
// and when the listener answered it.
type post struct {
	event, guid       string
	arrived, answered time.Time
}

// recorder is a listener that answers every correctly signed delivery 200 after hold, and records
// it; a delivery whose signature is wrong is answered 401.
type recorder struct {
	hold  time.Duration
	mu    sync.Mutex
	posts []post
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	arrived := time.Now()
	body, _ := io.ReadAll(req.Body)
	if req.Header.Get("X-Hub-Signature-256") != verify.GithubSignature(testSecret, body) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	time.Sleep(r.hold)
	r.mu.Lock()
	r.posts = append(r.posts, post{event: req.Header.Get("X-GitHub-Event"), guid: req.Header.Get("X-GitHub-Delivery"), arrived: arrived, answered: time.Now()})
	r.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (r *recorder) taken() []post {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]post(nil), r.posts...)
}

// readSentFile reads the replay's -sent file.
func readSentFile(t *testing.T, path string) []sentLine {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []sentLine
	lines := bufio.NewScanner(bytes.NewReader(raw))
	for lines.Scan() {
		var line sentLine
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			t.Fatalf("-sent line %q: %v", lines.Text(), err)
		}
		out = append(out, line)
	}
	return out
}

// Each -class sends its own event at its own rate, beside every other class: two classes at 20 and
// 5 a second for 2 seconds reach the listener 40 and 10 times, each under its class's event, and
// each send is one -sent line naming its class and event.
func TestEachClassSendsItsEventAtItsRate(t *testing.T) {
	rec := &recorder{}
	listener := httptest.NewServer(rec)
	defer listener.Close()
	jobs := writeBodies(t, t.TempDir(), "workflow_job", "queued", "completed")
	runs := writeBodies(t, t.TempDir(), "workflow_run", "requested", "completed")
	sent := filepath.Join(t.TempDir(), "sent.jsonl")
	var stdout, stderr bytes.Buffer
	code := runReplay(context.Background(), []string{
		"-url", listener.URL + "/webhook/github", "-secret-file", secretFile(t), "-duration", "2s", "-sent", sent,
		"-class", "name=jobs,event=workflow_job,dir=" + jobs + ",glob=workflow_job-*.json,rate=20",
		"-class", "name=runs,event=workflow_run,dir=" + runs + ",glob=workflow_run-*.json,rate=5",
	}, &stdout, &stderr, listener.Client())
	// A loaded runner can reach an arrival more than lateTolerance late, which the replay counts as
	// missed and exits 1 for: that is the replay's own rule, not this test's subject, so exit 1 is
	// taken where its only report is a schedule short of arrivals and no send failed.
	switch out := stdout.String(); {
	case code == 0:
	case code == 1 && strings.Contains(out, "incomplete:") && !strings.Contains(out, "failed ") && !strings.Contains(out, "sent nothing"):
	default:
		t.Fatalf("exit %d, want 0, or 1 for missed arrivals alone\nstdout:\n%s\nstderr:\n%s", code, out, stderr.String())
	}
	byEvent := map[string]int{}
	for _, p := range rec.taken() {
		byEvent[p.event]++
	}
	if n := byEvent["workflow_job"]; n < 36 || n > 44 {
		t.Errorf("the listener took %d workflow_job deliveries, want 40±4 (20 a second for 2 s): %v", n, byEvent)
	}
	if n := byEvent["workflow_run"]; n < 8 || n > 12 {
		t.Errorf("the listener took %d workflow_run deliveries, want 10±2 (5 a second for 2 s): %v", n, byEvent)
	}
	if len(byEvent) != 2 {
		t.Errorf("the listener took events %v, want workflow_job and workflow_run alone", byEvent)
	}
	byClass := map[string]int{}
	for _, line := range readSentFile(t, sent) {
		if want := map[string]string{"jobs": "workflow_job", "runs": "workflow_run"}[line.Class]; line.Event != want {
			t.Errorf("-sent line of class %q names event %q, want %q", line.Class, line.Event, want)
		}
		if line.Status != http.StatusOK || line.GUID == "" || line.File == "" || line.SHA256 == "" {
			t.Errorf("-sent line %+v: want status 200, a GUID, the body's file and its SHA-256", line)
		}
		byClass[line.Class]++
	}
	if byClass["jobs"] != byEvent["workflow_job"] || byClass["runs"] != byEvent["workflow_run"] {
		t.Errorf("-sent lines by class %v, want one per delivery the listener took (%v)", byClass, byEvent)
	}
}

// runSchedule runs schedule from now at 4 a second for 4 arrivals under ctx and returns its counts
// and the arrivals it issued, in order.
func runSchedule(ctx context.Context) (issued, missed int, arrivals []int) {
	var mu sync.Mutex
	issued, missed = schedule(ctx, time.Now(), 4, 4, func(n int) bool {
		mu.Lock()
		defer mu.Unlock()
		arrivals = append(arrivals, n)
		return true
	})
	return issued, missed, arrivals
}

// A schedule issues its last arrival: 4 a second for 4 arrivals issues all 4, the last due at the
// run's end, on that arrival's own timer.
func TestAScheduleIssuesItsLastArrival(t *testing.T) {
	issued, missed, arrivals := runSchedule(context.Background())
	if issued != 4 || missed != 0 || len(arrivals) != 4 || arrivals[3] != 3 {
		t.Errorf("issued %d, missed %d, arrivals %v; want 4, 0 and [0 1 2 3]", issued, missed, arrivals)
	}
}

// A signal stops a schedule early: stopped at 0.6 s, 4 a second has issued the 2 arrivals due by
// then, and the other 2 are missed.
func TestASignalStopsAScheduleEarly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	issued, missed, arrivals := runSchedule(ctx)
	if issued != 2 || missed != 2 || len(arrivals) != 2 {
		t.Errorf("issued %d, missed %d, arrivals %v; want 2, 2 and [0 1]", issued, missed, arrivals)
	}
}

// A class with redeliver-every k sends every k-th delivery a second time under the delivery id it
// was first sent with, once the listener has answered the first send, as GitHub redelivers; the
// other deliveries are sent once, each under an id of its own.
func TestARedeliveryReusesItsGUID(t *testing.T) {
	rec := &recorder{hold: 50 * time.Millisecond}
	listener := httptest.NewServer(rec)
	defer listener.Close()
	jobs := writeBodies(t, t.TempDir(), "workflow_job", "completed")
	sent := filepath.Join(t.TempDir(), "sent.jsonl")
	var stdout, stderr bytes.Buffer
	code := runReplay(context.Background(), []string{
		"-url", listener.URL + "/webhook/github", "-secret-file", secretFile(t), "-duration", "1500ms", "-sent", sent,
		"-class", "name=jobs,event=workflow_job,dir=" + jobs + ",glob=workflow_job-*.json,rate=8,redeliver-every=3",
	}, &stdout, &stderr, listener.Client())
	if code != 0 {
		t.Fatalf("exit %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	posts := rec.taken()
	var order []string
	byGUID := map[string][]post{}
	for _, p := range posts {
		if len(byGUID[p.guid]) == 0 {
			order = append(order, p.guid)
		}
		byGUID[p.guid] = append(byGUID[p.guid], p)
	}
	if len(order) != 12 {
		t.Fatalf("the listener took %d distinct delivery ids, want 12 (8 a second for 1.5 s)", len(order))
	}
	for i, guid := range order {
		got := byGUID[guid]
		want := 1
		if (i+1)%3 == 0 {
			want = 2
		}
		if len(got) != want {
			t.Errorf("delivery %d (%s) reached the listener %d times, want %d", i+1, guid, len(got), want)
			continue
		}
		if want == 2 && got[1].arrived.Before(got[0].answered) {
			t.Errorf("delivery %d (%s) was sent again at %s, before its first send's answer at %s", i+1, guid, got[1].arrived.Format(time.RFC3339Nano), got[0].answered.Format(time.RFC3339Nano))
		}
	}
	redeliveries := 0
	for _, line := range readSentFile(t, sent) {
		if line.Redelivery {
			redeliveries++
			if len(byGUID[line.GUID]) != 2 {
				t.Errorf("-sent marks %s a redelivery, but the listener took it %d times", line.GUID, len(byGUID[line.GUID]))
			}
		}
	}
	if redeliveries != 4 {
		t.Errorf("-sent marks %d sends as redeliveries, want 4", redeliveries)
	}
}

// A -class flag that names no event is a usage error: the replay sends nothing and exits 2, naming
// the missing field.
func TestAClassFlagThatNamesNoEventIsAUsageError(t *testing.T) {
	rec := &recorder{}
	listener := httptest.NewServer(rec)
	defer listener.Close()
	jobs := writeBodies(t, t.TempDir(), "workflow_job", "completed")
	var stdout, stderr bytes.Buffer
	code := runReplay(context.Background(), []string{
		"-url", listener.URL + "/webhook/github", "-secret-file", secretFile(t), "-duration", "1s",
		"-class", "name=jobs,dir=" + jobs + ",glob=workflow_job-*.json,rate=5",
	}, &stdout, &stderr, listener.Client())
	if code != 2 {
		t.Fatalf("exit %d, want 2 (a usage error)\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "names no event") {
		t.Errorf("stderr %q does not say the class names no event", stderr.String())
	}
	if n := len(rec.taken()); n != 0 {
		t.Errorf("the listener took %d deliveries, want none", n)
	}
}

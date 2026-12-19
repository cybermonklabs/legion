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
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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
	// A runner stopped past the window's end can leave a send of a class this short outside its
	// window, which the replay reports incomplete and exits 1 for: that is the replay's own rule, not
	// this test's subject, so exit 1 is taken where every incomplete line names a class short within
	// its window and no send failed. A send is never dropped, so each class sends its whole schedule.
	switch out := stdout.String(); {
	case code == 0:
	case code == 1 && onlyWindowShortfalls(out) && !strings.Contains(out, "failed "):
	default:
		t.Fatalf("exit %d, want 0, or 1 for a class short within its window alone\nstdout:\n%s\nstderr:\n%s", code, out, stderr.String())
	}
	byEvent := map[string]int{}
	for _, p := range rec.taken() {
		byEvent[p.event]++
	}
	if n := byEvent["workflow_job"]; n != 40 {
		t.Errorf("the listener took %d workflow_job deliveries, want 40 (20 a second for 2 s): %v", n, byEvent)
	}
	if n := byEvent["workflow_run"]; n != 10 {
		t.Errorf("the listener took %d workflow_run deliveries, want 10 (5 a second for 2 s): %v", n, byEvent)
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

// onlyWindowShortfalls says whether every incomplete line of the replay's output out names a class
// short within its window, and out holds one or more.
func onlyWindowShortfalls(out string) bool {
	seen := false
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "incomplete: ") {
			if !strings.Contains(line, " within its window") {
				return false
			}
			seen = true
		}
	}
	return seen
}

// runSchedule runs schedule from now at 4 a second for 1 s under ctx and returns what it did and
// the arrivals it issued, in order.
func runSchedule(ctx context.Context) (scheduleResult, []int) {
	var mu sync.Mutex
	var arrivals []int
	s := schedule(ctx, time.Now(), 4, time.Second, func(n int) bool {
		mu.Lock()
		defer mu.Unlock()
		arrivals = append(arrivals, n)
		return true
	})
	return s, arrivals
}

// A schedule issues its last arrival: 4 a second for 1 s issues all 4, the last due at the run's
// end, on that arrival's own timer.
func TestAScheduleIssuesItsLastArrival(t *testing.T) {
	s, arrivals := runSchedule(context.Background())
	if s.scheduled != 4 || s.issued != 4 || len(arrivals) != 4 || arrivals[3] != 3 {
		t.Errorf("scheduled %d, issued %d, arrivals %v; want 4, 4 and [0 1 2 3]", s.scheduled, s.issued, arrivals)
	}
}

// A signal stops a schedule early: stopped at 0.6 s, 4 a second has issued the 2 arrivals due by
// then, never the other 2, and the schedule is behind by them.
func TestASignalStopsAScheduleEarly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	s, arrivals := runSchedule(ctx)
	if s.issued != 2 || len(arrivals) != 2 || s.behind() != "issued 2 of 4 scheduled" {
		t.Errorf("issued %d, arrivals %v, behind %q; want 2, [0 1] and \"issued 2 of 4 scheduled\"", s.issued, arrivals, s.behind())
	}
}

// A schedule whose sender stops for 250 ms, as a shared build node stops a load generator, issues
// every arrival, the ones due while it was stopped late, in order, and reports how late: 20 a
// second for 1 s, the sender stopped for 250 ms inside its issue of arrival 4 (due at 0.25 s),
// issues all 20. Arrival 4 is issued at 0.50 s or later, 250 ms late or more; arrival 5, due at
// 0.30 s, and arrival 6, due at 0.35 s, go out after it, so three or more are later than 100 ms.
func TestAPausedScheduleIssuesEveryArrivalLate(t *testing.T) {
	var arrivals []int
	s := schedule(context.Background(), time.Now(), 20, time.Second, func(n int) bool {
		arrivals = append(arrivals, n)
		if n == 4 {
			time.Sleep(250 * time.Millisecond)
		}
		return true
	})
	if s.issued != 20 || len(arrivals) != 20 || arrivals[19] != 19 {
		t.Errorf("issued %d, arrivals %v; want 20 and [0 ... 19]", s.issued, arrivals)
	}
	if s.late < 3 || s.maxLate < 250*time.Millisecond {
		t.Errorf("%d arrivals later than 100 ms, the largest lateness %s; want 3 or more and 250ms or more", s.late, s.maxLate)
	}
}

// A schedule stops at its window's end and the grace: a send not issued by then has failed the
// phase already, so a sender held back without end (a listener that never answers, every slot
// taken) ends there rather than stretching the phase. 20 a second for 1 s, each issue held 2 s,
// returns within the window (1.1 s), the 10 s grace and one more issue, with the sends it never
// issued named.
func TestAScheduleStopsAtItsWindowAndGrace(t *testing.T) {
	start := time.Now()
	s := schedule(context.Background(), start, 20, time.Second, func(int) bool {
		time.Sleep(2 * time.Second)
		return true
	})
	took := time.Since(start)
	if bound := time.Second + lateAfter + issueGrace + 2*time.Second; took > bound+time.Second {
		t.Errorf("the schedule returned after %s, want within %s and 1 s", took, bound)
	}
	if want := fmt.Sprintf("issued %d of 20 scheduled before its window of 1.1s and the 10s grace ended", s.issued); s.issued >= 20 || s.behind() != want {
		t.Errorf("issued %d, behind %q; want fewer than 20 and %q", s.issued, s.behind(), want)
	}
}

// replay's report judges each class against its window, the run's duration and 100 ms: a class
// passes when it issued its whole schedule, 99% of it within the window and its last send within
// 10 s after it, and its row reports how many sends were later than 100 ms and the largest
// lateness, whether or not it passes.
func TestReplayReportJudgesEachClassAgainstItsWindow(t *testing.T) {
	const second = time.Second
	for _, c := range []struct {
		name       string
		rate       float64
		s          scheduleResult
		row        string
		incomplete string
	}{
		{
			name: "99 of 100 within the window", rate: 1,
			s:   scheduleResult{duration: 100 * second, scheduled: 100, issued: 100, inWindow: 99, late: 3, maxLate: 2500 * time.Millisecond, last: 101 * second},
			row: "jobs\t1.00\t100\t100\t99\t3\t2500\t0.99",
		},
		{
			name: "95 of 100 within the window", rate: 1,
			s:          scheduleResult{duration: 100 * second, scheduled: 100, issued: 100, inWindow: 95, late: 5, maxLate: 5 * second, last: 105 * second},
			row:        "jobs\t1.00\t100\t100\t95\t5\t5000\t0.95",
			incomplete: "incomplete: jobs issued 95 of 100 scheduled within its window of 1m40.1s, below 99%",
		},
		{
			name: "98 of 100 within the window", rate: 1,
			s:          scheduleResult{duration: 100 * second, scheduled: 100, issued: 100, inWindow: 98, late: 2, maxLate: 3 * second, last: 102 * second},
			row:        "jobs\t1.00\t100\t100\t98\t2\t3000\t0.98",
			incomplete: "incomplete: jobs issued 98 of 100 scheduled within its window of 1m40.1s, below 99%",
		},
		{
			name: "the last send at the grace's end", rate: 1,
			s:   scheduleResult{duration: 100 * second, scheduled: 100, issued: 100, inWindow: 99, late: 1, maxLate: 10 * second, last: 110100 * time.Millisecond},
			row: "jobs\t1.00\t100\t100\t99\t1\t10000\t0.99",
		},
		{
			name: "the last send past the grace", rate: 1,
			s:          scheduleResult{duration: 100 * second, scheduled: 100, issued: 100, inWindow: 99, late: 1, maxLate: 10200 * time.Millisecond, last: 110200 * time.Millisecond},
			row:        "jobs\t1.00\t100\t100\t99\t1\t10200\t0.99",
			incomplete: "incomplete: jobs issued its last send 10.1s after its window of 1m40.1s, past the 10s grace",
		},
		{
			name: "a schedule stopped short", rate: 1,
			s:          scheduleResult{duration: 100 * second, scheduled: 100, issued: 99, inWindow: 99, last: 99 * second},
			row:        "jobs\t1.00\t100\t99\t99\t0\t0\t0.99",
			incomplete: "incomplete: jobs issued 99 of 100 scheduled",
		},
		{
			name: "a schedule stopped at its window and grace", rate: 1,
			s:          scheduleResult{duration: 100 * second, scheduled: 100, issued: 97, inWindow: 90, late: 40, maxLate: 10 * second, last: 110 * second, cut: true},
			row:        "jobs\t1.00\t100\t97\t90\t40\t10000\t0.90",
			incomplete: "incomplete: jobs issued 97 of 100 scheduled before its window of 1m40.1s and the 10s grace ended",
		},
		{
			name: "a run too short for its rate", rate: 1.5,
			s:          scheduleResult{duration: second, scheduled: 1, issued: 1, inWindow: 1, last: 667 * time.Millisecond},
			row:        "jobs\t1.50\t1\t1\t1\t0\t0\t1.00",
			incomplete: "incomplete: jobs schedules 1.00/s, below 1.50/s less 1%: the run is too short for its rate",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			code := replayReport(&out, nil, []classCount{{name: "jobs", rate: c.rate, scheduleResult: c.s}})
			var row, incomplete string
			for line := range strings.Lines(out.String()) {
				line = strings.TrimSuffix(line, "\n")
				switch {
				case strings.HasPrefix(line, "jobs\t"):
					row = line
				case strings.HasPrefix(line, "incomplete: "):
					incomplete = line
				}
			}
			wantCode := 0
			if c.incomplete != "" {
				wantCode = 1
			}
			if code != wantCode || row != c.row || incomplete != c.incomplete {
				t.Errorf("exit %d, row %q, incomplete %q; want %d, %q and %q\n%s", code, row, incomplete, wantCode, c.row, c.incomplete, out.String())
			}
		})
	}
}

// pauseProcess stops this test's whole process for d, after delay, as a shared build node's
// scheduler stops a load generator: a child shell, in a process group of its own so a Ctrl-C at the
// terminal does not reach it, sends it SIGSTOP and, d later, SIGCONT; a shell stopped by a signal
// between the two still sends SIGCONT on its way out.
func pauseProcess(t *testing.T, after, d time.Duration) {
	t.Helper()
	pid := os.Getpid()
	cmd := exec.Command("sh", "-c", fmt.Sprintf("trap 'kill -CONT %d' EXIT; trap 'exit 1' INT TERM HUP; sleep %.3f; kill -STOP %d; sleep %.3f", pid, after.Seconds(), pid, d.Seconds()))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
}

// storingListener is a listener that publishes each correctly signed delivery's CI-lane envelope,
// the one contracts.GithubCIEnvelope gives, on the lane under its delivery id, as the listener
// does, and answers 200; the lose-th delivery (from 1) it answers 200 and does not store, a lost
// delivery. It answers 500 to a delivery it could not store.
type storingListener struct {
	lane  *testLane
	lose  int
	mu    sync.Mutex
	count int
	taken map[string]int
}

func (s *storingListener) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	if req.Header.Get("X-Hub-Signature-256") != verify.GithubSignature(testSecret, body) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	guid := req.Header.Get("X-GitHub-Delivery")
	s.mu.Lock()
	s.count++
	lost := s.count == s.lose
	s.taken[guid]++
	s.mu.Unlock()
	if !lost {
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		env := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: req.Header.Get("X-GitHub-Event"), Delivery: guid, Body: parsed}, body)
		data, err := json.Marshal(env)
		if err == nil {
			_, err = s.lane.js.Publish(testnats.Context(s.lane.t), env.Topic, data, jetstream.WithMsgID(guid))
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

// runPausedPhase replays workflow_job at 20 a second for 3 s to a storingListener that loses its
// lose-th delivery (none for 0), the test's process stopped for 250 ms a second in, and returns
// the replay's exit and output, the lane and the listener. It fails t unless the replay's row for
// the class shows the pause: a send later than 100 ms and a largest lateness of 150 ms or more.
func runPausedPhase(t *testing.T, lose int) (int, string, *testLane, *storingListener) {
	t.Helper()
	lane := newTestLane(t)
	lane.body(contracts.GithubWorkflowJob, 1)
	lane.body(contracts.GithubWorkflowJob, 2)
	store := &storingListener{lane: lane, lose: lose, taken: map[string]int{}}
	listener := httptest.NewServer(store)
	t.Cleanup(listener.Close)
	pauseProcess(t, time.Second, 250*time.Millisecond)
	var stdout, stderr bytes.Buffer
	code := runReplay(context.Background(), []string{
		"-url", listener.URL + "/webhook/github", "-secret-file", secretFile(t), "-duration", "3s", "-sent", lane.sent,
		"-class", "name=jobs,event=workflow_job,dir=" + lane.bodies + ",glob=workflow_job-*.json,rate=20",
	}, &stdout, &stderr, listener.Client())
	out := stdout.String() + stderr.String()
	var late, maxLateMS int
	for line := range strings.Lines(stdout.String()) {
		if f := strings.Split(strings.TrimSuffix(line, "\n"), "\t"); len(f) == 8 && f[0] == "jobs" {
			late, _ = strconv.Atoi(f[5])
			maxLateMS, _ = strconv.Atoi(f[6])
		}
	}
	if late < 1 || maxLateMS < 150 {
		t.Fatalf("the replay's row shows %d sends later than 100 ms and a largest lateness of %d ms, want 1 or more and 150 ms or more: the pause did not land\n%s", late, maxLateMS, out)
	}
	return code, out, lane, store
}

// A phase whose sender is stopped for 250 ms, as a shared build node stops it, passes: the sends
// due while it was stopped go out late, each of the 60 scheduled (20 a second for 3 s) reaches
// the listener once, and each is stored once.
func TestAPausedPhaseCatchesUpAndPasses(t *testing.T) {
	code, out, lane, store := runPausedPhase(t, 0)
	if code != 0 {
		t.Errorf("exit %d, want 0 for a phase that sent its whole schedule late\n%s", code, out)
	}
	if len(store.taken) != 60 {
		t.Errorf("the listener took %d distinct deliveries, want 60 (20 a second for 3 s)\n%s", len(store.taken), out)
	}
	for guid, n := range store.taken {
		if n != 1 {
			t.Errorf("the listener took %s %d times, want once", guid, n)
		}
	}
	report, lines := lane.verify(contracts.GithubWorkflowJob)
	if k := kind(t, report, contracts.GithubWorkflowJob); k.Verdict != "PASS" || k.StoredOnce != 60 {
		t.Errorf("workflow_job's verdict %q, stored once %d; want PASS and 60\n%s", k.Verdict, k.StoredOnce, lines)
	}
}

// A paused phase that loses a delivery still fails: the sender sent its whole schedule, but one
// delivery answered 200 is not on the lane, so its kind fails.
func TestALostDeliveryFailsAPausedPhase(t *testing.T) {
	code, out, lane, _ := runPausedPhase(t, 7)
	if code != 0 {
		t.Errorf("exit %d, want 0: every send was made and answered 200\n%s", code, out)
	}
	report, lines := lane.verify(contracts.GithubWorkflowJob)
	if k := kind(t, report, contracts.GithubWorkflowJob); k.Verdict != "FAIL" || k.NotStored != 1 {
		t.Errorf("workflow_job's verdict %q, not stored %d; want FAIL and 1\n%s", k.Verdict, k.NotStored, lines)
	}
}

// A sender that cannot keep up fails its phase though it drops nothing: with one send slot and a
// listener that holds each answer 1/95 s, a class at 100 a second for 3 s issues at most 95 a
// second, so 294 or fewer of its 300 sends by the window's end at 3.1 s, below 297 (99%). Every
// one of its 300 sends reaches the listener, the ones it fell behind on late, and the replay exits
// 1, naming the sends it issued within the phase's window.
func TestASenderHeldTo95PercentFailsItsPhase(t *testing.T) {
	rec := &recorder{hold: time.Second / 95}
	listener := httptest.NewServer(rec)
	defer listener.Close()
	jobs := writeBodies(t, t.TempDir(), "workflow_job", "completed")
	var stdout, stderr bytes.Buffer
	code := runReplay(context.Background(), []string{
		"-url", listener.URL + "/webhook/github", "-secret-file", secretFile(t), "-duration", "3s", "-concurrency", "1",
		"-class", "name=jobs,event=workflow_job,dir=" + jobs + ",glob=workflow_job-*.json,rate=100",
	}, &stdout, &stderr, listener.Client())
	if code != 1 || !strings.Contains(stdout.String(), "incomplete: jobs issued ") || !strings.Contains(stdout.String(), " within its window") {
		t.Errorf("exit %d, want 1 and an incomplete line for jobs naming its sends within its window\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
	if n := len(rec.taken()); n != 300 {
		t.Errorf("the listener took %d deliveries, want all 300 (100 a second for 3 s)\nstdout:\n%s", n, stdout.String())
	}
}

// A listener that holds every answer ends the replay at the window and the grace, not when the
// schedule would have drained: with one send slot and each answer held 5 s, a class at 20 a second
// for 1 s issues its sends at 0.05 s, 5.05 s and 10.05 s, and its fourth waits for the slot until
// the window (1.1 s) and the 10 s grace end, at 11.1 s; it is never sent. The replay waits for the
// third answer, at 15.05 s, and exits 1 naming the sends it never issued. Without the end, the
// fourth would go out at 15.05 s and the replay would wait for its answer to 20.05 s.
func TestAStuckListenerEndsThePhaseAtItsGrace(t *testing.T) {
	rec := &recorder{hold: 5 * time.Second}
	listener := httptest.NewServer(rec)
	defer listener.Close()
	jobs := writeBodies(t, t.TempDir(), "workflow_job", "completed")
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := runReplay(context.Background(), []string{
		"-url", listener.URL + "/webhook/github", "-secret-file", secretFile(t), "-duration", "1s", "-concurrency", "1",
		"-class", "name=jobs,event=workflow_job,dir=" + jobs + ",glob=workflow_job-*.json,rate=20",
	}, &stdout, &stderr, listener.Client())
	took := time.Since(start)
	if want := "incomplete: jobs issued 3 of 20 scheduled before its window of 1.1s and the 10s grace ended"; code != 1 || !strings.Contains(stdout.String(), want) {
		t.Errorf("exit %d, want 1 and %q\nstdout:\n%s\nstderr:\n%s", code, want, stdout.String(), stderr.String())
	}
	if n := len(rec.taken()); n != 3 || took > 17*time.Second {
		t.Errorf("the listener took %d deliveries and the replay returned after %s, want 3 and within 17 s", n, took)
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

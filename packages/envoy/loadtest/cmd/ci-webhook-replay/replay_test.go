package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/google/uuid"
)

// received is one request the fake listener took.
type received struct {
	guid, event, sum string
	at               time.Time
	signed           bool
}

// fakeListener answers 202 to a request signed with secret over the bytes it carries and 401 to
// any other, and keeps each request it took.
type fakeListener struct {
	secret string
	mu     sync.Mutex
	got    []received
}

func (l *fakeListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	mac := hmac.New(sha256.New, []byte(l.secret))
	mac.Write(body)
	signed := err == nil && hmac.Equal([]byte(r.Header.Get("X-Hub-Signature-256")), []byte("sha256="+hex.EncodeToString(mac.Sum(nil))))
	sum := sha256.Sum256(body)
	l.mu.Lock()
	l.got = append(l.got, received{guid: r.Header.Get("X-GitHub-Delivery"), event: r.Header.Get("X-GitHub-Event"), sum: hex.EncodeToString(sum[:]), at: time.Now(), signed: signed})
	l.mu.Unlock()
	if !signed {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readSent(t *testing.T, path string) []sentLine {
	t.Helper()
	var lines []sentLine
	if err := readJSONL(path, func(b []byte) error {
		var line sentLine
		if err := json.Unmarshal(b, &line); err != nil {
			return err
		}
		lines = append(lines, line)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return lines
}

// Sixty seconds at 10 a second: 600 deliveries in the rates file's shares (workflow_job 4,
// check_run 3, workflow_run 2, check_suite 1 a second), each kind at its rate in every 10-second
// window rather than in a burst, each under a GUID of its own, each signed with the secret over
// the bytes sent, and each in sent.jsonl with the answer it got. A replay that reuses a GUID, signs
// other bytes or with another secret, sends a burst, or misses its rates fails here.
func TestTheReplaySendsEachKindAtItsRateAndSignsEachDelivery(t *testing.T) {
	dir := t.TempDir()
	const secret = "replay-test-secret"
	writeFile(t, filepath.Join(dir, "secret"), secret+"\n")
	rates := map[string]int{"workflow_job": 4, "check_run": 3, "workflow_run": 2, "check_suite": 1}
	var classes []string
	for kind, rate := range rates {
		writeFile(t, filepath.Join(dir, "bodies", kind+"-completed.json"), fmt.Sprintf("{\n  \"action\": \"completed\",\n  %q: {\"id\": 7}\n}\n", kind))
		classes = append(classes, fmt.Sprintf(`{"name": %q, "event": %q, "dir": %q, "glob": %q, "rate": %d}`, kind, kind, filepath.Join(dir, "bodies"), kind+"-*.json", rate))
	}
	writeFile(t, filepath.Join(dir, "rates.json"), `{"concurrency": 32, "phases": [{"name": "test", "duration": "60s", "classes": [`+strings.Join(classes, ",")+`]}]}`)
	listener := &fakeListener{secret: secret}
	server := httptest.NewServer(listener)
	defer server.Close()
	sentPath := filepath.Join(dir, "sent.jsonl")
	began := time.Now()
	err := replay(context.Background(), []string{"-url", server.URL, "-secret-file", filepath.Join(dir, "secret"),
		"-rates", filepath.Join(dir, "rates.json"), "-phase", "test", "-sent", sentPath})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if took := time.Since(began); took < 59*time.Second || took > 65*time.Second {
		t.Errorf("the replay took %s, want about 60 s", took)
	}
	listener.mu.Lock()
	defer listener.mu.Unlock()
	if len(listener.got) != 600 {
		t.Fatalf("the listener took %d requests, want 600", len(listener.got))
	}
	byGUID := map[string]received{}
	windows := map[string]*[6]int{}
	for kind := range rates {
		windows[kind] = &[6]int{}
	}
	// The windows start at the replay's first send, not at the call: the call also reads the rates
	// and the bodies, and a loaded machine delays that by up to a second, which the duration check
	// above bounds. The windows judge the pacing from there.
	first := listener.got[0].at
	for _, r := range listener.got {
		if r.at.Before(first) {
			first = r.at
		}
	}
	for _, r := range listener.got {
		if !r.signed {
			t.Errorf("delivery %s (%s) is not signed with the secret over its bytes", r.guid, r.event)
		}
		if _, err := uuid.Parse(r.guid); err != nil {
			t.Errorf("delivery id %q is not a GUID", r.guid)
		}
		if _, seen := byGUID[r.guid]; seen {
			t.Errorf("delivery id %s was sent twice", r.guid)
		}
		byGUID[r.guid] = r
		window, ok := windows[r.event]
		if !ok {
			t.Fatalf("a request of event %q, which no class sends", r.event)
		}
		if i := int(r.at.Sub(first) / (10 * time.Second)); i < 6 {
			window[i]++
		}
	}
	for kind, rate := range rates {
		for i, n := range windows[kind] {
			if n < 10*rate-1 || n > 10*rate+1 {
				t.Errorf("%s: %d requests in seconds %d-%d, want %d", kind, n, 10*i, 10*(i+1), 10*rate)
			}
		}
	}
	lines := readSent(t, sentPath)
	if len(lines) != 600 {
		t.Fatalf("sent.jsonl holds %d lines, want 600", len(lines))
	}
	for _, line := range lines {
		r, ok := byGUID[line.GUID]
		switch {
		case !ok:
			t.Errorf("sent line %+v names a delivery the listener never took", line)
		case line.Event != r.event || line.SHA256 != r.sum || line.Class != line.Event:
			t.Errorf("sent line %+v does not match the request (event %s, body sha256 %s)", line, r.event, r.sum)
		case line.Status != http.StatusAccepted || line.Time.IsZero() || line.Due.IsZero() || line.BadSignature:
			t.Errorf("sent line %+v: want status 202, a due time, a send time and no bad signature", line)
		}
	}
}

// A stall of the replay process holds up the sends that come due during it; once the process runs
// again it sends each of them, late, so the phase still sends every delivery its rates name, and
// the report gives each class's late sends and its largest lateness. A stall shorter than
// maxLateness passes; a longer one fails the replay as unable to hold its rates, with every send
// still made. One W2-E2 Job (legion-rt-4tg5r) missed one send in each of three classes at once,
// with no request slower than 5.5 ms: one stall of the loaded node above 100 ms. Mutant: a send
// more than lateTolerance late dropped as missed (the short stall's run fails).
func TestAStalledReplaySendsWhatItHeldUpAndRecordsHowLate(t *testing.T) {
	const secret = "stall-test-secret"
	listener := &fakeListener{secret: secret}
	server := httptest.NewServer(listener)
	defer server.Close()
	run := func(t *testing.T, stall time.Duration) (*classCount, string, error) {
		var sent bytes.Buffer
		out := bufio.NewWriter(&sent)
		r := &replayer{url: server.URL, secret: secret, client: server.Client(), heads: &heads{},
			slots: make(chan struct{}, 8), out: out, counts: map[string]*classCount{}}
		r.enc = json.NewEncoder(out)
		s := stream{name: "check_run", rate: 20, pick: func(n int) delivery {
			if n == 3 {
				time.Sleep(stall) // the process stalls while send 3 comes due
			}
			return delivery{Event: "check_run", Action: "completed", Body: []byte(`{"action": "completed", "check_run": {"id": 7}}`)}
		}}
		r.counts[s.name] = &classCount{name: s.name, rate: s.rate, scheduled: 10}
		r.schedule(context.Background(), time.Now(), s)
		r.inflight.Wait()
		var printed strings.Builder
		err := r.report(&printed, []stream{s})
		return r.counts[s.name], printed.String(), err
	}
	t.Run("a stall of 300 ms", func(t *testing.T) {
		c, printed, err := run(t, 300*time.Millisecond)
		if err != nil || c.issued != 10 || c.missed != 0 {
			t.Fatalf("issued %d, missed %d, error %v; want all 10 sent and no error:\n%s", c.issued, c.missed, err, printed)
		}
		if c.late == 0 || c.maxLate < 250*time.Millisecond || c.maxLate > maxLateness {
			t.Errorf("late %d, largest lateness %s; want the held-up sends counted late, the largest about 300 ms:\n%s", c.late, c.maxLate, printed)
		}
	})
	t.Run("a stall longer than maxLateness", func(t *testing.T) {
		c, printed, err := run(t, maxLateness+300*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "could not hold its rates") {
			t.Fatalf("error %v; want the replay to fail as unable to hold its rates:\n%s", err, printed)
		}
		if c.issued != 10 || c.missed != 0 {
			t.Errorf("issued %d, missed %d; want every held-up send still made", c.issued, c.missed)
		}
	})
}

// -bad-signature-at signs exactly one request wrongly, which the listener refuses with 401, and
// marks that request's sent line; every other request is signed correctly, and the replay fails.
func TestTheSignatureControlBreaksOneRequestAlone(t *testing.T) {
	dir := t.TempDir()
	const secret = "control-test-secret"
	writeFile(t, filepath.Join(dir, "secret"), secret)
	writeFile(t, filepath.Join(dir, "check_run-completed.json"), `{"action": "completed", "check_run": {"id": 7}}`)
	writeFile(t, filepath.Join(dir, "rates.json"), fmt.Sprintf(`{"phases": [{"name": "control", "duration": "2s", "classes": [
		{"name": "check_run", "event": "check_run", "dir": %q, "glob": "check_run-*.json", "rate": 5}]}]}`, dir))
	listener := &fakeListener{secret: secret}
	server := httptest.NewServer(listener)
	defer server.Close()
	sentPath := filepath.Join(dir, "sent.jsonl")
	err := replay(context.Background(), []string{"-url", server.URL, "-secret-file", filepath.Join(dir, "secret"),
		"-rates", filepath.Join(dir, "rates.json"), "-phase", "control", "-sent", sentPath, "-bad-signature-at", "3"})
	if err == nil {
		t.Error("the replay with one refused request succeeded")
	}
	listener.mu.Lock()
	unsigned := 0
	for _, r := range listener.got {
		if !r.signed {
			unsigned++
		}
	}
	listener.mu.Unlock()
	if unsigned != 1 {
		t.Errorf("the listener took %d wrongly signed requests, want 1", unsigned)
	}
	lines := readSent(t, sentPath)
	refused, marked := 0, 0
	for _, line := range lines {
		if line.Status == http.StatusUnauthorized {
			refused++
		}
		if line.BadSignature {
			marked++
			if line.Status != http.StatusUnauthorized {
				t.Errorf("the marked request was answered %d, want 401", line.Status)
			}
		}
	}
	if len(lines) != 10 || refused != 1 || marked != 1 {
		t.Errorf("sent.jsonl holds %d lines, %d answered 401 and %d marked; want 10, 1 and 1", len(lines), refused, marked)
	}
}

// A corpus directory is read in its index's order, GitHub's deliveries alone, its large bodies
// left out, each body's bytes as written; a JSONL named directly is read the same way, its paths
// relative to its own directory. A body that is neither a path nor a JSON object is refused.
func TestACorpusIsReadInItsOrderWithItsBodiesAsWritten(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "bodies", "1.json"), `{"action": "opened",  "n": 1}`)
	writeFile(t, filepath.Join(dir, "deliveries.jsonl"), strings.Join([]string{
		`{"route": "github", "event": "pull_request", "action": "opened", "body": "bodies/1.json", "headers": {"X-GitHub-Hook-ID": "1"}}`,
		`{"route": "slack", "event": "message", "action": "none", "body": "bodies/1.json"}`,
		`{"route": "github", "event": "check_run", "action": "completed", "large": true, "body": "bodies/1.json"}`,
		`{"event": "push", "action": "none", "body": {"ref": "refs/heads/main"}}`,
	}, "\n")+"\n")
	for _, path := range []string{dir, filepath.Join(dir, "deliveries.jsonl")} {
		got, err := readCorpus(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if len(got) != 2 || got[0].Event != "pull_request" || string(got[0].Body) != `{"action": "opened",  "n": 1}` || got[0].Headers["X-GitHub-Hook-ID"] != "1" ||
			got[1].Event != "push" || string(got[1].Body) != `{"ref": "refs/heads/main"}` {
			t.Errorf("read %s: %+v", path, got)
		}
	}
	writeFile(t, filepath.Join(dir, "bad.jsonl"), `{"event": "push", "body": 7}`+"\n")
	if _, err := readCorpus(filepath.Join(dir, "bad.jsonl")); err == nil {
		t.Error("a body that is a number was read")
	}
}

// Weights send each action its share of the picks, evenly spread: completed 3 and created 1 give
// completed, completed, created, completed, over and over, and a body whose action has no weight is
// never sent. A weighted action with no body is refused.
func TestWeightsSpreadEachActionsShareEvenly(t *testing.T) {
	bodies := []delivery{{Action: "completed", Body: []byte("c1")}, {Action: "created", Body: []byte("r1")}, {Action: "rerequested", Body: []byte("q1")}, {Action: "completed", Body: []byte("c2")}}
	pick, err := newPicker("check_run", bodies, map[string]int{"completed": 3, "created": 1})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for n := range 8 {
		got = append(got, string(pick(n).Body))
	}
	if want := "c1 c2 r1 c1 c2 c1 r1 c2"; strings.Join(got, " ") != want {
		t.Errorf("picks %v, want %s", got, want)
	}
	if _, err := newPicker("check_run", bodies, map[string]int{"completed": 1, "queued": 1}); err == nil {
		t.Error("a weight on an action no body names was taken")
	}
}

// With heads_every 4, the n-th check run takes id 90,000,000,000 + n/2 (a created and its
// completed share one), every check run and suite takes the head and suite id of its group of 4
// check runs, each pull request it names that head, and every other number keeps its digits.
func TestVaryGivesCheckRunsPairsAndHeads(t *testing.T) {
	h := &heads{every: 4}
	run := delivery{Event: "check_run", Body: []byte(`{"action":"created","check_run":{"id":1,"head_sha":"old","app":{"id":12345678901234567},
		"check_suite":{"id":2,"head_sha":"old"},"pull_requests":[{"head":{"sha":"old"}}]}}`)}
	var shas []string
	for n, want := range []struct{ id, suite string }{
		{"90000000000", "80000000000"}, {"90000000000", "80000000000"}, {"90000000001", "80000000000"},
		{"90000000001", "80000000000"}, {"90000000002", "80000000001"}, {"90000000002", "80000000001"},
	} {
		d, err := h.vary(run)
		if err != nil {
			t.Fatal(err)
		}
		head := jsonField(t, d.Body, "check_run", "head_sha")
		got := []string{
			jsonField(t, d.Body, "check_run", "id"), jsonField(t, d.Body, "check_run", "check_suite", "id"),
			jsonField(t, d.Body, "check_run", "app", "id"), jsonField(t, d.Body, "check_run", "check_suite", "head_sha"),
			jsonField(t, d.Body, "check_run", "pull_requests", 0, "head", "sha"),
		}
		wanted := []string{want.id, want.suite, "12345678901234567", head, head}
		if head == "old" || strings.Join(got, " ") != strings.Join(wanted, " ") {
			t.Errorf("check run %d varied to %v on head %s, want %v on a new head", n, got, head, wanted)
		}
		shas = append(shas, head)
	}
	if shas[0] != shas[3] || shas[3] == shas[4] || shas[4] != shas[5] {
		t.Errorf("heads %v: want one head for the first four check runs and another for the next", shas)
	}
	suite, err := h.vary(delivery{Event: "check_suite", Body: []byte(`{"action":"completed","check_suite":{"id":2,"head_sha":"old"}}`)})
	if err != nil {
		t.Fatal(err)
	}
	id, head := jsonField(t, suite.Body, "check_suite", "id"), jsonField(t, suite.Body, "check_suite", "head_sha")
	if id != "80000000001" || head != shas[4] {
		t.Errorf("the suite varied to id %s on head %s, want id 80000000001 on head %s", id, head, shas[4])
	}
	job := delivery{Event: "workflow_job", Body: []byte(`{"workflow_job":{"id":1}}`)}
	if d, err := h.vary(job); err != nil || string(d.Body) != string(job.Body) {
		t.Errorf("a workflow_job body varied to %s, %v; want it as it was", d.Body, err)
	}
}

// Each phase of a rates file that puts jobs on the heads sends heads, check runs, suites and jobs
// of its own: a later phase's process starts its counts at 0, and without its own space it would
// send the earlier phase's, whose job attempts the listener already holds. A rates file without
// jobs_on_heads sends every phase in the first phase's space, as it did before.
func TestEachPhaseWithJobsSendsIdentitiesOfItsOwn(t *testing.T) {
	rates := ratesFile{JobsOnHeads: true, Phases: []phase{{Name: "1x"}, {Name: "10x"}}}
	if a, b := phaseSpace(rates, rates.Phases[0]), phaseSpace(rates, rates.Phases[1]); a != 0 || b != 1 {
		t.Fatalf("the phases' spaces are %d and %d, want 0 and 1", a, b)
	}
	rates.JobsOnHeads = false
	if got := phaseSpace(rates, rates.Phases[1]); got != 0 {
		t.Fatalf("without jobs_on_heads the second phase's space is %d, want 0", got)
	}
	identities := func(space int64) []string {
		h := &heads{every: 2, jobs: true, space: space}
		run, err := h.vary(delivery{Event: "check_run", Body: []byte(`{"action":"created","check_run":{"id":1,"head_sha":"old","check_suite":{"id":1}}}`)})
		if err != nil {
			t.Fatal(err)
		}
		job, err := h.vary(delivery{Event: "workflow_job", Action: "completed", Body: []byte(`{"action":"completed","workflow_job":{"id":1,"head_sha":"old"}}`)})
		if err != nil {
			t.Fatal(err)
		}
		return []string{jsonField(t, run.Body, "check_run", "id"), jsonField(t, run.Body, "check_run", "head_sha"),
			jsonField(t, job.Body, "workflow_job", "id"), jsonField(t, job.Body, "workflow_job", "head_sha")}
	}
	first, second := identities(0), identities(1)
	for i, what := range []string{"check run id", "check run head", "job id", "job head"} {
		if first[i] == second[i] {
			t.Errorf("the two phases sent the same %s, %s", what, first[i])
		}
	}
}

// With jobs_on_heads, a workflow_job body takes the head of the last check run sent, the id of its
// job, 95,000,000,000 + the jobs completed before it, and the attempt 2: a queued or in-progress
// body takes the id of the job its next completed body ends, and a completed body ends that job. At
// a head's boundary, every check run sent so far a multiple of heads_every, the job stays on the
// head of those runs, not the next one, which no run has named yet. Its run id keeps its digits.
// Without jobs_on_heads it is sent as it was (TestVaryGivesCheckRunsPairsAndHeads).
func TestVaryPutsWorkflowJobsOnTheCurrentHead(t *testing.T) {
	h := &heads{every: 2, jobs: true}
	run := delivery{Event: "check_run", Body: []byte(`{"action":"created","check_run":{"id":1,"head_sha":"old"}}`)}
	job := func(action string) delivery {
		return delivery{Event: "workflow_job", Action: action,
			Body: []byte(`{"action":"` + action + `","workflow_job":{"id":1,"run_id":12345678901234567,"run_attempt":1,"head_sha":"old"}}`)}
	}
	var heads []string
	send := func(runs int) {
		for range runs {
			d, err := h.vary(run)
			if err != nil {
				t.Fatal(err)
			}
			heads = append(heads, jsonField(t, d.Body, "check_run", "head_sha"))
		}
	}
	send(3)
	for n, want := range []struct{ action, id string }{
		{"queued", "95000000000"}, {"in_progress", "95000000000"}, {"completed", "95000000000"},
		{"queued", "95000000001"}, {"completed", "95000000001"}, {"completed", "95000000002"},
	} {
		d, err := h.vary(job(want.action))
		if err != nil {
			t.Fatal(err)
		}
		got := []string{jsonField(t, d.Body, "workflow_job", "id"), jsonField(t, d.Body, "workflow_job", "head_sha"),
			jsonField(t, d.Body, "workflow_job", "run_id"), jsonField(t, d.Body, "workflow_job", "run_attempt")}
		wanted := []string{want.id, heads[2], "12345678901234567", "2"}
		if strings.Join(got, " ") != strings.Join(wanted, " ") {
			t.Errorf("workflow_job %d (%s) varied to %v, want %v", n, want.action, got, wanted)
		}
	}
	send(1)
	d, err := h.vary(job("queued"))
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonField(t, d.Body, "workflow_job", "head_sha"); got != heads[3] {
		t.Errorf("at a head's boundary the job went to head %s, want %s, the head of the 4 runs sent", got, heads[3])
	}
}

// jsonField is the value at path in the JSON body b, numbers as written, printed; a path step is a
// member name or an array index.
func jsonField(t *testing.T, b []byte, path ...any) string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	for _, step := range path {
		switch step := step.(type) {
		case string:
			object, _ := v.(map[string]any)
			v = object[step]
		case int:
			array, _ := v.([]any)
			if step >= len(array) {
				return "<missing>"
			}
			v = array[step]
		}
	}
	return fmt.Sprint(v)
}

// Every class of every phase of each rates file beside load.sh reads its recorded bodies, from the
// directory a run starts in (packages/envoy), and has a body for each action it weights, so a
// run's phases can start; and each file sets a head every few check runs. The KV-write run's file
// also puts the jobs on those heads, with a 1x and a 10x phase of 30 minutes each.
func TestEveryClassOfTheIntakeRatesFileReadsItsBodies(t *testing.T) {
	envoy := filepath.Join("..", "..", "..")
	for _, name := range []string{"rates-e1-intake.json", "rates-w2el-kv-writes.json"} {
		rates, err := os.ReadFile(filepath.Join(envoy, "loadtest", "cievents", name))
		if err != nil {
			t.Fatal(err)
		}
		var file ratesFile
		if err := json.Unmarshal(rates, &file); err != nil {
			t.Fatal(err)
		}
		if file.HeadsEvery <= 0 || len(file.Phases) == 0 {
			t.Fatalf("%s: heads_every %d and %d phases: want a head every few check runs and phases", name, file.HeadsEvery, len(file.Phases))
		}
		if name == "rates-w2el-kv-writes.json" {
			var phases []string
			for _, p := range file.Phases {
				phases = append(phases, p.Name+" "+p.Duration)
			}
			if !file.JobsOnHeads || strings.Join(phases, ", ") != "1x 30m, 10x 30m" {
				t.Errorf("%s: jobs_on_heads %t and phases %v, want the jobs on the heads and 1x 30m, 10x 30m", name, file.JobsOnHeads, phases)
			}
		}
		for _, p := range file.Phases {
			for _, c := range p.Classes {
				c.Dir = filepath.Join(envoy, c.Dir)
				bodies, err := readClass(c)
				if err != nil {
					t.Errorf("%s phase %s: %v", name, p.Name, err)
					continue
				}
				if _, err := newPicker(c.Name, bodies, c.Weights); err != nil {
					t.Errorf("%s phase %s: %v", name, p.Name, err)
				}
			}
		}
	}
}

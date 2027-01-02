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
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/roundtrip"
)

type received struct {
	guid, event, sum, copySum string
	at                        time.Time
	signed                    bool
}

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
	copySum := ""
	if copied, err := githubbody.ProjectCICopy(r.Header.Get("X-GitHub-Event"), body); err == nil {
		sum := sha256.Sum256([]byte(copied))
		copySum = hex.EncodeToString(sum[:])
	}
	l.mu.Lock()
	l.got = append(l.got, received{guid: r.Header.Get("X-GitHub-Delivery"), event: r.Header.Get("X-GitHub-Event"), sum: hex.EncodeToString(sum[:]),
		copySum: copySum, at: time.Now(), signed: signed})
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

func TestTheReplaySendsEachKindAtItsRateAndSignsEachDelivery(t *testing.T) {
	dir := t.TempDir()
	const secret = "replay-test-secret"
	const span = 2500 * time.Millisecond
	rates := map[string]int{"workflow_job": 16, "check_run": 12, "workflow_run": 8, "check_suite": 4}
	var classes []string
	for kind, rate := range rates {
		writeFile(t, filepath.Join(dir, "bodies", kind+"-completed.json"), fmt.Sprintf("{\n  \"action\": \"completed\",\n  %q: {\"id\": 7}\n}\n", kind))
		classes = append(classes, fmt.Sprintf(`{"name": %q, "event": %q, "dir": %q, "glob": %q, "rate": %d}`, kind, kind, filepath.Join(dir, "bodies"), kind+"-*.json", rate))
	}
	writeFile(t, filepath.Join(dir, "rates.json"), `{"concurrency": 32, "phases": [{"name": "test", "duration": "15s", "classes": [`+strings.Join(classes, ",")+`]}]}`)
	file, selected, err := readPhase(filepath.Join(dir, "rates.json"), "test")
	if err != nil {
		t.Fatal(err)
	}
	duration, err := time.ParseDuration(selected.Duration)
	if err != nil {
		t.Fatal(err)
	}
	streams, err := phaseStreams(selected, "")
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		listener := &fakeListener{secret: secret}
		sentPath := filepath.Join(dir, "sent.jsonl")
		sent, err := os.Create(sentPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sent.Close() }()
		r := &replayer{
			url: "http://listener.invalid", secret: secret,
			client: &http.Client{Transport: roundtrip.Handler(listener), Timeout: requestTimeout},
			heads:  &heads{every: file.HeadsEvery},
			slots:  make(chan struct{}, file.Concurrency),
			out:    bufio.NewWriterSize(sent, 1<<20),
			counts: map[string]*classCount{},
		}
		r.enc = json.NewEncoder(r.out)
		for _, s := range streams {
			r.counts[s.name] = &classCount{name: s.name, rate: s.rate, scheduled: int(s.rate * duration.Seconds())}
		}
		began := time.Now()
		var scheduling sync.WaitGroup
		for _, s := range streams {
			scheduling.Go(func() { r.schedule(t.Context(), began, s) })
		}
		scheduling.Wait()
		r.inflight.Wait()
		if err := r.out.Flush(); err != nil {
			t.Fatal(err)
		}
		var printed strings.Builder
		if err := r.report(&printed, streams); err != nil {
			t.Fatalf("replay: %v\n%s", err, printed.String())
		}
		if took := time.Since(began); took != 15*time.Second {
			t.Errorf("the replay took %s, want 15 s", took)
		}
		for kind, rate := range rates {
			c := r.counts[kind]
			want := 15 * rate
			if c.scheduled != want || c.issued != want || c.missed != 0 || c.answered2xx != want ||
				c.otherStatus != 0 || c.failed != 0 || c.late != 0 || c.maxLate != 0 {
				t.Errorf("%s: counts %+v, want %d scheduled, sent and accepted without misses, errors or lateness:\n%s", kind, c, want, printed.String())
			}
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
			if i := int(r.at.Sub(first) / span); i < 6 {
				window[i]++
			}
		}
		for kind, rate := range rates {
			want := int(span.Seconds() * float64(rate))
			for i, n := range windows[kind] {
				if n != want {
					t.Errorf("%s: %d requests in window %d of %s, want %d", kind, n, i, span, want)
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
			case line.Event != r.event || line.SHA256 != r.sum || line.CopySHA256 != r.copySum || line.Class != line.Event:
				t.Errorf("sent line %+v does not match the request (event %s, body sha256 %s, copy sha256 %s)", line, r.event, r.sum, r.copySum)
			case line.Status != http.StatusAccepted || line.Time.IsZero() || line.Due.IsZero() || line.BadSignature:
				t.Errorf("sent line %+v: want status 202, a due time, a send time and no bad signature", line)
			case !line.Time.Equal(line.Due) || !line.Time.Equal(r.at):
				t.Errorf("sent line %+v: want its due time, send time and handler time %s to match", line, r.at)
			}
		}
	})
}

func TestAStalledReplaySendsWhatItHeldUpAndRecordsHowLate(t *testing.T) {
	const secret = "stall-test-secret"
	for _, tc := range []struct {
		name  string
		stall time.Duration
		fails bool
	}{
		{"a stall of 300 ms", 300 * time.Millisecond, false},
		{"a stall longer than maxLateness", maxLateness + 300*time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				listener := &fakeListener{secret: secret}
				var sent bytes.Buffer
				out := bufio.NewWriter(&sent)
				r := &replayer{
					url: "http://listener.invalid", secret: secret,
					client: &http.Client{Transport: roundtrip.Handler(listener)}, heads: &heads{},
					slots: make(chan struct{}, 8), out: out, counts: map[string]*classCount{},
				}
				r.enc = json.NewEncoder(out)
				s := stream{name: "check_run", rate: 20, pick: func(n int) delivery {
					if n == 3 {
						synctest.Sleep(tc.stall)
					}
					return delivery{Event: "check_run", Action: "completed", Body: []byte(`{"action": "completed", "check_run": {"id": 7}}`)}
				}}
				c := &classCount{name: s.name, rate: s.rate, scheduled: 10}
				r.counts[s.name] = c
				r.schedule(t.Context(), time.Now(), s)
				r.inflight.Wait()
				var printed strings.Builder
				err := r.report(&printed, []stream{s})

				if c.issued != 10 || c.missed != 0 || c.answered2xx != 10 {
					t.Fatalf("issued %d, missed %d, accepted %d; want all 10 received and accepted:\n%s", c.issued, c.missed, c.answered2xx, printed.String())
				}
				if c.late == 0 || c.maxLate != tc.stall {
					t.Errorf("late %d, largest lateness %s; want the held-up sends counted late with a maximum of %s:\n%s", c.late, c.maxLate, tc.stall, printed.String())
				}
				if tc.fails {
					if err == nil || !strings.Contains(err.Error(), "could not hold its rates") {
						t.Fatalf("error %v; want the replay to fail as unable to hold its rates:\n%s", err, printed.String())
					}
				} else if err != nil {
					t.Fatalf("error %v; want a successful replay:\n%s", err, printed.String())
				}
			})
		})
	}
}

func TestTheSignatureControlBreaksOneRequestAlone(t *testing.T) {
	dir := t.TempDir()
	const secret = "control-test-secret"
	writeFile(t, filepath.Join(dir, "secret"), secret+"\n")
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

func TestEveryClassOfTheIntakeRatesFileReadsItsBodies(t *testing.T) {
	envoy := filepath.Join("..", "..", "..")
	rates, err := os.ReadFile(filepath.Join(envoy, "loadtest", "cievents", "rates-e1-intake.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file ratesFile
	if err := json.Unmarshal(rates, &file); err != nil {
		t.Fatal(err)
	}
	if file.HeadsEvery <= 0 || len(file.Phases) == 0 {
		t.Fatalf("heads_every %d and %d phases: want a head every few check runs and phases", file.HeadsEvery, len(file.Phases))
	}
	for _, p := range file.Phases {
		for _, c := range p.Classes {
			c.Dir = filepath.Join(envoy, c.Dir)
			bodies, err := readClass(c)
			if err != nil {
				t.Errorf("phase %s: %v", p.Name, err)
				continue
			}
			if _, err := newPicker(c.Name, bodies, c.Weights); err != nil {
				t.Errorf("phase %s: %v", p.Name, err)
			}
		}
	}
}

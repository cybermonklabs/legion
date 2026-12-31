package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/verify"
)

type postedWebhook struct {
	body   string
	signed bool
	at     time.Time
}

type postedWebhooks struct {
	mu   sync.Mutex
	byID map[string][]postedWebhook
}

func (p *postedWebhooks) transport(answer func(r *http.Request, arrived int) (*http.Response, error)) apiTestTransport {
	return func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		post := postedWebhook{body: string(body), at: time.Now(), signed: r.Header.Get("X-Hub-Signature-256") == verify.GithubSignature("s", body)}
		id := r.Header.Get("X-GitHub-Delivery")
		p.mu.Lock()
		p.byID[id] = append(p.byID[id], post)
		n := len(p.byID[id])
		p.mu.Unlock()
		return answer(r, n)
	}
}

func readAccepted(t *testing.T, path string) []acceptedDelivery {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var lines []acceptedDelivery
	for scanner := bufio.NewScanner(f); scanner.Scan(); {
		var line acceptedDelivery
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("line %d of -accepted: %v", len(lines)+1, err)
		}
		lines = append(lines, line)
	}
	return lines
}

func markedRun(t *testing.T, status func(arrived int) int, mark func(*webhookRun, *webhooksRecord)) (*webhooksRecord, map[string][]postedWebhook) {
	t.Helper()
	posted := &postedWebhooks{byID: map[string][]postedWebhook{}}
	rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
	synctest.Test(t, func(t *testing.T) {
		run := windowSender(2, webhookMaxInFlight, posted.transport(func(r *http.Request, arrived int) (*http.Response, error) {
			return answerLate(r, status(arrived))
		}))
		if mark != nil {
			mark(&run, rec)
		}
		run.send(t.Context(), time.Now(), time.Now().Add(5*time.Minute), rec)
	})
	return rec, posted.byID
}

func always(status int) func(int) int { return func(int) int { return status } }

func TestASecondPostGoesOutWithTheFirstAndLeavesTheOtherCounts(t *testing.T) {
	t.Parallel()
	plain, once := markedRun(t, always(http.StatusOK), nil)
	rec, posts := markedRun(t, always(http.StatusOK), func(run *webhookRun, rec *webhooksRecord) {
		run.twiceShare = 0.3
		rec.Twice = &webhooksTwice{Answers: map[string]int{}}
	})
	again := 0
	for id, all := range posts {
		if len(once[id]) != 1 || once[id][0].body != all[0].body {
			t.Fatalf("delivery %s is not the one the same seed sends without -twice-share", id)
		}
		if len(all) == 1 {
			continue
		}
		again++
		if len(all) != 2 || all[1].body != all[0].body || !all[1].at.Equal(all[0].at) {
			t.Fatalf("delivery %s was posted %d times, want two posts of one body at one moment", id, len(all))
		}
	}
	if again == 0 || again == len(posts) || rec.Twice.Planned != again || rec.Twice.Sent != again || !reflect.DeepEqual(rec.Twice.Answers, map[string]int{"200": again}) {
		t.Errorf("%d of %d deliveries were posted twice, and the record says %+v", again, len(posts), *rec.Twice)
	}
	rec.Twice = nil
	got, _ := json.Marshal(rec)
	if want, _ := json.Marshal(plain); string(got) != string(want) {
		t.Errorf("the second posts changed the sender's other counts:\n%s\nwant\n%s", got, want)
	}
}

func TestADeliveryIsWithoutA2xxOnlyWhenNoPostOfItGotOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status func(arrived int) int
		lost   func(deliveries, twice int) int
	}{
		"the post that arrives second gets the 2xx": {func(arrived int) int {
			if arrived == 2 {
				return http.StatusOK
			}
			return http.StatusServiceUnavailable
		}, func(deliveries, twice int) int { return deliveries - twice }},
		"no post gets one": {always(http.StatusServiceUnavailable), func(deliveries, _ int) int { return deliveries }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "accepted.jsonl")
			accepted, err := createAcceptedLog(path, func() {})
			if err != nil {
				t.Fatal(err)
			}
			rec, posts := markedRun(t, tc.status, func(run *webhookRun, rec *webhooksRecord) {
				run.twiceShare = 0.3
				rec.Twice = &webhooksTwice{Answers: map[string]int{}}
				run.accepted = accepted
			})
			answers, err := accepted.close()
			if err != nil {
				t.Fatal(err)
			}
			lost, want := 0, tc.lost(len(posts), rec.Twice.Planned)
			for _, s := range answers.Without2xx {
				for _, n := range s.Answers {
					lost += n
				}
			}
			if lost != want {
				t.Errorf("%d of %d deliveries, %d of them posted twice, are without a 2xx, want %d", lost, len(posts), rec.Twice.Planned, want)
			}
			if lines := readAccepted(t, path); len(lines) != len(posts)-want {
				t.Errorf("-accepted holds %d lines, want one for each of the %d deliveries with a 2xx", len(lines), len(posts)-want)
			}
		})
	}
}

func TestALargeDeliveryIsFilledToItsSizeAndSigned(t *testing.T) {
	t.Parallel()
	const size = 600_000
	_, plain := markedRun(t, always(http.StatusOK), nil)
	rec, posts := markedRun(t, always(http.StatusOK), func(run *webhookRun, rec *webhooksRecord) {
		run.largeShare, run.largeBytes = 0.1, size
		rec.Large = &webhooksLarge{}
	})
	large := 0
	for id, all := range posts {
		if !all[0].signed || !json.Valid([]byte(all[0].body)) {
			t.Fatalf("delivery %s of %d bytes is signed: %t, and is JSON: %t", id, len(all[0].body), all[0].signed, json.Valid([]byte(all[0].body)))
		}
		if len(all[0].body) == size {
			large++
		} else if len(plain[id]) != 1 || all[0].body != plain[id][0].body {
			t.Fatalf("delivery %s has %d bytes, neither -large-bytes nor the body it has without -large-share", id, len(all[0].body))
		}
	}
	if large == 0 || large == len(posts) || rec.Large.Planned != large || rec.Large.Acked != large {
		t.Errorf("%d of %d deliveries have %d bytes, and the record says %+v", large, len(posts), size, *rec.Large)
	}
}

func TestTheRecordGivesTheAnswerTimesAndEachSecondWithoutA2xx(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "accepted.jsonl")
	synctest.Test(t, func(t *testing.T) {
		from := time.Now()
		run := windowSender(1, 5, func(r *http.Request) (*http.Response, error) {
			switch time.Since(from) / time.Minute {
			case 1:
				return answerLate(r, http.StatusServiceUnavailable)
			case 2:
				return nil, errors.New("connection refused")
			default:
				return answerLate(r, http.StatusOK)
			}
		})
		var err error
		if run.accepted, err = createAcceptedLog(path, func() {}); err != nil {
			t.Fatal(err)
		}
		if err := run.accepted.nameUnaccepted(path + ".not"); err != nil {
			t.Fatal(err)
		}
		rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
		run.send(t.Context(), from, from.Add(3*time.Minute), rec)
		answers, err := run.accepted.close()
		if err != nil {
			t.Fatal(err)
		}

		sums := map[string]int{}
		for _, s := range answers.Without2xx {
			for answer, n := range s.Answers {
				sums[answer] += n
				minute := s.Second.Sub(from.UTC().Truncate(time.Second)) / time.Minute
				if (answer == "503" && minute != 1) || (answer == "error" && minute != 2) {
					t.Errorf("%d answers %s are in the second %s, minute %d", n, answer, s.Second, minute)
				}
			}
		}
		want := map[string]int{"503": rec.Answered["503"], "error": rec.Answered["error"], "dropped": rec.Dropped}
		if !reflect.DeepEqual(sums, want) || want["503"] == 0 || want["error"] == 0 || want["dropped"] == 0 {
			t.Errorf("the seconds sum to %v, want the record's %v, each above 0", sums, want)
		}
		wait := float64(windowAnswerWait / time.Millisecond)
		if got := answers.Ms; got.N != rec.Answered["200"]+rec.Answered["503"] || got.P99 != wait || got.Max != wait {
			t.Errorf("the answer times are %+v, want %d of %g ms", got, rec.Answered["200"]+rec.Answered["503"], wait)
		}
		lines := readAccepted(t, path)
		if len(lines) != rec.Acked {
			t.Errorf("-accepted holds %d lines for %d deliveries with a 2xx", len(lines), rec.Acked)
		}
		seen, named := map[string]bool{}, map[string]int{}
		for _, line := range lines {
			seen[line.ID] = true
		}
		f, err := os.Open(path + ".not")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		for unaccepted := json.NewDecoder(f); unaccepted.More(); {
			var line unacceptedDelivery
			if err := unaccepted.Decode(&line); err != nil {
				t.Fatal(err)
			}
			if seen[line.ID] || line.Route != "github" || line.Planned.IsZero() {
				t.Errorf("-unaccepted names %+v, which has a 2xx, a second line, or no route or instant", line)
			}
			seen[line.ID] = true
			named[line.Answer]++
		}
		if !reflect.DeepEqual(named, want) {
			t.Errorf("-unaccepted names %v, want each delivery of %v once", named, want)
		}
		if got := answers.Routes["github"]; got.Ms.N != answers.Ms.N || got.LongestWaitMs < wait {
			t.Errorf("GitHub's route has %+v, want its %d answers", got, answers.Ms.N)
		}
	})
}

func TestASlackEventGoesToItsOwnRouteSignedAndIsAccepted(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "accepted.jsonl")
	posted := map[string]string{}
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		run := windowSender(1, webhookMaxInFlight, func(r *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			id, status := r.Header.Get("X-GitHub-Delivery"), http.StatusOK
			if r.URL.Path == "/webhook/slack" {
				var event struct {
					ID string `json:"event_id"`
				}
				if json.Unmarshal(body, &event) != nil || !verify.Slack("slack-s", body, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), time.Now()) {
					status = http.StatusUnauthorized
				}
				id = event.ID
			}
			mu.Lock()
			posted[id] = r.URL.Path
			mu.Unlock()
			return answerLate(r, status)
		})
		run.plan.sent = append(run.plan.sent, webhookPlanned{webhookSlackEvent, "message", 1})
		run.plan.total++
		run.poster.slack, run.poster.slackSecret = "http://listener.example/webhook/slack", "slack-s"
		run.largeShare, run.largeBytes = 0.5, 10_000
		var err error
		if run.accepted, err = createAcceptedLog(path, func() {}); err != nil {
			t.Fatal(err)
		}
		run.send(t.Context(), time.Now(), time.Now().Add(time.Minute), &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}})
		if _, err := run.accepted.close(); err != nil {
			t.Fatal(err)
		}
	})
	routes := map[string]int{}
	for _, line := range readAccepted(t, path) {
		routes[line.Route]++
		if want := map[string]string{"": "/webhook/github", "slack": "/webhook/slack"}[line.Route]; posted[line.ID] != want {
			t.Errorf("-accepted names %s of route %q, which was posted to %q", line.ID, line.Route, posted[line.ID])
		}
		delete(posted, line.ID)
	}
	if len(posted) != 0 || routes["slack"] == 0 || routes[""] == 0 {
		t.Errorf("-accepted holds %v deliveries by route and lacks %v", routes, posted)
	}
}

func TestAnAcceptedFileThatCannotBeWrittenEndsTheSender(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	args, out := webhookCommandArgs(t, server.URL, "-duration", "1h", "-accepted", "/dev/full")
	done := make(chan error, 1)
	go func() { done <- sendWebhooks(t.Context(), args) }()
	if err := testwait.Receive(t, "the sender to end after a failed write", done); err == nil || !strings.Contains(err.Error(), "-accepted") {
		t.Errorf("the sender returned %v after a failed write of -accepted, want an error that names it", err)
	}
	if rec := readTestJSON[webhooksRecord](t, out); rec.Attempts == 0 {
		t.Error("the sender that a failed write ended left no record of what it sent")
	}
}

func TestTheSenderRefusesAShareOrSizeItCannotKeep(t *testing.T) {
	t.Parallel()
	args, _ := webhookCommandArgs(t, "http://127.0.0.1:1", "-duration", "1s")
	for _, more := range [][]string{
		{"-twice-share", "1"},
		{"-twice-share", "-0.1"},
		{"-large-share", "1", "-large-bytes", "600000"},
		{"-large-share", "0.1"},
		{"-large-share", "0.1", "-large-bytes", "26214401"},
		{"-large-bytes", "600000"},
	} {
		if err := sendWebhooks(t.Context(), append(args[:len(args):len(args)], more...)); err == nil || !strings.Contains(err.Error(), more[0]) {
			t.Errorf("with %v the sender returned %v, want an error that names %s", more, err, more[0])
		}
	}
}

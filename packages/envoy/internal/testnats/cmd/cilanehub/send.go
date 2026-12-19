package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

// sentLine is one answer to one send, as replay's -sent and postset's -out write it and verify,
// notif, order and stats read it: the class that sent it, the delivery's event and action, its
// delivery id, its body's file name less .json, the status (0 when the send got no answer), the
// answer time, whether it is a redelivery, the SHA-256 of the bytes sent, the listener's answer
// (postset alone) and the send's error.
type sentLine struct {
	Class      string  `json:"class"`
	Event      string  `json:"event"`
	Action     string  `json:"action"`
	GUID       string  `json:"guid"`
	File       string  `json:"file"`
	Status     int     `json:"status"`
	MS         float64 `json:"ms"`
	Redelivery bool    `json:"redelivery"`
	SHA256     string  `json:"sha256"`
	Answer     string  `json:"answer,omitempty"`
	Err        string  `json:"err,omitempty"`
}

func (l sentLine) ok() bool { return l.Err == "" && l.Status >= 200 && l.Status <= 299 }

func readSent(paths []string, each func(sentLine)) error {
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		lines := bufio.NewScanner(f)
		lines.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for lines.Scan() {
			var l sentLine
			if err := json.Unmarshal(lines.Bytes(), &l); err != nil {
				_ = f.Close()
				return fmt.Errorf("%s: %w", path, err)
			}
			each(l)
		}
		_ = f.Close()
		if err := lines.Err(); err != nil {
			return err
		}
	}
	return nil
}

func readAnswers(paths string) ([]sentLine, error) {
	var out []sentLine
	err := readSent(list(paths), func(l sentLine) { out = append(out, l) })
	return out, err
}

// deliveries is each distinct delivery id of answers, in the order of its first send, with that
// send.
func deliveries(answers []sentLine) []sentLine {
	seen := map[string]bool{}
	var out []sentLine
	for _, a := range answers {
		if !seen[a.GUID] {
			seen[a.GUID] = true
			out = append(out, a)
		}
	}
	return out
}

// delivery is one body sent under an event, with the headers it is sent with but the delivery id
// and the signature, which each send sets; name is its file name less .json.
type delivery struct {
	event   string
	action  string
	name    string
	body    []byte
	headers map[string]string
}

// readBodyFiles reads the files of dir whose names match glob, in name order, each compacted as
// GitHub sends a body, under the action the body names, to be sent as event, or, for event "", as
// the event its file name names (the part before its first "-").
func readBodyFiles(dir, glob, event string) ([]delivery, error) {
	paths, err := filepath.Glob(filepath.Join(dir, glob))
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	out := make([]delivery, 0, len(paths))
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var body bytes.Buffer
		if err := json.Compact(&body, raw); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		var named struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(body.Bytes(), &named)
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		e := event
		if e == "" {
			e = eventOf(name)
		}
		out = append(out, delivery{event: e, action: named.Action, name: name, body: body.Bytes(), headers: map[string]string{
			"X-GitHub-Event": e, "Content-Type": "application/json", "User-Agent": "GitHub-Hookshot/cilanehub",
		}})
	}
	return out, nil
}

// bodiesIn reads every *.json of dirs, compact, by file name less .json.
func bodiesIn(dirs []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, dir := range dirs {
		read, err := readBodyFiles(dir, "*.json", "")
		if err != nil {
			return nil, err
		}
		for _, d := range read {
			out[d.name] = d.body
		}
	}
	return out, nil
}

// sender posts deliveries to a listener's GitHub webhook route, each signed with secret.
type sender struct {
	url, secret string
	client      *http.Client
	keepAnswer  bool
}

// post sends d under the delivery id id, signed again, and returns its answer as a sentLine of
// class class, with the listener's answer kept when keepAnswer is set. It is bounded by GitHub's
// own 10-second wait for a webhook's answer, so a send made before a run's end is answered.
func (s sender) post(class string, d delivery, id string, redelivery bool) sentLine {
	line := sentLine{Class: class, Event: d.event, Action: d.action, GUID: id, File: d.name, Redelivery: redelivery, SHA256: sha(d.body)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(d.body))
	if err != nil {
		line.Err = err.Error()
		return line
	}
	for name, value := range d.headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("X-GitHub-Delivery", id)
	req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(s.secret, d.body))
	start := time.Now()
	resp, err := s.client.Do(req)
	if err != nil {
		line.MS = msSince(start)
		line.Err = err.Error()
		return line
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	line.MS = msSince(start)
	line.Status = resp.StatusCode
	if s.keepAnswer {
		line.Answer = strings.TrimSpace(string(answer))
	}
	return line
}

func msSince(start time.Time) float64 { return float64(time.Since(start).Microseconds()) / 1000 }

// lateAfter is how far past its due time a send may go out and still count as on time. A phase's
// window, in which keepUpFloor of its sends must go out, runs this long past its duration, so the
// send due at its end counts.
const lateAfter = 100 * time.Millisecond

// keepUpFloor is the share of its scheduled sends a phase must issue within its window. A sender a
// shared build node stops for a moment issues the sends due meanwhile late and catches up; one
// that cannot keep up with its rate falls further behind each second and below this share.
const keepUpFloor = 0.99

// issueGrace is how long after its window a phase may issue its last send: a sender still behind
// that long after its phase ended is not catching up from a pause, which on a shared node lasts
// about 250 ms.
const issueGrace = 10 * time.Second

// issueDeadline is how long after its start a schedule over duration issues sends: its window and
// issueGrace. A send not issued by then has failed the phase already, so a sender held back without
// end, such as by a listener that answers nothing, stops there rather than stretch the phase.
func issueDeadline(duration time.Duration) time.Duration { return duration + lateAfter + issueGrace }

// scheduleResult is what one schedule did over duration: the sends its rate makes over that time
// (scheduled), those it issued, those of them it issued within its window (duration and lateAfter
// from its start), those it issued more than lateAfter past their due time (late), the largest
// lateness of any, when it issued its last, from its start, and whether it stopped at its
// issueDeadline with sends never issued (cut).
type scheduleResult struct {
	duration                          time.Duration
	scheduled, issued, inWindow, late int
	maxLate, last                     time.Duration
	cut                               bool
}

// behind says how the schedule fell behind, "" when it kept up: it stopped at its issueDeadline or
// otherwise issued fewer sends than it scheduled, issued fewer than keepUpFloor of them within its
// window, or issued its last more than issueGrace after its window.
func (s scheduleResult) behind() string {
	window := s.duration + lateAfter
	switch {
	case s.cut:
		return fmt.Sprintf("issued %d of %d scheduled before its window of %s and the %s grace ended", s.issued, s.scheduled, window, issueGrace)
	case s.issued < s.scheduled:
		return fmt.Sprintf("issued %d of %d scheduled", s.issued, s.scheduled)
	case float64(s.inWindow) < keepUpFloor*float64(s.scheduled):
		return fmt.Sprintf("issued %d of %d scheduled within its window of %s, below %.0f%%", s.inWindow, s.scheduled, window, keepUpFloor*100)
	case s.last > window+issueGrace:
		return fmt.Sprintf("issued its last send %s after its window of %s, past the %s grace", (s.last - window).Round(time.Millisecond), window, issueGrace)
	}
	return ""
}

// schedule calls issue for each send n of the int(rate * duration) its rate makes over duration,
// the n-th (from 0) due (n+1)/rate seconds after start, and returns after the last, on that send's
// own timer. A send reached after its due time, because the sender was stopped or issue held it,
// is issued late, never dropped, and the sends due meanwhile go out at once after it, so the
// sender catches up; scheduleResult.behind judges whether it kept up. issue returns false for a
// send it could not issue. schedule issues nothing after its issueDeadline, and returns there with
// the rest never issued (cut). ctx is a signal to stop early: the sends already due are swept in
// and the rest are never issued.
func schedule(ctx context.Context, start time.Time, rate float64, duration time.Duration, issue func(n int) bool) scheduleResult {
	s := scheduleResult{duration: duration, scheduled: int(rate * duration.Seconds())}
	stopAt := issueDeadline(duration)
	dueAt := func(n int) time.Duration { return time.Duration(float64(n+1) / rate * float64(time.Second)) }
	try := func(n int) {
		if !issue(n) {
			return
		}
		at := time.Since(start)
		s.issued++
		s.last = at
		if at <= duration+lateAfter {
			s.inWindow++
		}
		late := at - dueAt(n)
		s.maxLate = max(s.maxLate, late)
		if late > lateAfter {
			s.late++
		}
	}
	due := func() int { return min(s.scheduled, int(rate*time.Since(start).Seconds())) }
	timer := time.NewTimer(time.Until(start.Add(dueAt(0))))
	defer timer.Stop()
	for n := 0; n < s.scheduled; {
		signalled := false
		select {
		case <-ctx.Done():
			signalled = true
		case <-timer.C:
		}
		for ; n < due(); n++ {
			if time.Since(start) > stopAt {
				s.cut = true
				return s
			}
			try(n)
		}
		if signalled {
			return s
		}
		timer.Reset(time.Until(start.Add(dueAt(n))))
	}
	return s
}

// nearestRank is the nearest-rank q quantile of sorted, 0 for none.
func nearestRank(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(q*float64(len(sorted)) + 0.999999)
	return sorted[max(rank, 1)-1]
}

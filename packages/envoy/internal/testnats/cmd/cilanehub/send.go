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

// lateTolerance is how far past its due time an arrival of a schedule may be issued and still count
// as on time: a sender that falls further behind would send a burst that is no load at the rate
// asked for.
const lateTolerance = 100 * time.Millisecond

// schedule calls issue for each arrival n of scheduled over the duration that ends at ctx's
// deadline, the n-th (from 0) due (n+1)/rate seconds after the start, the deadline less duration.
// Starting there, and not at the call, puts the last arrival at or before the deadline, so the
// sweep at the end issues it however late the call came. An arrival reached more than
// lateTolerance after it came due is not issued, nor is one issue declines (it returns false): each
// is missed, not waited for or issued late, so a stalled sender shows as missed arrivals rather than
// a lower rate or a burst that looks like success. Arrivals an early end of ctx leaves unreached are
// missed too. ctx must have a deadline.
func schedule(ctx context.Context, duration time.Duration, rate float64, scheduled int, issue func(n int) bool) (issued, missed int) {
	deadline, _ := ctx.Deadline()
	start := deadline.Add(-duration)
	dueAt := func(n int) time.Time { return start.Add(time.Duration(float64(n+1) / rate * float64(time.Second))) }
	try := func(n int) {
		if time.Since(dueAt(n)) > lateTolerance || !issue(n) {
			missed++
			return
		}
		issued++
	}
	due := func() int { return min(scheduled, int(rate*time.Since(start).Seconds())) }
	timer := time.NewTimer(time.Until(dueAt(0)))
	defer timer.Stop()
	for n := 0; n < scheduled; {
		select {
		case <-ctx.Done():
			for ; n < due(); n++ {
				try(n)
			}
			return issued, missed + scheduled - n
		case <-timer.C:
		}
		for ; n < due(); n++ {
			try(n)
		}
		timer.Reset(time.Until(dueAt(n)))
	}
	return issued, missed
}

// nearestRank is the nearest-rank q quantile of sorted, 0 for none.
func nearestRank(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(q*float64(len(sorted)) + 0.999999)
	return sorted[max(rank, 1)-1]
}

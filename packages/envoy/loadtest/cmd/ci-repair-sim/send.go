package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/verify"
)

// sendTries is how many times a delivery the listener did not answer 2xx is sent again under its
// one X-GitHub-Delivery, as GitHub's own redelivery would, before it counts as a rig loss.
const sendTries = 5

// Sender sends the world's deliveries that are not withheld to the listener, each at its time,
// signed as W2-E1's replay signs one (verify.GithubSignature over the bytes sent, a new
// X-GitHub-Delivery GUID), and records when each went out and what the listener answered.
type Sender struct {
	URL         string
	Secret      string
	Client      *http.Client
	Concurrency int

	world  *World
	bodies *Bodies
	// SentAt is each delivery's first send, in Unix nanoseconds, 0 for one not sent; Status the
	// listener's last answer (0 for none, -1 for a withheld delivery).
	SentAt []atomic.Int64
	Status []atomic.Int32

	mu     sync.Mutex
	counts map[sendKey]*sendCount
	losses []string
	// late counts the sends that went out more than 1 s, 5 s and 30 s after their time, and the
	// latest of them.
	late   [3]int
	latest time.Duration
	// refusedSince is when the listener first refused a send after the last one it took (zero
	// while it takes them), and refusal its last refusal's answer.
	refusedSince time.Time
	refusal      string
}

type sendKey struct {
	Minute time.Time
	Kind   string
}

type sendCount struct {
	Sent, Withheld, Failed, Retried int
}

// NewSender is the sender of w's deliveries to url.
func NewSender(w *World, bodies *Bodies, url, secret string, concurrency int) *Sender {
	s := &Sender{URL: url, Secret: secret, Concurrency: concurrency, world: w, bodies: bodies,
		SentAt: make([]atomic.Int64, len(w.Deliveries)), Status: make([]atomic.Int32, len(w.Deliveries)),
		counts: map[sendKey]*sendCount{}}
	transport := &http.Transport{MaxIdleConns: concurrency, MaxIdleConnsPerHost: concurrency, IdleConnTimeout: 90 * time.Second}
	s.Client = &http.Client{Transport: transport, Timeout: 30 * time.Second}
	return s
}

// Run sends every delivery at its time until the last or ctx ends. A withheld delivery is counted
// and not sent. A send that waits for a free slot goes out late, and its lateness is kept.
func (s *Sender) Run(ctx context.Context) {
	slots := make(chan struct{}, s.Concurrency)
	var inflight sync.WaitGroup
	for i, d := range s.world.Deliveries {
		if wait := time.Until(d.At); wait > time.Millisecond {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				inflight.Wait()
				return
			case <-timer.C:
			}
		}
		if d.Withheld != "" {
			s.Status[i].Store(-1)
			s.count(d.At, d.Kind, func(c *sendCount) { c.Withheld++ })
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			inflight.Wait()
			return
		}
		inflight.Go(func() {
			defer func() { <-slots }()
			s.send(ctx, i, d)
		})
	}
	inflight.Wait()
}

// send posts d until the listener answers 2xx or sendTries pass.
func (s *Sender) send(ctx context.Context, i int, d *Delivery) {
	body, err := s.bodies.Webhook(d)
	if err != nil {
		s.loss(d, err.Error())
		return
	}
	guid := uuid.NewString()
	signature := verify.GithubSignature(s.Secret, body)
	first := time.Now()
	s.SentAt[i].Store(first.UnixNano())
	status, answer := 0, ""
	for try := range sendTries {
		if try > 0 {
			s.count(d.At, d.Kind, func(c *sendCount) { c.Retried++ })
			select {
			case <-time.After(time.Duration(1<<try) * 250 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
		status, answer, err = s.post(ctx, d, guid, signature, body)
		if err == nil && status >= 200 && status < 300 {
			break
		}
	}
	s.Status[i].Store(int32(status))
	if status < 200 || status >= 300 {
		reason := fmt.Sprintf("answered %d: %s", status, answer)
		if err != nil {
			reason = err.Error()
		}
		s.loss(d, reason)
		s.mu.Lock()
		if s.refusedSince.IsZero() {
			s.refusedSince = time.Now()
		}
		s.refusal = reason
		s.mu.Unlock()
		return
	}
	s.count(d.At, d.Kind, func(c *sendCount) { c.Sent++ })
	late := first.Sub(d.At)
	s.mu.Lock()
	for k, over := range []time.Duration{time.Second, 5 * time.Second, 30 * time.Second} {
		if late > over {
			s.late[k]++
		}
	}
	s.latest = max(s.latest, late)
	s.refusedSince, s.refusal = time.Time{}, ""
	s.mu.Unlock()
}

// Refusing is how long, at now, the listener has refused every send (from its first refusal after
// the last send it took), and its last refusal's answer; 0 and "" while it takes them.
func (s *Sender) Refusing(now time.Time) (time.Duration, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refusedSince.IsZero() {
		return 0, ""
	}
	return now.Sub(s.refusedSince), s.refusal
}

// refusalAnswer is how much of a refusal's body the sender keeps: enough for the listener's
// reason, such as a full stream's "maximum bytes exceeded".
const refusalAnswer = 300

// post sends d once and answers the listener's status, and for a status that is not 2xx the first
// refusalAnswer bytes of its body.
func (s *Sender) post(ctx context.Context, d *Delivery, guid, signature string, body []byte) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GitHub-Hookshot/ci-repair-sim")
	req.Header.Set("X-GitHub-Event", d.Kind)
	req.Header.Set("X-GitHub-Delivery", guid)
	req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
	req.Header.Set("X-Hub-Signature-256", signature)
	resp, err := s.Client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	var answer string
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, refusalAnswer))
		answer = strings.TrimSpace(string(text))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, answer, nil
}

func (s *Sender) count(at time.Time, kind string, update func(*sendCount)) {
	key := sendKey{Minute: at.Truncate(time.Minute), Kind: kind}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.counts[key]
	if c == nil {
		c = &sendCount{}
		s.counts[key] = c
	}
	update(c)
}

func (s *Sender) loss(d *Delivery, reason string) {
	s.count(d.At, d.Kind, func(c *sendCount) { c.Failed++ })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.losses = append(s.losses, fmt.Sprintf("%s %s %s run %d attempt %d: %s", d.At.Format(time.RFC3339), d.Kind, d.Action, d.Run.ID, d.Attempt, reason))
}

// SentTime is when delivery i first went out, zero where it never did.
func (s *Sender) SentTime(i int) time.Time {
	if ns := s.SentAt[i].Load(); ns > 0 {
		return time.Unix(0, ns).UTC()
	}
	return time.Time{}
}

// Delivered says whether delivery i went out and the listener took it.
func (s *Sender) Delivered(i int) bool {
	status := s.Status[i].Load()
	return status >= 200 && status < 300
}

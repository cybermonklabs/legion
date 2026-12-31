package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const webhookLargestBody = 25 << 20

const webhookPadding = `,"loadgen_text":"`

type acceptedDelivery struct {
	ID      string    `json:"id"`
	Event   string    `json:"event"`
	At      time.Time `json:"at"`
	Attempt int       `json:"attempt"`
	Twice   bool      `json:"twice,omitempty"`
	Route   string    `json:"route,omitempty"`
}

type unacceptedDelivery struct {
	ID      string    `json:"id"`
	Route   string    `json:"route"`
	Event   string    `json:"event"`
	Planned time.Time `json:"planned"`
	At      time.Time `json:"at"`
	Answer  string    `json:"answer"`
	Again   string    `json:"again,omitempty"`
}

type webhooksTwice struct {
	Share   float64        `json:"share"`
	Planned int            `json:"planned"`
	Sent    int            `json:"sent"`
	Answers map[string]int `json:"answers"`
}

type webhooksLarge struct {
	Share   float64 `json:"share"`
	Bytes   int     `json:"bytes"`
	Planned int     `json:"planned"`
	Acked   int     `json:"acked"`
}

type webhooksAnswers struct {
	Ms         stat                            `json:"ms"`
	Without2xx []webhooksSecond                `json:"without_2xx"`
	Routes     map[string]webhooksRouteAnswers `json:"routes,omitempty"`
}

type webhooksRouteAnswers struct {
	Ms            stat    `json:"ms"`
	LongestWaitMs float64 `json:"longest_wait_ms"`
}

type webhooksRouteTimes struct {
	ms      []float64
	longest float64
}

type webhooksSecond struct {
	Second  time.Time      `json:"second"`
	Answers map[string]int `json:"answers"`
}

func acknowledged(answer string) bool { return len(answer) == 3 && answer[0] == '2' }

type acceptedLog struct {
	mu         sync.Mutex
	file       *os.File
	unaccepted *os.File
	err        error
	failed     func()
	ms         []float64
	seconds    map[time.Time]map[string]int
	routes     map[string]*webhooksRouteTimes
}

func createAcceptedLog(path string, failed func()) (*acceptedLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("-accepted: %w", err)
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, fmt.Errorf("-accepted: %w", err)
	}
	return &acceptedLog{file: f, failed: failed, seconds: map[time.Time]map[string]int{}}, nil
}

func (l *acceptedLog) nameUnaccepted(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("-unaccepted: %w", err)
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("-unaccepted: %w", err)
	}
	l.unaccepted, l.routes = f, map[string]*webhooksRouteTimes{}
	return nil
}

func (l *acceptedLog) write(file *os.File, line any) {
	if l.err != nil {
		return
	}
	if l.err = json.NewEncoder(file).Encode(line); l.err != nil {
		l.failed()
	}
}

func (l *acceptedLog) without2xx(d webhookDraw, answer, again string) {
	if l == nil {
		return
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	second := d.at.UTC().Truncate(time.Second)
	if l.seconds[second] == nil {
		l.seconds[second] = map[string]int{}
	}
	l.seconds[second][answer]++
	if l.unaccepted != nil {
		l.write(l.unaccepted, unacceptedDelivery{ID: d.deliveryID(), Route: d.route(), Event: d.event, Planned: d.at.UTC(), At: now.UTC(), Answer: answer, Again: again})
	}
}

func (l *acceptedLog) answered(d webhookDraw, answer string, began time.Time, attempt int) {
	if l == nil {
		return
	}
	now := time.Now()
	waited := float64(now.Sub(began)) / float64(time.Millisecond)
	l.mu.Lock()
	defer l.mu.Unlock()
	if attempt == 1 && answer != "error" {
		l.ms = append(l.ms, waited)
	}
	if l.routes != nil {
		times := l.routes[d.route()]
		if times == nil {
			times = &webhooksRouteTimes{}
			l.routes[d.route()] = times
		}
		if answer != "error" {
			times.ms = append(times.ms, waited)
		}
		times.longest = max(times.longest, waited)
	}
	if !acknowledged(answer) {
		return
	}
	line := acceptedDelivery{ID: d.deliveryID(), Event: d.event, At: now.UTC(), Attempt: attempt, Twice: d.twice}
	if d.event == webhookSlackEvent {
		line.Route = d.route()
	}
	l.write(l.file, line)
}

func (l *acceptedLog) close() (*webhooksAnswers, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	answers := &webhooksAnswers{Ms: mkStat(l.ms), Without2xx: []webhooksSecond{}}
	for second, counts := range l.seconds {
		answers.Without2xx = append(answers.Without2xx, webhooksSecond{Second: second, Answers: counts})
	}
	slices.SortFunc(answers.Without2xx, func(a, b webhooksSecond) int { return a.Second.Compare(b.Second) })
	for route, times := range l.routes {
		if answers.Routes == nil {
			answers.Routes = map[string]webhooksRouteAnswers{}
		}
		answers.Routes[route] = webhooksRouteAnswers{Ms: mkStat(times.ms), LongestWaitMs: times.longest}
	}
	err := errors.Join(l.err, l.file.Close())
	if l.unaccepted != nil {
		err = errors.Join(err, l.unaccepted.Close())
	}
	if err != nil {
		return answers, fmt.Errorf("-accepted %s, or -unaccepted beside it, lacks deliveries, so it proves nothing: %w", l.file.Name(), err)
	}
	return answers, nil
}

func enlargeWebhook(body []byte, size int) ([]byte, error) {
	if len(body) < 3 || body[0] != '{' || body[len(body)-1] != '}' {
		return nil, errors.New("the delivery's body is no JSON object with a field")
	}
	fill := max(0, size-len(body)-len(webhookPadding)-len(`"`))
	out := make([]byte, 0, len(body)+len(webhookPadding)+fill+1)
	out = append(out, body[:len(body)-1]...)
	out = append(out, webhookPadding...)
	out = append(out, bytes.Repeat([]byte("x"), fill)...)
	return append(out, `"}`...), nil
}

func checkWebhookMarks(twiceShare, largeShare float64, largeBytes int) error {
	for _, share := range []struct {
		flag string
		of   float64
	}{{"-twice-share", twiceShare}, {"-large-share", largeShare}} {
		if math.IsNaN(share.of) || share.of < 0 || share.of >= 1 {
			return fmt.Errorf("%s must be from 0 to under 1, not %g", share.flag, share.of)
		}
	}
	switch {
	case largeShare == 0 && largeBytes != 0:
		return errors.New("-large-bytes is the size of -large-share's bodies, and no -large-share is given")
	case largeShare > 0 && (largeBytes < 1 || largeBytes > webhookLargestBody):
		return fmt.Errorf("-large-share needs -large-bytes from 1 to %d, the largest body GitHub sends, not %d", webhookLargestBody, largeBytes)
	}
	return nil
}

func (r *webhooksRecord) planMarks(draws []webhookDraw) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range draws {
		if r.Twice != nil && d.twice {
			r.Twice.Planned++
		}
		if r.Large != nil && d.large > 0 {
			r.Large.Planned++
		}
	}
}

func (r *webhooksRecord) addTwice(answer string, sent time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !sent.IsZero() {
		r.Twice.Sent++
	}
	r.Twice.Answers[answer]++
}

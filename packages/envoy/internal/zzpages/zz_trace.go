package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
)

type traceKey struct{}

type trace struct {
	mu                        sync.Mutex
	listed                    time.Time
	mailFirst, mailLast       time.Time
	outcomeFirst, outcomeLast time.Time
	mail, outcomes            int
	mailAgain, outcomeAgain   int
	list, identity            time.Duration
}

func traceOf(ctx context.Context) *trace {
	t, _ := ctx.Value(traceKey{}).(*trace)
	return t
}

type series struct {
	mu   sync.Mutex
	took []time.Duration
	bad  int
}

func (s *series) add(took time.Duration, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.took = append(s.took, took)
	if failed {
		s.bad++
	}
}

type spread struct {
	N   int     `json:"n"`
	Bad int     `json:"bad"`
	P50 float64 `json:"p50"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

func (s *series) spread() spread {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.took) == 0 {
		return spread{}
	}
	slices.Sort(s.took)
	at := func(q float64) float64 { return s.took[int(q*float64(len(s.took)-1))].Seconds() }
	return spread{N: len(s.took), Bad: s.bad, P50: at(0.5), P99: at(0.99), Max: at(1)}
}

func (s spread) String() string {
	return fmt.Sprintf("n=%d bad=%d p50=%.3f p99=%.3f max=%.3f", s.N, s.Bad, s.P50, s.P99, s.Max)
}

type meters struct {
	mail, lists, listWaits, identities, outcomes, leases series
	mailTry                                              time.Duration
	mailAgain, outcomeAgain                              again
}

type again struct {
	mu sync.Mutex
	n  int
}

func (a *again) add(n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n += n
}

const leaderTry = 1750 * time.Millisecond

type timedMail struct {
	rolemailbox.Store
	room  chan struct{}
	lists chan struct{}
	now   func() *meters
}

func enter(ctx context.Context, room chan struct{}) (func(), error) {
	if room == nil {
		return func() {}, nil
	}
	select {
	case room <- struct{}{}:
		return func() { <-room }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m timedMail) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	leave, err := enter(ctx, m.room)
	if err != nil {
		return rolemailbox.Copy{}, err
	}
	defer leave()
	began := time.Now()
	c, err := m.Store.Read(ctx, subject)
	end := time.Now()
	t := traceOf(ctx)
	if t == nil {
		return c, err
	}
	all := m.now()
	all.mail.add(end.Sub(began), err != nil)
	tries := int(end.Sub(began) / all.mailTry)
	all.mailAgain.add(tries)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.mail == 0 {
		t.mailFirst = began
	}
	t.mailLast, t.mail, t.mailAgain = end, t.mail+1, t.mailAgain+tries
	return c, err
}

func (m timedMail) Subjects(ctx context.Context, of rolemailbox.Name) ([]string, error) {
	asked := time.Now()
	leave, err := enter(ctx, m.lists)
	if err != nil {
		return nil, err
	}
	defer leave()
	began := time.Now()
	subjects, err := m.Store.Subjects(ctx, of)
	if t := traceOf(ctx); t != nil {
		m.now().lists.add(time.Since(began), err != nil)
		m.now().listWaits.add(began.Sub(asked), false)
		t.mu.Lock()
		defer t.mu.Unlock()
		t.list, t.listed = time.Since(began), time.Now()
	}
	return subjects, err
}

func (m timedMail) Identity(ctx context.Context, of rolemailbox.Name) (string, error) {
	began := time.Now()
	identity, err := m.Store.Identity(ctx, of)
	if t := traceOf(ctx); t != nil {
		m.now().identities.add(time.Since(began), err != nil)
		t.mu.Lock()
		defer t.mu.Unlock()
		t.identity += time.Since(began)
	}
	return identity, err
}

type timedBucket struct {
	roleservice.Bucket
	now      func() *meters
	outcomes bool
	room     chan struct{}
}

func (b timedBucket) Read(ctx context.Context, key string) (roleservice.Record, error) {
	leave, err := enter(ctx, b.room)
	if err != nil {
		return roleservice.Record{}, err
	}
	defer leave()
	began := time.Now()
	record, err := b.Bucket.Read(ctx, key)
	end := time.Now()
	t := traceOf(ctx)
	if t == nil {
		return record, err
	}
	all := b.now()
	if !b.outcomes {
		all.leases.add(end.Sub(began), err != nil)
		return record, err
	}
	all.outcomes.add(end.Sub(began), err != nil)
	tries := int(end.Sub(began) / leaderTry)
	all.outcomeAgain.add(tries)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.outcomes == 0 {
		t.outcomeFirst = began
	}
	t.outcomeLast, t.outcomes, t.outcomeAgain = end, t.outcomes+1, t.outcomeAgain+tries
	return record, err
}

type tally struct {
	mu     *sync.Mutex
	causes map[string]int
}

func newTally() tally { return tally{&sync.Mutex{}, map[string]int{}} }

var (
	longWord = regexp.MustCompile(`[A-Za-z0-9_.-]*[0-9a-f]{16,}[A-Za-z0-9_.-]*`)
	number   = regexp.MustCompile(`[0-9]+`)
)

func (t tally) Enabled(context.Context, slog.Level) bool { return true }

func (t tally) WithAttrs([]slog.Attr) slog.Handler { return t }

func (t tally) WithGroup(string) slog.Handler { return t }

func (t tally) Handle(_ context.Context, r slog.Record) error {
	text := r.Message
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			text += ": " + a.Value.String()
		}
		return true
	})
	text = number.ReplaceAllString(longWord.ReplaceAllString(text, "<id>"), "<n>")
	t.mu.Lock()
	defer t.mu.Unlock()
	t.causes[text]++
	return nil
}

func (t tally) take() map[string]int {
	t.mu.Lock()
	defer t.mu.Unlock()
	taken := maps.Clone(t.causes)
	clear(t.causes)
	return taken
}

func listed(causes map[string]int) string {
	var lines []string
	for text, n := range causes {
		lines = append(lines, fmt.Sprintf("%d x %s", n, text))
	}
	slices.SortFunc(lines, func(a, b string) int { return strings.Compare(b, a) })
	return strings.Join(lines[:min(len(lines), 8)], "\n      ")
}

package envoy

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	roleLineEvery   = time.Minute
	roleOutageAfter = 5 * time.Minute

	roleRightRefused = "right_refused"
	roleOutage       = "outage"
)

type roleMessage struct{ role, publicationID string }

type roleLine struct {
	at   time.Time
	held int
}

type roleLines map[string]roleLine

func (l roleLines) count(now time.Time, reason string) (count int, due bool) {
	line, told := l[reason]
	if told && now.Sub(line.at) < roleLineEvery {
		line.held++
		l[reason] = line
		return 0, false
	}
	l[reason] = roleLine{at: now}
	return line.held + 1, true
}

type roleWaits struct {
	clock clock.Clock
	log   *slog.Logger

	mu    sync.Mutex
	first map[roleMessage]time.Time
	lines roleLines
}

func newRoleWaits(clk clock.Clock, log *slog.Logger) *roleWaits {
	return &roleWaits{clock: clk, log: log, first: map[roleMessage]time.Time{}, lines: roleLines{}}
}

func (w *roleWaits) taken() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.first)
}

func (w *roleWaits) fault(reason, words string, attrs ...slog.Attr) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tell(w.clock.Now(), reason, words, attrs...)
}

func (w *roleWaits) unavailable(message roleMessage, words string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.clock.Now()
	since, waited := w.first[message]
	if !waited {
		since = now
		w.first[message] = now
	}
	if now.Sub(since) >= roleOutageAfter {
		w.tell(now, roleOutage, words, slog.Time("since", since))
		return
	}
	w.tell(now, "", words)
}

func (w *roleWaits) tell(now time.Time, reason, words string, attrs ...slog.Attr) {
	count, due := w.lines.count(now, reason)
	if !due {
		return
	}
	attrs = append([]slog.Attr{slog.Int("count", count), slog.String("error", words)}, attrs...)
	if reason == "" {
		w.log.LogAttrs(context.Background(), slog.LevelWarn, "dispatch outbox: role sends wait", attrs...)
		return
	}
	w.log.LogAttrs(context.Background(), slog.LevelError, "dispatch outbox: role sends are not taken",
		append([]slog.Attr{slog.String("reason", reason)}, attrs...)...)
}

package envoy

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	roleLineEvery   = time.Minute
	roleOutageAfter = 5 * time.Minute
	// Longer than any pause between two tries, so a question that comes later is a new one.
	roleWaitLapses = 2 * retry.MaxDelay

	roleRightRefused = "right_refused"
	roleOutage       = "outage"
)

// roleMessage is what waits for the role service. A read of who holds the role has no publication id.
type roleMessage struct{ role, publicationID string }

type roleWait struct{ since, last time.Time }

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

// roleWaits counts how long a message or a read of who holds a role has waited for the role service.
type roleWaits struct {
	clock clock.Clock
	log   *slog.Logger

	mu      sync.Mutex
	waiting map[roleMessage]roleWait
	lines   roleLines
}

func newRoleWaits(clk clock.Clock, log *slog.Logger) *roleWaits {
	return &roleWaits{clock: clk, log: log, waiting: map[roleMessage]roleWait{}, lines: roleLines{}}
}

// answered ends the waits of reads alone: the role service can say who holds a role while it takes no message.
func (w *roleWaits) answered() {
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.DeleteFunc(w.waiting, func(message roleMessage, _ roleWait) bool { return message.publicationID == "" })
}

func (w *roleWaits) taken() {
	w.mu.Lock()
	defer w.mu.Unlock()
	clear(w.waiting)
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
	wait, waited := w.waiting[message]
	if !waited || now.Sub(wait.last) > roleWaitLapses {
		wait.since = now
	}
	wait.last = now
	w.waiting[message] = wait
	if now.Sub(wait.since) >= roleOutageAfter {
		w.tell(now, roleOutage, words, slog.Time("since", wait.since))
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

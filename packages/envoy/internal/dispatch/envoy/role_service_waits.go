package envoy

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	roleWaitLineEvery = time.Minute
	roleOutageAfter   = 5 * time.Minute

	roleRightRefused = "right_refused"
	roleOutage       = "outage"
)

type roleMessage struct{ role, publicationID string }

type roleWaitLine struct {
	at   time.Time
	held int
}

// roleWaits logs the sends that the role service did not take, at most one line a minute for each
// reason: one waiting event logs no ERROR of its own, so these lines are what an alert reads.
type roleWaits struct {
	clock clock.Clock
	log   *slog.Logger

	mu sync.Mutex
	// first is when each message that still waits was unavailable for the first time. One time for the
	// service would not do: a send that failed once and never came back would turn the next short miss
	// into an outage.
	first map[roleMessage]time.Time
	lines map[string]roleWaitLine
}

func newRoleWaits(clk clock.Clock, log *slog.Logger) *roleWaits {
	return &roleWaits{clock: clk, log: log, first: map[roleMessage]time.Time{}, lines: map[string]roleWaitLine{}}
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
	line, told := w.lines[reason]
	if told && now.Sub(line.at) < roleWaitLineEvery {
		line.held++
		w.lines[reason] = line
		return
	}
	w.lines[reason] = roleWaitLine{at: now}
	attrs = append([]slog.Attr{slog.Int("count", line.held+1), slog.String("error", words)}, attrs...)
	if reason == "" {
		w.log.LogAttrs(context.Background(), slog.LevelWarn, "dispatch outbox: role sends wait", attrs...)
		return
	}
	w.log.LogAttrs(context.Background(), slog.LevelError, "dispatch outbox: role sends are not taken",
		append([]slog.Attr{slog.String("reason", reason)}, attrs...)...)
}

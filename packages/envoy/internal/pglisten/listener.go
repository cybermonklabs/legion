package pglisten

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

const (
	DefaultListenIdle  = 30 * time.Second
	DefaultPingTimeout = 5 * time.Second
	DefaultDialTimeout = time.Minute
	backoffFirst       = time.Second
	backoffMax         = 30 * time.Second
)

type Listener struct {
	Owner       string
	Dial        func(ctx context.Context) (*pgx.Conn, error)
	Channels    []string
	DialTimeout time.Duration
	ListenIdle  time.Duration
	PingTimeout time.Duration
	OnConnected func()
	OnNotify    func(channel, payload string)
	Backoff     func(attempt int) time.Duration
	Clock       clock.Clock
}

// Numbers splits the payloads that a channel brought into row numbers and the rest.
func Numbers(payloads []string) (numbers []int64, rest []string) {
	for _, payload := range payloads {
		if number, err := strconv.ParseInt(payload, 10, 64); err == nil {
			numbers = append(numbers, number)
		} else {
			rest = append(rest, payload)
		}
	}
	return numbers, rest
}

func (l *Listener) Run(ctx context.Context) {
	failures := 0
	for {
		listened, err := l.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		if listened {
			failures = 0
		}
		failures++
		wait := l.backoffFor(failures)
		slog.Warn(l.owner()+": a Postgres listener has no connection; redialing",
			"channels", strings.Join(l.Channels, ","), "error", err, "attempt", failures, "wait_ms", wait.Milliseconds())
		timer := l.clock().NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
	}
}

func (l *Listener) listen(ctx context.Context) (listened bool, err error) {
	c := l.clock()
	dialCtx, cancelDial := c.WithTimeout(ctx, l.dialWait())
	conn, err := l.Dial(dialCtx)
	cancelDial()
	if err != nil {
		return false, fmt.Errorf("dial: %w", err)
	}
	defer l.close(conn)
	listenCtx, cancel := c.WithTimeout(ctx, l.pingWait())
	_, err = conn.Exec(listenCtx, l.statement())
	cancel()
	if err != nil {
		return false, fmt.Errorf("listen: %w", err)
	}
	proven := c.Now()
	if l.OnConnected != nil {
		l.OnConnected()
	}
	for {
		waitCtx, cancel := c.WithTimeout(ctx, l.idle()-c.Now().Sub(proven))
		notification, err := conn.WaitForNotification(waitCtx)
		reached := errors.Is(waitCtx.Err(), context.DeadlineExceeded)
		cancel()
		if notification != nil {
			proven = c.Now()
			if l.OnNotify != nil {
				l.OnNotify(notification.Channel, notification.Payload)
			}
		}
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		if !reached {
			return true, fmt.Errorf("wait for a notification: %w", err)
		}
		pingCtx, cancel := c.WithTimeout(ctx, l.pingWait())
		err = conn.Ping(pingCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return true, ctx.Err()
			}
			return true, fmt.Errorf("ping an idle connection: %w", err)
		}
		proven = c.Now()
	}
}

func (l *Listener) statement() string {
	if len(l.Channels) == 0 {
		return ""
	}
	return "listen " + strings.Join(l.Channels, "; listen ")
}

func (l *Listener) close(conn *pgx.Conn) {
	ctx, cancel := l.clock().WithTimeout(context.Background(), l.pingWait())
	defer cancel()
	_ = conn.Close(ctx)
}

func (l *Listener) clock() clock.Clock {
	if l.Clock == nil {
		return clock.Real()
	}
	return l.Clock
}

func (l *Listener) idle() time.Duration {
	if l.ListenIdle == 0 {
		return DefaultListenIdle
	}
	return l.ListenIdle
}

func (l *Listener) owner() string {
	if l.Owner == "" {
		return "dispatch"
	}
	return l.Owner
}

func (l *Listener) pingWait() time.Duration {
	if l.PingTimeout == 0 {
		return DefaultPingTimeout
	}
	return l.PingTimeout
}

func (l *Listener) dialWait() time.Duration {
	if l.DialTimeout == 0 {
		return DefaultDialTimeout
	}
	return l.DialTimeout
}

func (l *Listener) backoffFor(attempt int) time.Duration {
	if l.Backoff == nil {
		return RedialBackoff(attempt)
	}
	return l.Backoff(attempt)
}

func RedialBackoff(attempt int) time.Duration {
	wait := backoffFirst
	for n := 1; n < attempt && wait < backoffMax; n++ {
		wait *= 2
	}
	wait = min(wait, backoffMax)
	return wait + rand.N(wait/2+1)
}

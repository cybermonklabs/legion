package main

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	neighbourIdleSpeeds       = 3
	neighbourSessionsInMinute = 12
)

// neighbourSpeedMinutes are minutes of the hour in which the fixed computation runs once: the same in a
// trial, in the hour and beside a shape's replay, so that their times compare.
var neighbourSpeedMinutes = []int{45, 46, 49}

// neighbourSpeedMinute is one run of the fixed computation, in no Minute before the load.
type neighbourSpeedMinute struct {
	Minute  *int      `json:"minute"`
	At      time.Time `json:"at"`
	Seconds float64   `json:"seconds"`
}

// neighbourLoadReadings is what the load does to the server beside its statements. A failed reading is
// noted and leaves its minute without that count: the load and the later readings go on.
type neighbourLoadReadings struct {
	mu       sync.Mutex
	sessions [60][]float64
	speed    []neighbourSpeedMinute
	note     string
}

func (l *neighbourLoadReadings) failed(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.note == "" {
		l.note = err.Error()
	}
}

func (l *neighbourLoadReadings) take(ctx context.Context, opt neighbourDriveOptions, warm *spanEnd) {
	var conn *pgx.Conn
	hangUp := func() {
		if conn != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
			conn = nil
		}
	}
	defer hangUp()
	count := func() (sending float64, err error) {
		if conn == nil {
			if conn, err = pgx.Connect(ctx, opt.dsn); err != nil {
				conn = nil
				return 0, err
			}
		}
		if err = conn.QueryRow(ctx, "select count(*) from pg_stat_activity where wait_event = 'ClientWrite'").Scan(&sending); err != nil {
			hangUp()
		}
		return sending, err
	}
	start, ok := warm.wait(ctx)
	var speeds sync.WaitGroup
	defer speeds.Wait()
	for i := 0; ok && i < opt.minutes*neighbourSessionsInMinute; i++ {
		m := opt.startMinute + i/neighbourSessionsInMinute
		if !sleepUntil(ctx, start.Add(time.Duration(i)*opt.minute/neighbourSessionsInMinute)) {
			return
		}
		if i%neighbourSessionsInMinute == 2 && slices.Contains(opt.speedMinutes, m) {
			speeds.Go(func() {
				timed, err := timeServerSpeed(context.WithoutCancel(ctx), opt.dsn, 1)
				if err != nil {
					l.failed(err)
					return
				}
				timed[0].Minute = &m
				l.mu.Lock()
				defer l.mu.Unlock()
				l.speed = append(l.speed, timed...)
			})
		}
		sending, err := count()
		if err != nil {
			l.failed(err)
			continue
		}
		l.sessions[m] = append(l.sessions[m], sending)
	}
}

func (l *neighbourLoadReadings) sending() []*float64 {
	means := make([]*float64, 60)
	for m, counts := range l.sessions {
		var sum float64
		for _, n := range counts {
			sum += n
		}
		if len(counts) > 0 {
			means[m] = new(sum / float64(len(counts)))
		}
	}
	return means
}

func timeServerSpeed(ctx context.Context, dsn string, times int) ([]neighbourSpeedMinute, error) {
	speed, err := timeServer(ctx, dsn, times)
	if err != nil {
		return nil, err
	}
	out := make([]neighbourSpeedMinute, times)
	for i := range out {
		out[i] = neighbourSpeedMinute{At: speed.At[i], Seconds: speed.Seconds[i]}
	}
	return out, nil
}

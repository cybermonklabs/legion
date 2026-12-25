// Package timeouts stands in for the store's statement timeouts: each Queue function queues on a
// batch, through a func value it hands queueAround, the statements that bound the statement the
// batch queues next and give the bound back after it.
package timeouts

import (
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const before = "dispatch.statement_timeout_before"

const (
	Save    = `select set_config('` + before + `', current_setting('statement_timeout'), true)`
	Restore = `select set_config('statement_timeout', current_setting('` + before + `'), true)`
)

func Config(d time.Duration) string {
	return "select set_config('statement_timeout', '" + strconv.FormatInt(d.Milliseconds(), 10) + "', true)"
}

func SessionConfig(d time.Duration) string {
	return "select set_config('statement_timeout', '" + strconv.FormatInt(d.Milliseconds(), 10) + "', false)"
}

// corpus: writes/admitted-param-sent-pinned
func QueueBound(b *pgx.Batch, d time.Duration) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, Config(d))
}

// corpus: writes/param-sent-planted-session-setting
func QueueSessionBound(b *pgx.Batch, d time.Duration) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, SessionConfig(d))
}

// corpus: writes/param-sent-pin-changed
func QueueRepinned(b *pgx.Batch, d time.Duration) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, Config(d))
}

// corpus: writes/param-sent-unpinned
func QueueUnpinned(b *pgx.Batch, d time.Duration) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, Config(d))
}

func queueAround(queue func(sql string), set string) (restore func()) {
	queue(Save)
	queue(set)
	return func() { queue(Restore) }
}

package main

import (
	"context"
	"log"
	"time"
)

const walFsyncEvery = time.Minute

const walFsyncSource = "pg_stat_io where object = 'wal': fsyncs and fsync_time summed over every backend type and context"

const walFsyncQuery = `select current_setting('track_wal_io_timing') = 'on', count(*)::int,
  coalesce(sum(fsyncs), 0)::bigint, coalesce(sum(fsync_time), 0)::float8
from pg_catalog.pg_stat_io where object = 'wal'`

type walFsyncCounters struct {
	timing      bool
	rows        int
	fsyncs      int64
	fsyncTimeMs float64
}

type walFsyncMinute struct {
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	Fsyncs      int64     `json:"fsyncs"`
	FsyncTimeMs float64   `json:"fsync_time_ms"`
	MeanMs      *float64  `json:"mean_ms"`
}

type walFsyncReading struct {
	Source   string           `json:"source"`
	Minutes  []walFsyncMinute `json:"minutes"`
	Failures int              `json:"failures"`
	Reason   string           `json:"reason,omitempty"`
}

type walFsyncRead struct {
	at time.Time
	c  walFsyncCounters
}

type walFsyncSampler struct {
	every time.Duration
	next  time.Time
	last  *walFsyncRead
	errs  readErrors
	out   walFsyncReading
}

func (d *pgxStatsDB) walFsyncs(ctx context.Context) (walFsyncCounters, error) {
	var c walFsyncCounters
	err := d.conn.QueryRow(ctx, walFsyncQuery).Scan(&c.timing, &c.rows, &c.fsyncs, &c.fsyncTimeMs)
	return c, err
}

func newWALFsyncSampler(every time.Duration, lg *log.Logger) *walFsyncSampler {
	return &walFsyncSampler{
		every: every,
		errs:  readErrors{name: "pg-statements wal fsync", lg: lg},
		out:   walFsyncReading{Source: walFsyncSource, Minutes: []walFsyncMinute{}},
	}
}

func (w *walFsyncSampler) due(now time.Time) bool {
	return w.out.Reason == "" && !now.Before(w.next)
}

func (w *walFsyncSampler) read(db pgStatsDB, at time.Time) {
	if w.next.IsZero() {
		w.next = at
	}
	if behind := at.Sub(w.next); behind >= 0 {
		w.next = w.next.Add(behind.Truncate(w.every) + w.every)
	}
	ctx, cancel := context.WithTimeout(context.Background(), pgLockReadTimeout)
	defer cancel()
	c, err := db.walFsyncs(ctx)
	switch {
	case err != nil:
		w.errs.add(err)
		w.last = nil
		return
	case c.rows == 0:
		w.out.Reason = "pg_stat_io holds no row of object wal: the server is older than PostgreSQL 18, whose pg_stat_io first counts the WAL's fsyncs"
		return
	case !c.timing:
		w.out.Reason = "track_wal_io_timing is off, so pg_stat_io's WAL fsync_time stays 0 and no fsync has a time"
		return
	}
	if last := w.last; last != nil && at.Sub(last.at) <= w.every+w.every/2 && c.fsyncs >= last.c.fsyncs && c.fsyncTimeMs >= last.c.fsyncTimeMs {
		m := walFsyncMinute{From: last.at.UTC(), To: at.UTC(), Fsyncs: c.fsyncs - last.c.fsyncs, FsyncTimeMs: c.fsyncTimeMs - last.c.fsyncTimeMs}
		if m.Fsyncs > 0 {
			m.MeanMs = new(m.FsyncTimeMs / float64(m.Fsyncs))
		}
		w.out.Minutes = append(w.out.Minutes, m)
	}
	w.last = &walFsyncRead{at: at, c: c}
}

func (w *walFsyncSampler) reading() walFsyncReading {
	w.out.Failures = w.errs.done()
	return w.out
}

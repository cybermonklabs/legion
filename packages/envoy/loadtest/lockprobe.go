package main

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type lockSample struct {
	at      time.Time
	pid     int32
	xact    time.Time
	state   string
	waitEv  string
	query   string
	waiters int
}

type lockProbe struct {
	samples []lockSample
	errors  int
}

const (
	commitOrderLockClassID uint32 = 1145656144
	commitOrderLockObjID   uint32 = 1096041288
)

const lockProbeQuery = `
with l as materialized (
  select pid, granted from pg_locks where locktype = 'advisory' and classid = $1 and objid = $2)
select coalesce(h.pid, 0), coalesce(h.xact_start, 'epoch'::timestamptz), coalesce(h.state, ''),
       coalesce(h.wait_event_type || ':' || h.wait_event, ''), coalesce(left(regexp_replace(h.query, '\s+', ' ', 'g'), 90), ''),
       (select count(*) from l where not l.granted)::int
from (select 1) one
left join (
  select a.pid, a.xact_start, a.state, a.wait_event_type, a.wait_event, a.query
  from l join pg_stat_activity a on a.pid = l.pid
  where l.granted
  limit 1) h on true`

const lockProbeInterval = time.Second

func (p *lockProbe) loop(ctx context.Context, url string, from, to time.Time, lg *log.Logger) {
	p.errors = pollPG(ctx, url, from, to, lockProbeInterval, "lockprobe", lg, func(ctx context.Context, conn *pgx.Conn) error {
		s := lockSample{at: time.Now()}
		if err := conn.QueryRow(ctx, lockProbeQuery, commitOrderLockClassID, commitOrderLockObjID).Scan(&s.pid, &s.xact, &s.state, &s.waitEv, &s.query, &s.waiters); err != nil {
			return err
		}
		p.samples = append(p.samples, s)
		return nil
	})
}

func holdDurations(samples []lockSample) []float64 {
	var holds []float64
	var cur *lockSample
	for i := range samples {
		s := &samples[i]
		if cur != nil && (s.pid != cur.pid || !s.xact.Equal(cur.xact)) {
			holds = append(holds, float64(s.at.Sub(cur.at))/1e6)
			cur = nil
		}
		if cur == nil && s.pid != 0 {
			cur = s
		}
	}
	return holds
}

type lockSummary struct {
	Samples       int           `json:"samples"`
	Errors        int           `json:"errors"`
	HeldFraction  float64       `json:"held_fraction"`
	Waiters       stat          `json:"waiters"`
	HoldMs        stat          `json:"hold_ms"`
	HoldsObserved int           `json:"holds_observed"`
	HolderDoing   []holderDoing `json:"holder_doing"`
}

type holderDoing struct {
	What  string  `json:"holder_doing"`
	Share float64 `json:"share_of_held_samples"`
}

func summarizeLock(samples []lockSample, failedReads int) lockSummary {
	out := lockSummary{Samples: len(samples), Errors: failedReads, HolderDoing: []holderDoing{}}
	if len(samples) == 0 {
		return out
	}
	held := 0
	var waiters []float64
	what := map[string]int{}
	for _, s := range samples {
		waiters = append(waiters, float64(s.waiters))
		if s.pid == 0 {
			continue
		}
		held++
		key := s.state
		if s.state == "active" {
			key = "active: " + s.query
		} else if s.waitEv != "" {
			key = s.state + " (" + s.waitEv + ")"
		}
		what[strings.TrimSpace(key)]++
	}
	holds := holdDurations(samples)
	out.HeldFraction = float64(held) / float64(len(samples))
	out.Waiters = mkStat(waiters)
	out.HoldMs = mkStat(holds)
	out.HoldsObserved = len(holds)
	for i, kv := range byCount(what) {
		if i == 12 {
			break
		}
		out.HolderDoing = append(out.HolderDoing, holderDoing{What: kv.k, Share: float64(kv.v) / float64(held)})
	}
	return out
}

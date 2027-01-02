package main

import (
	"net/http"
	"strings"
	"time"
)

type minuteFailures struct {
	Minute   time.Time `json:"minute"`
	Requests int       `json:"requests"`
	FiveXX   int       `json:"5xx"`
	Resets   int       `json:"resets"`
	Aborted  int       `json:"aborted"`
	Reads    *stat     `json:"reads_ms,omitempty"`
}

func minuteFailuresOf(ws, we time.Time, reqs []reqRec, writes []writeRec) []minuteFailures {
	n := int((we.Sub(ws) + time.Minute - 1) / time.Minute)
	if n <= 0 {
		return nil
	}
	out, reads := make([]minuteFailures, n), make([][]float64, n)
	for i := range out {
		out[i].Minute = ws.Add(time.Duration(i) * time.Minute).UTC()
	}
	minuteOf := func(startNs int64) int {
		return min(max(int(time.Unix(0, startNs).Sub(ws)/time.Minute), 0), n-1)
	}
	add := func(startNs int64, status int, transport bool, connFailure string) {
		m := &out[minuteOf(startNs)]
		m.Requests++
		switch {
		case transport && connFailure == connReset:
			m.Resets++
		case transport:
			m.Aborted++
		case status/100 == 5:
			m.FiveXX++
		}
	}
	for _, r := range reqs {
		add(r.at, r.status, r.transport, r.connFailure)
		if !r.transport && !r.cut && r.status < http.StatusBadRequest && strings.HasPrefix(r.route, http.MethodGet+" ") {
			i := minuteOf(r.at)
			reads[i] = append(reads[i], float64(r.latency)/1e6)
		}
	}
	for i, ms := range reads {
		if len(ms) > 0 {
			took := mkStat(ms)
			out[i].Reads = &took
		}
	}
	for _, w := range writes {
		if w.InWindow {
			add(w.Sent, w.Status, w.TransportErr != "", w.ConnFailure)
		}
	}
	return out
}

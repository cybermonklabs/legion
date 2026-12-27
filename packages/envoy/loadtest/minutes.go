package main

import (
	"time"
)

type minuteFailures struct {
	Minute   time.Time `json:"minute"`
	Requests int       `json:"requests"`
	FiveXX   int       `json:"5xx"`
	Resets   int       `json:"resets"`
	Aborted  int       `json:"aborted"`
}

func minuteFailuresOf(ws, we time.Time, reqs []reqRec, writes []writeRec) []minuteFailures {
	n := int((we.Sub(ws) + time.Minute - 1) / time.Minute)
	if n <= 0 {
		return nil
	}
	out := make([]minuteFailures, n)
	for i := range out {
		out[i].Minute = ws.Add(time.Duration(i) * time.Minute).UTC()
	}
	add := func(startNs int64, status int, transport bool, connFailure string) {
		i := min(max(int(time.Unix(0, startNs).Sub(ws)/time.Minute), 0), n-1)
		m := &out[i]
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
	}
	for _, w := range writes {
		if w.InWindow {
			add(w.Sent, w.Status, w.TransportErr != "", w.ConnFailure)
		}
	}
	return out
}

package main

import (
	"time"
)

// minuteFailures is one minute of the measured window, counted from the run's own requests: those
// that began in it (every request and event write the run sent in the window), the 5xx answers
// among them, and those that got no complete answer: Resets where the connection was reset or
// closed under the request (connFailureOf's reset), Aborted for every other cause (a refused or
// timed-out connect, a response past the client's timeout). A rollout that drops a request shows
// in the minute it began in.
type minuteFailures struct {
	Minute   time.Time `json:"minute"`
	Requests int       `json:"requests"`
	FiveXX   int       `json:"5xx"`
	Resets   int       `json:"resets"`
	Aborted  int       `json:"aborted"`
}

// minuteFailuresOf counts reqs and the in-window writes by the minute of the window from ws to we
// each began in, one entry for each minute, the last one shorter where the window is not whole
// minutes. A request that began a moment outside the window (its arrival was in it) counts in the
// window's first or last minute.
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

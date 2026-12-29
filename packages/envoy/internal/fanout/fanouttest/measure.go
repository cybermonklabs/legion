package fanouttest

import (
	"fmt"
	"time"
)

// The windows of the day the measurement judges, by the messages' stored times in the day.
const (
	DayWindow           = "day"
	Busiest15mWindow    = "busiest_15m"
	Busiest2mWindow     = "busiest_2m"
	BusiestMinuteWindow = "busiest_minute"
)

// The pace a slice must keep (R12, spec-v105's "Values"): 290 messages a second over the whole
// day and its busiest 15 minutes, 700 over its busiest two minutes, and over each of them ten
// times the copies a second the listener's sessions had on the day.
const (
	SustainedMessagesASecond = 290
	BusiestMessagesASecond   = 700
	CopiesTimes              = 10
)

// Window is a span of the day: its messages, the log numbers that bound them in the rig (the
// number before its first message, 0 for the start of the run, and its last message's) and the
// copies the listener's sessions had in it, by slice.
type Window struct {
	Name              string    `json:"name"`
	From              time.Time `json:"from"`
	Seconds           float64   `json:"seconds"`
	PrevSeq           uint64    `json:"prev_seq"`
	LastSeq           uint64    `json:"last_seq"`
	Messages          int64     `json:"messages"`
	RealCopies        int64     `json:"real_copies"`
	RealCopiesBySlice []int64   `json:"real_copies_by_slice"`
	MessagesBar       float64   `json:"messages_bar"`
}

// Busiest is the first span of the times, nondecreasing, that holds the most of them within span:
// the indexes of its first and last.
func Busiest(times []int64, span int64) (first, last int) {
	last = -1
	j := 0
	for i := range times {
		for j < len(times) && times[j] < times[i]+span {
			j++
		}
		if j-1-i > last-first {
			first, last = i, j-1
		}
	}
	return first, last
}

// Windows are the whole of what l loaded, its busiest 15 minutes, its busiest two minutes and its
// busiest whole minute, each with the real copies of each of slices slices, sliceOf placing a
// session.
func Windows(l *Loaded, sliceOf func(string) int, slices int) []Window {
	sliceOfSession := make([]int, len(l.Header.Sessions))
	for i, s := range l.Header.Sessions {
		sliceOfSession[i] = sliceOf(s)
	}
	window := func(name string, first, last int, from time.Time, seconds, bar float64) Window {
		w := Window{Name: name, From: from.UTC(), Seconds: seconds, MessagesBar: bar, RealCopiesBySlice: make([]int64, slices)}
		if last < first {
			return w
		}
		if first > 0 {
			w.PrevSeq = l.Seqs[first] - 1
		}
		w.LastSeq = l.Seqs[last]
		w.Messages = int64(last - first + 1)
		for _, to := range l.To[l.ToStart[first]:l.ToStart[last+1]] {
			w.RealCopies++
			w.RealCopiesBySlice[sliceOfSession[to]]++
		}
		return w
	}
	n := len(l.Times)
	day := window(DayWindow, 0, n-1, l.Header.From, l.End.Sub(l.Header.From).Seconds(), SustainedMessagesASecond)
	day.PrevSeq = 0
	windows := []Window{day}
	for _, span := range []struct {
		name string
		span time.Duration
		bar  float64
	}{{Busiest15mWindow, 15 * time.Minute, SustainedMessagesASecond}, {Busiest2mWindow, 2 * time.Minute, BusiestMessagesASecond}} {
		first, last := Busiest(l.Times, int64(span.span))
		from := l.Header.From
		if last >= first {
			from = time.Unix(0, l.Times[first])
		}
		windows = append(windows, window(span.name, first, last, from, span.span.Seconds(), span.bar))
	}
	bestFirst, bestLast := 0, -1
	for i := 0; i < n; {
		minute := time.Unix(0, l.Times[i]).Truncate(time.Minute)
		j := i
		for j < n && time.Unix(0, l.Times[j]).Truncate(time.Minute).Equal(minute) {
			j++
		}
		if j-1-i > bestLast-bestFirst {
			bestFirst, bestLast = i, j-1
		}
		i = j
	}
	from := l.Header.From
	if bestLast >= bestFirst {
		from = time.Unix(0, l.Times[bestFirst]).Truncate(time.Minute)
	}
	return append(windows, window(BusiestMinuteWindow, bestFirst, bestLast, from, 60, 0))
}

// MarkPass is when a slice's place passed a log number, in seconds from the start of the run, and
// the copies it had written for the log up to that number.
type MarkPass struct {
	Seq     uint64  `json:"seq"`
	Seconds float64 `json:"seconds"`
	Copies  int64   `json:"copies"`
}

// Measured is a window as the run read it: the seconds the run took over it (-1 where it never
// passed its last message), its messages and copies a second, and the bars they are judged by.
type Measured struct {
	Window              string  `json:"window"`
	Seconds             float64 `json:"seconds"`
	MessagesPerSecond   float64 `json:"messages_per_second"`
	MessagesBar         float64 `json:"messages_bar"`
	Copies              int64   `json:"copies"`
	CopiesPerSecond     float64 `json:"copies_per_second"`
	RealCopiesPerSecond float64 `json:"real_copies_per_second"`
	CopiesBar           float64 `json:"copies_bar"`
	Pass                bool    `json:"pass"`
}

// Measure is w as passes record it, its copies judged against ten times realCopies over the
// window's length in the day.
func Measure(w Window, realCopies int64, passes map[uint64]MarkPass) Measured {
	m := Measured{Window: w.Name, Seconds: -1, MessagesBar: w.MessagesBar, RealCopiesPerSecond: float64(realCopies) / w.Seconds}
	m.CopiesBar = CopiesTimes * m.RealCopiesPerSecond
	start := MarkPass{}
	if w.PrevSeq != 0 {
		var ok bool
		if start, ok = passes[w.PrevSeq]; !ok || start.Seconds < 0 {
			return m
		}
	}
	end, ok := passes[w.LastSeq]
	if !ok || end.Seconds < 0 {
		return m
	}
	m.Seconds = max(end.Seconds-start.Seconds, 1e-6)
	m.MessagesPerSecond = float64(w.Messages) / m.Seconds
	m.Copies = end.Copies - start.Copies
	m.CopiesPerSecond = float64(m.Copies) / m.Seconds
	m.Pass = m.MessagesPerSecond >= m.MessagesBar && m.CopiesPerSecond >= m.CopiesBar
	return m
}

// Judged is a run measured over each window, for each slice and for the replica, and every bar it
// missed. The replica passes a log number when its slowest slice does, and has written every
// slice's copies by then.
type Judged struct {
	Slices   [][]Measured `json:"slices"`
	Replica  []Measured   `json:"replica"`
	Failures []string     `json:"failures"`
}

// Judge measures run over windows; a window with no bar of messages is reported and not judged.
func Judge(windows []Window, run ReplicaRun) Judged {
	var j Judged
	replica := map[uint64]MarkPass{}
	for _, s := range run.Slices {
		passes := map[uint64]MarkPass{}
		for _, m := range s.Marks {
			passes[m.Seq] = m
			r, seen := replica[m.Seq]
			switch {
			case !seen:
				r = m
			case r.Seconds < 0 || m.Seconds < 0:
				r.Seconds = -1
			default:
				r.Seconds = max(r.Seconds, m.Seconds)
				r.Copies += m.Copies
			}
			replica[m.Seq] = r
		}
		var measured []Measured
		for _, w := range windows {
			m := Measure(w, w.RealCopiesBySlice[s.Slice], passes)
			if w.MessagesBar > 0 && !m.Pass {
				j.Failures = append(j.Failures, fmt.Sprintf("slice %d %s: %s", s.Slice, w.Name, missed(m)))
			}
			measured = append(measured, m)
		}
		if !s.Done {
			j.Failures = append(j.Failures, fmt.Sprintf("slice %d did not pass the log's end in %.0f s: %s", s.Slice, s.Seconds, s.Err))
		}
		j.Slices = append(j.Slices, measured)
	}
	for _, w := range windows {
		m := Measure(w, w.RealCopies, replica)
		if w.MessagesBar > 0 && !m.Pass {
			j.Failures = append(j.Failures, fmt.Sprintf("replica %s: %s", w.Name, missed(m)))
		}
		j.Replica = append(j.Replica, m)
	}
	return j
}

func missed(m Measured) string {
	if m.Seconds < 0 {
		return "its last message was never passed"
	}
	return fmt.Sprintf("%.1f messages a second against %.0f, %.1f copies a second against %.1f", m.MessagesPerSecond, m.MessagesBar, m.CopiesPerSecond, m.CopiesBar)
}

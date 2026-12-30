package fanouttest

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The pace a slice must keep (R12, spec-v105's "Values"): 290 messages a second over the day and its
// busiest 15 minutes, 700 over its busiest two minutes, and over the day ten times the copies a second
// the listener's sessions had.
const (
	SustainedMessagesASecond = 290
	BusiestMessagesASecond   = 700
	CopiesTimes              = 10
)

// The times a load that keeps the day's pace is judged by, each from when the log stored a message.
const (
	// CopyWithin and ReadWithin hold for all but LateShare of a slice's copies and reads.
	CopyWithin = 2 * time.Second
	ReadWithin = 2 * time.Second
	LateShare  = 0.01
	// LostAfter is how long after the window's last message a copy is taken as lost.
	LostAfter = 5 * time.Minute
	// DayWithin is how long after its first message of the whole day a slice may store its last copy: a
	// tenth of the day, which is CopiesTimes its real copies a second.
	DayWithin = 24 * time.Hour / CopiesTimes
	// SentWithin is how long after its time a message may be sent, and LoggedWithin how long after it was
	// sent the log may store it, for all but LateShare of the window's messages.
	SentWithin   = time.Second
	LoggedWithin = time.Second
	// QuietAfter is how long without mail makes a session quiet. The copy of the message that ends such a
	// time on the day is left out of CopyWithin, since the program writes few of them at once.
	QuietAfter = 2 * time.Minute
)

// Lateness is how long each of some copies, messages or reads took, in seconds.
type Lateness struct {
	Sessions int     `json:"sessions"`
	Copies   int64   `json:"copies"`
	Late     int64   `json:"late"`
	Median   float64 `json:"median"`
	P99      float64 `json:"p99"`
	Most     float64 `json:"most"`
}

// Share is the share of the copies that were late.
func (l Lateness) Share() float64 {
	if l.Copies == 0 {
		return 0
	}
	return float64(l.Late) / float64(l.Copies)
}

// Reads are a slice's reads of the window's messages: how many a second from the first that it has to
// the last, how many it had, and how many seconds after the log stored each the slice had it.
type Reads struct {
	Messages  int64   `json:"messages"`
	Had       int64   `json:"had"`
	PerSecond float64 `json:"per_second"`
	Late      int64   `json:"late"`
	P99       float64 `json:"p99"`
	Most      float64 `json:"most"`
}

// SliceJudged is one slice over the window.
type SliceJudged struct {
	Slice int   `json:"slice"`
	Reads Reads `json:"reads"`
	// PlaceSeconds is how long the slice's place took from the window's first message to its last.
	PlaceSeconds float64 `json:"place_seconds"`
	// Judged are the copies the slice is judged by, and LeftOut those that the day's record leaves out.
	// Whole are both. In a burst none of the three holds the copies to the sessions that get an event of
	// the fault, which are Flooded.
	Judged  Lateness `json:"judged"`
	LeftOut Lateness `json:"left_out"`
	Whole   Lateness `json:"whole"`
	Flooded Lateness `json:"flooded"`
	// Held are the copies that the program itself takes as ones to quiet sessions, by the time its own
	// newest copy to the session was stored, and HeldJudged those of them that are Judged.
	Held       int64 `json:"held"`
	HeldJudged int64 `json:"held_judged"`
	// Omitted are the LeftOut whose session rested only because the load leaves out the fault's events.
	Omitted int64 `json:"omitted"`
	// Waiting are the judged copies that were not stored CopyWithin after their message when the run was
	// stopped.
	Waiting int64 `json:"waiting"`
	// BusiestMinute is the most copies that a whole or begun minute from the window's first copy stored.
	BusiestMinute int64 `json:"busiest_minute"`
	// CopiesPerSecond runs from when the slice has its first message to its last stored copy.
	CopiesPerSecond     float64 `json:"copies_per_second"`
	RealCopiesPerSecond float64 `json:"real_copies_per_second"`
}

// SessionJudged is one session's copies and how often it was marked behind.
type SessionJudged struct {
	Session string `json:"session"`
	Slice   int    `json:"slice"`
	Flooded bool   `json:"flooded"`
	Marked  int64  `json:"marked"`
	Lateness
}

// Copies are the copies the window owes against those that ENVOY_MAILBOXES holds.
type Copies struct {
	Owed       int64 `json:"owed"`
	Stored     int64 `json:"stored"`
	Missing    int64 `json:"missing"`
	TooLate    int64 `json:"too_late"`
	Doubled    int64 `json:"doubled"`
	OutOfOrder int64 `json:"out_of_order"`
	// Unowed are stored entries that the listener's sessions did not get on the day.
	Unowed   int64    `json:"unowed"`
	Examples []string `json:"examples"`
}

// Judged is a run measured from its stores and its replica's record.
type Judged struct {
	Copies Copies `json:"copies"`
	// Slices count each time of a copy and of a read from when the log stored the message, and
	// SlicesFromSent, for a load that keeps the day's pace, from when the loader sent it.
	Slices         []SliceJudged `json:"slices"`
	SlicesFromSent []SliceJudged `json:"slices_from_sent,omitempty"`
	// Lead are the copies of the messages before the window, which are not judged.
	Lead Copies `json:"lead"`
	// Messages are the window's messages in all sets. Sent is how long after its time each message was
	// sent, taken once for all sets, and Logged how long after that the log stored it in each set.
	Messages int64    `json:"messages"`
	Sent     Lateness `json:"sent"`
	Logged   Lateness `json:"logged"`
	// CopiesPerSecond runs from the first message that a slice has to the last stored copy.
	CopiesPerSecond float64 `json:"copies_per_second"`
	FloodedSessions int     `json:"flooded_sessions"`
	OtherSessions   int     `json:"other_sessions"`
	FloodedMarked   int     `json:"flooded_marked"`
	OthersMarked    int     `json:"others_marked"`
	// Named are the flooded sessions, and each other session with more than LateShare of its copies late.
	Named []SessionJudged `json:"named"`
	// Failures are the bars missed by the times from the log, and FailuresFromSent by those from the loader.
	Failures         []string `json:"failures"`
	FailuresFromSent []string `json:"failures_from_sent,omitempty"`
	// SentLate says that the loader was not on time, and LoggedLate that the log stored the messages late,
	// each where it was so in a load that keeps the day's pace and is judged.
	SentLate   string `json:"sent_late,omitempty"`
	LoggedLate string `json:"logged_late,omitempty"`
}

// JudgedCopy is one stored copy as the judge took it, for the run's raw record.
type JudgedCopy struct {
	StoredCopy
	Slice int
	// SentAt is when the loader sent the message, in nanoseconds since 1970, or 0.
	SentAt int64
	// Lead is a copy of a message before the window, LeftOut one that the day's record leaves out, and
	// Held one that the program took as a copy to a quiet session.
	Lead, Flooded, LeftOut, Omitted, Held bool
}

func percentile(sorted []float64, share float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(0, int(math.Ceil(share*float64(len(sorted))))-1)]
}

func lateness(copies []JudgedCopy, fromSent bool, take func(JudgedCopy) bool) Lateness {
	var took []float64
	sessions := map[string]bool{}
	for _, c := range copies {
		if c.Lead || !take(c) {
			continue
		}
		from := c.LogTime
		if fromSent {
			from = c.SentAt
		}
		took = append(took, time.Duration(c.StoredAt-from).Seconds())
		sessions[c.Session] = true
	}
	l := latenessOf(took, CopyWithin)
	l.Sessions = len(sessions)
	return l
}

func latenessOf(took []float64, within time.Duration) Lateness {
	slices.Sort(took)
	l := Lateness{Copies: int64(len(took)), Median: percentile(took, 0.5), P99: percentile(took, 1-LateShare), Most: percentile(took, 1)}
	for _, seconds := range took {
		if seconds > within.Seconds() {
			l.Late++
		}
	}
	return l
}

type owedCopies struct {
	seqs            []uint64
	rested, omitted map[uint64]bool
}

// owedTo is each session's copies of the load by the log numbers of their messages, in order, with
// those that the day's record leaves out, and which sessions get an event of the fault in the window.
func owedTo(w *Window) (copies map[string]*owedCopies, flooded map[string]bool) {
	copies, flooded = map[string]*owedCopies{}, map[string]bool{}
	first, _ := w.Bounds()
	w.each(func(r WindowRecord, at uint64) {
		fault := at >= first && FaultEvent(r.Message.Subject)
		for i, to := range r.Message.To {
			for set := range w.Arrangement.Sets {
				session := SetName(w.Sessions[to], set, w.Arrangement.Sets)
				owed := copies[session]
				if owed == nil {
					owed = &owedCopies{rested: map[uint64]bool{}, omitted: map[uint64]bool{}}
					copies[session] = owed
				}
				seq := at + uint64(set)
				owed.seqs = append(owed.seqs, seq)
				if r.Rested[i] {
					owed.rested[seq] = true
				}
				if r.Omitted[i] {
					owed.omitted[seq] = true
				}
				if fault {
					flooded[session] = true
				}
			}
		}
	})
	return copies, flooded
}

func (c *Copies) example(format string, args ...any) {
	if len(c.Examples) < 20 {
		c.Examples = append(c.Examples, fmt.Sprintf(format, args...))
	}
}

// judge is a run under judgement.
type judge struct {
	w           *Window
	l           *Loaded
	run         ReplicaRun
	first, last uint64
	// stop is when a run that did not reach its end was stopped, in nanoseconds since 1970, or 0.
	stop int64
	// sent is when the loader sent each number of the log, in nanoseconds since 1970.
	sent map[uint64]int64
	out  Judged
	by   []sliceCopies
}

type sliceCopies struct {
	stored []JudgedCopy
	// owed are the window's copies, judged those of them that the slice is judged by, and due those of the
	// judged ones whose messages the log had stored when the run was stopped.
	owed, judged, due int64
	// waiting are the due copies that were not stored CopyWithin after their messages at the stop, by the
	// times from the log and from the loader.
	waiting, waitingFromSent int64
}

// Judge measures a run of the window that l loaded: each owed copy against the stored ones, and the
// times against the arrangement's bars. known is when each session got its newest copy before the run.
// For a run that was stopped it takes a bar as missed only where nothing after the stop could have kept
// it, or, where the replica stopped itself for its memory, where the bar was missed by then.
func Judge(w *Window, l *Loaded, run ReplicaRun, stored []StoredCopy, known map[string]int64) (Judged, []JudgedCopy) {
	j := &judge{w: w, l: l, run: run, by: make([]sliceCopies, native.FanoutSlices), sent: map[uint64]int64{}}
	j.first, j.last = w.Bounds()
	j.out.Messages = (w.Messages - w.LeadMessages) * int64(w.Arrangement.Sets)
	switch {
	case run.StoppedAt != 0:
		j.stop = run.Started.UnixNano() + run.StoppedAt
	case run.Stopped != "":
		j.stop = l.Ended.UnixNano()
	}
	for i, first := range l.Seqs {
		for set := range uint64(w.Arrangement.Sets) {
			if i < len(l.Sent) {
				j.sent[first+set] = l.Began.UnixNano() + l.Sent[i]
			}
		}
	}
	j.judgePace()
	j.judgeSessions(stored, known)
	j.out.FailuresFromSent = slices.Clone(j.out.Failures)
	var all []JudgedCopy
	began, ended := int64(math.MaxInt64), int64(0)
	for _, s := range run.Slices {
		o, from, to := j.judgeSlice(s, false)
		j.out.Slices = append(j.out.Slices, o)
		j.out.Failures = append(j.out.Failures, j.misses(o, s, false)...)
		if to > 0 {
			began, ended = min(began, from), max(ended, to)
		}
		if w.Arrangement.Paced {
			o, _, _ = j.judgeSlice(s, true)
			j.out.SlicesFromSent = append(j.out.SlicesFromSent, o)
			j.out.FailuresFromSent = append(j.out.FailuresFromSent, j.misses(o, s, true)...)
		}
	}
	for _, by := range j.by {
		all = append(all, by.stored...)
	}
	if ended > began {
		j.out.CopiesPerSecond = float64(j.out.Copies.Stored) / time.Duration(ended-began).Seconds()
	}
	return j.out, all
}

// loggedAt is when the log stored its number seq, where the replica recorded it.
func (j *judge) loggedAt(seq uint64) (int64, bool) {
	if j.run.TimesFrom == 0 || seq < j.run.TimesFrom || seq-j.run.TimesFrom >= uint64(len(j.run.LogTimes)) {
		return 0, false
	}
	return j.run.Started.UnixNano() + j.run.LogTimes[seq-j.run.TimesFrom], true
}

// judgePace measures the loader against the day's pace, and the log against the loader. Of a run that
// was stopped only the messages due before the stop count for the loader.
func (j *judge) judgePace() {
	a := j.w.Arrangement
	if !a.Paced {
		return
	}
	var sentAfter, loggedAfter []float64
	index := 0
	j.w.each(func(r WindowRecord, at uint64) {
		i := index
		index++
		if at < j.first {
			return
		}
		due := j.l.Began.Add(r.Message.Time.Sub(j.w.Start)).UnixNano()
		if i >= len(j.l.Sent) {
			if j.stop != 0 && due < j.stop {
				sentAfter = append(sentAfter, time.Duration(j.stop-due).Seconds())
			}
			return
		}
		sent := j.l.Began.UnixNano() + j.l.Sent[i]
		if j.stop == 0 || due < j.stop {
			sentAfter = append(sentAfter, time.Duration(sent-due).Seconds())
		}
		for set := range uint64(a.Sets) {
			if logged, ok := j.loggedAt(at + set); ok {
				loggedAfter = append(loggedAfter, time.Duration(logged-sent).Seconds())
			}
		}
	})
	j.out.Sent, j.out.Logged = latenessOf(sentAfter, SentWithin), latenessOf(loggedAfter, LoggedWithin)
	if a.Bars == NoBars {
		return
	}
	if j.out.Sent.Share() > LateShare {
		j.out.SentLate = fmt.Sprintf("the loader sent %d of the window's %d messages more than %s after their time, above %.0f%%", j.out.Sent.Late, j.out.Sent.Copies, SentWithin, 100*LateShare)
	}
	if float64(j.out.Logged.Late) > LateShare*float64(j.out.Messages) {
		j.out.LoggedLate = fmt.Sprintf("the log stored %d of the window's %d messages more than %s after they were sent, above %.0f%%", j.out.Logged.Late, j.out.Messages, LoggedWithin, 100*LateShare)
	}
}

// deadline is the last time at which the slice's copies count, or 0 where none is known.
func (j *judge) deadline(slice int) int64 {
	switch {
	case j.w.Arrangement.Bars == RateBars:
		for _, s := range j.run.Slices {
			if had := passOf(s, j.first).Had; s.Slice == slice && had >= 0 {
				return j.run.Started.UnixNano() + int64(had*float64(time.Second)) + DayWithin.Nanoseconds()
			}
		}
	case j.w.Arrangement.Paced:
		if last, ok := j.loggedAt(j.last); ok {
			return last + LostAfter.Nanoseconds()
		}
	}
	return 0
}

func (j *judge) judgeSessions(stored []StoredCopy, known map[string]int64) {
	a := j.w.Arrangement
	want, flooded := owedTo(j.w)
	bySession := map[string][]StoredCopy{}
	for _, c := range stored {
		bySession[c.Session] = append(bySession[c.Session], c)
	}
	marked := map[string]int64{}
	for _, s := range j.run.Slices {
		for session, times := range s.MarkedBehind {
			marked[session] = times
		}
	}
	for _, session := range sortedSessions(want, bySession) {
		slice := topology.FanoutSliceOf(session)
		by, deadline := &j.by[slice], j.deadline(slice)
		owed := want[session]
		if owed == nil {
			owed = &owedCopies{}
		}
		count := func(seq uint64) *Copies {
			if seq < j.first {
				return &j.out.Lead
			}
			return &j.out.Copies
		}
		judged := func(seq uint64) bool {
			return seq >= j.first && !owed.rested[seq] && (a.Bars != BurstBars || !flooded[session])
		}
		seen := map[uint64]bool{}
		newest, before := uint64(0), known[session]
		var copies []JudgedCopy
		for _, c := range bySession[session] {
			_, isOwed := slices.BinarySearch(owed.seqs, c.LogSeq)
			of := count(c.LogSeq)
			switch {
			case c.Kind != native.SessionMailCopyKindMessage || !isOwed:
				of.Unowed++
				of.example("%s of slice %d holds a %s of %d at %d, which the day does not owe it", session, slice, c.Kind, c.LogSeq, c.Seq)
				before = c.StoredAt
				continue
			case seen[c.LogSeq]:
				of.Doubled++
				of.example("%s of slice %d holds a second copy of %d at %d", session, slice, c.LogSeq, c.Seq)
				continue
			case c.LogSeq < newest:
				of.OutOfOrder++
				of.example("%s of slice %d holds the copy of %d at %d, after that of %d", session, slice, c.LogSeq, c.Seq, newest)
			}
			if deadline != 0 && c.StoredAt > deadline {
				of.TooLate++
				of.example("%s of slice %d got the copy of %d at %d, %.1f s after the last time for one", session, slice, c.LogSeq, c.Seq, time.Duration(c.StoredAt-deadline).Seconds())
			}
			of.Stored++
			seen[c.LogSeq], newest = true, max(newest, c.LogSeq)
			copies = append(copies, JudgedCopy{StoredCopy: c, Slice: slice, SentAt: j.sent[c.LogSeq], Lead: c.LogSeq < j.first, Flooded: flooded[session],
				LeftOut: owed.rested[c.LogSeq], Omitted: owed.omitted[c.LogSeq], Held: before == 0 || c.LogTime-before > QuietAfter.Nanoseconds()})
			before = c.StoredAt
		}
		inWindow := int64(0)
		for _, seq := range owed.seqs {
			of := count(seq)
			of.Owed++
			if seq >= j.first {
				inWindow++
			}
			if judged(seq) {
				by.judged++
			}
			logged, isLogged := j.loggedAt(seq)
			due := isLogged && (j.stop == 0 || logged <= j.stop)
			if judged(seq) && due {
				by.due++
			}
			if seen[seq] {
				continue
			}
			of.Missing++
			of.example("%s of slice %d has no copy of %d", session, slice, seq)
			if judged(seq) && due && j.stop != 0 {
				if j.stop-logged > CopyWithin.Nanoseconds() {
					by.waiting++
				}
				if j.stop-j.sent[seq] > CopyWithin.Nanoseconds() {
					by.waitingFromSent++
				}
			}
		}
		by.owed += inWindow
		by.stored = append(by.stored, copies...)
		if inWindow == 0 {
			continue
		}
		if flooded[session] {
			j.out.FloodedSessions++
			if marked[session] > 0 {
				j.out.FloodedMarked++
			}
		} else {
			j.out.OtherSessions++
			if marked[session] > 0 {
				j.out.OthersMarked++
			}
		}
		of := SessionJudged{Session: session, Slice: slice, Flooded: flooded[session], Marked: marked[session],
			Lateness: lateness(copies, false, func(c JudgedCopy) bool { return c.Flooded || !c.LeftOut })}
		if of.Flooded || of.Marked > 0 || of.Share() > LateShare {
			j.out.Named = append(j.out.Named, of)
		}
	}
	for _, missed := range []struct {
		n    int64
		what string
	}{{j.out.Copies.Missing, "were not stored"}, {j.out.Copies.TooLate, "were stored too late"}, {j.out.Copies.Doubled, "were stored twice"}, {j.out.Copies.OutOfOrder, "were stored out of order"}} {
		if missed.n > 0 && (j.stop == 0 || missed.what != "were not stored") {
			j.out.Failures = append(j.out.Failures, fmt.Sprintf("%d of %d copies %s", missed.n, j.out.Copies.Owed, missed.what))
		}
	}
}

// judgeSlice measures the slice, and gives when it had its first message and stored its last copy, in
// nanoseconds since 1970.
func (j *judge) judgeSlice(s SliceRun, fromSent bool) (o SliceJudged, from, to int64) {
	a, by := j.w.Arrangement, j.by[s.Slice]
	o = SliceJudged{Slice: s.Slice, RealCopiesPerSecond: float64(by.owed) / a.Span.Seconds(), Waiting: by.waiting}
	if fromSent {
		o.Waiting = by.waitingFromSent
	}
	j.measureReads(&o, s, fromSent)
	outside := func(c JudgedCopy) bool { return a.Bars == BurstBars && c.Flooded }
	o.Judged = lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !outside(c) && !c.LeftOut })
	o.LeftOut = lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !outside(c) && c.LeftOut })
	o.Whole = lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !outside(c) })
	o.Flooded = lateness(by.stored, fromSent, func(c JudgedCopy) bool { return c.Flooded })
	var times []int64
	for _, c := range by.stored {
		if c.Lead {
			continue
		}
		times = append(times, c.StoredAt)
		if outside(c) {
			continue
		}
		if c.Omitted {
			o.Omitted++
		}
		if c.Held {
			o.Held++
			if !c.LeftOut {
				o.HeldJudged++
			}
		}
	}
	first, last := passOf(s, j.first), passOf(s, j.last)
	if first.Seconds >= 0 && last.Seconds >= 0 {
		o.PlaceSeconds = last.Seconds - first.Seconds
	}
	if first.Had < 0 || len(times) == 0 {
		return o, 0, 0
	}
	slices.Sort(times)
	minutes := map[int64]int64{}
	for _, at := range times {
		minutes[(at-times[0])/time.Minute.Nanoseconds()]++
	}
	for _, copies := range minutes {
		o.BusiestMinute = max(o.BusiestMinute, copies)
	}
	from = j.run.Started.Add(time.Duration(first.Had * float64(time.Second))).UnixNano()
	to = times[len(times)-1]
	o.CopiesPerSecond = float64(len(times)) / max(time.Duration(to-from).Seconds(), 1e-6)
	return o, from, to
}

func (j *judge) misses(o SliceJudged, s SliceRun, fromSent bool) []string {
	a, by := j.w.Arrangement, j.by[s.Slice]
	var failures []string
	miss := func(format string, args ...any) {
		failures = append(failures, fmt.Sprintf("slice %d ", o.Slice)+fmt.Sprintf(format, args...))
	}
	since := "stored"
	if fromSent {
		since = "sent"
	}
	itself := j.run.StoppedAt != 0
	if j.stop == 0 || itself && o.Reads.Had > 1 {
		if o.Reads.PerSecond < a.ReadBar {
			miss("read %.1f messages a second, want at least %.0f", o.Reads.PerSecond, a.ReadBar)
		}
	}
	reads, copies := o.Reads.Messages, by.judged
	if itself {
		reads, copies = 0, by.due
		for seq := j.first; seq <= j.last; seq++ {
			if logged, ok := j.loggedAt(seq); ok && logged <= j.stop {
				reads++
			}
		}
	}
	if a.Bars == BurstBars && float64(o.Reads.Late) > LateShare*float64(reads) {
		miss("had %d of %d messages more than %s after they were %s, or not at all, want at most %.0f%%", o.Reads.Late, reads, ReadWithin, since, 100*LateShare)
	}
	if late := o.Judged.Late + o.Waiting; (a.Bars == CopyBars || a.Bars == BurstBars) && float64(late) > LateShare*float64(copies) {
		miss("stored %d of %d judged copies more than %s after their messages were %s, want at most %.0f%%", late, copies, CopyWithin, since, 100*LateShare)
	}
	if j.stop == 0 && (!s.Done || s.Err != "") {
		miss("did not pass the log's end in %.0f s: %s", s.Seconds, s.Err)
	}
	return failures
}

// measureReads takes a message that the slice never had as a late read, and of a run that was stopped
// only one that was stored ReadWithin before the stop.
func (j *judge) measureReads(o *SliceJudged, s SliceRun, fromSent bool) {
	o.Reads.Messages = j.out.Messages
	first, last := passOf(s, j.first).Had, passOf(s, j.last).Had
	if first >= 0 && last >= 0 {
		o.Reads.Had = o.Reads.Messages
	}
	if len(s.Reads) > 0 {
		var took []float64
		never := int64(0)
		o.Reads.Had = 0
		j.w.each(func(_ WindowRecord, at uint64) {
			if at < j.first {
				return
			}
			for set := range uint64(j.w.Arrangement.Sets) {
				i := at + set - j.run.TimesFrom
				from, ok := j.loggedAt(at + set)
				if fromSent {
					from = j.sent[at+set]
				}
				switch {
				case i < uint64(len(s.Reads)):
					o.Reads.Had++
					last = time.Duration(s.Reads[i]).Seconds()
					took = append(took, time.Duration(j.run.Started.UnixNano()+s.Reads[i]-from).Seconds())
				case j.stop == 0 || ok && j.stop-from > ReadWithin.Nanoseconds():
					never++
				}
			}
		})
		l := latenessOf(took, ReadWithin)
		o.Reads.Late, o.Reads.P99, o.Reads.Most = l.Late+never, l.P99, l.Most
	}
	if first >= 0 && last > first {
		o.Reads.PerSecond = float64(o.Reads.Had) / (last - first)
	}
}

func passOf(s SliceRun, seq uint64) MarkPass {
	for _, m := range s.Marks {
		if m.Seq == seq {
			return m
		}
	}
	return MarkPass{Seq: seq, Had: -1, Seconds: -1}
}

func sortedSessions(want map[string]*owedCopies, stored map[string][]StoredCopy) []string {
	var sessions []string
	for session := range want {
		sessions = append(sessions, session)
	}
	for session := range stored {
		if want[session] == nil {
			sessions = append(sessions, session)
		}
	}
	slices.Sort(sessions)
	return sessions
}

// MarkPass is when a slice had a message and when its place passed it, each in seconds from the start
// of the run and -1 where it never did, and the copies it had written for the log up to it.
type MarkPass struct {
	Seq     uint64  `json:"seq"`
	Had     float64 `json:"had"`
	Seconds float64 `json:"seconds"`
	Copies  int64   `json:"copies"`
}

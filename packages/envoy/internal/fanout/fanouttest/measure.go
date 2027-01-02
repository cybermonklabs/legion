package fanouttest

import (
	"bytes"
	"encoding/json"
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
	// SentWithin is how long after its time a message may be sent, and LoggedWithin how long after
	// the loader was ready to send it the log may store it, for all but LateShare of the window's messages.
	SentWithin   = time.Second
	LoggedWithin = time.Second
	// QuietAfter is how long without mail makes a session quiet. The copy of the message that ends such a
	// time on the day is left out of CopyWithin, since the program writes few of them at once.
	QuietAfter = 2 * time.Minute
)

// ClocksWithin is the most by which two of a run's machines' clocks can differ for that to count against the
// run. Above it their difference is taken off each time that two of them made.
const ClocksWithin = 100 * time.Millisecond

// MostBodyBytes is the most that the text of an ordinary copy may take, written as a JSON string and without
// the envelope's github_body. The copy of a longer one is the notice too_large.
//
// Judge measures it with none of fan-out's code, so that a fault there shows. It makes the loader's text again,
// which holds no github_body and is as long in each set, and only where the text would be over the limit if JSON
// wrote each of its bytes in the longest form. A message that the loader cannot make is in no log.
const MostBodyBytes = 1_000_000

const longestEscape = len(`\u0000`)

const noClocks = 1000 * 24 * time.Hour

// Terms are what the rules ask of a run beside its times. StoresOnly is a play beside services that no harness
// asks anything: only the log and the mailboxes tell what fan-out did. Fan-out has not just started there, so the
// time before the window counts as the window does, but for CopyWithin. Hosts, where it is set, holds the rights
// that each session's copies must have, in place of FixtureContext, and when each was at its host. Stop, where it
// is set, is a server's stop during the load, which changes no rule.
type Terms struct {
	Apart      time.Duration
	NoClocks   bool
	OneLeader  bool
	ByHand     time.Time
	LogRead    bool
	StoresOnly bool
	Hosts      *Hosts
	Stop       *ServerStop
}

func (t Terms) slack(oneClock bool) time.Duration {
	switch {
	case oneClock:
		return 0
	case t.NoClocks:
		return -noClocks
	case t.Apart > ClocksWithin:
		return -t.Apart
	}
	return t.Apart
}

// Lateness is how long each of some copies, messages or reads took, in seconds.
type Lateness struct {
	Sessions int     `json:"sessions"`
	Copies   int64   `json:"copies"`
	Late     int64   `json:"late"`
	ByClock  int64   `json:"by_clock,omitempty"`
	Excused  int64   `json:"excused,omitempty"`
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
	ByClock   int64   `json:"by_clock,omitempty"`
	Excused   int64   `json:"excused,omitempty"`
	P99       float64 `json:"p99"`
	Most      float64 `json:"most"`
}

// SliceJudged is one slice over the window.
type SliceJudged struct {
	Slice               int       `json:"slice"`
	Reads               Reads     `json:"reads,omitzero"`
	PlaceSeconds        float64   `json:"place_seconds,omitempty"`
	Judged              Lateness  `json:"judged"`
	LeftOut             Lateness  `json:"left_out"`
	Whole               Lateness  `json:"whole"`
	Flooded             Lateness  `json:"flooded"`
	Apart               []Apart   `json:"apart,omitempty"`
	Held                int64     `json:"held"`
	HeldJudged          int64     `json:"held_judged"`
	Omitted             int64     `json:"omitted"`
	Waiting             int64     `json:"waiting"`
	UpToStop            *UpToStop `json:"up_to_stop,omitempty"`
	BusiestMinute       int64     `json:"busiest_minute"`
	CopiesPerSecond     float64   `json:"copies_per_second"`
	RealCopiesPerSecond float64   `json:"real_copies_per_second"`
}

// UpToStop are the judged copies, and the window's messages, of which the message was stored, or ready to be
// sent, more than CopyWithin and ReadWithin before a signal stopped the run. Late are those that came later
// than that, or not at all.
type UpToStop struct {
	Copies       int64 `json:"copies"`
	CopiesLate   int64 `json:"copies_late"`
	Messages     int64 `json:"messages"`
	MessagesLate int64 `json:"messages_late"`
}

// BehindReadings are the moments of a message by which its copy stood behind a quiet one: at that moment
// the program held or wrote a copy to the same session that it took as one to a quiet session, or a copy
// that itself stood behind such a one. Neither count decides a run, which is judged by all of them.
var BehindReadings = [2]string{WhenStored, WhenHad}

const (
	WhenStored = "when the log stored the message"
	WhenHad    = "when the slice had the message"
)

// Apart are a slice's judged copies that stood behind a quiet one, and the others with what the late ones
// of them waited for.
type Apart struct {
	Reading     string   `json:"reading"`
	BehindQuiet Lateness `json:"behind_quiet"`
	Others      Lateness `json:"others"`
	Unknown     int64    `json:"unknown"`
	Waits       Waits    `json:"waits"`
}

// Waits counts late copies by the longest part of their time: until the slice had the message, from then
// until the program sent the copy, which waits for the one before it in its session, and until it was stored.
type Waits struct {
	Read  int64 `json:"read"`
	Line  int64 `json:"line"`
	Write int64 `json:"write"`
}

// SessionJudged is one session's copies and how often it was marked behind.
type SessionJudged struct {
	Session string `json:"session"`
	Slice   int    `json:"slice"`
	Flooded bool   `json:"flooded"`
	Marked  int64  `json:"marked"`
	Lateness
}

// Copies are the copies the window owes against those that ENVOY_MAILBOXES holds. A copy that is stored a
// second time or out of order behind one of the window's counts as the window's, whenever its message came.
type Copies struct {
	Owed         int64    `json:"owed"`
	Stored       int64    `json:"stored"`
	Missing      int64    `json:"missing"`
	TooLate      int64    `json:"too_late"`
	Doubled      int64    `json:"doubled"`
	OutOfOrder   int64    `json:"out_of_order"`
	Unowed       int64    `json:"unowed"`
	OtherContext int64    `json:"other_context"`
	NoContext    int64    `json:"no_context,omitempty"`
	OtherTime    int64    `json:"other_time,omitempty"`
	Examples     []string `json:"examples"`
}

// StopCounts is how long after a server's stop its late copies are counted apart.
const StopCounts = 10 * time.Minute

// ServerStop is a server that was stopped during the load at At, and was Back when it answered and its streams were
// current. Whoever stopped it tells these. Judged are the copies under way in the StopCounts after At that the
// judged slices count too, by the same rule, and LeftOut those that they leave out.
type ServerStop struct {
	Server  string    `json:"server"`
	At      time.Time `json:"at"`
	Back    time.Time `json:"back"`
	Judged  Lateness  `json:"judged"`
	LeftOut Lateness  `json:"left_out"`
}

// QuietCopies are the window's copies to sessions that had rested on the day, whether the run judges them or
// not: how long each took from when the log stored its message to when the mailbox stored it, and how long
// the program waited for the answer to it. A copy that was sent and got no answer counts with the time until
// the program's end, and is one of the Unanswered.
type QuietCopies struct {
	Lateness
	Answer     Lateness `json:"answer"`
	Unanswered int64    `json:"unanswered,omitempty"`
}

// Judged is a run measured from its stores and its replica's record. OfOthers are the stored copies of messages
// that the load did not write, in a log that is Shared: nothing is said of them.
type Judged struct {
	Copies           Copies          `json:"copies"`
	Slices           []SliceJudged   `json:"slices"`
	SlicesFromSent   []SliceJudged   `json:"slices_from_sent,omitempty"`
	Lead             Copies          `json:"lead"`
	Messages         int64           `json:"messages"`
	Sent             Lateness        `json:"sent"`
	SentOwn          Lateness        `json:"sent_own"`
	Logged           Lateness        `json:"logged"`
	Writes           Lateness        `json:"writes"`
	RowWrites        Lateness        `json:"row_writes"`
	FirstCopies      int             `json:"first_copies"`
	FirstRefused     int             `json:"first_refused"`
	CopiesPerSecond  float64         `json:"copies_per_second"`
	FloodedSessions  int             `json:"flooded_sessions"`
	OtherSessions    int             `json:"other_sessions"`
	FloodedMarked    int             `json:"flooded_marked"`
	OthersMarked     int             `json:"others_marked"`
	Quiet            QuietCopies     `json:"quiet"`
	Named            []SessionJudged `json:"named"`
	EndedBefore      EndedBefore     `json:"ended_before"`
	OfOthers         int64           `json:"of_others,omitempty"`
	Away             Away            `json:"away,omitzero"`
	Lists            ListsStood      `json:"lists,omitzero"`
	Hosts            HostsJudged     `json:"hosts,omitzero"`
	HostTimes        *HostTimes      `json:"host_times,omitempty"`
	Returns          *Returns        `json:"returns,omitempty"`
	Stop             *ServerStop     `json:"server_stop,omitempty"`
	Lost             []string        `json:"lost"`
	Failures         []string        `json:"failures"`
	FailuresFromSent []string        `json:"failures_from_sent,omitempty"`
	SentLate         string          `json:"sent_late,omitempty"`
	LoggedLate       string          `json:"logged_late,omitempty"`
}

// JudgedCopy is one stored copy as the judge took it, for the run's raw record.
type JudgedCopy struct {
	StoredCopy
	Slice                                        int
	SentAt, ReadyAt                              int64
	HadAt, WrittenAt, AnsweredAt                 int64
	Lead, Flooded, Quiet, LeftOut, Omitted, Held bool
	BehindQuiet, unknown                         [len(BehindReadings)]bool
	HostAt                                       int64
	Gone                                         bool
}

func percentile(sorted []float64, share float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(0, int(math.Ceil(share*float64(len(sorted))))-1)]
}

func (j *judge) quietCopies(all []JudgedCopy) QuietCopies {
	q := QuietCopies{Lateness: j.lateness(all, false, func(c JudgedCopy) bool { return c.Quiet })}
	ended := j.run.Started.Add(time.Duration(j.run.Seconds * float64(time.Second))).UnixNano()
	var took []float64
	for key, write := range j.writes {
		if key.seq < j.first || !j.owed[key.session].isRested(key.seq) {
			continue
		}
		answered := write[1]
		if answered == 0 {
			q.Unanswered++
			answered = max(ended, write[0])
		}
		took = append(took, time.Duration(answered-write[0]).Seconds())
	}
	q.Answer = latenessOf(took, CopyWithin, 0)
	return q
}

func (j *judge) lateness(copies []JudgedCopy, fromSent bool, take func(JudgedCopy) bool) Lateness {
	var took []float64
	sessions := map[string]bool{}
	for _, c := range copies {
		if c.Lead || !take(c) {
			continue
		}
		from := c.LogTime
		if fromSent {
			from = c.ReadyAt
		}
		took = append(took, time.Duration(c.StoredAt-from).Seconds())
		sessions[c.Session] = true
	}
	l := latenessOf(took, CopyWithin, j.copySlack(fromSent))
	l.Sessions = len(sessions)
	return l
}

func (j *judge) copySlack(fromSent bool) time.Duration {
	return j.terms.slack(j.terms.OneLeader && !fromSent)
}

func (j *judge) readSlack(fromSent bool) time.Duration { return j.terms.slack(fromSent) }

func latenessOf(took []float64, within, slack time.Duration) Lateness {
	slices.Sort(took)
	l := Lateness{Copies: int64(len(took)), Median: percentile(took, 0.5), P99: percentile(took, 1-LateShare), Most: percentile(took, 1)}
	for _, seconds := range took {
		read, counted := seconds > within.Seconds(), seconds-within.Seconds() > -slack.Seconds()
		if counted {
			l.Late++
		}
		if counted && !read {
			l.ByClock++
		}
		if read && !counted {
			l.Excused++
		}
	}
	return l
}

type owedCopies struct {
	seqs            []uint64
	rested, omitted map[uint64]bool
}

func (o *owedCopies) isRested(seq uint64) bool { return o != nil && o.rested[seq] }

func owedTo(w *Window) (copies map[string]*owedCopies, flooded map[string]bool) {
	copies, flooded = map[string]*owedCopies{}, map[string]bool{}
	first, _ := w.Bounds()
	byLog := w.byLog()
	of := func(session string) *owedCopies {
		if copies[session] == nil {
			copies[session] = &owedCopies{rested: map[uint64]bool{}, omitted: map[uint64]bool{}}
		}
		return copies[session]
	}
	w.each(func(r WindowRecord, at []uint64) {
		fault := at[0] >= first && FaultEvent(r.Message.Subject)
		for i, to := range r.Message.To {
			for set := range w.Arrangement.Sets {
				session := SetName(w.Sessions[to], set, w.Arrangement.Sets)
				owed, seq := of(session), at[set]
				if _, differs := byLog[session][seq]; differs {
					continue
				}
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
	for session, differs := range byLog {
		owed := of(session)
		for seq, owes := range differs {
			if owes {
				owed.seqs = append(owed.seqs, seq)
			}
		}
		slices.Sort(owed.seqs)
	}
	return copies, flooded
}

func tooLarge(w *Window) map[uint64]bool {
	large := map[uint64]bool{}
	w.each(func(r WindowRecord, at []uint64) {
		m := *r.Message
		if longestEscape*m.DataBytes+len(`""`) <= MostBodyBytes {
			return
		}
		msg, _, err := dayMessage(m, messageID(m.Seq, 0, w.Arrangement.Sets), 0, w.Arrangement.NoConditions, bytes.Repeat([]byte{'x'}, m.DataBytes))
		if err != nil {
			return
		}
		body, err := json.Marshal(string(msg.Data))
		if err != nil || len(body) <= MostBodyBytes {
			return
		}
		for _, seq := range at {
			large[seq] = true
		}
	})
	return large
}

func (c *Copies) example(format string, args ...any) {
	if len(c.Examples) < 20 {
		c.Examples = append(c.Examples, fmt.Sprintf(format, args...))
	}
}

type judge struct {
	w           *Window
	l           *Loaded
	run         ReplicaRun
	first, last uint64
	terms       Terms
	owed        map[string]*owedCopies
	flooded     map[string]bool
	tooLarge    map[uint64]bool
	stop        int64
	sent, ready map[uint64]int64
	writes      map[copyKey][2]int64
	out         Judged
	by          []sliceCopies
	recorded    bool
}

type copyKey struct {
	session string
	seq     uint64
}

type sliceCopies struct {
	stored                   []JudgedCopy
	owed, judged, due        int64
	waiting, waitingFromSent int64
}

// Judge measures a run of the window that l loaded: each owed copy against the stored ones, of the kind that
// MostBodyBytes asks for, and the times against the arrangement's bars. A stored copy that nobody is owed is
// among the Lost of a run that was stopped too. known is when each session got its newest copy before the run.
// For a run that was stopped it takes a bar as missed only where nothing after the stop could have kept
// it, or, where the replica stopped itself for its memory, where the bar was missed by then. A copy that
// is not stored is then lost only where its time was over. A run that a signal stopped has missed a bar where
// the messages of UpToStop alone missed it.
func Judge(w *Window, l *Loaded, run ReplicaRun, stored []StoredCopy, known map[string]int64, terms Terms) (Judged, []JudgedCopy) {
	w = w.As(l)
	j := &judge{w: w, l: l, run: run, terms: terms, by: make([]sliceCopies, native.FanoutSlices), sent: map[uint64]int64{}, ready: map[uint64]int64{}, writes: map[copyKey][2]int64{}}
	j.first, j.last = w.Bounds()
	j.out.Messages = (w.Messages - w.LeadMessages) * int64(w.Arrangement.Sets)
	switch {
	case run.StoppedAt != 0:
		j.stop = run.Started.UnixNano() + run.StoppedAt
	case !terms.ByHand.IsZero():
		j.stop = terms.ByHand.UnixNano()
	case run.Stopped != "":
		j.stop = run.StoppedOutside.UnixNano()
	}
	j.owed, j.flooded = owedTo(w)
	j.tooLarge, j.out.EndedBefore = tooLarge(w), w.EndedBefore
	j.recorded = slices.ContainsFunc(run.Slices, func(s SliceRun) bool { return s.Read > 0 || len(s.Reads) > 0 })
	l.EachSeq(w.Arrangement.Sets, func(i, _ int, seq uint64) {
		if i < len(l.Sent) {
			j.sent[seq] = l.Began.UnixNano() + l.Sent[i]
		}
	})
	from, isLogged := j.loggedAt(j.first)
	var took []float64
	first := map[string]CopyWrite{}
	for _, w := range run.Writes {
		if earliest, again := first[w.Session]; !again || w.At < earliest.At {
			first[w.Session] = w
		}
		at, key := run.Started.UnixNano()+w.At, copyKey{w.Session, w.LogSeq}
		times, again := j.writes[key]
		if !again {
			times[0] = at
		}
		if !w.Failed {
			times[1] = at + w.Took
		}
		j.writes[key] = times
		if isLogged && at >= from && !w.Failed {
			took = append(took, time.Duration(w.Took).Seconds())
		}
	}
	j.out.Writes = latenessOf(took, CopyWithin, 0)
	j.out.FirstCopies = len(first)
	for _, w := range first {
		if w.Refused {
			j.out.FirstRefused++
		}
	}
	took = nil
	for _, w := range run.RowWrites {
		if isLogged && run.Started.UnixNano()+w.At >= from && !w.Failed {
			took = append(took, time.Duration(w.Took).Seconds())
		}
	}
	j.out.RowWrites = latenessOf(took, CopyWithin, 0)
	j.judgePace()
	j.judgeLists()
	j.judgeSessions(stored, known)
	if j.out.Away = w.Away; w.Arrangement.Away {
		j.out.Away.Waiting = j.out.Copies.Stored + j.out.Lead.Stored
	}
	var all []JudgedCopy
	began, ended := int64(math.MaxInt64), int64(0)
	runs := run.Slices
	if terms.StoresOnly {
		runs = make([]SliceRun, native.FanoutSlices)
		for i := range runs {
			runs[i].Slice = i
		}
	}
	for _, s := range runs {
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
	j.judgeHosts()
	for _, by := range j.by {
		all = append(all, by.stored...)
	}
	j.out.Quiet = j.quietCopies(all)
	j.out.Stop = j.judgeStop(all)
	if ended > began {
		j.out.CopiesPerSecond = float64(j.out.Copies.Stored) / time.Duration(ended-began).Seconds()
	}
	return j.out, all
}

func (j *judge) judgeStop(all []JudgedCopy) *ServerStop {
	if j.terms.Stop == nil {
		return nil
	}
	stop := *j.terms.Stop
	from, to := stop.At.UnixNano(), stop.At.Add(StopCounts).UnixNano()
	underWay := func(c JudgedCopy) bool { return !j.outside(c) && c.StoredAt > from && c.LogTime < to }
	stop.Judged = j.lateness(all, false, func(c JudgedCopy) bool { return underWay(c) && !c.LeftOut })
	stop.LeftOut = j.lateness(all, false, func(c JudgedCopy) bool { return underWay(c) && c.LeftOut })
	return &stop
}

func (j *judge) loggedAt(seq uint64) (int64, bool) {
	if j.run.TimesFrom == 0 || seq < j.run.TimesFrom || seq-j.run.TimesFrom >= uint64(len(j.run.LogTimes)) {
		return 0, false
	}
	return j.run.Started.UnixNano() + j.run.LogTimes[seq-j.run.TimesFrom], true
}

func (j *judge) loggedBy(seq uint64) (int64, bool) {
	if at, ok := j.loggedAt(seq); ok {
		return at, true
	}
	return j.l.Ended.UnixNano(), j.l.Whole
}

func (j *judge) hadAt(slice int, seq uint64) int64 {
	for _, s := range j.run.Slices {
		if i := seq - j.run.TimesFrom; s.Slice == slice && j.run.TimesFrom != 0 && i < uint64(len(s.Reads)) {
			return j.run.Started.UnixNano() + s.Reads[i]
		}
	}
	return 0
}

func (j *judge) judgePace() {
	a := j.w.Arrangement
	if !a.Paced {
		return
	}
	stop := j.stop
	if stop != 0 {
		stop = min(stop, j.l.Ended.UnixNano())
	}
	var sentAfter, ownAfter, loggedAfter []float64
	index, before, own, held := 0, int64(0), int64(0), j.l.Held
	due, unstored, slack := int64(0), int64(0), j.terms.slack(false)
	j.w.each(func(r WindowRecord, at []uint64) {
		i := index
		index++
		dueAt := j.l.Began.Add(r.Message.Time.Sub(j.w.Start)).UnixNano()
		var sent, blocked int64
		switch {
		case i < len(j.l.Sent):
			sent, blocked = j.l.Began.UnixNano()+j.l.Sent[i], j.l.Blocked[i]
		case stop != 0 && dueAt < stop:
			sent, blocked, held = stop, held, 0
		default:
			return
		}
		busy := sent - max(dueAt, before)
		own = min(sent, max(dueAt, own)+busy-min(busy, blocked))
		before = sent
		for _, seq := range at {
			j.ready[seq] = own
		}
		if at[0] < j.first {
			return
		}
		if stop == 0 || dueAt < stop {
			sentAfter = append(sentAfter, time.Duration(sent-dueAt).Seconds())
			ownAfter = append(ownAfter, time.Duration(own-dueAt).Seconds())
		}
		if stop != 0 && dueAt >= stop-LoggedWithin.Nanoseconds() {
			return
		}
		for _, seq := range at {
			due++
			logged, ok := j.loggedAt(seq)
			switch {
			case stop != 0 && (ok && logged+slack.Nanoseconds() > stop || !ok && j.terms.LogRead && !j.terms.NoClocks):
				unstored++
			case ok:
				loggedAfter = append(loggedAfter, time.Duration(logged-own).Seconds())
			}
		}
	})
	j.out.Sent, j.out.SentOwn, j.out.Logged = latenessOf(sentAfter, SentWithin, 0), latenessOf(ownAfter, SentWithin, 0), latenessOf(loggedAfter, LoggedWithin, slack)
	j.out.Logged.Copies, j.out.Logged.Late = j.out.Logged.Copies+unstored, j.out.Logged.Late+unstored
	if a.Bars == NoBars {
		return
	}
	if j.out.SentOwn.Share() > LateShare {
		j.out.SentLate = fmt.Sprintf("the loader sent %d of the window's %d messages more than %s after their time by its own doing, above %.0f%%", j.out.SentOwn.Late, j.out.SentOwn.Copies, SentWithin, 100*LateShare)
	}
	of, which := j.out.Messages, "the window's %d messages"
	if stop != 0 {
		of, which = due, "the %d messages due "+LoggedWithin.String()+" before the stop"
	}
	if float64(j.out.Logged.Late) > LateShare*float64(of) {
		j.out.LoggedLate = fmt.Sprintf("the log stored %d of "+which+" more than %s after the loader was ready to send them, above %.0f%%", j.out.Logged.Late, of, LoggedWithin, 100*LateShare)
	}
}

func (j *judge) deadline(slice int) int64 {
	switch {
	case j.w.Arrangement.NoTimeBar != "":
	case j.w.Arrangement.Bars == RateBars:
		for _, s := range j.run.Slices {
			if had := passOf(s, j.first).Had; s.Slice == slice && had >= 0 {
				return j.run.Started.UnixNano() + int64(had*float64(time.Second)) + (DayWithin - j.terms.slack(false)).Nanoseconds()
			}
		}
	case j.w.Arrangement.Paced:
		if last, ok := j.loggedBy(j.last); ok {
			_, byLog := j.loggedAt(j.last)
			return last + (LostAfter - j.terms.slack(byLog && j.terms.OneLeader)).Nanoseconds()
		}
	}
	return 0
}

func (j *judge) ownContext(c StoredCopy) (own, known bool) {
	if j.terms.Hosts == nil {
		return c.Context == FixtureContext(c.Session), c.Context != ""
	}
	return j.terms.Hosts.ownContext(c)
}

func (j *judge) judgeSessions(stored []StoredCopy, known map[string]int64) {
	a := j.w.Arrangement
	want, flooded := j.owed, j.flooded
	bySession := map[string][]StoredCopy{}
	for _, c := range stored {
		if j.l.Shared && c.LogSeq != 0 {
			if _, ours := slices.BinarySearch(j.l.Seqs, c.LogSeq); !ours {
				j.out.OfOthers++
				continue
			}
		}
		bySession[c.Session] = append(bySession[c.Session], c)
	}
	marked := map[string]int64{}
	for _, s := range j.run.Slices {
		for session, times := range s.MarkedBehind {
			marked[session] = times
		}
	}
	lost := int64(0)
	for _, session := range sortedSessions(want, bySession) {
		slice := topology.FanoutSliceOf(session)
		by, deadline := &j.by[slice], j.deadline(slice)
		owed := want[session]
		if owed == nil {
			owed = &owedCopies{}
		}
		count := func(seq uint64) *Copies {
			if seq != 0 && seq < j.first {
				return &j.out.Lead
			}
			return &j.out.Copies
		}
		judged := func(seq uint64) bool {
			return seq >= j.first && (a.JudgeQuiet || !owed.rested[seq]) && (a.Bars != BurstBars || !flooded[session])
		}
		seen := map[uint64]bool{}
		newest, before := uint64(0), known[session]
		var copies []JudgedCopy
		for _, c := range bySession[session] {
			byHeader := c.LogTime
			if logged, isLogged := j.loggedAt(c.LogSeq); isLogged {
				c.LogTime = logged
			}
			_, isOwed := slices.BinarySearch(owed.seqs, c.LogSeq)
			of, kind := count(c.LogSeq), native.SessionMailCopyKindMessage
			if j.tooLarge[c.LogSeq] {
				kind = native.SessionMailCopyKindTooLarge
			}
			switch {
			case c.Kind != kind || !isOwed:
				of.Unowed++
				of.example("%s of slice %d holds a %s of %d at %d, which the day does not owe it", session, slice, c.Kind, c.LogSeq, c.Seq)
				continue
			case seen[c.LogSeq]:
				of = count(newest)
				of.Doubled++
				of.example("%s of slice %d holds a second copy of %d at %d", session, slice, c.LogSeq, c.Seq)
				continue
			case c.LogSeq < newest:
				late := count(newest)
				late.OutOfOrder++
				late.example("%s of slice %d holds the copy of %d at %d, after that of %d", session, slice, c.LogSeq, c.Seq, newest)
			}
			switch own, known := j.ownContext(c); {
			case own:
			case !known:
				of.NoContext++
			default:
				of.OtherContext++
				of.example("%s of slice %d holds the copy of %d at %d under the context %s, which is not its own", session, slice, c.LogSeq, c.Seq, c.Context)
			}
			if deadline != 0 && c.StoredAt > deadline {
				of.TooLate++
				of.example("%s of slice %d got the copy of %d at %d, %.1f s after the last time for one", session, slice, c.LogSeq, c.Seq, time.Duration(c.StoredAt-deadline).Seconds())
			}
			if c.LogTime != byHeader {
				of.OtherTime++
				of.example("%s of slice %d holds the copy of %d at %d, whose header has a time of the log that is %s from the log's own", session, slice, c.LogSeq, c.Seq, time.Duration(byHeader-c.LogTime))
			}
			of.Stored++
			seen[c.LogSeq], newest = true, max(newest, c.LogSeq)
			judgedCopy := JudgedCopy{StoredCopy: c, Slice: slice, SentAt: j.sent[c.LogSeq], ReadyAt: j.ready[c.LogSeq], Lead: c.LogSeq < j.first, Flooded: flooded[session],
				Quiet: owed.rested[c.LogSeq], LeftOut: !a.JudgeQuiet && owed.rested[c.LogSeq], Omitted: !a.JudgeQuiet && owed.omitted[c.LogSeq], HadAt: j.hadAt(slice, c.LogSeq)}
			if write, ok := j.writes[copyKey{session, c.LogSeq}]; ok {
				judgedCopy.WrittenAt, judgedCopy.AnsweredAt = write[0], write[1]
				judgedCopy.Held = before == 0 || judgedCopy.WrittenAt-before > QuietAfter.Nanoseconds()
				before = judgedCopy.WrittenAt
			}
			for r, reading := range BehindReadings {
				at := c.LogTime
				if reading == WhenHad {
					at = judgedCopy.HadAt
				}
				next := judgedCopy.WrittenAt
				for i := len(copies) - 1; i >= 0 && !judgedCopy.BehindQuiet[r]; i-- {
					ahead := copies[i]
					if ahead.AnsweredAt == 0 {
						judgedCopy.unknown[r] = at < next
						break
					}
					if ahead.AnsweredAt <= at {
						break
					}
					judgedCopy.BehindQuiet[r] = ahead.HadAt <= at && (ahead.Held || ahead.BehindQuiet[r])
					next = ahead.WrittenAt
				}
			}
			copies = append(copies, judgedCopy)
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
			logged, isLogged := j.loggedBy(seq)
			due := isLogged && (j.stop == 0 || logged <= j.stop)
			if judged(seq) && due {
				by.due++
			}
			if seen[seq] {
				continue
			}
			of.Missing++
			if (seq >= j.first || j.terms.StoresOnly) && (j.stop == 0 || deadline != 0 && j.stop > deadline) {
				lost++
			}
			of.example("%s of slice %d has no copy of %d", session, slice, seq)
			if judged(seq) && due && j.stop != 0 {
				if j.stop-logged > (CopyWithin - j.terms.slack(false)).Nanoseconds() {
					by.waiting++
				}
				if j.stop-j.ready[seq] > CopyWithin.Nanoseconds() {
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
			Lateness: j.lateness(copies, false, func(c JudgedCopy) bool { return c.Flooded || !c.LeftOut })}
		if of.Flooded || of.Marked > 0 || of.Share() > LateShare {
			j.out.Named = append(j.out.Named, of)
		}
	}
	held := j.out.Copies
	if lead := j.out.Lead; j.terms.StoresOnly {
		held.Owed, held.Stored, held.TooLate, held.Doubled = held.Owed+lead.Owed, held.Stored+lead.Stored, held.TooLate+lead.TooLate, held.Doubled+lead.Doubled
		held.OutOfOrder, held.OtherContext, held.Unowed = held.OutOfOrder+lead.OutOfOrder, held.OtherContext+lead.OtherContext, held.Unowed+lead.Unowed
	}
	for _, missed := range []struct {
		n    int64
		what string
	}{{lost, "were not stored"}, {held.TooLate, "were stored too late"}, {held.Doubled, "were stored twice"}, {held.OutOfOrder, "were stored out of order"}, {held.OtherContext, "were stored under another session's rights"}} {
		if missed.n > 0 {
			j.out.Lost = append(j.out.Lost, fmt.Sprintf("%d of %d copies %s", missed.n, held.Owed, missed.what))
		}
	}
	if held.Unowed > 0 {
		j.out.Lost = append(j.out.Lost, fmt.Sprintf("%d of %d stored copies are owed to nobody", held.Unowed, held.Stored+held.Doubled+held.Unowed))
	}
}

// outside tells whether the copy is none of the load's bars for a time, since its session is in the fault's events.
func (j *judge) outside(c JudgedCopy) bool { return j.w.Arrangement.Bars == BurstBars && c.Flooded }

func (j *judge) judgeSlice(s SliceRun, fromSent bool) (o SliceJudged, from, to int64) {
	a, by := j.w.Arrangement, j.by[s.Slice]
	o = SliceJudged{Slice: s.Slice, RealCopiesPerSecond: float64(by.owed) / a.Span.Seconds(), Waiting: by.waiting}
	if fromSent {
		o.Waiting = by.waitingFromSent
	}
	j.measureReads(&o, s, fromSent)
	o.Judged = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !j.outside(c) && !c.LeftOut })
	o.LeftOut = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !j.outside(c) && c.LeftOut })
	o.Whole = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return !j.outside(c) })
	o.Flooded = j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return c.Flooded })
	if !j.terms.ByHand.IsZero() {
		o.UpToStop.Copies, o.UpToStop.CopiesLate = o.Waiting, o.Waiting
		for _, c := range by.stored {
			from, slack := c.LogTime, j.terms.slack(false)
			if fromSent {
				from, slack = c.ReadyAt, 0
			}
			if c.Lead || c.LeftOut || j.outside(c) || j.stop-from <= (CopyWithin-slack).Nanoseconds() {
				continue
			}
			o.UpToStop.Copies++
			if c.StoredAt-from > (CopyWithin - j.copySlack(fromSent)).Nanoseconds() {
				o.UpToStop.CopiesLate++
			}
		}
	}
	timed := func(c JudgedCopy) bool { return !j.outside(c) && !c.LeftOut && c.HadAt != 0 && c.WrittenAt != 0 }
	for r, reading := range BehindReadings {
		apart := Apart{Reading: reading,
			BehindQuiet: j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return timed(c) && c.BehindQuiet[r] }),
			Others:      j.lateness(by.stored, fromSent, func(c JudgedCopy) bool { return timed(c) && !c.BehindQuiet[r] })}
		for _, c := range by.stored {
			from := c.LogTime
			if fromSent {
				from = c.ReadyAt
			}
			if c.Lead || !timed(c) || c.BehindQuiet[r] {
				continue
			}
			if c.unknown[r] {
				apart.Unknown++
			}
			if c.StoredAt-from <= (CopyWithin - j.copySlack(fromSent)).Nanoseconds() {
				continue
			}
			switch read, line, write := c.HadAt-from, c.WrittenAt-c.HadAt, c.StoredAt-c.WrittenAt; max(read, line, write) {
			case read:
				apart.Waits.Read++
			case line:
				apart.Waits.Line++
			default:
				apart.Waits.Write++
			}
		}
		o.Apart = append(o.Apart, apart)
	}
	if j.terms.StoresOnly {
		o.Reads, o.Apart = Reads{}, nil
	}
	var times []int64
	for _, c := range by.stored {
		if c.Lead {
			continue
		}
		times = append(times, c.StoredAt)
		if j.outside(c) {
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
	from, begun := j.run.Started.Add(time.Duration(first.Had*float64(time.Second))).UnixNano(), first.Had >= 0
	if j.terms.StoresOnly {
		from, begun = j.loggedAt(j.first)
	}
	if !begun || len(times) == 0 {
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
		since = "ready to be sent"
	}
	itself, byHand := j.run.StoppedAt != 0, o.UpToStop != nil
	if j.terms.StoresOnly {
		a.ReadBar = 0
	}
	if j.stop == 0 || itself && o.Reads.Had > 1 || byHand && a.Bars == RateBars && o.Reads.Had > 0 {
		if o.Reads.PerSecond < a.ReadBar {
			miss("read %.1f messages a second, want at least %.0f", o.Reads.PerSecond, a.ReadBar)
		}
	}
	reads, copies := o.Reads.Messages, by.judged
	lateReads, lateCopies := o.Reads.Late, o.Judged.Late+o.Waiting
	switch {
	case byHand:
		reads, copies, lateReads, lateCopies = o.UpToStop.Messages, o.UpToStop.Copies, o.UpToStop.MessagesLate, o.UpToStop.CopiesLate
	case itself:
		reads, copies = 0, by.due
		for seq := j.first; seq <= j.last; seq++ {
			if logged, ok := j.loggedAt(seq); ok && logged <= j.stop {
				reads++
			}
		}
	}
	if a.Bars == BurstBars && float64(lateReads) > LateShare*float64(reads) {
		miss("had %d of %d messages more than %s after they were %s, or not at all, want at most %.0f%%", lateReads, reads, ReadWithin, since, 100*LateShare)
	}
	if (a.Bars == CopyBars || a.Bars == BurstBars) && float64(lateCopies) > LateShare*float64(copies) {
		miss("stored %d of %d judged copies more than %s after their messages were %s, want at most %.0f%%", lateCopies, copies, CopyWithin, since, 100*LateShare)
	}
	if j.stop == 0 && !j.terms.StoresOnly && (!s.Done || s.Err != "") {
		miss("did not pass the log's end in %.0f s: %s", s.Seconds, s.Err)
	}
	return failures
}

func (j *judge) measureReads(o *SliceJudged, s SliceRun, fromSent bool) {
	byHand, slack := !j.terms.ByHand.IsZero(), j.readSlack(fromSent)
	if byHand {
		o.UpToStop = &UpToStop{}
	}
	o.Reads.Messages = j.out.Messages
	first, last := passOf(s, j.first).Had, passOf(s, j.last).Had
	if first >= 0 && last >= 0 {
		o.Reads.Had = o.Reads.Messages
	}
	switch {
	case len(s.Reads) > 0 || byHand && j.recorded && j.w.Arrangement.Paced:
		var took []float64
		never := int64(0)
		o.Reads.Had = 0
		j.eachOfWindow(func(seq uint64) {
			i := seq - j.run.TimesFrom
			from, ok := j.loggedAt(seq)
			if fromSent {
				from = j.ready[seq]
			}
			had := i < uint64(len(s.Reads))
			waited := j.stop - from
			if had {
				o.Reads.Had++
				last = time.Duration(s.Reads[i]).Seconds()
				waited = j.run.Started.UnixNano() + s.Reads[i] - from
				took = append(took, time.Duration(waited).Seconds())
			} else if j.stop == 0 || ok && waited > (ReadWithin-slack).Nanoseconds() {
				never++
			}
			if byHand && ok && j.stop-from > (ReadWithin-slack).Nanoseconds() {
				o.UpToStop.Messages++
				if waited > (ReadWithin - slack).Nanoseconds() {
					o.UpToStop.MessagesLate++
				}
			}
		})
		l := latenessOf(took, ReadWithin, slack)
		o.Reads.Late, o.Reads.ByClock, o.Reads.Excused, o.Reads.P99, o.Reads.Most = l.Late+never, l.ByClock, l.Excused, l.P99, l.Most
	case byHand && first >= 0 && last < 0:
		j.eachOfWindow(func(seq uint64) {
			if seq < j.l.FirstSeq+uint64(s.Read) {
				o.Reads.Had++
			}
		})
		last = s.Seconds
	}
	if first >= 0 && last > first {
		o.Reads.PerSecond = float64(o.Reads.Had) / (last - first)
	}
}

func (j *judge) eachOfWindow(do func(seq uint64)) {
	j.w.each(func(_ WindowRecord, at []uint64) {
		if at[0] < j.first {
			return
		}
		for _, seq := range at {
			do(seq)
		}
	})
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
